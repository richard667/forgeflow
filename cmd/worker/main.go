package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/richard667/forgeflow/pkg/discovery"
	"github.com/richard667/forgeflow/pkg/workerclient"
)

type storedCredentials struct {
	ServerURL   string `json:"server_url"`
	WorkerID    int64  `json:"worker_id"`
	WorkerToken string `json:"worker_token"`
	Name        string `json:"name"`
}

func main() {
	serverURL := flag.String("server", "http://127.0.0.1:8080", "forgeflow server base URL")
	enrollToken := flag.String("enroll-token", "", "one-time enrollment token generated from Forgeflow UI")
	name := flag.String("name", "", "worker display name (defaults to hostname)")
	labelsRaw := flag.String("labels", "", "comma-separated worker labels (e.g. mac,arm64,gpu)")
	workRoot := flag.String("work-root", filepath.Join(os.TempDir(), "forgeflow-worker"), "root directory for isolated run workspaces")
	credFile := flag.String("cred-file", defaultCredPath(), "path to store persistent worker credentials")
	customCLIsRaw := flag.String("custom-cli", "", "comma-separated custom CLI mappings: type=/path/to/bin,type2=/path/to/bin2")
	heartbeatSec := flag.Int("heartbeat-sec", 15, "heartbeat interval in seconds")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	baseURL := strings.TrimRight(strings.TrimSpace(*serverURL), "/")
	workerName := strings.TrimSpace(*name)
	if workerName == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "worker-node"
		}
		workerName = host
	}
	labels := parseCSV(*labelsRaw)
	customSpecs := parseCustomCLIs(*customCLIsRaw)
	hostInfo := discovery.HostInfo()
	runtimes := discovery.Discover(ctx, customSpecs)

	if err := os.MkdirAll(*workRoot, 0o755); err != nil {
		log.Fatalf("create work-root %s: %v", *workRoot, err)
	}

	client := &http.Client{Timeout: 35 * time.Second}
	creds, err := loadCredentials(*credFile)
	if err != nil || creds.WorkerID <= 0 || creds.WorkerToken == "" || *enrollToken != "" {
		if strings.TrimSpace(*enrollToken) == "" {
			log.Fatalf("no valid credentials at %s and --enroll-token is empty", *credFile)
		}
		creds, err = enrollWorker(ctx, client, baseURL, strings.TrimSpace(*enrollToken), workerName, labels, hostInfo, *workRoot, runtimes)
		if err != nil {
			log.Fatalf("enroll failed: %v", err)
		}
		if err := saveCredentials(*credFile, creds); err != nil {
			log.Printf("warning: failed to persist credentials to %s: %v", *credFile, err)
		}
		log.Printf("enrolled worker id=%d name=%s runtimes=%d", creds.WorkerID, creds.Name, len(runtimes))
	} else {
		baseURL = strings.TrimRight(creds.ServerURL, "/")
		log.Printf("loaded existing credentials for worker id=%d server=%s", creds.WorkerID, baseURL)
	}

	interval := time.Duration(*heartbeatSec) * time.Second
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	// Send immediate heartbeat on boot
	if err := sendHeartbeat(ctx, client, baseURL, creds, labels, hostInfo, *workRoot, runtimes); err != nil {
		log.Printf("initial heartbeat error: %v", err)
	}

	// Start task poll & execution loop in background (Spec 002 B14 / Spec 003 B12)
	runner := &workerclient.Runner{
		ServerURL:   baseURL,
		WorkerID:    creds.WorkerID,
		WorkerToken: creds.WorkerToken,
		WorkRoot:    *workRoot,
		CustomSpecs: customSpecs,
	}
	var pollWG sync.WaitGroup
	pollWG.Add(1)
	go func() {
		defer pollWG.Done()
		runner.RunPollLoop(ctx)
	}()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	log.Printf("forgeflow-worker running (id=%d, discovered %d CLIs); press Ctrl+C to stop", creds.WorkerID, len(runtimes))
	for {
		select {
		case <-ctx.Done():
			log.Printf("worker shutting down, waiting for active task cleanup...")
			pollWG.Wait()
			return
		case <-ticker.C:
			latest := discovery.Discover(ctx, customSpecs)
			if err := sendHeartbeat(ctx, client, baseURL, creds, labels, hostInfo, *workRoot, latest); err != nil {
				log.Printf("heartbeat error: %v", err)
			}
		}
	}
}

func defaultCredPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "forgeflow-worker-credentials.json")
	}
	return filepath.Join(home, ".forgeflow-worker", "credentials.json")
}

func loadCredentials(path string) (storedCredentials, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return storedCredentials{}, err
	}
	var c storedCredentials
	if err := json.Unmarshal(raw, &c); err != nil {
		return storedCredentials{}, err
	}
	return c, nil
}

func saveCredentials(path string, c storedCredentials) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func enrollWorker(
	ctx context.Context,
	client *http.Client,
	baseURL, enrollToken, name string,
	labels []string,
	hostInfo map[string]any,
	workRoot string,
	runtimes []discovery.RuntimeInfo,
) (storedCredentials, error) {
	payload, _ := json.Marshal(map[string]any{
		"enroll_token": enrollToken,
		"name":         name,
		"labels":       labels,
		"host_info":    hostInfo,
		"work_root":    workRoot,
		"runtimes":     runtimes,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/workers/enroll", bytes.NewReader(payload))
	if err != nil {
		return storedCredentials{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return storedCredentials{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		return storedCredentials{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}
	var parsed struct {
		Data struct {
			WorkerID    int64  `json:"worker_id"`
			WorkerToken string `json:"worker_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return storedCredentials{}, err
	}
	return storedCredentials{
		ServerURL:   baseURL,
		WorkerID:    parsed.Data.WorkerID,
		WorkerToken: parsed.Data.WorkerToken,
		Name:        name,
	}, nil
}

func sendHeartbeat(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	creds storedCredentials,
	labels []string,
	hostInfo map[string]any,
	workRoot string,
	runtimes []discovery.RuntimeInfo,
) error {
	payload, _ := json.Marshal(map[string]any{
		"labels":    labels,
		"host_info": hostInfo,
		"work_root": workRoot,
		"runtimes":  runtimes,
	})
	url := fmt.Sprintf("%s/api/v1/workers/%d/heartbeat", baseURL, creds.WorkerID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+creds.WorkerToken)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("heartbeat HTTP %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

func parseCSV(raw string) []string {
	out := make([]string, 0)
	for _, part := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func parseCustomCLIs(raw string) []discovery.CustomSpec {
	out := make([]discovery.CustomSpec, 0)
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.SplitN(entry, "=", 2)
		if len(parts) != 2 {
			continue
		}
		out = append(out, discovery.CustomSpec{
			CLIType:    strings.TrimSpace(parts[0]),
			BinaryPath: strings.TrimSpace(parts[1]),
		})
	}
	return out
}
