package spec007_project_management

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/richard667/forgeflow/conformance/harness"
)

type apiEnvelope struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

type projectDTO struct {
	ID                 int64  `json:"id"`
	Key                string `json:"key"`
	Name               string `json:"name"`
	Description        string `json:"description"`
	WorkerID           int64  `json:"worker_id"`
	WorkerName         string `json:"worker_name"`
	WorkerStatus       string `json:"worker_status"`
	RepoPath           string `json:"repo_path"`
	NormalizedRepoPath string `json:"normalized_repo_path"`
	DefaultBranch      string `json:"default_branch"`
	SpecDir            string `json:"spec_dir"`
	WorkspaceMode      string `json:"workspace_mode"`
	InBounds           bool   `json:"in_bounds"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
}

type projectSingleResp struct {
	apiEnvelope
	Data projectDTO `json:"data"`
}

type projectListResp struct {
	apiEnvelope
	Data struct {
		Items []projectDTO `json:"items"`
		Total int          `json:"total"`
	} `json:"data"`
}

type specItemDTO struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	UpdatedAt string `json:"updated_at"`
}

type specListResp struct {
	apiEnvelope
	Data struct {
		SpecDir string        `json:"spec_dir"`
		Items   []specItemDTO `json:"items"`
	} `json:"data"`
}

type writeSpecResp struct {
	apiEnvelope
	Data struct {
		RelativePath string `json:"relative_path"`
		BytesWritten int    `json:"bytes_written"`
	} `json:"data"`
}

type gitInfoResp struct {
	apiEnvelope
	Data struct {
		IsGitRepo     bool     `json:"is_git_repo"`
		Detached      bool     `json:"detached"`
		CurrentBranch string   `json:"current_branch"`
		Branches      []string `json:"branches"`
		IsClean       bool     `json:"is_clean"`
		HeadCommit    string   `json:"head_commit"`
	} `json:"data"`
}

type workerListResp struct {
	apiEnvelope
	Data struct {
		Items []struct {
			ID           int64    `json:"id"`
			Name         string   `json:"name"`
			Status       string   `json:"status"`
			IsBuiltin    bool     `json:"is_builtin"`
			AllowedRoots []string `json:"allowed_roots"`
			WorkRoot     string   `json:"work_root"`
		} `json:"items"`
		Total int `json:"total"`
	} `json:"data"`
}

func mustReadFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read testdata/%s: %v", name, err)
	}
	return raw
}

func waitBuiltinWorkerID(t *testing.T, srv *harness.ServerInstance, token string) int64 {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		st, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/workers?status=online", token, nil)
		if st == http.StatusOK {
			var resp workerListResp
			harness.MustDecodeJSON(t, raw, &resp)
			for _, w := range resp.Data.Items {
				if w.IsBuiltin && w.Status == "online" {
					return w.ID
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("builtin local worker did not become online within timeout")
	return 0
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Forgeflow Test",
		"GIT_AUTHOR_EMAIL=test@forgeflow.local",
		"GIT_COMMITTER_NAME=Forgeflow Test",
		"GIT_COMMITTER_EMAIL=test@forgeflow.local",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestSpec007_E2_UnauthorizedAndNotFound(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	// E2: Unauthenticated request -> 401/100401
	st, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/projects", "", nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("[E2] GET /api/v1/projects unauthenticated expected 401, got %d body=%s", st, string(raw))
	}
	var env apiEnvelope
	harness.MustDecodeJSON(t, raw, &env)
	if env.Code != 100401 {
		t.Fatalf("[E2] expected code 100401, got %d", env.Code)
	}

	// E2: Non-existent project -> 404/100404
	st, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/projects/999999", token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[E2] GET nonexistent project expected 404, got %d body=%s", st, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &env)
	if env.Code != 100404 {
		t.Fatalf("[E2] expected code 100404, got %d", env.Code)
	}
}

func TestSpec007_B1_B2_B3_E1_E3_ProjectCRUDAndSymlinkNormalization(t *testing.T) {
	harness.ResetDB(t, "")

	allowedRoot := t.TempDir()
	outsideDir := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "repo-alpha")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo-alpha: %v", err)
	}
	symlinkAlias := filepath.Join(allowedRoot, "repo-alpha-link")
	if err := os.Symlink(repoDir, symlinkAlias); err != nil {
		t.Fatalf("symlink repo-alpha: %v", err)
	}
	escapeLink := filepath.Join(allowedRoot, "escape-outside-link")
	if err := os.Symlink(outsideDir, escapeLink); err != nil {
		t.Fatalf("symlink outside: %v", err)
	}

	resolvedAllowed, err := filepath.EvalSymlinks(allowedRoot)
	if err != nil {
		t.Fatalf("eval symlinks allowedRoot: %v", err)
	}
	resolvedRepo, err := filepath.EvalSymlinks(repoDir)
	if err != nil {
		t.Fatalf("eval symlinks repoDir: %v", err)
	}

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkerAllowedRoots: []string{resolvedAllowed},
	})
	token := srv.SignToken(t, "admin")
	builtinID := waitBuiltinWorkerID(t, srv, token)

	// E1: Repo outside allowed_roots -> 400
	badOutside, _ := json.Marshal(map[string]any{
		"name":      "Outside Repo",
		"worker_id": builtinID,
		"repo_path": outsideDir,
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, badOutside)
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] outside repo expected 400, got %d body=%s", st, string(raw))
	}

	// E1: Symlink inside allowed_roots pointing outside allowed_roots -> 400
	badEscape, _ := json.Marshal(map[string]any{
		"name":      "Escape Symlink Repo",
		"worker_id": builtinID,
		"repo_path": escapeLink,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, badEscape)
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] symlink escaping allowed_roots expected 400, got %d body=%s", st, string(raw))
	}

	// E1: Invalid fields (default_branch starting with '-', spec_dir with '..', bad workspace_mode, non-existent dir)
	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{"invalid_branch", map[string]any{"name": "P", "worker_id": builtinID, "repo_path": repoDir, "default_branch": "--upload-pack=evil"}},
		{"invalid_spec_dir", map[string]any{"name": "P", "worker_id": builtinID, "repo_path": repoDir, "spec_dir": "../etc"}},
		{"invalid_ws_mode", map[string]any{"name": "P", "worker_id": builtinID, "repo_path": repoDir, "workspace_mode": "invalid_mode"}},
		{"nonexistent_dir", map[string]any{"name": "P", "worker_id": builtinID, "repo_path": filepath.Join(allowedRoot, "missing-repo")}},
		{"relative_repo", map[string]any{"name": "P", "worker_id": builtinID, "repo_path": "relative/repo"}},
	} {
		b, _ := json.Marshal(tc.payload)
		st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, b)
		if st != http.StatusBadRequest {
			t.Fatalf("[E1] %s expected 400, got %d body=%s", tc.name, st, string(raw))
		}
	}

	// B1: Create Project with auto-generated key and defaults
	createBody, _ := json.Marshal(map[string]any{
		"name":           "Alpha Repository",
		"description":    "Primary Go service",
		"worker_id":      builtinID,
		"repo_path":      repoDir,
		"default_branch": "main",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, createBody)
	if st != http.StatusCreated {
		t.Fatalf("[B1] create project expected 201, got %d body=%s", st, string(raw))
	}
	var created projectSingleResp
	harness.MustDecodeJSON(t, raw, &created)
	if created.Data.ID <= 0 || !strings.HasPrefix(created.Data.Key, "proj-") {
		t.Fatalf("[B1] expected auto-generated proj-* key, got %+v", created.Data)
	}
	if created.Data.NormalizedRepoPath != resolvedRepo {
		t.Fatalf("[B1] expected normalized_repo_path=%q, got %q", resolvedRepo, created.Data.NormalizedRepoPath)
	}
	if created.Data.SpecDir != "docs/specs" || created.Data.WorkspaceMode != "git_worktree" || !created.Data.InBounds {
		t.Fatalf("[B1] unexpected defaults: %+v", created.Data)
	}

	// E3: Symlink alias pointing to same real directory on same Worker -> 409/100409
	dupSymlinkBody, _ := json.Marshal(map[string]any{
		"name":      "Alpha Alias",
		"worker_id": builtinID,
		"repo_path": symlinkAlias,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, dupSymlinkBody)
	if st != http.StatusConflict {
		t.Fatalf("[E3] duplicate via symlink alias expected 409, got %d body=%s", st, string(raw))
	}
	var env apiEnvelope
	harness.MustDecodeJSON(t, raw, &env)
	if env.Code != 100409 {
		t.Fatalf("[E3] expected code 100409, got %d", env.Code)
	}

	// E3: Duplicate explicit key -> 409
	repoBeta := filepath.Join(allowedRoot, "repo-beta")
	_ = os.MkdirAll(repoBeta, 0o755)
	dupKeyBody, _ := json.Marshal(map[string]any{
		"key":       created.Data.Key,
		"name":      "Beta Dup Key",
		"worker_id": builtinID,
		"repo_path": repoBeta,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, dupKeyBody)
	if st != http.StatusConflict {
		t.Fatalf("[E3] duplicate key expected 409, got %d body=%s", st, string(raw))
	}

	// B2: List projects with filters & GetByID
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects?worker_id=%d&keyword=Alpha", builtinID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B2] list projects expected 200, got %d body=%s", st, string(raw))
	}
	var listResp projectListResp
	harness.MustDecodeJSON(t, raw, &listResp)
	if listResp.Data.Total != 1 || len(listResp.Data.Items) != 1 || listResp.Data.Items[0].ID != created.Data.ID {
		t.Fatalf("[B2] unexpected list response: %+v", listResp.Data)
	}

	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d", created.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B2] get project by id expected 200, got %d body=%s", st, string(raw))
	}

	// B3: Update project (changing repo_path to repo-beta re-resolves normalized_repo_path)
	resolvedBeta, _ := filepath.EvalSymlinks(repoBeta)
	updBody, _ := json.Marshal(map[string]any{
		"name":           "Alpha Renamed",
		"description":    "Updated desc",
		"worker_id":      builtinID,
		"repo_path":      repoBeta,
		"default_branch": "develop",
		"spec_dir":       "specs",
		"workspace_mode": "isolated_copy",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/projects/%d", created.Data.ID), token, updBody)
	if st != http.StatusOK {
		t.Fatalf("[B3] update project expected 200, got %d body=%s", st, string(raw))
	}
	var updated projectSingleResp
	harness.MustDecodeJSON(t, raw, &updated)
	if updated.Data.NormalizedRepoPath != resolvedBeta || updated.Data.SpecDir != "specs" || updated.Data.WorkspaceMode != "isolated_copy" {
		t.Fatalf("[B3] unexpected updated project: %+v", updated.Data)
	}

	// B3: Delete project -> 200, subsequent GET -> 404
	st, _, raw = srv.DoJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/projects/%d", created.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B3] delete project expected 200, got %d body=%s", st, string(raw))
	}
	st, _, _ = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d", created.Data.ID), token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[B3] get deleted project expected 404, got %d", st)
	}
}

func TestSpec007_B4_B5_B6_B7_E1_E2_SpecsAndGitProxy(t *testing.T) {
	harness.ResetDB(t, "")

	allowedRoot := t.TempDir()
	outsideSecret := filepath.Join(t.TempDir(), "secret.md")
	_ = os.WriteFile(outsideSecret, []byte("# TOP SECRET\n"), 0o600)

	gitRepo := filepath.Join(allowedRoot, "git-service")
	_ = os.MkdirAll(gitRepo, 0o755)
	runGit(t, gitRepo, "init", "-b", "main")
	_ = os.WriteFile(filepath.Join(gitRepo, "README.md"), []byte("# Service\n"), 0o644)
	runGit(t, gitRepo, "add", "README.md")
	runGit(t, gitRepo, "commit", "-m", "initial commit")
	runGit(t, gitRepo, "branch", "feature/spec-proxy")
	headSHA := runGit(t, gitRepo, "rev-parse", "HEAD")

	nonGitRepo := filepath.Join(allowedRoot, "plain-dir")
	_ = os.MkdirAll(nonGitRepo, 0o755)

	resolvedAllowed, _ := filepath.EvalSymlinks(allowedRoot)
	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkerAllowedRoots: []string{resolvedAllowed},
	})
	token := srv.SignToken(t, "admin")
	builtinID := waitBuiltinWorkerID(t, srv, token)

	// Create Git project and non-Git project
	createGit, _ := json.Marshal(map[string]any{
		"key":            "git-service",
		"name":           "Git Service",
		"worker_id":      builtinID,
		"repo_path":      gitRepo,
		"default_branch": "main",
		"spec_dir":       "docs/specs",
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, createGit)
	if st != http.StatusCreated {
		t.Fatalf("create git project expected 201, got %d body=%s", st, string(raw))
	}
	var gitProj projectSingleResp
	harness.MustDecodeJSON(t, raw, &gitProj)

	createPlain, _ := json.Marshal(map[string]any{
		"key":       "plain-dir",
		"name":      "Plain Dir",
		"worker_id": builtinID,
		"repo_path": nonGitRepo,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, createPlain)
	if st != http.StatusCreated {
		t.Fatalf("create plain project expected 201, got %d body=%s", st, string(raw))
	}
	var plainProj projectSingleResp
	harness.MustDecodeJSON(t, raw, &plainProj)

	// B7: git-info on clean main branch
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/git-info", gitProj.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B7] git-info expected 200, got %d body=%s", st, string(raw))
	}
	var gi gitInfoResp
	harness.MustDecodeJSON(t, raw, &gi)
	if !gi.Data.IsGitRepo || gi.Data.Detached || gi.Data.CurrentBranch != "main" || !gi.Data.IsClean || gi.Data.HeadCommit != headSHA {
		t.Fatalf("[B7] unexpected git-info on main: %+v", gi.Data)
	}
	if len(gi.Data.Branches) < 2 {
		t.Fatalf("[B7] expected >=2 branches, got %+v", gi.Data.Branches)
	}

	// B7: git-info on non-git directory
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/git-info", plainProj.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B7] non-git git-info expected 200, got %d body=%s", st, string(raw))
	}
	var plainGI gitInfoResp
	harness.MustDecodeJSON(t, raw, &plainGI)
	if plainGI.Data.IsGitRepo || plainGI.Data.Detached || len(plainGI.Data.Branches) != 0 {
		t.Fatalf("[B7] unexpected non-git info: %+v", plainGI.Data)
	}

	// B4: List specs before docs/specs exists -> empty []
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/specs", gitProj.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B4] list empty specs expected 200, got %d body=%s", st, string(raw))
	}
	var emptySpecs specListResp
	harness.MustDecodeJSON(t, raw, &emptySpecs)
	if emptySpecs.Data.SpecDir != "docs/specs" || len(emptySpecs.Data.Items) != 0 {
		t.Fatalf("[B4] expected empty items, got %+v", emptySpecs.Data)
	}

	// B6: Atomic write specs (top-level & nested)
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/projects/%d/specs", gitProj.Data.ID), token, mustReadFixture(t, "write_spec.json"))
	if st != http.StatusOK {
		t.Fatalf("[B6] write spec #1 expected 200, got %d body=%s", st, string(raw))
	}
	var wr1 writeSpecResp
	harness.MustDecodeJSON(t, raw, &wr1)
	if wr1.Data.RelativePath != "docs/specs/001-auth.md" || wr1.Data.BytesWritten <= 0 {
		t.Fatalf("[B6] unexpected write spec resp: %+v", wr1.Data)
	}

	nestedBody, _ := json.Marshal(map[string]any{
		"path":    "nested/002-api.md",
		"content": "# Nested API Spec\n",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/projects/%d/specs", gitProj.Data.ID), token, nestedBody)
	if st != http.StatusOK {
		t.Fatalf("[B6] write nested spec expected 200, got %d body=%s", st, string(raw))
	}

	// E1/E2: Reject non-.md, traversal, spec_dir escape, and >2 MiB write (413)
	for _, bad := range []map[string]any{
		{"path": "script.sh", "content": "#!/bin/sh\n"},
		{"path": "../escape.md", "content": "# nope\n"},
		{"path": "003.md", "content": "# nope\n", "spec_dir": "docs"},
	} {
		b, _ := json.Marshal(bad)
		st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/projects/%d/specs", gitProj.Data.ID), token, b)
		if st != http.StatusBadRequest {
			t.Fatalf("[E1] bad write spec %+v expected 400, got %d body=%s", bad, st, string(raw))
		}
	}
	oversizeContent := strings.Repeat("a", (2<<20)+64)
	oversizeBody, _ := json.Marshal(map[string]any{"path": "huge.md", "content": oversizeContent})
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/projects/%d/specs", gitProj.Data.ID), token, oversizeBody)
	if st != http.StatusRequestEntityTooLarge {
		t.Fatalf("[E2] >2MiB spec write expected 413, got %d body=%s", st, string(raw))
	}

	// Place an escaping symlink inside docs/specs — list MUST skip it and direct read MUST reject it (400)
	_ = os.Symlink(outsideSecret, filepath.Join(gitRepo, "docs", "specs", "evil-link.md"))

	// B4: List specs returns sorted items with RFC3339 UTC updated_at and skips evil-link.md
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/specs", gitProj.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B4] list specs expected 200, got %d body=%s", st, string(raw))
	}
	var specs specListResp
	harness.MustDecodeJSON(t, raw, &specs)
	if len(specs.Data.Items) != 2 || specs.Data.Items[0].Path != "001-auth.md" || specs.Data.Items[1].Path != "nested/002-api.md" {
		t.Fatalf("[B4] expected [001-auth.md, nested/002-api.md], got %+v", specs.Data.Items)
	}
	if _, err := time.Parse(time.RFC3339, specs.Data.Items[0].UpdatedAt); err != nil {
		t.Fatalf("[B4] expected RFC3339 updated_at, got %q: %v", specs.Data.Items[0].UpdatedAt, err)
	}

	// B5: Read spec returns text/markdown + security headers
	st, hdr, raw := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/specs/nested/002-api.md", gitProj.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B5] read spec expected 200, got %d body=%s", st, string(raw))
	}
	if !strings.HasPrefix(hdr.Get("Content-Type"), "text/markdown") {
		t.Fatalf("[B5] expected text/markdown Content-Type, got %q", hdr.Get("Content-Type"))
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(hdr.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("[B5] missing security headers: nosniff=%q csp=%q", hdr.Get("X-Content-Type-Options"), hdr.Get("Content-Security-Policy"))
	}
	if string(raw) != "# Nested API Spec\n" {
		t.Fatalf("[B5] unexpected spec content: %q", string(raw))
	}

	// E1: Direct read of symlink escaping spec_dir -> 400
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/specs/evil-link.md", gitProj.Data.ID), token, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] reading escaping symlink expected 400, got %d body=%s", st, string(raw))
	}

	// E2: Missing spec -> 404
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/specs/missing.md", gitProj.Data.ID), token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[E2] reading missing spec expected 404, got %d body=%s", st, string(raw))
	}

	// B7: Detached HEAD detection + dirty check (we added docs/specs files)
	runGit(t, gitRepo, "checkout", "--detach", headSHA)
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/git-info", gitProj.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B7] detached git-info expected 200, got %d body=%s", st, string(raw))
	}
	var detachedGI gitInfoResp
	harness.MustDecodeJSON(t, raw, &detachedGI)
	if !detachedGI.Data.IsGitRepo || !detachedGI.Data.Detached || detachedGI.Data.CurrentBranch != "" || detachedGI.Data.IsClean {
		t.Fatalf("[B7] expected detached & dirty git-info, got %+v", detachedGI.Data)
	}
}

func TestSpec007_B2_B3_B4_E1_E3_E4_RemoteControlChannelBoundsOfflineTimeoutAndActiveDelete(t *testing.T) {
	harness.ResetDB(t, "")

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		DisableBuiltinWorker:      true,
		WorkerHeartbeatTimeoutSec: 2,
		WorkerControlTimeoutSec:   2,
	})
	token := srv.SignToken(t, "admin")

	// Enroll a remote worker with allowed_roots=[/remote/code] and work_root=/remote/work
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, mustReadFixture(t, "create_enroll_token.json"))
	if st != http.StatusCreated {
		t.Fatalf("create enroll token expected 201, got %d body=%s", st, string(raw))
	}
	var etResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &etResp)

	enrollBody, _ := json.Marshal(map[string]any{
		"enroll_token":    etResp.Data.Token,
		"name":            "remote-worker-01",
		"work_root":       "/remote/work",
		"allowed_roots":   []string{"/remote/code"},
		"max_concurrency": 4,
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/usr/local/bin/claude", "version": "1.0.0", "available": true},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll remote worker expected 201, got %d body=%s", st, string(raw))
	}
	var enrolled struct {
		Data struct {
			WorkerID    int64  `json:"worker_id"`
			WorkerToken string `json:"worker_token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &enrolled)

	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	hbPath := fmt.Sprintf("/api/v1/workers/%d/heartbeat", enrolled.Data.WorkerID)

	// Start a controlled remote worker goroutine answering fs_resolve_repo & fs_list_specs over channel="control"
	type ctrlTask struct {
		ID      int64           `json:"id"`
		Kind    string          `json:"kind"`
		LeaseID string          `json:"lease_id"`
		Payload json.RawMessage `json:"payload"`
	}
	pollControl := func(timeoutSec int) *ctrlTask {
		reqBody, _ := json.Marshal(map[string]any{"channel": "control", "timeout_sec": timeoutSec})
		st, _, r := srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, reqBody)
		if st != http.StatusOK {
			t.Fatalf("poll control expected 200, got %d body=%s", st, string(r))
		}
		var pr struct {
			Data struct {
				ControlTask *ctrlTask `json:"control_task"`
			} `json:"data"`
		}
		harness.MustDecodeJSON(t, r, &pr)
		return pr.Data.ControlTask
	}
	completeControl := func(task *ctrlTask, result any) {
		compPath := fmt.Sprintf("/api/v1/workers/%d/control-tasks/%d/complete", enrolled.Data.WorkerID, task.ID)
		resRaw, _ := json.Marshal(result)
		body, _ := json.Marshal(map[string]any{
			"status":   "succeeded",
			"lease_id": task.LeaseID,
			"result":   json.RawMessage(resRaw),
		})
		st, _, r := srv.DoJSON(t, http.MethodPost, compPath, enrolled.Data.WorkerToken, body)
		if st != http.StatusOK {
			t.Fatalf("complete control task %d expected 200, got %d body=%s", task.ID, st, string(r))
		}
	}

	// Create remote Project while worker handles fs_resolve_repo
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ct := pollControl(5)
		if ct == nil || ct.Kind != "fs_resolve_repo" || ct.LeaseID == "" {
			return
		}
		completeControl(ct, map[string]any{
			"normalized_repo_path": "/remote/code/service-a",
			"in_allowed_roots":     true,
			"exists_dir":           true,
		})
	}()

	createProj, _ := json.Marshal(map[string]any{
		"key":       "remote-service-a",
		"name":      "Remote Service A",
		"worker_id": enrolled.Data.WorkerID,
		"repo_path": "/remote/code/service-a",
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, createProj)
	wg.Wait()
	if st != http.StatusCreated {
		t.Fatalf("[B1] remote create project expected 201, got %d body=%s", st, string(raw))
	}
	var proj projectSingleResp
	harness.MustDecodeJSON(t, raw, &proj)

	// Cannot delete worker while referenced by Project -> 409
	st, _, raw = srv.DoJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/workers/%d", enrolled.Data.WorkerID), token, nil)
	if st != http.StatusConflict {
		t.Fatalf("delete worker referenced by project expected 409, got %d body=%s", st, string(raw))
	}

	// E3 + E4: While a project control task is in-flight, DELETE project returns 409, and uncompleted control task times out with 504!
	claimedCh := make(chan *ctrlTask, 1)
	specsStatusCh := make(chan int, 1)
	go func() {
		stSpec, _, _ := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/specs", proj.Data.ID), token, nil)
		specsStatusCh <- stSpec
	}()
	go func() {
		claimedCh <- pollControl(5)
	}()

	claimed := <-claimedCh
	if claimed == nil || claimed.Kind != "fs_list_specs" {
		t.Fatalf("expected worker to claim fs_list_specs, got %+v", claimed)
	}
	// Active control task exists -> DELETE project MUST return 409!
	stDel, _, rawDel := srv.DoJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/projects/%d", proj.Data.ID), token, nil)
	if stDel != http.StatusConflict {
		t.Fatalf("[E3] delete project with active control task expected 409, got %d body=%s", stDel, string(rawDel))
	}
	// Do NOT complete claimed task -> wait for control timeout -> 504!
	stTimeout := <-specsStatusCh
	if stTimeout != http.StatusGatewayTimeout {
		t.Fatalf("[E4] uncompleted control task expected 504, got %d", stTimeout)
	}

	// B2/E1: Worker heartbeat shrinks allowed_roots -> project becomes in_bounds=false -> specs returns 400!
	shrinkHB, _ := json.Marshal(map[string]any{
		"allowed_roots": []string{"/remote/other"},
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/usr/local/bin/claude", "version": "1.0.0", "available": true},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, hbPath, enrolled.Data.WorkerToken, shrinkHB)
	if st != http.StatusOK {
		t.Fatalf("heartbeat shrink allowed_roots expected 200, got %d body=%s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d", proj.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("get project expected 200, got %d body=%s", st, string(raw))
	}
	var outOfBoundsProj projectSingleResp
	harness.MustDecodeJSON(t, raw, &outOfBoundsProj)
	if outOfBoundsProj.Data.InBounds {
		t.Fatalf("[B2] expected project in_bounds=false after allowed_roots shrink, got %+v", outOfBoundsProj.Data)
	}
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/specs", proj.Data.ID), token, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] out-of-bounds project specs expected 400, got %d body=%s", st, string(raw))
	}

	// Restore allowed_roots, then let heartbeat expire -> worker offline -> 503/100503!
	restoreHB, _ := json.Marshal(map[string]any{
		"allowed_roots": []string{"/remote/code"},
		"runtimes": []map[string]any{
			{"cli_type": "claude", "binary_path": "/usr/local/bin/claude", "version": "1.0.0", "available": true},
		},
	})
	st, _, _ = srv.DoJSON(t, http.MethodPost, hbPath, enrolled.Data.WorkerToken, restoreHB)
	if st != http.StatusOK {
		t.Fatalf("restore allowed_roots heartbeat expected 200, got %d", st)
	}
	// Wait > heartbeat_timeout_sec (2s) so worker transitions to offline
	select {
	case <-time.After(2300 * time.Millisecond):
	case <-context.Background().Done():
	}
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/projects/%d/specs", proj.Data.ID), token, nil)
	if st != http.StatusServiceUnavailable {
		t.Fatalf("[E4] offline worker specs expected 503, got %d body=%s", st, string(raw))
	}
	var env apiEnvelope
	harness.MustDecodeJSON(t, raw, &env)
	if env.Code != 100503 {
		t.Fatalf("[E4] expected code 100503, got %d", env.Code)
	}
}
