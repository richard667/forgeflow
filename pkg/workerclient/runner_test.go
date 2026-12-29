package workerclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInjectAgentOverlayAndCleanup(t *testing.T) {
	workDir := t.TempDir()
	origAgentsPath := filepath.Join(workDir, "AGENTS.md")
	const origContent = "# Original Repo Rules\n"
	if err := os.WriteFile(origAgentsPath, []byte(origContent), 0o600); err != nil {
		t.Fatalf("write original AGENTS.md: %v", err)
	}

	prof := &AgentProfile{
		Key:      "coder",
		CLIType:  "claude",
		AgentsMD: "# Extra Agent Rules\nRun tests.",
		Skills: []MaterializedSkill{
			{
				Key:     "go-review",
				Name:    "Go Review",
				Content: "# Go Review Skill",
				Files: []SkillFile{
					{Path: "references/check.md", Content: "- race check"},
				},
			},
		},
	}

	overlay, err := InjectAgentOverlay(workDir, prof)
	if err != nil {
		t.Fatalf("InjectAgentOverlay failed: %v", err)
	}

	for _, rel := range []string{
		".claude/skills/go-review/SKILL.md",
		".claude/skills/go-review/references/check.md",
		".agents/skills/go-review/SKILL.md",
		".agents/skills/go-review/references/check.md",
	} {
		if _, err := os.Stat(filepath.Join(workDir, rel)); err != nil {
			t.Fatalf("expected injected file %s: %v", rel, err)
		}
	}

	overlay.Cleanup()

	for _, rel := range []string{".claude/skills/go-review", ".agents/skills/go-review"} {
		if _, err := os.Stat(filepath.Join(workDir, rel)); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed after cleanup", rel)
		}
	}
	restored, err := os.ReadFile(origAgentsPath)
	if err != nil || string(restored) != origContent {
		t.Fatalf("expected original AGENTS.md restored, got %q err=%v", string(restored), err)
	}
}

func TestInjectAgentOverlay_PreservesExistingAndRollsBackPartialFailure(t *testing.T) {
	workDir := t.TempDir()
	conflictDir := filepath.Join(workDir, ".claude/skills/demo/conflict")
	if err := os.MkdirAll(conflictDir, 0o755); err != nil {
		t.Fatalf("mkdir conflict: %v", err)
	}
	keepPath := filepath.Join(conflictDir, "keep.txt")
	if err := os.WriteFile(keepPath, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write keep: %v", err)
	}

	_, err := InjectAgentOverlay(workDir, &AgentProfile{
		Key:     "coder",
		CLIType: "claude",
		Skills: []MaterializedSkill{
			{
				Key:     "demo",
				Name:    "Demo",
				Content: "# Demo",
				Files:   []SkillFile{{Path: "conflict", Content: "cannot overwrite dir"}},
			},
		},
	})
	if err == nil {
		t.Fatalf("expected error when injected file collides with existing directory")
	}
	if _, sErr := os.Stat(filepath.Join(workDir, ".claude/skills/demo/SKILL.md")); !os.IsNotExist(sErr) {
		t.Fatalf("expected SKILL.md rolled back on partial injection failure")
	}
	got, rErr := os.ReadFile(keepPath)
	if rErr != nil || string(got) != "keep" {
		t.Fatalf("expected keep.txt intact after rollback, got %q err=%v", string(got), rErr)
	}
}

func TestRunCommandTask_TimeoutKillsProcessGroupPromptly(t *testing.T) {
	workDir := t.TempDir()
	r := &Runner{}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	start := time.Now()
	comp := r.runCommandTask(ctx, workDir, &TaskPayload{Cmd: "sleep 3 & wait"})
	elapsed := time.Since(start)
	if comp.Status != "failed" || !strings.Contains(comp.ErrorMessage, "timed out") {
		t.Fatalf("expected timed out failed completion, got %+v", comp)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("timeout took too long (%v); process group was not killed promptly", elapsed)
	}
}

func TestWorkerEnvSanitizationAndSymlinkSafety(t *testing.T) {
	t.Setenv("FORGEFLOW_MASTER_KEY", "master-key-worker")
	t.Setenv("FORGEFLOW_DB_DSN", "postgres://worker-secret")
	t.Setenv("FORGEFLOW_JWT_SECRET", "jwt-worker")
	t.Setenv("FORGEFLOW_ADMIN_PASSWORD", "admin-worker")
	t.Setenv("WORKER_NORMAL_VAR", "keep-worker")

	workDir := t.TempDir()
	r := &Runner{}
	cmdComp := r.runCommandTask(context.Background(), workDir, &TaskPayload{Cmd: "env"})
	if cmdComp.Status != "succeeded" {
		t.Fatalf("worker command failed: %+v", cmdComp)
	}
	for _, forbidden := range []string{"FORGEFLOW_MASTER_KEY", "FORGEFLOW_DB_DSN", "FORGEFLOW_JWT_SECRET", "FORGEFLOW_ADMIN_PASSWORD"} {
		if strings.Contains(cmdComp.Stdout, forbidden) {
			t.Fatalf("worker command leaked %q", forbidden)
		}
	}
	if !strings.Contains(cmdComp.Stdout, "WORKER_NORMAL_VAR=keep-worker") {
		t.Fatalf("worker command dropped normal env")
	}

	// copyDirClean skips external & broken symlinks
	outside := t.TempDir()
	secretPath := filepath.Join(outside, "secret.txt")
	_ = os.WriteFile(secretPath, []byte("outside-secret"), 0o600)
	src, dst := t.TempDir(), t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "safe.txt"), []byte("safe"), 0o600)
	_ = os.Symlink(secretPath, filepath.Join(src, "ext_link.txt"))
	_ = os.Symlink(filepath.Join(outside, "missing.txt"), filepath.Join(src, "broken.txt"))
	if err := copyDirClean(src, dst); err != nil {
		t.Fatalf("copyDirClean: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "ext_link.txt")); !os.IsNotExist(err) {
		t.Fatalf("copyDirClean copied external symlink")
	}
}

func TestSyncStreamBuf_8MiBCapAndChunkedLogUpload(t *testing.T) {
	var b syncStreamBuf
	chunk := strings.Repeat("A", 1<<20) // 1 MiB
	for i := 0; i < 10; i++ {
		_, _ = b.Write([]byte(chunk))
	}
	out := b.String()
	if len(out) > maxStreamBufBytes+len(truncatedStreamLabel) {
		t.Fatalf("expected syncStreamBuf capped at 8 MiB + marker, got %d bytes", len(out))
	}
	if !strings.HasSuffix(out, truncatedStreamLabel) {
		t.Fatalf("expected truncated marker at end of capped buffer")
	}

	// Verify uploadLogsChunked splits > 512 KiB into multiple batches <= 512 KiB each
	var batches []int
	r := &Runner{
		ServerURL:   "http://example.invalid",
		WorkerID:    1,
		WorkerToken: "tok",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(req.Body)
				var payload struct {
					Stdout string `json:"stdout"`
					Stderr string `json:"stderr"`
				}
				_ = json.Unmarshal(raw, &payload)
				size := len(payload.Stdout) + len(payload.Stderr)
				if size > maxLogChunkBytes {
					t.Errorf("chunk exceeded 512 KiB: got %d", size)
				}
				batches = append(batches, size)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"code":0}`)),
					Header:     make(http.Header),
				}, nil
			}),
		},
	}
	bigOut := strings.Repeat("X", (1<<20)+123) // > 1 MiB -> must take 3 batches
	if err := r.uploadLogsChunked(context.Background(), 7, bigOut, ""); err != nil {
		t.Fatalf("uploadLogsChunked failed: %v", err)
	}
	if len(batches) != 3 {
		t.Fatalf("expected 3 chunks for >1MiB output, got %d (%v)", len(batches), batches)
	}
}

func TestParseStructuredCLIEvents(t *testing.T) {
	raw := `{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"analyzing code"},{"type":"tool_use","name":"read_file","input":{"path":"a.go"}},{"type":"text","text":"final answer"}]}}`
	text, events := parseStructuredCLIEvents(raw)
	if text != "final answer" {
		t.Fatalf("expected clean extracted text 'final answer', got %q", text)
	}
	if len(events) != 2 || events[0].EventType != "thinking" || events[1].EventType != "tool_call" {
		t.Fatalf("unexpected parsed events: %+v", events)
	}

	// Non-event JSON (e.g. review gate) must stay verbatim
	gateJSON := `{"approved":true,"comments":"ok"}`
	gText, gEvents := parseStructuredCLIEvents(gateJSON)
	if gText != gateJSON || len(gEvents) != 0 {
		t.Fatalf("expected review JSON preserved verbatim, got text=%q events=%+v", gText, gEvents)
	}
}

func TestPrepareTaskWorkspace_GitWorktreeForbidsFallbackOnNonGitDir(t *testing.T) {
	plainDir := t.TempDir()
	r := &Runner{WorkRoot: t.TempDir()}
	_, err := r.prepareTaskWorkspace(context.Background(), &TaskPayload{
		RunID:         1,
		WorkspacePath: plainDir,
		WorkspaceMode: "git_worktree",
		BranchName:    "forgeflow/run-1",
	})
	if err == nil || !strings.Contains(err.Error(), "not a valid git repository") {
		t.Fatalf("expected explicit failure without silent fallback on non-git dir, got %v", err)
	}
}

func TestUploadLogs_ChecksHTTPStatusAndLiveStreaming(t *testing.T) {
	bodyDrained := false
	r := &Runner{
		ServerURL:   "http://example.invalid",
		WorkerID:    1,
		WorkerToken: "tok",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusConflict,
					Body:       io.NopCloser(strings.NewReader(`{"code":100409}`)),
					Header:     make(http.Header),
				}, nil
			}),
		},
	}
	if err := r.uploadLogs(context.Background(), 99, "out", ""); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("expected error on HTTP 409, got %v", err)
	}

	r.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body: &drainTrackCloser{
					Reader:  strings.NewReader(`{"code":0}`),
					onDrain: func() { bodyDrained = true },
				},
				Header: make(http.Header),
			}, nil
		}),
	}
	if err := r.uploadLogs(context.Background(), 99, "out", ""); err != nil || !bodyDrained {
		t.Fatalf("expected 200 ok with drained body: err=%v drained=%v", err, bodyDrained)
	}

	var mu sync.Mutex
	var streamed []string
	ctx := context.WithValue(context.Background(), logFlushCtxKey{}, func(outChunk, errChunk string) {
		mu.Lock()
		streamed = append(streamed, outChunk)
		mu.Unlock()
	})
	cmd := exec.Command("sh", "-c", "printf 'first-chunk\n'; sleep 1.8; printf 'second-chunk\n'")
	stdout, _, code, _, _, err := runCmdWithProcessGroup(ctx, cmd)
	if err != nil || code != 0 || !strings.Contains(stdout, "second-chunk") {
		t.Fatalf("streaming cmd failed: code=%d err=%v out=%q", code, err, stdout)
	}
	mu.Lock()
	joined := strings.Join(streamed, "")
	mu.Unlock()
	if !strings.Contains(joined, "first-chunk") {
		t.Fatalf("expected live streaming callback to receive first-chunk, got %q", joined)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type drainTrackCloser struct {
	io.Reader
	onDrain func()
}

func (d *drainTrackCloser) Read(p []byte) (int, error) {
	n, err := d.Reader.Read(p)
	if err == io.EOF && d.onDrain != nil {
		d.onDrain()
	}
	return n, err
}

func (d *drainTrackCloser) Close() error { return nil }
