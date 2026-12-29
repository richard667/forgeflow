package spec002_workflow_execution_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/richard667/forgeflow/conformance/harness"
)

type apiEnvelope[T any] struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
	Data      T      `json:"data"`
}

type workflowDTO struct {
	ID               int64  `json:"id"`
	Status           string `json:"status"`
	Version          int32  `json:"version"`
	DefaultProjectID *int64 `json:"default_project_id"`
}

type projectDTO struct {
	ID                 int64  `json:"id"`
	Key                string `json:"key"`
	Name               string `json:"name"`
	WorkerID           int64  `json:"worker_id"`
	RepoPath           string `json:"repo_path"`
	NormalizedRepoPath string `json:"normalized_repo_path"`
	DefaultBranch      string `json:"default_branch"`
	SpecDir            string `json:"spec_dir"`
	WorkspaceMode      string `json:"workspace_mode"`
}

type stepRunDTO struct {
	StepKey          string         `json:"step_key"`
	Type             string         `json:"type"`
	Status           string         `json:"status"`
	Revision         int32          `json:"revision"`
	Attempt          int32          `json:"attempt"`
	BaseCommit       string         `json:"base_commit"`
	CommitSHA        string         `json:"commit_sha"`
	ExitCode         *int32         `json:"exit_code"`
	Outputs          map[string]any `json:"outputs"`
	ErrorMessage     *string        `json:"error_message"`
	ShowGitDiff      bool           `json:"show_git_diff"`
	ReviewFiles      []string       `json:"review_files"`
	ApprovedByUserID *int64         `json:"approved_by_user_id"`
	ApprovedBy       string         `json:"approved_by"`
	ApprovalComment  string         `json:"approval_comment"`
}

type runDTO struct {
	ID                 int64          `json:"id"`
	WorkflowID         int64          `json:"workflow_id"`
	WorkflowVersion    int32          `json:"workflow_version"`
	Status             string         `json:"status"`
	ProjectID          *int64         `json:"project_id"`
	ProjectKey         string         `json:"project_key"`
	ProjectName        string         `json:"project_name"`
	SpecPath           string         `json:"spec_path"`
	WorkspaceMode      string         `json:"workspace_mode"`
	BranchName         string         `json:"branch_name"`
	BaseBranch         string         `json:"base_branch"`
	BaseCommit         string         `json:"base_commit"`
	HeadCommit         string         `json:"head_commit"`
	DeliveryStatus     string         `json:"delivery_status"`
	MergedTargetBranch string         `json:"merged_target_branch"`
	MergeCommitSHA     string         `json:"merge_commit_sha"`
	MergedBy           string         `json:"merged_by"`
	DiffStat           string         `json:"diff_stat"`
	TriggerType        string         `json:"trigger_type"`
	TriggeredBy        string         `json:"triggered_by"`
	Params             map[string]any `json:"params"`
	Outputs            map[string]any `json:"outputs"`
	ErrorMessage       *string        `json:"error_message"`
	Steps              []stepRunDTO   `json:"steps"`
}

type stepEventDTO struct {
	Seq       int64           `json:"seq"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt string          `json:"created_at"`
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initGitRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "docs", "specs"), 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	mustGit(t, dir, "init", "-b", "main")
	mustGit(t, dir, "config", "user.name", "Test Dev")
	mustGit(t, dir, "config", "user.email", "test@forgeflow.local")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Demo Repo\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs", "specs", "001-demo.md"), []byte("# Spec 001 Demo\n"), 0o644); err != nil {
		t.Fatalf("write spec: %v", err)
	}
	mustGit(t, dir, "add", "-A")
	mustGit(t, dir, "commit", "-m", "initial commit")
	return mustGit(t, dir, "rev-parse", "HEAD")
}

func waitBuiltinWorkerOnline(t *testing.T, srv *harness.ServerInstance, token string) int64 {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/workers", token, nil)
		if st == http.StatusOK {
			var env apiEnvelope[struct {
				Items []struct {
					ID        int64  `json:"id"`
					IsBuiltin bool   `json:"is_builtin"`
					Status    string `json:"status"`
				} `json:"items"`
			}]
			harness.MustDecodeJSON(t, raw, &env)
			for _, w := range env.Data.Items {
				if w.IsBuiltin && w.Status == "online" {
					return w.ID
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("builtin local worker did not come online within timeout")
	return 0
}

func createProject(t *testing.T, srv *harness.ServerInstance, token string, body map[string]any) projectDTO {
	t.Helper()
	rawBody, _ := json.Marshal(body)
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, rawBody)
	if st != http.StatusCreated {
		t.Fatalf("create project failed: status=%d body=%s", st, string(raw))
	}
	var env apiEnvelope[projectDTO]
	harness.MustDecodeJSON(t, raw, &env)
	return env.Data
}

func enrollRemoteWorker(t *testing.T, srv *harness.ServerInstance, token, name, workRoot string, allowedRoots []string) (int64, string) {
	t.Helper()
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"`+name+`"}`))
	if st != http.StatusCreated {
		t.Fatalf("enroll token: %d %s", st, string(raw))
	}
	var et struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &et)
	enrollBody, _ := json.Marshal(map[string]any{
		"enroll_token":  et.Data.Token,
		"name":          name,
		"labels":        []string{"linux"},
		"work_root":     workRoot,
		"allowed_roots": allowedRoots,
		"runtimes":      []map[string]any{{"cli_type": "claude", "binary_path": "/usr/bin/claude", "version": "1.0.0", "available": true}},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll worker: %d %s", st, string(raw))
	}
	var enrolled struct {
		Data struct {
			WorkerID    int64  `json:"worker_id"`
			WorkerToken string `json:"worker_token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &enrolled)
	return enrolled.Data.WorkerID, enrolled.Data.WorkerToken
}

// registerRemoteProject 创建绑定到未启动真实客户端的远程 Worker 的 Project（通过模拟一次 fs_resolve_repo 控制任务响应）。
func registerRemoteProject(t *testing.T, srv *harness.ServerInstance, token string, workerID int64, workerToken string, projBody map[string]any) projectDTO {
	t.Helper()
	repoPath, _ := projBody["repo_path"].(string)
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", workerID)
		st, _, raw := srv.DoJSON(t, http.MethodPost, pollPath, workerToken, []byte(`{"channel":"control","timeout_sec":5}`))
		if st != http.StatusOK {
			return
		}
		var pr struct {
			Data struct {
				ControlTask *struct {
					ID      int64  `json:"id"`
					LeaseID string `json:"lease_id"`
				} `json:"control_task"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &pr); err != nil || pr.Data.ControlTask == nil {
			return
		}
		compBody, _ := json.Marshal(map[string]any{
			"status":   "succeeded",
			"lease_id": pr.Data.ControlTask.LeaseID,
			"result": map[string]any{
				"normalized_repo_path": repoPath,
				"in_allowed_roots":     true,
				"exists_dir":           true,
			},
		})
		_, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/control-tasks/%d/complete", workerID, pr.Data.ControlTask.ID), workerToken, compBody)
	}()
	proj := createProject(t, srv, token, projBody)
	<-doneCh
	return proj
}

func pollRunStatus(t *testing.T, srv *harness.ServerInstance, token string, runID int64, wantStatuses ...string) runDTO {
	t.Helper()
	want := make(map[string]bool, len(wantStatuses))
	for _, s := range wantStatuses {
		want[s] = true
	}
	deadline := time.Now().Add(20 * time.Second)
	var last runDTO
	for time.Now().Before(deadline) {
		st, _, raw := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", runID), token, nil)
		if st != http.StatusOK {
			t.Fatalf("poll run %d got status %d: %s", runID, st, string(raw))
		}
		var env apiEnvelope[runDTO]
		harness.MustDecodeJSON(t, raw, &env)
		last = env.Data
		if want[last.Status] {
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("run %d did not reach %v within timeout, last=%+v", runID, wantStatuses, last)
	return last
}

func findStep(t *testing.T, r runDTO, key string) stepRunDTO {
	t.Helper()
	for _, s := range r.Steps {
		if s.StepKey == key {
			return s
		}
	}
	t.Fatalf("step %q not found in run %+v", key, r)
	return stepRunDTO{}
}

// TestSpec002_B1_B2_E1_E2_E3_ValidationAuthAndThreeNodeLinearity 验证鉴权、404、三节点静态预检（禁 chat/harness/models/workspace、单 Run 可写线性约束）、以及 Project/Spec/Git 触发入参校验。
func TestSpec002_B1_B2_E1_E2_E3_ValidationAuthAndThreeNodeLinearity(t *testing.T) {
	harness.ResetDB(t, "")
	allowedRoot := t.TempDir()
	nonGitDir := filepath.Join(allowedRoot, "plain-dir")
	if err := os.MkdirAll(filepath.Join(nonGitDir, "docs", "specs"), 0o755); err != nil {
		t.Fatalf("mkdir plain dir: %v", err)
	}
	gitDir := filepath.Join(allowedRoot, "git-repo")
	initGitRepo(t, gitDir)

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkerAllowedRoots: []string{allowedRoot},
	})
	token := srv.SignToken(t, "qa")
	builtinID := waitBuiltinWorkerOnline(t, srv, token)

	gitProj := createProject(t, srv, token, map[string]any{
		"key":            "git-proj",
		"name":           "Git Repo",
		"worker_id":      builtinID,
		"repo_path":      gitDir,
		"default_branch": "main",
		"spec_dir":       "docs/specs",
		"workspace_mode": "git_worktree",
	})
	plainProj := createProject(t, srv, token, map[string]any{
		"key":            "plain-proj",
		"name":           "Plain Dir",
		"worker_id":      builtinID,
		"repo_path":      nonGitDir,
		"default_branch": "main",
		"spec_dir":       "docs/specs",
		"workspace_mode": "git_worktree",
	})

	// E3: 未携带 Bearer JWT -> 401 + 100401
	st, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/runs/1", "", nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("[E3] expected 401, got %d: %s", st, string(raw))
	}
	var unauthEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, raw, &unauthEnv)
	if unauthEnv.Code != 100401 {
		t.Fatalf("[E3] expected 100401, got %d", unauthEnv.Code)
	}

	// E3: 不存在的 Run -> 404 + 100404
	st, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/runs/999999", token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[E3] expected 404, got %d: %s", st, string(raw))
	}

	// 创建 draft 空模板
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, readFixture(t, "create_draft.json"))
	if st != http.StatusCreated {
		t.Fatalf("create draft: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	// E1: 触发 draft 模板返回 400
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(fmt.Sprintf(`{"project_id":%d}`, gitProj.ID)))
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] expected 400 triggering draft, got %d: %s", st, string(raw))
	}

	// B2 / E2: 拦截环依赖、路径穿越、已移除的 chat/harness/models/workspace、单 Run 并行 command 可写步骤、非法 on_reject_retry
	invalidDefs := []struct {
		name string
		spec string
		body []byte
	}{
		{name: "cycle", spec: "E2", body: readFixture(t, "activate_invalid_cycle.json")},
		{name: "path_traversal", spec: "E2", body: readFixture(t, "activate_invalid_path.json")},
		{
			name: "removed_chat_step",
			spec: "E2",
			body: []byte(`{"name":"Bad","status":"active","definition":{"steps":[{"key":"c","name":"Chat","type":"chat","with":{"output_file":"a.md"}}]}}`),
		},
		{
			name: "removed_harness_step",
			spec: "E2",
			body: []byte(`{"name":"Bad","status":"active","definition":{"steps":[{"key":"h","name":"Harness","type":"harness","with":{"provider":"claude","prompt":"hi"}}]}}`),
		},
		{
			name: "removed_top_models",
			spec: "E2",
			body: []byte(`{"name":"Bad","status":"active","definition":{"models":{"m":{"provider":"anthropic","model":"c"}},"steps":[{"key":"c","name":"Cmd","type":"command","with":{"cmd":"echo hi"}}]}}`),
		},
		{
			name: "removed_top_workspace",
			spec: "E2",
			body: []byte(`{"name":"Bad","status":"active","definition":{"workspace":"/tmp/x","steps":[{"key":"c","name":"Cmd","type":"command","with":{"cmd":"echo hi"}}]}}`),
		},
		{
			name: "parallel_command_writable_rejected",
			spec: "E2",
			body: []byte(`{"name":"Parallel Cmd","status":"active","definition":{"steps":[{"key":"c1","name":"C1","type":"command","with":{"cmd":"echo 1"}},{"key":"c2","name":"C2","type":"command","with":{"cmd":"echo 2"}}]}}`),
		},
		{
			name: "parallel_command_and_approval_rejected",
			spec: "E2",
			body: []byte(`{"name":"Parallel Cmd App","status":"active","definition":{"steps":[{"key":"c1","name":"C1","type":"command","with":{"cmd":"echo 1"}},{"key":"ap","name":"Ap","type":"approval"}]}}`),
		},
		{
			name: "on_reject_retry_non_agent_target",
			spec: "E2",
			body: []byte(`{"name":"Bad Retry Target","status":"active","definition":{"steps":[{"key":"c1","name":"C1","type":"command","with":{"cmd":"echo 1"}},{"key":"ap","name":"Ap","type":"approval","depends_on":["c1"],"with":{"on_reject_retry":{"target_step_key":"c1","max_retries":3}}}]}}`),
		},
	}
	for _, tc := range invalidDefs {
		t.Run(tc.name, func(t *testing.T) {
			st, _, raw := srv.DoJSON(t, http.MethodPut, wfPath, token, tc.body)
			if st != http.StatusBadRequest {
				t.Fatalf("[%s] %s expected 400, got %d: %s", tc.spec, tc.name, st, string(raw))
			}
			var env apiEnvelope[any]
			harness.MustDecodeJSON(t, raw, &env)
			if env.Code != 100400 {
				t.Fatalf("[%s] %s expected 100400, got %d", tc.spec, tc.name, env.Code)
			}
		})
	}

	// 激活合法线性模板（包含 ${run.spec_path} 与 ${params.env}）
	validSpecDef := []byte(`{
		"name":"Linear Spec WF",
		"status":"active",
		"definition":{
			"schema_version":"v1",
			"steps":[
				{"key":"check","name":"Check","type":"command","with":{"cmd":"echo ${run.spec_path} ${params.env} ${run.branch}"}}
			]
		}
	}`)
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, validSpecDef)
	if st != http.StatusOK {
		t.Fatalf("activate valid wf failed: %d %s", st, string(raw))
	}

	// E1: 触发校验失败场景
	badTriggers := []struct {
		name string
		body string
	}{
		{"missing_project_id", `{"spec_path":"docs/specs/001-demo.md","params":{"env":"prod"}}`},
		{"missing_required_spec_path", fmt.Sprintf(`{"project_id":%d,"params":{"env":"prod"}}`, gitProj.ID)},
		{"spec_path_outside_spec_dir", fmt.Sprintf(`{"project_id":%d,"spec_path":"README.md","params":{"env":"prod"}}`, gitProj.ID)},
		{"spec_path_traversal", fmt.Sprintf(`{"project_id":%d,"spec_path":"docs/specs/../001-demo.md","params":{"env":"prod"}}`, gitProj.ID)},
		{"missing_required_param", fmt.Sprintf(`{"project_id":%d,"spec_path":"docs/specs/001-demo.md"}`, gitProj.ID)},
		{"invalid_trigger_type", fmt.Sprintf(`{"project_id":%d,"spec_path":"docs/specs/001-demo.md","trigger_type":"bogus","params":{"env":"prod"}}`, gitProj.ID)},
		{"invalid_base_branch_leading_dash", fmt.Sprintf(`{"project_id":%d,"spec_path":"docs/specs/001-demo.md","base_branch":"-evil","params":{"env":"prod"}}`, gitProj.ID)},
		{"nonexistent_base_branch", fmt.Sprintf(`{"project_id":%d,"spec_path":"docs/specs/001-demo.md","base_branch":"no-such-branch","params":{"env":"prod"}}`, gitProj.ID)},
		{"git_worktree_on_non_git_repo", fmt.Sprintf(`{"project_id":%d,"spec_path":"docs/specs/001-demo.md","base_branch":"main","workspace_mode":"git_worktree","params":{"env":"prod"}}`, plainProj.ID)},
	}
	for _, tc := range badTriggers {
		t.Run("trigger_"+tc.name, func(t *testing.T) {
			st, _, raw := srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(tc.body))
			if st != http.StatusBadRequest {
				t.Fatalf("[E1] %s expected 400, got %d: %s", tc.name, st, string(raw))
			}
		})
	}
}

// TestSpec002_B3_B4_B5_B6_B7_B8_B9_B10_B11_B13_E4_LinearApprovalRestartArtifactsAndPagination 验证线性执行、审批同意/拒绝、服务重启恢复、产物安全头与 413 限额、操作人归属及统一页码分页。
func TestSpec002_B3_B4_B5_B6_B7_B8_B9_B10_B11_B13_E4_LinearApprovalRestartArtifactsAndPagination(t *testing.T) {
	harness.ResetDB(t, "")
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "app-repo")
	initGitRepo(t, repoDir)
	workDir := t.TempDir()

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkDir:            workDir,
		WorkerAllowedRoots: []string{allowedRoot},
	})
	token := srv.SignToken(t, "release-manager")
	builtinID := waitBuiltinWorkerOnline(t, srv, token)

	proj := createProject(t, srv, token, map[string]any{
		"key":            "app-repo",
		"name":           "App Repo",
		"worker_id":      builtinID,
		"repo_path":      repoDir,
		"default_branch": "main",
		"workspace_mode": "isolated_copy",
	})

	// 创建模板并绑定 default_project_id
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(fmt.Sprintf(`{"key":"linear-rel","name":"Linear Release","default_project_id":%d,"definition":{}}`, proj.ID)))
	if st != http.StatusCreated {
		t.Fatalf("create draft: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	// 激活（保留 default_project_id）
	var actObj map[string]any
	harness.MustDecodeJSON(t, readFixture(t, "activate_parallel_approval.json"), &actObj)
	actObj["default_project_id"] = proj.ID
	actBytes, _ := json.Marshal(actObj)
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, actBytes)
	if st != http.StatusOK {
		t.Fatalf("activate: %d %s", st, string(raw))
	}

	// B4: 省略 project_id 回退 default_project_id，校验 expected_version=1 冲突 409，expected_version=2 成功 201
	st, _, _ = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"expected_version":1,"params":{"env":"prod"}}`))
	if st != http.StatusConflict {
		t.Fatalf("[E4] stale expected_version=1 expected 409, got %d", st)
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"expected_version":2,"spec_path":"docs/specs/001-demo.md","params":{"env":"prod"}}`))
	if st != http.StatusCreated {
		t.Fatalf("[B4] expected 201, got %d: %s", st, string(raw))
	}
	var createdRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &createdRun)
	runID := createdRun.Data.ID
	if createdRun.Data.ProjectKey != "app-repo" || createdRun.Data.ProjectName != "App Repo" || createdRun.Data.SpecPath != "docs/specs/001-demo.md" {
		t.Fatalf("[B4] expected project snapshot & spec_path on run, got %+v", createdRun.Data)
	}

	// B5/B11: 等待进入 waiting_approval，检查 approval step 的 show_git_diff 与渲染后的 review_files
	waiting := pollRunStatus(t, srv, token, runID, "waiting_approval")
	gateStep := findStep(t, waiting, "gate")
	if !gateStep.ShowGitDiff || len(gateStep.ReviewFiles) != 1 || gateStep.ReviewFiles[0] != "artifacts/prep.txt" {
		t.Fatalf("[B7/B11] expected gate show_git_diff=true and rendered review_files=[artifacts/prep.txt], got %+v", gateStep)
	}

	// B5: 重启服务验证等待态恢复且已 succeeded 上游不重跑
	srv.Stop()
	srv = harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkDir:            workDir,
		WorkerAllowedRoots: []string{allowedRoot},
	})
	waitBuiltinWorkerOnline(t, srv, token)

	// E2: approve 缺 decision 或非法 decision 返回 400
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/gate/approve", runID), token, []byte(`{"approved":true,"comment":"old field"}`))
	if st != http.StatusBadRequest {
		t.Fatalf("[E2] legacy approved field without decision expected 400, got %d: %s", st, string(raw))
	}
	// E4: 非 waiting_approval 节点审批返回 409
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/prep/approve", runID), token, readFixture(t, "approve_yes.json"))
	if st != http.StatusConflict {
		t.Fatalf("[E4] approving non-waiting step expected 409, got %d", st)
	}

	// B11: decision="approve"
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/gate/approve", runID), token, readFixture(t, "approve_yes.json"))
	if st != http.StatusOK {
		t.Fatalf("[B11] approve expected 200, got %d: %s", st, string(raw))
	}
	done := pollRunStatus(t, srv, token, runID, "succeeded")
	if done.Outputs["final_report"] != "artifacts/final.md" || done.Outputs["deployed_env"] != "prod" {
		t.Fatalf("[B6] unexpected top outputs: %+v", done.Outputs)
	}
	if findStep(t, done, "prep").Attempt != 1 || findStep(t, done, "build").Attempt != 1 {
		t.Fatalf("[B5] succeeded upstream steps must not re-run: %+v", done.Steps)
	}
	if g := findStep(t, done, "gate"); g.ApprovedBy != "release-manager" || g.ApprovalComment != "LGTM, ship it" {
		t.Fatalf("[B7/B11] expected approved_by & comment recorded, got %+v", g)
	}

	// B8 & B9: 查询日志、读取归档产物并校验防御性安全头 + 路径穿越 400 + 不存在 404
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/final/logs", runID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), "final-ok") {
		t.Fatalf("[B8] expected final logs, got %d %s", st, string(raw))
	}
	st, hdr, artBody := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/artifacts/final.md", runID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(artBody), "env=prod") {
		t.Fatalf("[B9] read artifact failed: %d %s", st, string(artBody))
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(hdr.Get("Content-Disposition"), "attachment") || hdr.Get("Content-Security-Policy") == "" {
		t.Fatalf("[B9] missing defense headers on artifact response: %+v", hdr)
	}
	st, _, _ = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/%%2e%%2e/secret.txt", runID), token, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("[B9] path traversal expected 400, got %d", st)
	}
	st, _, _ = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/artifacts/missing.md", runID), token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[B9] missing artifact expected 404, got %d", st)
	}

	// E1: 非 git_worktree 的 Run 调用 /diff 与 /git/discard 返回 400
	st, _, _ = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/diff", runID), token, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] /diff on isolated_copy run expected 400, got %d", st)
	}
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/discard", runID), token, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] /git/discard on isolated_copy run expected 400, got %d", st)
	}

	// B11 拒绝分支：第二次 Run decision="reject" -> gate=failed, final=skipped, run=failed
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"spec_path":"docs/specs/001-demo.md","params":{"env":"prod"}}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger run 2: %d %s", st, string(raw))
	}
	var run2 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run2)
	pollRunStatus(t, srv, token, run2.Data.ID, "waiting_approval")
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/gate/approve", run2.Data.ID), token, readFixture(t, "approve_no.json"))
	if st != http.StatusOK {
		t.Fatalf("[B11] reject expected 200, got %d: %s", st, string(raw))
	}
	rejected := pollRunStatus(t, srv, token, run2.Data.ID, "failed")
	if findStep(t, rejected, "gate").Status != "failed" || findStep(t, rejected, "final").Status != "skipped" {
		t.Fatalf("[B6/B11] expected gate=failed final=skipped, got %+v", rejected.Steps)
	}

	// B13: 统一服务端页码分页 + project_id / spec_path / status / triggered_by 过滤
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs?project_id=%d&spec_path=docs/specs/001-demo.md&status=failed&triggered_by=release-manager&page=1&page_size=10", proj.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B13] filtered runs expected 200, got %d: %s", st, string(raw))
	}
	var filtered apiEnvelope[struct {
		Items    []map[string]any `json:"items"`
		Total    int              `json:"total"`
		Page     int              `json:"page"`
		PageSize int              `json:"page_size"`
	}]
	harness.MustDecodeJSON(t, raw, &filtered)
	if filtered.Data.Total != 1 || len(filtered.Data.Items) != 1 {
		t.Fatalf("[B13] expected 1 filtered failed run, got %+v", filtered.Data)
	}
	for _, badQuery := range []string{"/api/v1/runs?page=0", "/api/v1/runs?page_size=101", "/api/v1/runs?limit=5"} {
		st, _, _ = srv.DoJSON(t, http.MethodGet, badQuery, token, nil)
		if st != http.StatusBadRequest {
			t.Fatalf("[E1] %s expected 400, got %d", badQuery, st)
		}
	}
}

// TestSpec002_B10_B12_E5_RetryTimeoutCancelOrphanRecoveryAndConcurrentCancel 验证命令重试/超时/取消/重启孤儿回收及并发取消竞态（R54）。
func TestSpec002_B10_B12_E5_RetryTimeoutCancelOrphanRecoveryAndConcurrentCancel(t *testing.T) {
	harness.ResetDB(t, "")
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "ops-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	workDir := t.TempDir()

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkDir:            workDir,
		WorkerAllowedRoots: []string{allowedRoot},
	})
	token := srv.SignToken(t, "ops")
	builtinID := waitBuiltinWorkerOnline(t, srv, token)

	proj := createProject(t, srv, token, map[string]any{
		"key":            "ops-repo",
		"name":           "Ops Repo",
		"worker_id":      builtinID,
		"repo_path":      repoDir,
		"workspace_mode": "isolated_copy",
	})

	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(fmt.Sprintf(`{"name":"Ops WF","default_project_id":%d,"definition":{}}`, proj.ID)))
	if st != http.StatusCreated {
		t.Fatalf("create draft: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	// 1. B10 / E5: 多次重试无跳号（attempt 1->2->3）+ 缺失产物失败
	counterFile := filepath.Join(t.TempDir(), "retry.cnt")
	flakyCmd := fmt.Sprintf(`n=$(cat %s 2>/dev/null || echo 0); n=$((n+1)); echo $n > %s; echo "try-$n"; if [ $n -lt 3 ]; then echo "fail-$n" >&2; exit 1; fi; echo "ok-3"`, counterFile, counterFile)
	actRetry, _ := json.Marshal(map[string]any{
		"name":               "Retry WF",
		"status":             "active",
		"default_project_id": proj.ID,
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{
					"key":   "flaky",
					"name":  "Flaky",
					"type":  "command",
					"retry": map[string]any{"limit": 2, "interval_sec": 0},
					"with":  map[string]any{"cmd": flakyCmd},
				},
				{
					"key":        "missing_art",
					"name":       "Missing Artifact",
					"type":       "command",
					"depends_on": []string{"flaky"},
					"with":       map[string]any{"cmd": "echo no-file"},
					"outputs":    map[string]any{"out": map[string]any{"from": "file", "path": "out/absent.txt"}},
				},
				{
					"key":        "downstream_skipped",
					"name":       "Skipped",
					"type":       "command",
					"depends_on": []string{"missing_art"},
					"with":       map[string]any{"cmd": "echo never"},
				},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, actRetry)
	if st != http.StatusOK {
		t.Fatalf("activate retry: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger retry: %d %s", st, string(raw))
	}
	var retryRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &retryRun)
	failedRun := pollRunStatus(t, srv, token, retryRun.Data.ID, "failed")
	if fl := findStep(t, failedRun, "flaky"); fl.Status != "succeeded" || fl.Attempt != 3 {
		t.Fatalf("[B10] expected flaky succeeded on attempt=3, got %+v", fl)
	}
	if findStep(t, failedRun, "missing_art").Status != "failed" || findStep(t, failedRun, "downstream_skipped").Status != "skipped" {
		t.Fatalf("[E5] expected missing_art=failed downstream_skipped=skipped, got %+v", failedRun.Steps)
	}
	// B8: 查询 attempt=1 独立日志
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/flaky/logs?attempt=1", retryRun.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), "fail-1") {
		t.Fatalf("[B8] expected attempt=1 stderr fail-1, got %d %s", st, string(raw))
	}

	// 2. E5: 超时强杀进程组
	actTimeout, _ := json.Marshal(map[string]any{
		"name":               "Timeout WF",
		"status":             "active",
		"default_project_id": proj.ID,
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{"key": "timeout_step", "name": "Timeout", "type": "command", "timeout_sec": 1, "with": map[string]any{"cmd": "sleep 10"}},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, actTimeout)
	if st != http.StatusOK {
		t.Fatalf("activate timeout: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger timeout: %d %s", st, string(raw))
	}
	var toRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &toRun)
	toDone := pollRunStatus(t, srv, token, toRun.Data.ID, "failed")
	if findStep(t, toDone, "timeout_step").Status != "failed" {
		t.Fatalf("[E5] expected timeout_step failed, got %+v", toDone.Steps)
	}

	// 3. B12: 8 并发取消审批中 Run -> 严格 1x200 + 7x409，零 500
	actApp, _ := json.Marshal(map[string]any{
		"name":               "Cancel Race WF",
		"status":             "active",
		"default_project_id": proj.ID,
		"definition": map[string]any{
			"schema_version": "v1",
			"steps":          []map[string]any{{"key": "gate", "name": "Gate", "type": "approval"}},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, actApp)
	if st != http.StatusOK {
		t.Fatalf("activate approval: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger approval: %d %s", st, string(raw))
	}
	var raceRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &raceRun)
	pollRunStatus(t, srv, token, raceRun.Data.ID, "waiting_approval")

	var ok200, conflict409, other atomic.Int32
	var wg sync.WaitGroup
	barrier := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-barrier
			code, _, _ := srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/cancel", raceRun.Data.ID), token, nil)
			switch code {
			case http.StatusOK:
				ok200.Add(1)
			case http.StatusConflict:
				conflict409.Add(1)
			default:
				other.Add(1)
			}
		}()
	}
	close(barrier)
	wg.Wait()
	if ok200.Load() != 1 || conflict409.Load() != 7 || other.Load() != 0 {
		t.Fatalf("[B12] expected 1x200 7x409 0xother on concurrent cancel, got 200=%d 409=%d other=%d", ok200.Load(), conflict409.Load(), other.Load())
	}

	// 4. B5: 重启回收孤儿 running 实例
	actSlow, _ := json.Marshal(map[string]any{
		"name":               "Slow WF",
		"status":             "active",
		"default_project_id": proj.ID,
		"definition": map[string]any{
			"schema_version": "v1",
			"steps":          []map[string]any{{"key": "slow", "name": "Slow", "type": "command", "with": map[string]any{"cmd": "sleep 20"}}},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, actSlow)
	if st != http.StatusOK {
		t.Fatalf("activate slow: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger slow: %d %s", st, string(raw))
	}
	var orphanRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &orphanRun)
	pollRunStatus(t, srv, token, orphanRun.Data.ID, "running")

	srv.Kill()
	srv = harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkDir:            workDir,
		WorkerAllowedRoots: []string{allowedRoot},
	})
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", orphanRun.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("get orphan run: %d %s", st, string(raw))
	}
	var rec apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &rec)
	if rec.Data.Status != "failed" || findStep(t, rec.Data, "slow").Status != "failed" {
		t.Fatalf("[B5] expected orphan run & step failed after crash restart, got %+v", rec.Data)
	}
}

// TestSpec002_B8_B14_B15_WorkerEventsAtomicArtifactsLeaseReapAndInPlaceMutex 验证结构化 step_events（去重+增量拉取+终态409）、按次隔离产物目录原子发布、租约过期自动回收以及 in_place 并发与 assistant_turn 双向互斥。
func TestSpec002_B8_B14_B15_WorkerEventsAtomicArtifactsLeaseReapAndInPlaceMutex(t *testing.T) {
	harness.ResetDB(t, "")
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "remote-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		DisableBuiltinWorker:      true,
		WorkerLeaseTTLSec:         2,
		WorkerLeaseReapIntervalMS: 300,
	})
	token := srv.SignToken(t, "admin")

	workerID, workerToken := enrollRemoteWorker(t, srv, token, "remote-b14", filepath.Join(t.TempDir(), "work"), []string{allowedRoot})
	proj := registerRemoteProject(t, srv, token, workerID, workerToken, map[string]any{
		"key":            "remote-proj",
		"name":           "Remote Repo",
		"worker_id":      workerID,
		"repo_path":      repoDir,
		"workspace_mode": "isolated_copy",
	})

	// 创建激活工作流
	wfDef := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{
				"key":  "produce",
				"name": "Produce",
				"type": "command",
				"with": map[string]any{"cmd": "echo hi"},
				"outputs": map[string]any{
					"out": map[string]any{"from": "file", "path": "out/result.txt"},
				},
			},
		},
	}
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(fmt.Sprintf(`{"name":"Events & Artifacts WF","default_project_id":%d,"definition":{}}`, proj.ID)))
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	actBytes, _ := json.Marshal(map[string]any{"name": "Events & Artifacts WF", "status": "active", "default_project_id": proj.ID, "definition": wfDef})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actBytes)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	// 1. Trigger Run #1, poll task, push events (with duplicate seq & incremental after_seq), test atomic artifact publish & late 409
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{"workspace_mode":"isolated_copy"}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger run1: %d %s", st, string(raw))
	}
	var run1 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run1)

	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", workerID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, workerToken, []byte(`{"channel":"step","timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("[B14] poll step expected 200, got %d %s", st, string(raw))
	}
	var p1 struct {
		Data struct {
			Task *struct {
				ID      int64  `json:"id"`
				LeaseID string `json:"lease_id"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &p1)
	if p1.Data.Task == nil || p1.Data.Task.LeaseID == "" {
		t.Fatalf("[B14] expected leased step task, got %s", string(raw))
	}
	taskID := p1.Data.Task.ID
	leaseID := p1.Data.Task.LeaseID

	// B14: 上报结构化 step_events（包含重复 seq=1 去重验证）
	evPath := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/events", workerID, taskID)
	evPayload := []byte(`{"events":[
		{"seq":1,"event_type":"thinking","payload":{"text":"analyzing spec"}},
		{"seq":2,"event_type":"tool_call","payload":{"tool":"read_file","path":"README.md"}},
		{"seq":1,"event_type":"thinking","payload":{"text":"duplicate ignored"}}
	]}`)
	st, _, raw = srv.DoJSON(t, http.MethodPost, evPath, workerToken, evPayload)
	if st != http.StatusOK {
		t.Fatalf("[B14] post step events expected 200, got %d %s", st, string(raw))
	}

	// B8: 查询全量事件与增量 ?after_seq=1
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/produce/events", run1.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B8] get events expected 200, got %d %s", st, string(raw))
	}
	var evAll apiEnvelope[struct {
		Items []stepEventDTO `json:"items"`
	}]
	harness.MustDecodeJSON(t, raw, &evAll)
	if len(evAll.Data.Items) != 2 || evAll.Data.Items[0].Seq != 1 || evAll.Data.Items[1].Seq != 2 {
		t.Fatalf("[B8] expected 2 deduplicated events in seq order, got %+v", evAll.Data.Items)
	}
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/produce/events?after_seq=1", run1.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B8] get incremental events expected 200, got %d %s", st, string(raw))
	}
	var evInc apiEnvelope[struct {
		Items []stepEventDTO `json:"items"`
	}]
	harness.MustDecodeJSON(t, raw, &evInc)
	if len(evInc.Data.Items) != 1 || evInc.Data.Items[0].Seq != 2 {
		t.Fatalf("[B8] expected only seq=2 after_seq=1, got %+v", evInc.Data.Items)
	}

	// B14 / I5: 上报日志 + 原子发布产物 + 冲突重报返回 409 且绝不覆盖 WINNER-V1 + 终态后迟到 events/logs 返回 409
	_, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/logs", workerID, taskID), workerToken, []byte(`{"stdout":"log-ok\n"}`))
	compPath := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", workerID, taskID)
	winBody := fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0,"artifacts":[{"path":"out/result.txt","content":"WINNER-V1"}]}`, leaseID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, compPath, workerToken, []byte(winBody))
	if st != http.StatusOK {
		t.Fatalf("[B14] complete expected 200, got %d %s", st, string(raw))
	}
	// 相同载荷幂等 200
	st, _, _ = srv.DoJSON(t, http.MethodPost, compPath, workerToken, []byte(winBody))
	if st != http.StatusOK {
		t.Fatalf("[B14] idempotent complete expected 200, got %d", st)
	}
	// 冲突载荷返回 409 且不覆盖产物
	st, _, _ = srv.DoJSON(t, http.MethodPost, compPath, workerToken, []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0,"artifacts":[{"path":"out/result.txt","content":"LOSER-V2"}]}`, leaseID)))
	if st != http.StatusConflict {
		t.Fatalf("[B14] conflicting complete expected 409, got %d", st)
	}
	// 终态后迟到 events & logs 返回 409
	st, _, _ = srv.DoJSON(t, http.MethodPost, evPath, workerToken, []byte(`{"events":[{"seq":3,"event_type":"status","payload":{"msg":"late"}}]}`))
	if st != http.StatusConflict {
		t.Fatalf("[B14/E4] late step events expected 409, got %d", st)
	}
	pollRunStatus(t, srv, token, run1.Data.ID, "succeeded")
	st, _, artData := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/out/result.txt", run1.Data.ID), token, nil)
	if st != http.StatusOK || string(artData) != "WINNER-V1" {
		t.Fatalf("[I5] expected WINNER-V1 preserved, got %d %q", st, string(artData))
	}

	// 2. B14 / E5: 租约到期自动回收（Lease TTL=2s, Reap=300ms）-> Worker 领取后不续租，自动失败释放槽位
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{"workspace_mode":"isolated_copy"}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger lease run: %d %s", st, string(raw))
	}
	var leaseRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &leaseRun)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, workerToken, []byte(`{"channel":"step","timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll lease run: %d %s", st, string(raw))
	}
	// 不续租，等待 lease reaper 回收
	reaped := pollRunStatus(t, srv, token, leaseRun.Data.ID, "failed")
	if findStep(t, reaped, "produce").Status != "failed" {
		t.Fatalf("[B14/E5] expected expired lease step marked failed, got %+v", reaped.Steps)
	}

	// 3. B15: in_place 10 并发触发严格 1x201 + 9x409
	var ok201, conf409, other atomic.Int32
	var wg sync.WaitGroup
	startCh := make(chan struct{})
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			code, _, _ := srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{"workspace_mode":"in_place"}`))
			switch code {
			case http.StatusCreated:
				ok201.Add(1)
			case http.StatusConflict:
				conf409.Add(1)
			default:
				other.Add(1)
			}
		}()
	}
	close(startCh)
	wg.Wait()
	if ok201.Load() != 1 || conf409.Load() != 9 || other.Load() != 0 {
		t.Fatalf("[B15] concurrent in_place expected 1x201 9x409 0xother, got 201=%d 409=%d other=%d", ok201.Load(), conf409.Load(), other.Load())
	}
}

// TestSpec002_B11_B15_E4_E6_GitWorktreeMultiSpecParallelRetryRollbackAndDeliveryClosure 端到端验证 Git Branch-First 交付闭环：
// - 同一 Project 多 Spec 真并行 `git_worktree` Run + 未提交 Spec 初始 Commit
// - 每步精准提交 + `approval decision="retry"` 两阶段回滚与 `(revision-1) < max_retries` 拦截
// - `GET /diff`、`POST /git/push`（含 502 错误）、`POST /git/merge`（含 `merge_conflict` / `not_fast_forward` / `worktree_dirty` / `untracked_blocking_files` + `replace_identical_untracked` / `target_checked_out_elsewhere` / 幂等 / 异目标 409）、`POST /git/discard`
// - E6: Worker offline 返回 503 与控制任务超时返回 504
func TestSpec002_B11_B15_E4_E6_GitWorktreeMultiSpecParallelRetryRollbackAndDeliveryClosure(t *testing.T) {
	harness.ResetDB(t, "")
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "delivery-repo")
	baseSHA := initGitRepo(t, repoDir)

	// 添加本地 bare remote 以测试真实的 git push（含成功、幂等、与非法 remote 400）
	bareRemote := filepath.Join(t.TempDir(), "origin.git")
	if err := os.MkdirAll(bareRemote, 0o755); err != nil {
		t.Fatalf("mkdir bare: %v", err)
	}
	mustGit(t, bareRemote, "init", "--bare")
	mustGit(t, repoDir, "remote", "add", "origin", bareRemote)
	mustGit(t, repoDir, "push", "-u", "origin", "main")

	// 写入一份未提交的新 Spec（验证未提交 Spec 同步进 Run 分支并打初始 Commit，同时在主工作区留下同名 untracked 文件用于验证 untracked_blocking_files 与 replace_identical_untracked!）
	untrackedSpecRel := "docs/specs/002-feature-a.md"
	untrackedSpecContent := "# Spec 002 Feature A\n\nUntracked spec waiting to be implemented.\n"
	if err := os.WriteFile(filepath.Join(repoDir, untrackedSpecRel), []byte(untrackedSpecContent), 0o644); err != nil {
		t.Fatalf("write untracked spec a: %v", err)
	}
	untrackedSpecBRel := "docs/specs/003-feature-b.md"
	if err := os.WriteFile(filepath.Join(repoDir, untrackedSpecBRel), []byte("# Spec 003 Feature B\n"), 0o644); err != nil {
		t.Fatalf("write untracked spec b: %v", err)
	}

	// 在临时 PATH 里放一个假 claude CLI 脚本供可写 agent 步骤测试 approval retry 回滚
	fakeBinDir := t.TempDir()
	fakeClaudePath := filepath.Join(fakeBinDir, "claude")
	fakeClaudeScript := `#!/bin/sh
set -e
if echo "$*" | grep -q "SECOND_REVISION_FEEDBACK"; then
  printf 'package app\n// v2 revised\n' > app.go
else
  printf 'package app\n// v1 initial\n' > app.go
fi
echo '{"status":"done"}'
`
	if err := os.WriteFile(fakeClaudePath, []byte(fakeClaudeScript), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}

	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkerAllowedRoots:        []string{allowedRoot},
		WorkerHeartbeatTimeoutSec: 3,
		Env:                       []string{"PATH=" + fakeBinDir + ":" + os.Getenv("PATH")},
	})
	token := srv.SignToken(t, "admin")
	builtinID := waitBuiltinWorkerOnline(t, srv, token)

	proj := createProject(t, srv, token, map[string]any{
		"key":            "delivery-repo",
		"name":           "Delivery Repo",
		"worker_id":      builtinID,
		"repo_path":      repoDir,
		"default_branch": "main",
		"spec_dir":       "docs/specs",
		"workspace_mode": "git_worktree",
	})

	// 创建一个跨节点可复用 CLI Agent 供 approval retry 目标使用
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/agents", token, []byte(`{
		"key":"coder-retry",
		"name":"Coder Retry",
		"cli_type":"claude",
		"permission_mode":"write_paths"
	}`))
	if st != http.StatusCreated {
		t.Fatalf("create agent: %d %s", st, string(raw))
	}

	// 工作流 1: agent(write_paths: app.go) -> approval(on_reject_retry target=code, max_retries=1)
	wf1Def := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{
				"key":  "code",
				"name": "Implement Code",
				"type": "agent",
				"with": map[string]any{
					"agent_ref":       "coder-retry",
					"permission_mode": "write_paths",
					"write_paths":     []string{"app.go"},
					"input_files":     []string{"${run.spec_path}"},
					"prompt":          "Implement ${run.spec_path} on branch ${run.branch}",
				},
				"outputs": map[string]any{
					"commit_sha": map[string]any{"from": "builtin", "path": "commit_sha"},
				},
			},
			{
				"key":        "review_code",
				"name":       "Code Approval",
				"type":       "approval",
				"depends_on": []string{"code"},
				"with": map[string]any{
					"message":       "请审阅代码 Diff",
					"show_git_diff": true,
					"on_reject_retry": map[string]any{
						"target_step_key": "code",
						"max_retries":     1,
					},
				},
			},
		},
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(fmt.Sprintf(`{"name":"Git Delivery WF","default_project_id":%d,"definition":{}}`, proj.ID)))
	if st != http.StatusCreated {
		t.Fatalf("create wf1: %d %s", st, string(raw))
	}
	var wf1 apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf1)
	act1, _ := json.Marshal(map[string]any{"name": "Git Delivery WF", "status": "active", "default_project_id": proj.ID, "definition": wf1Def})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf1.Data.ID), token, act1)
	if st != http.StatusOK {
		t.Fatalf("activate wf1: %d %s", st, string(raw))
	}

	// 工作流 2（用于多 Spec 真并行 Run 测试）
	wf2Def := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{
				"key":  "write_b",
				"name": "Write B",
				"type": "command",
				"with": map[string]any{"cmd": "echo 'feature-b' > feature_b.txt && test -f \"${run.spec_path}\""},
			},
		},
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(fmt.Sprintf(`{"name":"Feature B WF","default_project_id":%d,"definition":{}}`, proj.ID)))
	if st != http.StatusCreated {
		t.Fatalf("create wf2: %d %s", st, string(raw))
	}
	var wf2 apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf2)
	act2, _ := json.Marshal(map[string]any{"name": "Feature B WF", "status": "active", "default_project_id": proj.ID, "definition": wf2Def})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf2.Data.ID), token, act2)
	if st != http.StatusOK {
		t.Fatalf("activate wf2: %d %s", st, string(raw))
	}

	// B15: 并发启动同一 Project 的两条不同 Spec 的 git_worktree Run（验证真并行零干扰）
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf1.Data.ID), token, []byte(fmt.Sprintf(`{"spec_path":%q,"base_branch":"main","workspace_mode":"git_worktree"}`, untrackedSpecRel)))
	if st != http.StatusCreated {
		t.Fatalf("trigger runA: %d %s", st, string(raw))
	}
	var runA apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &runA)
	if runA.Data.BaseCommit != baseSHA || runA.Data.BranchName != fmt.Sprintf("forgeflow/run-%d", runA.Data.ID) {
		t.Fatalf("[B4/B15] expected locked base_commit & branch_name, got %+v", runA.Data)
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf2.Data.ID), token, []byte(fmt.Sprintf(`{"spec_path":%q,"base_branch":"main","workspace_mode":"git_worktree"}`, untrackedSpecBRel)))
	if st != http.StatusCreated {
		t.Fatalf("trigger parallel runB: %d %s", st, string(raw))
	}
	var runB apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &runB)

	// RunB 独立成功，RunA 停在 waiting_approval（已有初始 spec commit + code v1 commit）
	doneB := pollRunStatus(t, srv, token, runB.Data.ID, "succeeded")
	if doneB.DeliveryStatus != "pending" || doneB.HeadCommit == baseSHA {
		t.Fatalf("[B15] expected runB delivery_status=pending with new head_commit, got %+v", doneB)
	}
	waitA := pollRunStatus(t, srv, token, runA.Data.ID, "waiting_approval")
	codeStepRev1 := findStep(t, waitA, "code")
	if codeStepRev1.CommitSHA == "" || codeStepRev1.BaseCommit == "" || codeStepRev1.CommitSHA == codeStepRev1.BaseCommit {
		t.Fatalf("[B15] expected code rev 1 to record base_commit & commit_sha, got %+v", codeStepRev1)
	}

	// B11: approval decision="retry" 空 comment 返回 400
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/review_code/approve", runA.Data.ID), token, []byte(`{"decision":"retry","comment":"   "}`))
	if st != http.StatusBadRequest {
		t.Fatalf("[E2] retry with blank comment expected 400, got %d", st)
	}

	// B11: approval decision="retry" -> 两阶段 worktree_reset 回滚到 codeStepRev1.BaseCommit，重跑 code revision=2（注入 SECOND_REVISION_FEEDBACK）
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/review_code/approve", runA.Data.ID), token, []byte(`{"decision":"retry","comment":"请补充 SECOND_REVISION_FEEDBACK 注释"}`))
	if st != http.StatusOK {
		t.Fatalf("[B11] approval retry expected 200, got %d: %s", st, string(raw))
	}
	// 等待再次进入 waiting_approval，且 code revision=2、新 commit_sha != rev1、分支历史严格线性（无 v1 脏提交）
	deadline := time.Now().Add(20 * time.Second)
	var waitA2 runDTO
	for time.Now().Before(deadline) {
		r := pollRunStatus(t, srv, token, runA.Data.ID, "waiting_approval", "running")
		if r.Status == "waiting_approval" && findStep(t, r, "code").Revision == 2 {
			waitA2 = r
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	codeStepRev2 := findStep(t, waitA2, "code")
	if codeStepRev2.Revision != 2 || codeStepRev2.CommitSHA == "" || codeStepRev2.CommitSHA == codeStepRev1.CommitSHA {
		t.Fatalf("[B11] expected code rev2 with fresh commit after rollback, rev1=%+v rev2=%+v", codeStepRev1, codeStepRev2)
	}
	// 验证 max_retries=1 已耗尽 -> (revision-1)=1 >= 1 再次 retry 返回 409！
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/review_code/approve", runA.Data.ID), token, []byte(`{"decision":"retry","comment":"retry again"}`))
	if st != http.StatusConflict {
		t.Fatalf("[B11/E4] retry exceeding max_retries expected 409, got %d: %s", st, string(raw))
	}

	// 批准 RunA -> succeeded
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/review_code/approve", runA.Data.ID), token, readFixture(t, "approve_yes.json"))
	if st != http.StatusOK {
		t.Fatalf("approve runA: %d %s", st, string(raw))
	}
	doneA := pollRunStatus(t, srv, token, runA.Data.ID, "succeeded")
	if doneA.DeliveryStatus != "pending" {
		t.Fatalf("[B15] expected runA delivery_status=pending, got %+v", doneA)
	}

	// B15: GET /runs/:id/diff 验证看到 v2 revised 而无 v1 initial，且包含同步的 Spec 文件
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/diff", runA.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B15] GET /diff expected 200, got %d: %s", st, string(raw))
	}
	var diffEnv apiEnvelope[struct {
		BranchName string `json:"branch_name"`
		HeadCommit string `json:"head_commit"`
		DiffStat   string `json:"diff_stat"`
		DiffPatch  string `json:"diff_patch"`
	}]
	harness.MustDecodeJSON(t, raw, &diffEnv)
	if !strings.Contains(diffEnv.Data.DiffPatch, "// v2 revised") || strings.Contains(diffEnv.Data.DiffPatch, "// v1 initial") {
		t.Fatalf("[B15] expected rolled-back v2 patch only, got:\n%s", diffEnv.Data.DiffPatch)
	}

	// B15 / E1: POST /git/push 非法 remote 返回 400，合法 remote 推送成功 -> delivery_status="pushed"，重复推送幂等 200
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/push", runA.Data.ID), token, []byte(`{"remote":"-bad"}`))
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] push invalid remote expected 400, got %d", st)
	}
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/push", runA.Data.ID), token, []byte(`{"remote":"nonexistent"}`))
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] push nonexistent remote expected 400, got %d", st)
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/push", runA.Data.ID), token, []byte(`{"remote":"origin","force":false}`))
	if st != http.StatusOK {
		t.Fatalf("[B15] git push expected 200, got %d: %s", st, string(raw))
	}
	// 重复 push 幂等 200
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/push", runA.Data.ID), token, []byte(`{"remote":"origin","force":false}`))
	if st != http.StatusOK {
		t.Fatalf("[B15] repeat git push expected 200, got %d", st)
	}

	// B15 / E4: POST /git/merge 场景全覆盖：
	// (a) target_branch == branch_name 返回 400
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runA.Data.ID), token, []byte(fmt.Sprintf(`{"target_branch":%q}`, doneA.BranchName)))
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] merge into self branch expected 400, got %d", st)
	}
	// (b) 主工作区有同名 untracked spec 文件 -> 默认返回 409 { reason: "untracked_blocking_files" }
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runA.Data.ID), token, []byte(`{"target_branch":"main","strategy":"merge"}`))
	if st != http.StatusConflict || !strings.Contains(string(raw), "untracked_blocking_files") {
		t.Fatalf("[B15/E4] expected 409 untracked_blocking_files, got %d: %s", st, string(raw))
	}
	// (c) 主工作区有修改改动（dirty）-> 返回 409 { reason: "worktree_dirty" }
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Dirty Edit\n"), 0o644); err != nil {
		t.Fatalf("dirty readme: %v", err)
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runA.Data.ID), token, []byte(`{"target_branch":"main","strategy":"merge","replace_identical_untracked":true}`))
	if st != http.StatusConflict || !strings.Contains(string(raw), "worktree_dirty") {
		t.Fatalf("[B15/E4] expected 409 worktree_dirty, got %d: %s", st, string(raw))
	}
	mustGit(t, repoDir, "checkout", "--", "README.md")

	// (d) 显式 replace_identical_untracked=true 且主工作区干净 -> 成功合并到 main，记录 merged_target_branch & merge_commit_sha！
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runA.Data.ID), token, []byte(`{"target_branch":"main","strategy":"merge","replace_identical_untracked":true}`))
	if st != http.StatusOK {
		t.Fatalf("[B15] merge with replace_identical_untracked=true expected 200, got %d: %s", st, string(raw))
	}
	// 同目标重复 merge 幂等 200；异目标 merge 返回 409
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runA.Data.ID), token, []byte(`{"target_branch":"main"}`))
	if st != http.StatusOK {
		t.Fatalf("[B15] idempotent repeat merge to same target expected 200, got %d", st)
	}
	mustGit(t, repoDir, "branch", "release", baseSHA)
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runA.Data.ID), token, []byte(`{"target_branch":"release"}`))
	if st != http.StatusConflict {
		t.Fatalf("[B15/E4] merge to different target branch after merged expected 409, got %d", st)
	}

	// (e) RunB 针对已推进的 main（分叉）用 ff_only -> 返回 409 not_fast_forward；
	// 然后把 release 分支检出到另一个非主 worktree -> merge 到 release 返回 409 target_checked_out_elsewhere；
	// 清理该额外 worktree 后，merge RunB 到未检出的 release 分支（update-ref CAS）-> 成功 200！
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runB.Data.ID), token, []byte(`{"target_branch":"main","strategy":"ff_only"}`))
	if st != http.StatusConflict || !strings.Contains(string(raw), "not_fast_forward") {
		t.Fatalf("[B15/E4] ff_only on diverged main expected 409 not_fast_forward, got %d: %s", st, string(raw))
	}

	extraWT := filepath.Join(t.TempDir(), "other-wt")
	mustGit(t, repoDir, "worktree", "add", extraWT, "release")
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runB.Data.ID), token, []byte(`{"target_branch":"release","strategy":"merge"}`))
	if st != http.StatusConflict || !strings.Contains(string(raw), "target_checked_out_elsewhere") {
		t.Fatalf("[B15/E4] target checked out in non-main worktree expected 409 target_checked_out_elsewhere, got %d: %s", st, string(raw))
	}
	mustGit(t, repoDir, "worktree", "remove", "--force", extraWT)
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runB.Data.ID), token, []byte(`{"target_branch":"release","strategy":"merge"}`))
	if st != http.StatusOK {
		t.Fatalf("[B15] merge into non-checked-out release branch expected 200, got %d: %s", st, string(raw))
	}

	// (f) 构造真实文件冲突验证 merge_conflict (409 + conflicted_files)
	wfConflictDef := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{"key": "edit_readme", "name": "Edit README", "type": "command", "with": map[string]any{"cmd": "printf '# Conflict Branch\\n' > README.md"}},
		},
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(fmt.Sprintf(`{"name":"Conflict WF","default_project_id":%d,"definition":{}}`, proj.ID)))
	if st != http.StatusCreated {
		t.Fatalf("create conflict wf: %d %s", st, string(raw))
	}
	var wfC apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wfC)
	actC, _ := json.Marshal(map[string]any{"name": "Conflict WF", "status": "active", "default_project_id": proj.ID, "definition": wfConflictDef})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wfC.Data.ID), token, actC)
	if st != http.StatusOK {
		t.Fatalf("activate conflict wf: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wfC.Data.ID), token, []byte(`{"base_branch":"main","workspace_mode":"git_worktree"}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger conflict run: %d %s", st, string(raw))
	}
	var runC apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &runC)
	pollRunStatus(t, srv, token, runC.Data.ID, "succeeded")
	// 在 main 上修改同一行 README.md 制造冲突
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Main Conflicting Line\n"), 0o644); err != nil {
		t.Fatalf("write conflicting main readme: %v", err)
	}
	mustGit(t, repoDir, "add", "README.md")
	mustGit(t, repoDir, "commit", "-m", "main edit readme")
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runC.Data.ID), token, []byte(`{"target_branch":"main","strategy":"merge"}`))
	if st != http.StatusConflict || !strings.Contains(string(raw), "merge_conflict") || !strings.Contains(string(raw), "README.md") {
		t.Fatalf("[B15/E4] expected 409 merge_conflict mentioning README.md, got %d: %s", st, string(raw))
	}

	// (g) B15: POST /git/discard 清理分支并置 discarded（幂等 200），此后 /diff /push /merge 均返回 409
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/discard", runC.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B15] discard expected 200, got %d: %s", st, string(raw))
	}
	st, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/discard", runC.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B15] repeat discard expected 200, got %d", st)
	}
	for _, ep := range []struct {
		m string
		p string
		b []byte
	}{
		{http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/diff", runC.Data.ID), nil},
		{http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/push", runC.Data.ID), []byte(`{}`)},
		{http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/git/merge", runC.Data.ID), []byte(`{}`)},
	} {
		st, _, raw = srv.DoJSON(t, ep.m, ep.p, token, ep.b)
		if st != http.StatusConflict {
			t.Fatalf("[E4] %s %s after discard expected 409, got %d: %s", ep.m, ep.p, st, string(raw))
		}
	}

	// (h) E6: 离线 Worker 触发 git_worktree Run 返回 503，控制任务超时返回 504
	offRoot := t.TempDir()
	offRepo := filepath.Join(offRoot, "off-repo")
	initGitRepo(t, offRepo)
	srvOff := harness.StartServerWithOptions(t, harness.ServerOptions{
		DisableBuiltinWorker:      true,
		WorkerHeartbeatTimeoutSec: 2,
		WorkerControlTimeoutSec:   1,
	})
	tokOff := srvOff.SignToken(t, "admin")
	offWID, offWTok := enrollRemoteWorker(t, srvOff, tokOff, "e6-worker", filepath.Join(t.TempDir(), "w"), []string{offRoot})
	offProj := registerRemoteProject(t, srvOff, tokOff, offWID, offWTok, map[string]any{
		"key":            "e6-proj",
		"name":           "E6 Repo",
		"worker_id":      offWID,
		"repo_path":      offRepo,
		"default_branch": "main",
		"workspace_mode": "git_worktree",
	})
	st, _, raw = srvOff.DoJSON(t, http.MethodPost, "/api/v1/workflows", tokOff, []byte(fmt.Sprintf(`{"name":"E6 WF","default_project_id":%d,"definition":{}}`, offProj.ID)))
	if st != http.StatusCreated {
		t.Fatalf("create e6 wf: %d %s", st, string(raw))
	}
	var wfE6 apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wfE6)
	st, _, raw = srvOff.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wfE6.Data.ID), tokOff, []byte(fmt.Sprintf(`{"name":"E6 WF","status":"active","default_project_id":%d,"definition":{"steps":[{"key":"c","name":"C","type":"command","with":{"cmd":"echo hi"}}]}}`, offProj.ID)))
	if st != http.StatusOK {
		t.Fatalf("activate e6 wf: %d %s", st, string(raw))
	}
	// Worker 刚上线但无人消费 control 任务 -> git_resolve_base 超时返回 504 + 100504
	st, _, raw = srvOff.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wfE6.Data.ID), tokOff, []byte(`{"base_branch":"main","workspace_mode":"git_worktree"}`))
	if st != http.StatusGatewayTimeout {
		t.Fatalf("[E6] control task timeout expected 504, got %d: %s", st, string(raw))
	}
	// 等待 heartbeat_timeout_sec=2s 过期使 Worker 变 offline -> 返回 503 + 100503
	time.Sleep(2500 * time.Millisecond)
	st, _, raw = srvOff.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wfE6.Data.ID), tokOff, []byte(`{"base_branch":"main","workspace_mode":"git_worktree"}`))
	if st != http.StatusServiceUnavailable {
		t.Fatalf("[E6] offline worker expected 503, got %d: %s", st, string(raw))
	}
}
