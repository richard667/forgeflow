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
	"github.com/richard667/forgeflow/utils"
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
	workRoot := flag.String("work-root", filepath.Join(os.TempDir(), "forgeflow-worker"), "root directory for isolated run workspaces (must not overlap allowed-roots)")
	allowedRootsRaw := flag.String("allowed-roots", "", "comma-separated POSIX absolute directories allowed for Project repositories")
	maxConcurrency := flag.Int("max-concurrency", 4, "maximum concurrent step tasks on this worker (1..64)")
	credFile := flag.String("cred-file", defaultCredPath(), "path to store persistent worker credentials")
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
	allowedRoots := parseCSV(*allowedRootsRaw)

	cleanWorkRoot, err := utils.ValidateCanonicalNonRootPOSIXDir(*workRoot)
	if err != nil {
		log.Fatalf("invalid --work-root: %v", err)
	}
	if err := os.MkdirAll(cleanWorkRoot, 0o755); err != nil {
		log.Fatalf("create work-root %s: %v", cleanWorkRoot, err)
	}
	resolvedRoots := make([]string, 0, len(allowedRoots))
	for _, r := range allowedRoots {
		cleaned, vErr := utils.ValidateCanonicalNonRootPOSIXDir(r)
		if vErr != nil {
			log.Fatalf("invalid --allowed-roots entry %q: %v", r, vErr)
		}
		info, sErr := os.Stat(cleaned)
		if sErr != nil || !info.IsDir() {
			log.Fatalf("--allowed-roots entry %q does not exist or is not a directory", cleaned)
		}
		if realPath, evalErr := filepath.EvalSymlinks(cleaned); evalErr == nil {
			cleaned = realPath
		}
		resolvedRoots = append(resolvedRoots, cleaned)
	}
	if _, err := utils.ValidateAllowedRoots(resolvedRoots, cleanWorkRoot); err != nil {
		log.Fatalf("invalid allowed-roots / work-root configuration: %v", err)
	}
	if *maxConcurrency < 1 || *maxConcurrency > 64 {
		log.Fatalf("--max-concurrency must be between 1 and 64")
	}

	hostInfo := discovery.HostInfo()
	runtimes := discovery.Discover(ctx)

	client := &http.Client{Timeout: 35 * time.Second}
	creds, err := loadCredentials(*credFile)
	if err != nil || creds.WorkerID <= 0 || creds.WorkerToken == "" || *enrollToken != "" {
		if strings.TrimSpace(*enrollToken) == "" {
			log.Fatalf("no valid credentials at %s and --enroll-token is empty", *credFile)
		}
		creds, err = enrollWorker(ctx, client, baseURL, strings.TrimSpace(*enrollToken), workerName, labels, hostInfo, cleanWorkRoot, resolvedRoots, *maxConcurrency, runtimes)
		if err != nil {
			log.Fatalf("enroll failed: %v", err)
		}
		if err := saveCredentials(*credFile, creds); err != nil {
			log.Printf("warning: failed to persist credentials to %s: %v", *credFile, err)
		}
		log.Printf("enrolled worker id=%d name=%s runtimes=%d allowed_roots=%v", creds.WorkerID, creds.Name, len(runtimes), resolvedRoots)
	} else {
		baseURL = strings.TrimRight(creds.ServerURL, "/")
		log.Printf("loaded existing credentials for worker id=%d server=%s", creds.WorkerID, baseURL)
	}

	interval := time.Duration(*heartbeatSec) * time.Second
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	var hbAllowedRoots *[]string
	if strings.TrimSpace(*allowedRootsRaw) != "" {
		hbAllowedRoots = &resolvedRoots
	}
	if err := sendHeartbeat(ctx, client, baseURL, creds, labels, hostInfo, cleanWorkRoot, hbAllowedRoots, *maxConcurrency, runtimes); err != nil {
		log.Printf("initial heartbeat error: %v", err)
	}

	runner := &workerclient.Runner{
		ServerURL:      baseURL,
		WorkerID:       creds.WorkerID,
		WorkerToken:    creds.WorkerToken,
		WorkRoot:       cleanWorkRoot,
		AllowedRoots:   resolvedRoots,
		MaxConcurrency: *maxConcurrency,
	}
	var pollWG sync.WaitGroup
	pollWG.Add(1)
	go func() {
		defer pollWG.Done()
		runner.RunPollLoop(ctx)
	}()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	log.Printf("forgeflow-worker running (id=%d, discovered %d CLIs, max_concurrency=%d); press Ctrl+C to stop", creds.WorkerID, len(runtimes), *maxConcurrency)
	for {
		select {
		case <-ctx.Done():
			log.Printf("worker shutting down, waiting for active task cleanup...")
			pollWG.Wait()
			return
		case <-ticker.C:
			latest := discovery.Discover(ctx)
			if err := sendHeartbeat(ctx, client, baseURL, creds, labels, hostInfo, cleanWorkRoot, hbAllowedRoots, *maxConcurrency, latest); err != nil {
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
	allowedRoots []string,
	maxConcurrency int,
	runtimes []discovery.RuntimeInfo,
) (storedCredentials, error) {
	payload, _ := json.Marshal(map[string]any{
		"enroll_token":    enrollToken,
		"name":            name,
		"labels":          labels,
		"host_info":       hostInfo,
		"work_root":       workRoot,
		"allowed_roots":   allowedRoots,
		"max_concurrency": maxConcurrency,
		"runtimes":        runtimes,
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
	allowedRoots *[]string,
	maxConcurrency int,
	runtimes []discovery.RuntimeInfo,
) error {
	body := map[string]any{
		"labels":          labels,
		"host_info":       hostInfo,
		"work_root":       workRoot,
		"max_concurrency": maxConcurrency,
		"runtimes":        runtimes,
	}
	if allowedRoots != nil {
		body["allowed_roots"] = *allowedRoots
	}
	payload, _ := json.Marshal(body)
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
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("heartbeat HTTP %d: %s", resp.StatusCode, string(raw))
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
