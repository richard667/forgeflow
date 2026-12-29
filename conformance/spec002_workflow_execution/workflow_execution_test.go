package spec002_workflow_execution_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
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
	ID      int64  `json:"id"`
	Status  string `json:"status"`
	Version int32  `json:"version"`
}

type stepRunDTO struct {
	StepKey      string         `json:"step_key"`
	Type         string         `json:"type"`
	Status       string         `json:"status"`
	Revision     int32          `json:"revision"`
	Attempt      int32          `json:"attempt"`
	ExitCode     *int32         `json:"exit_code"`
	Outputs      map[string]any `json:"outputs"`
	ErrorMessage *string        `json:"error_message"`
}

type runDTO struct {
	ID              int64          `json:"id"`
	WorkflowID      int64          `json:"workflow_id"`
	WorkflowVersion int32          `json:"workflow_version"`
	Status          string         `json:"status"`
	TriggerType     string         `json:"trigger_type"`
	Params          map[string]any `json:"params"`
	Outputs         map[string]any `json:"outputs"`
	ErrorMessage    *string        `json:"error_message"`
	Steps           []stepRunDTO   `json:"steps"`
}

type stepLogsDTO struct {
	RunID        int64          `json:"run_id"`
	StepKey      string         `json:"step_key"`
	Revision     int32          `json:"revision"`
	Attempt      int32          `json:"attempt"`
	Status       string         `json:"status"`
	Stdout       string         `json:"stdout"`
	Stderr       string         `json:"stderr"`
	ExitCode     *int32         `json:"exit_code"`
	Artifacts    []string       `json:"artifacts"`
	Outputs      map[string]any `json:"outputs"`
	ErrorMessage *string        `json:"error_message"`
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func pollRunStatus(t *testing.T, srv *harness.ServerInstance, token string, runID int64, wantStatuses ...string) runDTO {
	t.Helper()
	want := make(map[string]bool, len(wantStatuses))
	for _, s := range wantStatuses {
		want[s] = true
	}
	deadline := time.Now().Add(15 * time.Second)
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

func TestSpec002_B1_B2_E1_E2_E3_ValidationAndAuth(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "qa")

	// E3: 未携带 Bearer JWT 返回 401 + 100401
	st, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/runs/1", "", nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("[E3] expected 401, got %d: %s", st, string(raw))
	}
	var unauthEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, raw, &unauthEnv)
	if unauthEnv.Code != 100401 {
		t.Fatalf("[E3] expected 100401, got %d", unauthEnv.Code)
	}

	// E3: 查询不存在的 Run / Workflow 返回 404 + 100404
	st, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/runs/999999", token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[E3] expected 404, got %d: %s", st, string(raw))
	}
	var nfEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, raw, &nfEnv)
	if nfEnv.Code != 100404 {
		t.Fatalf("[E3] expected 100404, got %d", nfEnv.Code)
	}

	// 创建 draft 空定义模板（允许）
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, readFixture(t, "create_draft.json"))
	if st != http.StatusCreated {
		t.Fatalf("create draft failed: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	// E1: 尝试触发 draft 模板返回 400 + 100400
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, readFixture(t, "trigger_prod.json"))
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] expected 400 triggering draft, got %d: %s", st, string(raw))
	}

	// B2 / E2: 发布 active 时拦截环依赖与路径穿越
	for _, tc := range []struct {
		name    string
		spec    string
		fixture string
	}{
		{name: "cycle", spec: "E2", fixture: "activate_invalid_cycle.json"},
		{name: "path_traversal", spec: "E2", fixture: "activate_invalid_path.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, _, raw := srv.DoJSON(t, http.MethodPut, wfPath, token, readFixture(t, tc.fixture))
			if st != http.StatusBadRequest {
				t.Fatalf("[%s] expected 400, got %d: %s", tc.spec, st, string(raw))
			}
			var env apiEnvelope[any]
			harness.MustDecodeJSON(t, raw, &env)
			if env.Code != 100400 {
				t.Fatalf("[%s] expected 100400, got %d", tc.spec, env.Code)
			}
		})
	}

	// 合法激活后校验 E1 缺失必需 params 与非法 trigger_type
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, readFixture(t, "activate_parallel_approval.json"))
	if st != http.StatusOK {
		t.Fatalf("activate workflow failed: %d %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, readFixture(t, "trigger_missing_param.json"))
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] expected 400 on missing params.env, got %d: %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"trigger_type":"invalid","params":{"env":"prod"}}`))
	if st != http.StatusBadRequest {
		t.Fatalf("[E1] expected 400 on invalid trigger_type, got %d: %s", st, string(raw))
	}
}

func TestSpec002_B3_B4_B5_B6_B7_B8_B9_B10_B11_B13_E4_ParallelApprovalRestartAndArtifacts(t *testing.T) {
	harness.ResetDB(t, "")
	workDir := t.TempDir()
	srv := harness.StartServerWithOptions(t, harness.ServerOptions{WorkDir: workDir})
	token := srv.SignToken(t, "release-manager")

	// 创建并激活模板
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, readFixture(t, "create_draft.json"))
	if st != http.StatusCreated {
		t.Fatalf("create draft: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, readFixture(t, "activate_parallel_approval.json"))
	if st != http.StatusOK {
		t.Fatalf("activate: %d %s", st, string(raw))
	}

	// B4: 触发执行，锁定 workflow_version = 2
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, readFixture(t, "trigger_prod.json"))
	if st != http.StatusCreated {
		t.Fatalf("[B4] expected 201, got %d: %s", st, string(raw))
	}
	var createdRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &createdRun)
	runID := createdRun.Data.ID
	if createdRun.Data.WorkflowVersion != 2 || createdRun.Data.Status != "pending" {
		t.Fatalf("[B4] unexpected created run: %+v", createdRun.Data)
	}

	// B5/B6/B11: 等待 branch_a 完成且 gate 进入 waiting_approval，Run 整体进入 waiting_approval
	waiting := pollRunStatus(t, srv, token, runID, "waiting_approval")
	prepStep := findStep(t, waiting, "prep")
	branchA := findStep(t, waiting, "branch_a")
	gateStep := findStep(t, waiting, "gate")
	if prepStep.Status != "succeeded" || branchA.Status != "succeeded" || gateStep.Status != "waiting_approval" {
		t.Fatalf("[B5/B6] unexpected step states while waiting_approval: %+v", waiting.Steps)
	}
	if branchA.Outputs["env_out"] != "prod" || branchA.Outputs["ok"] != true {
		t.Fatalf("[B3] unexpected branch_a JSON outputs: %+v", branchA.Outputs)
	}

	// B5: 重启服务验证等待态可恢复且已 succeeded 上游不重复执行
	srv.Stop()
	srv = harness.StartServerWithOptions(t, harness.ServerOptions{WorkDir: workDir})

	// B7: 重启后查询 Run 详情仍保持完整
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", runID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B7] get run after restart failed: %d %s", st, string(raw))
	}
	var afterRestart apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &afterRestart)
	if afterRestart.Data.Status != "waiting_approval" {
		t.Fatalf("[B5] expected waiting_approval after restart, got %s", afterRestart.Data.Status)
	}

	// E2: approve 缺失必填 approved 字段返回 400 + 100400
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/gate/approve", runID), token, []byte(`{"comment":"missing approved"}`))
	if st != http.StatusBadRequest {
		t.Fatalf("[E2] expected 400 when approved missing, got %d: %s", st, string(raw))
	}

	// E4: 对非 waiting_approval 步骤执行审批返回 409 + 100409
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/prep/approve", runID), token, readFixture(t, "approve_yes.json"))
	if st != http.StatusConflict {
		t.Fatalf("[E4] expected 409 approving non-waiting step, got %d: %s", st, string(raw))
	}

	// B11: 同意审批，触发汇聚节点 final
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/gate/approve", runID), token, readFixture(t, "approve_yes.json"))
	if st != http.StatusOK {
		t.Fatalf("[B11] approve failed: %d %s", st, string(raw))
	}

	done := pollRunStatus(t, srv, token, runID, "succeeded")
	if done.Outputs["final_report"] != "artifacts/final.md" || done.Outputs["deployed_env"] != "prod" {
		t.Fatalf("[B6] unexpected top outputs: %+v", done.Outputs)
	}
	// 验证重启恢复后已 succeeded 的上游节点未重复执行
	if findStep(t, done, "prep").Attempt != 1 || findStep(t, done, "branch_a").Attempt != 1 {
		t.Fatalf("[B5] upstream succeeded steps should not re-run: %+v", done.Steps)
	}

	// B8: 查询步骤日志与产物清单
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/final/logs", runID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B8] get logs failed: %d %s", st, string(raw))
	}
	var logsEnv apiEnvelope[stepLogsDTO]
	harness.MustDecodeJSON(t, raw, &logsEnv)
	if !strings.Contains(logsEnv.Data.Stdout, "final-ok") || len(logsEnv.Data.Artifacts) != 1 || logsEnv.Data.Artifacts[0] != "artifacts/final.md" {
		t.Fatalf("[B8] unexpected final step logs: %+v", logsEnv.Data)
	}

	// B9: 读取产物文件内容与 Content-Type，并校验路径穿越返回 400
	st, hdr, artBody := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/artifacts/final.md", runID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B9] read artifact failed: %d %s", st, string(artBody))
	}
	if !strings.Contains(hdr.Get("Content-Type"), "text/markdown") {
		t.Fatalf("[B9] expected markdown content-type, got %q", hdr.Get("Content-Type"))
	}
	if !strings.Contains(string(artBody), "env=prod") || !strings.Contains(string(artBody), "prep=prep-v1") {
		t.Fatalf("[B9] unexpected artifact body: %s", string(artBody))
	}

	st, _, travRaw := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/%%2e%%2e/secret.txt", runID), token, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("[B9] expected 400 on path traversal, got %d: %s", st, string(travRaw))
	}

	st, _, missRaw := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/artifacts/no-such-file.md", runID), token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[B9] expected 404 on missing artifact, got %d: %s", st, string(missRaw))
	}

	// E4: 对终态 Run 执行取消或审批返回 409 + 100409
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/cancel", runID), token, nil)
	if st != http.StatusConflict {
		t.Fatalf("[E4] expected 409 cancelling terminal run, got %d: %s", st, string(raw))
	}

	// B11 拒绝分支：再触发一次 Run 并拒绝审批，验证 gate=failed、final=skipped、run=failed
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, readFixture(t, "trigger_prod.json"))
	if st != http.StatusCreated {
		t.Fatalf("trigger second run failed: %d %s", st, string(raw))
	}
	var run2 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run2)
	pollRunStatus(t, srv, token, run2.Data.ID, "waiting_approval")

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/gate/approve", run2.Data.ID), token, readFixture(t, "approve_no.json"))
	if st != http.StatusOK {
		t.Fatalf("[B11] reject failed: %d %s", st, string(raw))
	}
	rejected := pollRunStatus(t, srv, token, run2.Data.ID, "failed")
	if findStep(t, rejected, "gate").Status != "failed" || findStep(t, rejected, "final").Status != "skipped" {
		t.Fatalf("[B6/B11] expected gate=failed & final=skipped, got %+v", rejected.Steps)
	}

	// B13: 统一服务端页码分页查询运行历史列表（page/page_size/total，倒序返回）
	st, _, listAllRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/runs", token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B13] list runs failed: %d %s", st, string(listAllRaw))
	}
	var listAll apiEnvelope[struct {
		Items []struct {
			ID           int64  `json:"id"`
			WorkflowID   int64  `json:"workflow_id"`
			WorkflowKey  string `json:"workflow_key"`
			WorkflowName string `json:"workflow_name"`
			Status       string `json:"status"`
			TriggeredBy  string `json:"triggered_by"`
		} `json:"items"`
		Total    int `json:"total"`
		Page     int `json:"page"`
		PageSize int `json:"page_size"`
	}]
	harness.MustDecodeJSON(t, listAllRaw, &listAll)
	if listAll.Data.Total != 2 || len(listAll.Data.Items) != 2 || listAll.Data.Page != 1 || listAll.Data.PageSize != 20 {
		t.Fatalf("[B13] expected 2 runs with page=1 page_size=20, got %+v", listAll.Data)
	}
	if listAll.Data.Items[0].ID != run2.Data.ID || listAll.Data.Items[1].ID != runID {
		t.Fatalf("[B13] expected newest-first ordering (%d then %d), got %+v", run2.Data.ID, runID, listAll.Data.Items)
	}
	if listAll.Data.Items[0].WorkflowKey == "" || listAll.Data.Items[0].WorkflowName == "" {
		t.Fatalf("[B13] expected workflow metadata populated, got %+v", listAll.Data.Items[0])
	}

	// B13 + E1: 按状态过滤、triggered_by 过滤与非法参数校验
	st, _, failedOnlyRaw := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs?workflow_id=%d&status=failed&triggered_by=release-manager", wf.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B13] filter failed runs got %d: %s", st, string(failedOnlyRaw))
	}
	var failedOnly apiEnvelope[struct {
		Items    []map[string]any `json:"items"`
		Total    int              `json:"total"`
		Page     int              `json:"page"`
		PageSize int              `json:"page_size"`
	}]
	harness.MustDecodeJSON(t, failedOnlyRaw, &failedOnly)
	if failedOnly.Data.Total != 1 {
		t.Fatalf("[B13] expected 1 failed run, got %+v", failedOnly.Data)
	}

	st, _, kwRaw := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs?keyword=%s&page=1&page_size=10", listAll.Data.Items[0].WorkflowKey), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B13] keyword filter runs got %d: %s", st, string(kwRaw))
	}
	var kwResp apiEnvelope[struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}]
	harness.MustDecodeJSON(t, kwRaw, &kwResp)
	if kwResp.Data.Total != 2 || len(kwResp.Data.Items) != 2 {
		t.Fatalf("[B13] expected 2 runs matching workflow_key keyword, got %+v", kwResp.Data)
	}

	for _, badURL := range []string{
		"/api/v1/runs?status=not_a_status",
		"/api/v1/runs?page=0",
		"/api/v1/runs?page_size=101",
		"/api/v1/runs?limit=10",
	} {
		st, _, badFilterRaw := srv.DoJSON(t, http.MethodGet, badURL, token, nil)
		if st != http.StatusBadRequest {
			t.Fatalf("[E1] %s expected 400, got %d: %s", badURL, st, string(badFilterRaw))
		}
	}
}

func TestSpec002_B10_B12_E5_RetryMissingArtifactTimeoutCancelAndOrphanRecovery(t *testing.T) {
	harness.ResetDB(t, "")
	workDir := t.TempDir()
	srv := harness.StartServerWithOptions(t, harness.ServerOptions{WorkDir: workDir})
	token := srv.SignToken(t, "ops")

	// 创建模板
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, readFixture(t, "create_draft.json"))
	if st != http.StatusCreated {
		t.Fatalf("create draft: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	// 1. 重试成功 + 缺失必填产物文件导致失败并跳过下游（B10 / E5 / B8 历史 attempt 查询）
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, readFixture(t, "activate_retry_and_fail.json"))
	if st != http.StatusOK {
		t.Fatalf("activate retry workflow: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger retry workflow: %d %s", st, string(raw))
	}
	var retryRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &retryRun)

	failedRun := pollRunStatus(t, srv, token, retryRun.Data.ID, "failed")
	flaky := findStep(t, failedRun, "flaky")
	if flaky.Status != "succeeded" || flaky.Attempt != 2 {
		t.Fatalf("[B10] expected flaky succeeded on attempt 2, got %+v", flaky)
	}
	if findStep(t, failedRun, "missing_artifact").Status != "failed" || findStep(t, failedRun, "downstream_skipped").Status != "skipped" {
		t.Fatalf("[E5] expected missing_artifact=failed & downstream_skipped=skipped, got %+v", failedRun.Steps)
	}

	// B8: 查询历史 attempt=1 与 attempt=2 日志
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/flaky/logs?revision=1&attempt=1", retryRun.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B8] query attempt 1 logs failed: %d %s", st, string(raw))
	}
	var att1 apiEnvelope[stepLogsDTO]
	harness.MustDecodeJSON(t, raw, &att1)
	if !strings.Contains(att1.Data.Stderr, "first-fail") {
		t.Fatalf("[B8] expected first-fail in attempt 1 stderr, got %+v", att1.Data)
	}

	// 2. 超时终止进程组（E5）
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, readFixture(t, "activate_timeout.json"))
	if st != http.StatusOK {
		t.Fatalf("activate timeout workflow: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger timeout workflow: %d %s", st, string(raw))
	}
	var toRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &toRun)
	toDone := pollRunStatus(t, srv, token, toRun.Data.ID, "failed")
	if findStep(t, toDone, "timeout_step").Status != "failed" {
		t.Fatalf("[E5] expected timeout_step=failed, got %+v", toDone.Steps)
	}

	// 3. 取消运行中的执行实例（B12）
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, readFixture(t, "activate_slow.json"))
	if st != http.StatusOK {
		t.Fatalf("activate slow workflow: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger slow workflow: %d %s", st, string(raw))
	}
	var cancelRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &cancelRun)
	pollRunStatus(t, srv, token, cancelRun.Data.ID, "running")

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/cancel", cancelRun.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B12] cancel run failed: %d %s", st, string(raw))
	}
	var cancelled apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &cancelled)
	if cancelled.Data.Status != "cancelled" || findStep(t, cancelled.Data, "slow").Status != "cancelled" || findStep(t, cancelled.Data, "after").Status != "cancelled" {
		t.Fatalf("[B12] expected cancelled status on run and steps, got %+v", cancelled.Data)
	}

	// 4. 服务重启清理孤儿 running 实例（B5）
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger orphan workflow: %d %s", st, string(raw))
	}
	var orphanRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &orphanRun)
	pollRunStatus(t, srv, token, orphanRun.Data.ID, "running")

	srv.Stop()
	srv = harness.StartServerWithOptions(t, harness.ServerOptions{WorkDir: workDir})

	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", orphanRun.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B5] query orphan run after restart failed: %d %s", st, string(raw))
	}
	var recovered apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &recovered)
	if recovered.Data.Status != "failed" || findStep(t, recovered.Data, "slow").Status != "failed" {
		t.Fatalf("[B5] expected orphan run & slow step marked failed after restart, got %+v", recovered.Data)
	}
}

func TestSpec002_B14_B15_WorkerLongPollAndWorkspaceLock(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "tester")

	// Enroll a dedicated worker
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"b14"}`))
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
		"enroll_token": et.Data.Token,
		"name":         "remote-exec-worker",
		"labels":       []string{"linux"},
		"work_root":    "/tmp/ff-b14-work",
		"runtimes":     []map[string]any{},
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

	// Create & activate workflow bound to this worker with in_place mode
	createWF, _ := json.Marshal(map[string]any{
		"key":            "worker-poll-wf",
		"name":           "Worker Poll Workflow",
		"worker_id":      enrolled.Data.WorkerID,
		"workspace_path": "/tmp/shared-repo-b15",
		"workspace_mode": "in_place",
		"definition":     map[string]any{},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, createWF)
	if st != http.StatusCreated {
		t.Fatalf("create workflow: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	activateWF, _ := json.Marshal(map[string]any{
		"name":           "Worker Poll Workflow",
		"status":         "active",
		"worker_id":      enrolled.Data.WorkerID,
		"workspace_path": "/tmp/shared-repo-b15",
		"workspace_mode": "in_place",
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{
					"key":  "remote_cmd",
					"name": "Remote Command",
					"type": "command",
					"with": map[string]any{"cmd": "echo hello-from-remote"},
				},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, activateWF)
	if st != http.StatusOK {
		t.Fatalf("activate workflow: %d %s", st, string(raw))
	}

	// Trigger Run #1
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger run 1: %d %s", st, string(raw))
	}
	var run1 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run1)

	// B15: Trigger concurrent Run #2 on same (worker_id, workspace_path) in_place -> 409 Conflict
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusConflict {
		t.Fatalf("[B15] concurrent in_place run expected 409, got %d body=%s", st, string(raw))
	}

	// B14: Worker polls for assigned task
	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("[B14] worker poll expected 200, got %d body=%s", st, string(raw))
	}
	var pollResp struct {
		Data struct {
			Task *struct {
				ID            int64  `json:"id"`
				RunID         int64  `json:"run_id"`
				StepKey       string `json:"step_key"`
				Type          string `json:"type"`
				LeaseID       string `json:"lease_id"`
				WorkspacePath string `json:"workspace_path"`
				WorkspaceMode string `json:"workspace_mode"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &pollResp)
	if pollResp.Data.Task == nil || pollResp.Data.Task.RunID != run1.Data.ID || pollResp.Data.Task.StepKey != "remote_cmd" {
		t.Fatalf("[B14] expected task for run %d remote_cmd, got %s", run1.Data.ID, string(raw))
	}
	taskID := pollResp.Data.Task.ID
	leaseID := pollResp.Data.Task.LeaseID

	// B14: Worker streams logs
	logsPath := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/logs", enrolled.Data.WorkerID, taskID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, logsPath, enrolled.Data.WorkerToken, []byte(`{"stdout":"hello-from-remote\n","stderr":""}`))
	if st != http.StatusOK {
		t.Fatalf("[B14] upload logs expected 200, got %d body=%s", st, string(raw))
	}

	// B14: Worker checks task status
	statusPath := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/status", enrolled.Data.WorkerID, taskID)
	st, _, raw = srv.DoJSON(t, http.MethodGet, statusPath, enrolled.Data.WorkerToken, nil)
	if st != http.StatusOK {
		t.Fatalf("[B14] task status expected 200, got %d body=%s", st, string(raw))
	}

	// B14: Worker reports task completion
	completePath := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, taskID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, completePath, enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0}`, leaseID)))
	if st != http.StatusOK {
		t.Fatalf("[B14] complete task expected 200, got %d body=%s", st, string(raw))
	}

	// Verify Run #1 reaches succeeded and logs are readable
	done := pollRunStatus(t, srv, token, run1.Data.ID, "succeeded")
	if findStep(t, done, "remote_cmd").Status != "succeeded" {
		t.Fatalf("[B14] expected remote_cmd succeeded, got %+v", done.Steps)
	}
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/remote_cmd/logs", run1.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), "hello-from-remote") {
		t.Fatalf("[B14] expected streamed stdout in step logs, got %d %s", st, string(raw))
	}
}

// TestSpec002_B15_R06_ConcurrentInPlaceBarrier 验证多并发起跑及路径别名下，同一 (worker_id, workspace_path) 仅允许 1 个 in_place Run（R06）。
func TestSpec002_B15_R06_ConcurrentInPlaceBarrier(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"r06"}`))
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
		"enroll_token": et.Data.Token,
		"name":         "r06-worker",
		"work_root":    "/tmp/ff-r06-work",
		"runtimes":     []map[string]any{},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll: %d %s", st, string(raw))
	}
	var enrolled struct {
		Data struct {
			WorkerID int64 `json:"worker_id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &enrolled)

	sharedDir := t.TempDir()
	wfIDs := make([]int64, 2)
	// Workflow 1 uses clean path; Workflow 2 uses trailing slash alias pointing to the exact same dir
	paths := []string{sharedDir, sharedDir + "/."}
	for i := 0; i < 2; i++ {
		body, _ := json.Marshal(map[string]any{
			"name":           fmt.Sprintf("R06 WF %d", i+1),
			"worker_id":      enrolled.Data.WorkerID,
			"workspace_path": paths[i],
			"workspace_mode": "in_place",
			"definition":     map[string]any{},
		})
		st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, body)
		if st != http.StatusCreated {
			t.Fatalf("create wf %d: %d %s", i, st, string(raw))
		}
		var wf apiEnvelope[workflowDTO]
		harness.MustDecodeJSON(t, raw, &wf)
		wfIDs[i] = wf.Data.ID

		actBody, _ := json.Marshal(map[string]any{
			"name":           fmt.Sprintf("R06 WF %d", i+1),
			"status":         "active",
			"worker_id":      enrolled.Data.WorkerID,
			"workspace_path": paths[i],
			"workspace_mode": "in_place",
			"definition": map[string]any{
				"schema_version": "v1",
				"steps": []map[string]any{
					{"key": "cmd1", "name": "Cmd", "type": "command", "with": map[string]any{"cmd": "echo r06"}},
				},
			},
		})
		st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actBody)
		if st != http.StatusOK {
			t.Fatalf("activate wf %d: %d %s", i, st, string(raw))
		}
	}

	const concurrency = 10
	start := make(chan struct{})
	var wg sync.WaitGroup
	var ok201, conflict409, other atomic.Int32
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		wfID := wfIDs[i%2]
		go func() {
			defer wg.Done()
			<-start
			code, _, _ := srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wfID), token, []byte(`{}`))
			switch code {
			case http.StatusCreated:
				ok201.Add(1)
			case http.StatusConflict:
				conflict409.Add(1)
			default:
				other.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if ok201.Load() != 1 || conflict409.Load() != concurrency-1 || other.Load() != 0 {
		t.Fatalf("[B15/R06] expected strictly 1x201 and %dx409, got 201=%d 409=%d other=%d",
			concurrency-1, ok201.Load(), conflict409.Load(), other.Load())
	}
}

// TestSpec002_B5_B14_R04_OrphanTaskNotClaimedAfterCrash 验证异常崩溃重启后，已失败 Run 的遗留 Worker 任务不可被领取（R04）。
func TestSpec002_B5_B14_R04_OrphanTaskNotClaimedAfterCrash(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"r04"}`))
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
		"enroll_token": et.Data.Token,
		"name":         "r04-worker",
		"work_root":    "/tmp/ff-r04-work",
		"runtimes":     []map[string]any{},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll: %d %s", st, string(raw))
	}
	var enrolled struct {
		Data struct {
			WorkerID    int64  `json:"worker_id"`
			WorkerToken string `json:"worker_token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &enrolled)

	createWF, _ := json.Marshal(map[string]any{
		"name":      "R04 Crash WF",
		"worker_id": enrolled.Data.WorkerID,
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{"key": "remote_cmd", "name": "Remote", "type": "command", "with": map[string]any{"cmd": "echo should-not-run"}},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, createWF)
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	actWF, _ := json.Marshal(map[string]any{
		"name":      "R04 Crash WF",
		"status":    "active",
		"worker_id": enrolled.Data.WorkerID,
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{"key": "remote_cmd", "name": "Remote", "type": "command", "with": map[string]any{"cmd": "echo should-not-run"}},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actWF)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("create run: %d %s", st, string(raw))
	}
	var run1 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run1)

	// Wait briefly until run enters running and task is queued, then SIGKILL server ungracefully
	pollRunStatus(t, srv, token, run1.Data.ID, "running")
	time.Sleep(150 * time.Millisecond)
	srv.Kill()

	// Restart server -> startup recovery must fail run AND cancel orphan queued worker_tasks atomically
	srv2 := harness.StartServer(t, "")
	token2 := srv2.SignToken(t, "admin")

	st, _, raw = srv2.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", run1.Data.ID), token2, nil)
	if st != http.StatusOK {
		t.Fatalf("get run after restart: %d %s", st, string(raw))
	}
	var runAfter apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &runAfter)
	if runAfter.Data.Status != "failed" {
		t.Fatalf("[B5/R04] expected run failed after crash recovery, got %s", runAfter.Data.Status)
	}

	// Worker polls -> MUST receive task=null (no orphan task claimed!)
	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	st, _, raw = srv2.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":1}`))
	if st != http.StatusOK {
		t.Fatalf("[B14/R04] poll expected 200, got %d body=%s", st, string(raw))
	}
	var pollAfter struct {
		Data struct {
			Task *struct {
				ID int64 `json:"id"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &pollAfter)
	if pollAfter.Data.Task != nil {
		t.Fatalf("[B14/R04] expected task=null (no orphan task claimed), got task %+v", pollAfter.Data.Task)
	}
}

// TestSpec002_B14_R05_WorkerDeleteAndRevokeGuardrails 验证被引用节点禁止删除、吊销后拒绝触发新 Run 且取消排队任务（R05）。
func TestSpec002_B14_R05_WorkerDeleteAndRevokeGuardrails(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"r05"}`))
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
		"enroll_token": et.Data.Token,
		"name":         "r05-worker",
		"work_root":    "/tmp/ff-r05-work",
		"runtimes":     []map[string]any{},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll: %d %s", st, string(raw))
	}
	var enrolled struct {
		Data struct {
			WorkerID int64 `json:"worker_id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &enrolled)

	createWF, _ := json.Marshal(map[string]any{
		"name":      "R05 Remote Cmd WF",
		"worker_id": enrolled.Data.WorkerID,
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{"key": "remote_cmd", "name": "Remote", "type": "command", "with": map[string]any{"cmd": "echo must-not-run-on-server"}},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, createWF)
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)
	actWF, _ := json.Marshal(map[string]any{
		"name":      "R05 Remote Cmd WF",
		"status":    "active",
		"worker_id": enrolled.Data.WorkerID,
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{"key": "remote_cmd", "name": "Remote", "type": "command", "with": map[string]any{"cmd": "echo must-not-run-on-server"}},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, actWF)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	// Deleting a worker still referenced by a workflow must return 409 Conflict (never silently fall back to server shell!)
	workerPath := fmt.Sprintf("/api/v1/workers/%d", enrolled.Data.WorkerID)
	st, _, raw = srv.DoJSON(t, http.MethodDelete, workerPath, token, nil)
	if st != http.StatusConflict {
		t.Fatalf("[R05] delete referenced worker expected 409, got %d body=%s", st, string(raw))
	}

	// Start a Run, then revoke the bound worker -> queued task is cancelled & Run transitions to failed (never hangs)
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger run: %d %s", st, string(raw))
	}
	var run1 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run1)
	pollRunStatus(t, srv, token, run1.Data.ID, "running")

	st, _, raw = srv.DoJSON(t, http.MethodPost, workerPath+"/revoke", token, nil)
	if st != http.StatusOK {
		t.Fatalf("revoke worker: %d %s", st, string(raw))
	}
	pollRunStatus(t, srv, token, run1.Data.ID, "failed")

	// Triggering a new Run against a revoked worker must return 400
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusBadRequest {
		t.Fatalf("[R05] trigger run on revoked worker expected 400, got %d body=%s", st, string(raw))
	}
}

// TestSpec002_B8_B10_R11_MultiRetryAndStandaloneAttemptQuery 验证多次重试 attempt 编号连续无跳号且单传 attempt 生效（R11）。
func TestSpec002_B8_B10_R11_MultiRetryAndStandaloneAttemptQuery(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	counterFile := filepath.Join(t.TempDir(), "retry.cnt")
	cmdScript := fmt.Sprintf(`n=$(cat %s 2>/dev/null || echo 0); n=$((n+1)); echo $n > %s; echo "try-$n"; if [ $n -lt 3 ]; then exit 1; fi; echo "ok-3"`, counterFile, counterFile)

	wfBody, _ := json.Marshal(map[string]any{
		"name": "R11 Multi Retry WF",
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{
					"key":   "flaky",
					"name":  "Flaky Step",
					"type":  "command",
					"retry": map[string]any{"limit": 2, "interval_sec": 0},
					"with":  map[string]any{"cmd": cmdScript},
				},
			},
		},
	})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wfBody)
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	actBody, _ := json.Marshal(map[string]any{
		"name":   "R11 Multi Retry WF",
		"status": "active",
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{
					"key":   "flaky",
					"name":  "Flaky Step",
					"type":  "command",
					"retry": map[string]any{"limit": 2, "interval_sec": 0},
					"with":  map[string]any{"cmd": cmdScript},
				},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("create run: %d %s", st, string(raw))
	}
	var run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run)

	done := pollRunStatus(t, srv, token, run.Data.ID, "succeeded")
	flaky := findStep(t, done, "flaky")
	if flaky.Attempt != 3 {
		t.Fatalf("[R11] expected final attempt=3 (no gap to 4), got %d", flaky.Attempt)
	}

	// Query standalone ?attempt=1, ?attempt=2, ?attempt=3 without revision -> all must return 200 with exact stdout!
	for _, wantAttempt := range []int{1, 2, 3} {
		st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/flaky/logs?attempt=%d", run.Data.ID, wantAttempt), token, nil)
		if st != http.StatusOK {
			t.Fatalf("[R11] standalone ?attempt=%d expected 200, got %d body=%s", wantAttempt, st, string(raw))
		}
		wantText := fmt.Sprintf("try-%d", wantAttempt)
		if !strings.Contains(string(raw), wantText) {
			t.Fatalf("[R11] ?attempt=%d expected stdout containing %q, got %s", wantAttempt, wantText, string(raw))
		}
	}
}

// TestSpec002_B3_B11_R12_ApprovalOutputAlias 验证审批节点自定义输出别名并正确渲染到顶层 Run outputs（R12）。
func TestSpec002_B3_B11_R12_ApprovalOutputAlias(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	def := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{
				"key":  "gate",
				"name": "Approval Gate",
				"type": "approval",
				"with": map[string]any{"message": "please approve"},
				"outputs": map[string]any{
					"accepted": map[string]any{"from": "json", "path": "$.approved"},
				},
			},
		},
		"outputs": map[string]any{
			"verdict": "${steps.gate.outputs.accepted}",
		},
	}
	wfBody, _ := json.Marshal(map[string]any{"name": "R12 Alias WF", "definition": def})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wfBody)
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	actBody, _ := json.Marshal(map[string]any{"name": "R12 Alias WF", "status": "active", "definition": def})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("create run: %d %s", st, string(raw))
	}
	var run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run)

	pollRunStatus(t, srv, token, run.Data.ID, "waiting_approval")
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/steps/gate/approve", run.Data.ID), token, []byte(`{"approved":true,"comment":"ship"}`))
	if st != http.StatusOK {
		t.Fatalf("approve: %d %s", st, string(raw))
	}
	done := pollRunStatus(t, srv, token, run.Data.ID, "succeeded")
	if got := fmt.Sprint(done.Outputs["verdict"]); got != "true" {
		t.Fatalf("[R12] expected top output verdict='true', got %q (outputs=%+v)", got, done.Outputs)
	}
}

// TestSpec002_B14_R10_R17_NonZeroExitCancelledAndLateLogsRejected 验证非零退出码、取消任务绝不标记成功，且终态后迟到日志被拒绝（R10/R17）。
func TestSpec002_B14_R10_R17_NonZeroExitCancelledAndLateLogsRejected(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"r10"}`))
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
		"enroll_token": et.Data.Token,
		"name":         "r10-worker",
		"work_root":    "/tmp/ff-r10-work",
		"runtimes":     []map[string]any{},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll: %d %s", st, string(raw))
	}
	var enrolled struct {
		Data struct {
			WorkerID    int64  `json:"worker_id"`
			WorkerToken string `json:"worker_token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &enrolled)

	def := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{"key": "cmd1", "name": "Cmd", "type": "command", "with": map[string]any{"cmd": "echo test"}},
		},
	}
	wfBody, _ := json.Marshal(map[string]any{"name": "R10 WF", "worker_id": enrolled.Data.WorkerID, "definition": def})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wfBody)
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	actBody, _ := json.Marshal(map[string]any{"name": "R10 WF", "status": "active", "worker_id": enrolled.Data.WorkerID, "definition": def})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	// Case 1: Worker reports succeeded with non-zero exit_code=5 -> Run MUST fail, AND late logs MUST return 409!
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("run1: %d %s", st, string(raw))
	}
	var run1 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run1)

	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll1: %d %s", st, string(raw))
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
	task1 := p1.Data.Task.ID

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, task1), enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":5,"stdout":"first"}`, p1.Data.Task.LeaseID)))
	if st != http.StatusOK {
		t.Fatalf("complete1: %d %s", st, string(raw))
	}
	pollRunStatus(t, srv, token, run1.Data.ID, "failed")

	// R17: Late log upload on terminal task must return 409 and preserve original stdout="first" & exit_code=5
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/logs", enrolled.Data.WorkerID, task1), enrolled.Data.WorkerToken, []byte(`{"stdout":"late","stderr":""}`))
	if st != http.StatusConflict {
		t.Fatalf("[R17] late log upload expected 409, got %d body=%s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/cmd1/logs", run1.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"stdout":"first"`) || strings.Contains(string(raw), "late") {
		t.Fatalf("[R17] expected final stdout='first' preserved, got %d %s", st, string(raw))
	}

	// Case 2: Worker reports cancelled -> Run MUST be cancelled (NOT succeeded)
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("run2: %d %s", st, string(raw))
	}
	var run2 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run2)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll2: %d %s", st, string(raw))
	}
	var p2 struct {
		Data struct {
			Task *struct {
				ID      int64  `json:"id"`
				LeaseID string `json:"lease_id"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &p2)
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, p2.Data.Task.ID), enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"cancelled","lease_id":%q}`, p2.Data.Task.LeaseID)))
	if st != http.StatusOK {
		t.Fatalf("complete2: %d %s", st, string(raw))
	}
	pollRunStatus(t, srv, token, run2.Data.ID, "cancelled")
}

func TestSpec002_B14_F04_CompleteWorkerTaskAtomicityIdempotencyAndLogs(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	// Enroll remote worker
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"name":"f04-worker"}`))
	if st != http.StatusCreated {
		t.Fatalf("enroll token: %d %s", st, string(raw))
	}
	var et struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &et)
	regBody, _ := json.Marshal(map[string]any{"enroll_token": et.Data.Token, "name": "f04-worker", "work_root": "/tmp/ff-f04-work", "runtimes": []map[string]any{}})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", regBody)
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

	def := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{
				"key":  "build",
				"name": "Build",
				"type": "command",
				"with": map[string]any{"cmd": "echo build"},
				"outputs": map[string]any{
					"artifact": map[string]any{"from": "file", "path": "out/result.txt"},
				},
			},
		},
	}
	wfBody, _ := json.Marshal(map[string]any{
		"name":           "F04 Worker Complete WF",
		"worker_id":      enrolled.Data.WorkerID,
		"workspace_path": t.TempDir(),
		"workspace_mode": "isolated_copy",
		"definition":     def,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wfBody)
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	actBody, _ := json.Marshal(map[string]any{
		"name":           "F04 Worker Complete WF",
		"status":         "active",
		"worker_id":      enrolled.Data.WorkerID,
		"workspace_path": t.TempDir(),
		"workspace_mode": "isolated_copy",
		"definition":     def,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("create run: %d %s", st, string(raw))
	}
	var run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run)

	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll: %d %s", st, string(raw))
	}
	var p struct {
		Data struct {
			Task *struct {
				ID      int64  `json:"id"`
				LeaseID string `json:"lease_id"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &p)
	if p.Data.Task == nil {
		t.Fatalf("expected polled task, got nil")
	}
	taskID := p.Data.Task.ID
	taskLease := p.Data.Task.LeaseID

	// 1. Stream logs first
	logsPath := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/logs", enrolled.Data.WorkerID, taskID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, logsPath, enrolled.Data.WorkerToken, []byte(`{"stdout":"streamed-build-log\n","stderr":""}`))
	if st != http.StatusOK {
		t.Fatalf("upload logs: %d %s", st, string(raw))
	}

	// 2. Complete with invalid artifact path -> must return 400 AND leave task status as "running" (retryable!)
	compPath := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, taskID)
	badPayload := []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0,"artifacts":[{"path":"../evil.txt","content":"pwn"}]}`, taskLease))
	st, _, raw = srv.DoJSON(t, http.MethodPost, compPath, enrolled.Data.WorkerToken, badPayload)
	if st != http.StatusBadRequest {
		t.Fatalf("[F04] invalid artifact path expected 400, got %d body=%s", st, string(raw))
	}
	statusPath := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/status", enrolled.Data.WorkerID, taskID)
	st, _, raw = srv.DoJSON(t, http.MethodGet, statusPath, enrolled.Data.WorkerToken, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"status":"running"`) {
		t.Fatalf("[F04] task must remain running after artifact validation error, got %d %s", st, string(raw))
	}

	// 3. Retry with valid artifact and empty stdout (must merge previously streamed stdout!)
	goodPayload := []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0,"stdout":"","artifacts":[{"path":"out/result.txt","content":"build-ok-f04"}]}`, taskLease))
	st, _, raw = srv.DoJSON(t, http.MethodPost, compPath, enrolled.Data.WorkerToken, goodPayload)
	if st != http.StatusOK {
		t.Fatalf("[F04] valid complete retry expected 200, got %d body=%s", st, string(raw))
	}

	// 4. Idempotent duplicate completion with same status -> 200; conflicting status -> 409
	st, _, raw = srv.DoJSON(t, http.MethodPost, compPath, enrolled.Data.WorkerToken, goodPayload)
	if st != http.StatusOK {
		t.Fatalf("[F04] idempotent duplicate complete expected 200, got %d body=%s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, compPath, enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"failed","lease_id":%q}`, taskLease)))
	if st != http.StatusConflict {
		t.Fatalf("[F04] conflicting terminal status expected 409, got %d body=%s", st, string(raw))
	}

	// 5. Run succeeds with streamed log and artifact readable
	pollRunStatus(t, srv, token, run.Data.ID, "succeeded")
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/build/logs", run.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), "streamed-build-log") {
		t.Fatalf("[F04] expected merged streamed log, got %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/out/result.txt", run.Data.ID), token, nil)
	if st != http.StatusOK || string(raw) != "build-ok-f04" {
		t.Fatalf("[F04] expected readable artifact, got %d %q", st, string(raw))
	}
}

func TestSpec002_B6_B14_F08_F10_CancelledDownstreamSkippedAndIsolatedRetries(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	// Enroll remote worker
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"f08-f10"}`))
	if st != http.StatusCreated {
		t.Fatalf("enroll token: %d %s", st, string(raw))
	}
	var et struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &et)
	regBody, _ := json.Marshal(map[string]any{"enroll_token": et.Data.Token, "name": "f08-worker", "work_root": "/tmp/ff-f08-work", "runtimes": []map[string]any{}})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", regBody)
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

	// Part 1 (F10): 2-step DAG where step1 reports cancelled -> step2 MUST become skipped (NOT pending)
	cancelDef := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{"key": "step1", "name": "Step 1", "type": "command", "with": map[string]any{"cmd": "echo 1"}},
			{"key": "step2", "name": "Step 2", "type": "command", "depends_on": []string{"step1"}, "with": map[string]any{"cmd": "echo 2"}},
		},
	}
	wf1Body, _ := json.Marshal(map[string]any{
		"name": "F10 Cancelled Downstream WF", "worker_id": enrolled.Data.WorkerID, "definition": cancelDef,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wf1Body)
	if st != http.StatusCreated {
		t.Fatalf("create wf1: %d %s", st, string(raw))
	}
	var wf1 apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf1)
	act1Body, _ := json.Marshal(map[string]any{
		"name": "F10 Cancelled Downstream WF", "status": "active", "worker_id": enrolled.Data.WorkerID, "definition": cancelDef,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf1.Data.ID), token, act1Body)
	if st != http.StatusOK {
		t.Fatalf("activate wf1: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf1.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("run1: %d %s", st, string(raw))
	}
	var run1 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run1)

	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll1: %d %s", st, string(raw))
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
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, p1.Data.Task.ID), enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"cancelled","lease_id":%q}`, p1.Data.Task.LeaseID)))
	if st != http.StatusOK {
		t.Fatalf("complete cancelled: %d %s", st, string(raw))
	}
	done1 := pollRunStatus(t, srv, token, run1.Data.ID, "cancelled")
	if step2 := findStep(t, done1, "step2"); step2.Status != "skipped" {
		t.Fatalf("[F10] expected downstream step2 status='skipped' after upstream cancelled, got %+v", step2)
	}

	// Part 2 (F08): Remote isolated_copy harness without agent_ref dispatches to worker with fallback_clis,
	// preserves attempt=1 vs attempt=2 logs independently, and ReadArtifact does NOT fall back to stale source repo file.
	srcRepo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(srcRepo, "artifacts"), 0o750); err != nil {
		t.Fatalf("mkdir src artifacts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcRepo, "artifacts", "stale.txt"), []byte("stale-from-source-repo"), 0o600); err != nil {
		t.Fatalf("write stale: %v", err)
	}
	harnessDef := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{
				"key":   "code_step",
				"name":  "Remote Harness Without AgentRef",
				"type":  "harness",
				"retry": map[string]any{"limit": 1, "interval_sec": 0},
				"with": map[string]any{
					"provider": "claude",
					"fallback": []map[string]any{{"provider": "codex"}},
					"prompt":   "implement feature",
				},
			},
		},
	}
	wf2Body, _ := json.Marshal(map[string]any{
		"name": "F08 Harness Retry WF", "worker_id": enrolled.Data.WorkerID, "workspace_path": srcRepo, "workspace_mode": "isolated_copy", "definition": harnessDef,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wf2Body)
	if st != http.StatusCreated {
		t.Fatalf("create wf2: %d %s", st, string(raw))
	}
	var wf2 apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf2)
	act2Body, _ := json.Marshal(map[string]any{
		"name": "F08 Harness Retry WF", "status": "active", "worker_id": enrolled.Data.WorkerID, "workspace_path": srcRepo, "workspace_mode": "isolated_copy", "definition": harnessDef,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf2.Data.ID), token, act2Body)
	if st != http.StatusOK {
		t.Fatalf("activate wf2: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf2.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("run2: %d %s", st, string(raw))
	}
	var run2 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run2)

	// Attempt 1: polls harness task (with fallback_clis: ["codex"]), uploads attempt-1 log, fails
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll attempt 1: %d %s", st, string(raw))
	}
	var hp1 struct {
		Data struct {
			Task *struct {
				ID           int64    `json:"id"`
				LeaseID      string   `json:"lease_id"`
				FallbackCLIs []string `json:"fallback_clis"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &hp1)
	if hp1.Data.Task == nil || len(hp1.Data.Task.FallbackCLIs) != 1 || hp1.Data.Task.FallbackCLIs[0] != "codex" {
		t.Fatalf("[F08] expected worker harness task with fallback_clis=[codex], got %s", string(raw))
	}
	_, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/logs", enrolled.Data.WorkerID, hp1.Data.Task.ID), enrolled.Data.WorkerToken, []byte(`{"stdout":"attempt-1-stream\n"}`))
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, hp1.Data.Task.ID), enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"failed","lease_id":%q,"exit_code":1,"error_message":"transient"}`, hp1.Data.Task.LeaseID)))
	if st != http.StatusOK {
		t.Fatalf("complete attempt 1: %d %s", st, string(raw))
	}

	// Attempt 2: polls retry task, uploads attempt-2 log, succeeds
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll attempt 2: %d %s", st, string(raw))
	}
	var hp2 struct {
		Data struct {
			Task *struct {
				ID      int64  `json:"id"`
				LeaseID string `json:"lease_id"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &hp2)
	if hp2.Data.Task == nil {
		t.Fatalf("[F08] expected retry task attempt 2, got nil")
	}
	_, _, _ = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/logs", enrolled.Data.WorkerID, hp2.Data.Task.ID), enrolled.Data.WorkerToken, []byte(`{"stdout":"attempt-2-stream\n"}`))
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, hp2.Data.Task.ID), enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0,"changed_files":["a.go"]}`, hp2.Data.Task.LeaseID)))
	if st != http.StatusOK {
		t.Fatalf("complete attempt 2: %d %s", st, string(raw))
	}

	pollRunStatus(t, srv, token, run2.Data.ID, "succeeded")

	// Verify attempt=1 and attempt=2 logs are strictly isolated (no overwrite!)
	st, _, raw1 := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/code_step/logs?attempt=1", run2.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(raw1), "attempt-1-stream") || strings.Contains(string(raw1), "attempt-2-stream") {
		t.Fatalf("[F08] expected isolated attempt=1 logs, got %d %s", st, string(raw1))
	}
	st, _, raw2 := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/steps/code_step/logs?attempt=2", run2.Data.ID), token, nil)
	if st != http.StatusOK || !strings.Contains(string(raw2), "attempt-2-stream") || strings.Contains(string(raw2), "attempt-1-stream") {
		t.Fatalf("[F08] expected isolated attempt=2 logs, got %d %s", st, string(raw2))
	}

	// Verify ReadArtifact does NOT fall back to stale.txt sitting in source repo for isolated_copy Worker Run!
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/artifacts/stale.txt", run2.Data.ID), token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[F08] isolated_copy ReadArtifact must not fall back to source repo file, expected 404 got %d %q", st, string(raw))
	}
}

func TestSpec002_B12_B14_R49_R52_R53_R54_HardeningSuite(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	// 1. R54: 8 concurrent cancels on a waiting_approval run -> 1x200, 7x409, ZERO 500s!
	appDef := map[string]any{
		"schema_version": "v1",
		"steps":          []map[string]any{{"key": "gate", "name": "Gate", "type": "approval", "with": map[string]any{}}},
	}
	wfAppBody, _ := json.Marshal(map[string]any{"name": "R54 Cancel Race WF", "definition": appDef})
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wfAppBody)
	if st != http.StatusCreated {
		t.Fatalf("create app wf: %d %s", st, string(raw))
	}
	var wfApp apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wfApp)
	actAppBody, _ := json.Marshal(map[string]any{"name": "R54 Cancel Race WF", "status": "active", "definition": appDef})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wfApp.Data.ID), token, actAppBody)
	if st != http.StatusOK {
		t.Fatalf("activate app wf: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wfApp.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger app run: %d %s", st, string(raw))
	}
	var appRun apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &appRun)
	pollRunStatus(t, srv, token, appRun.Data.ID, "waiting_approval")

	var ok200, conflict409, err500 atomic.Int32
	var wg sync.WaitGroup
	barrier := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-barrier
			code, _, _ := srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/cancel", appRun.Data.ID), token, nil)
			switch code {
			case http.StatusOK:
				ok200.Add(1)
			case http.StatusConflict:
				conflict409.Add(1)
			default:
				err500.Add(1)
			}
		}()
	}
	close(barrier)
	wg.Wait()
	if ok200.Load() != 1 || conflict409.Load() != 7 || err500.Load() != 0 {
		t.Fatalf("[R54] expected 1x200 7x409 0xother on concurrent cancel, got 200=%d 409=%d other=%d", ok200.Load(), conflict409.Load(), err500.Load())
	}

	// Enroll remote worker for R49 + R52 + R53
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"r52"}`))
	if st != http.StatusCreated {
		t.Fatalf("enroll token: %d %s", st, string(raw))
	}
	var et struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &et)
	regBody, _ := json.Marshal(map[string]any{"enroll_token": et.Data.Token, "name": "r52-worker", "work_root": "/tmp/ff-r52-work", "runtimes": []map[string]any{}})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", regBody)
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

	// 2. R49: Remote worker workspace_path with local Server symlink MUST NOT be rewritten to Server symlink target
	realTarget := t.TempDir()
	symParent := t.TempDir()
	remoteAliasPath := filepath.Join(symParent, "remote-link")
	if err := os.Symlink(realTarget, remoteAliasPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// 3. R52 & R53: Retryable command requiring out/res.txt
	cmdDef := map[string]any{
		"schema_version": "v1",
		"steps": []map[string]any{
			{
				"key":   "gen",
				"name":  "Generate",
				"type":  "command",
				"retry": map[string]any{"limit": 1, "interval_sec": 0},
				"with":  map[string]any{"cmd": "echo gen"},
				"outputs": map[string]any{
					"res": map[string]any{"from": "file", "path": "out/res.txt"},
				},
			},
		},
	}
	wfBody, _ := json.Marshal(map[string]any{
		"name": "R49 R52 R53 WF", "worker_id": enrolled.Data.WorkerID, "workspace_path": remoteAliasPath, "workspace_mode": "isolated_copy", "definition": cmdDef,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, wfBody)
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	actBody, _ := json.Marshal(map[string]any{
		"name": "R49 R52 R53 WF", "status": "active", "worker_id": enrolled.Data.WorkerID, "workspace_path": remoteAliasPath, "workspace_mode": "isolated_copy", "definition": cmdDef,
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID), token, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/workflows/%d/runs", wf.Data.ID), token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger run: %d %s", st, string(raw))
	}
	var run apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run)

	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll attempt 1: %d %s", st, string(raw))
	}
	var p1 struct {
		Data struct {
			Task *struct {
				ID            int64  `json:"id"`
				LeaseID       string `json:"lease_id"`
				WorkspacePath string `json:"workspace_path"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &p1)
	if p1.Data.Task == nil {
		t.Fatalf("expected task 1, got nil")
	}
	if p1.Data.Task.WorkspacePath != remoteAliasPath {
		t.Fatalf("[R49] remote workspace_path was rewritten by Server symlink: got %q want %q", p1.Data.Task.WorkspacePath, remoteAliasPath)
	}

	comp1Path := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, p1.Data.Task.ID)
	// R10: Empty status must be rejected with 400 (NOT defaulted to succeeded!)
	st, _, raw = srv.DoJSON(t, http.MethodPost, comp1Path, enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"","lease_id":%q}`, p1.Data.Task.LeaseID)))
	if st != http.StatusBadRequest {
		t.Fatalf("[R10] empty completion status expected 400, got %d body=%s", st, string(raw))
	}

	// R52: Conflicting artifact tree ("doc" + "doc/child") must return 400 and leave NO partial "doc" file!
	st, _, raw = srv.DoJSON(t, http.MethodPost, comp1Path, enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0,"artifacts":[{"path":"doc","content":"partial"},{"path":"doc/child","content":"conflict"}]}`, p1.Data.Task.LeaseID)))
	if st != http.StatusBadRequest {
		t.Fatalf("[R52] conflicting artifact tree expected 400, got %d body=%s", st, string(raw))
	}
	st, _, _ = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/doc", run.Data.ID), token, nil)
	if st != http.StatusNotFound {
		t.Fatalf("[R52] failed artifact upload left partial 'doc' readable (status=%d)", st)
	}

	// R53: Attempt 1 reports failed WITH out/res.txt -> must NOT publish stale file!
	st, _, raw = srv.DoJSON(t, http.MethodPost, comp1Path, enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"failed","lease_id":%q,"exit_code":1,"error_message":"boom","artifacts":[{"path":"out/res.txt","content":"from-failed-attempt"}]}`, p1.Data.Task.LeaseID)))
	if st != http.StatusOK {
		t.Fatalf("complete attempt 1 failed: %d %s", st, string(raw))
	}
	// R52: Conflicting payload on same terminal status must return 409!
	st, _, raw = srv.DoJSON(t, http.MethodPost, comp1Path, enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"failed","lease_id":%q,"exit_code":2,"error_message":"different"}`, p1.Data.Task.LeaseID)))
	if st != http.StatusConflict {
		t.Fatalf("[R52] duplicate complete with different payload expected 409, got %d body=%s", st, string(raw))
	}

	// Attempt 2 reports succeeded WITHOUT out/res.txt -> Run MUST FAIL (must NOT reuse failed attempt 1's file!)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll attempt 2: %d %s", st, string(raw))
	}
	var p2 struct {
		Data struct {
			Task *struct {
				ID      int64  `json:"id"`
				LeaseID string `json:"lease_id"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &p2)
	if p2.Data.Task == nil {
		t.Fatalf("expected retry task 2, got nil")
	}
	comp2Path := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, p2.Data.Task.ID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, comp2Path, enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0}`, p2.Data.Task.LeaseID)))
	if st != http.StatusOK {
		t.Fatalf("complete attempt 2: %d %s", st, string(raw))
	}

	pollRunStatus(t, srv, token, run.Data.ID, "failed")
}

// TestSpec002_B4_B13_F15_R38_TriggerExpectedVersionAndOptionalListLimit 验证触发 Run 的 expected_version 冲突保护（R38）与列表可选 limit（F15）。
func TestSpec002_B4_B13_F15_R38_TriggerExpectedVersionAndOptionalListLimit(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(`{"name":"Trigger Lock WF","definition":{}}`))
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	actBody := []byte(`{"name":"Trigger Lock WF","status":"active","definition":{"schema_version":"v1","steps":[{"key":"echo_ok","name":"Echo","type":"command","with":{"cmd":"echo ok"}}]}}`)
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, actBody)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}

	// Workflow is now v2; triggering with stale expected_version=1 MUST return 409 Conflict
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"expected_version":1}`))
	if st != http.StatusConflict {
		t.Fatalf("[R38] stale trigger expected_version=1 expected 409, got %d body=%s", st, string(raw))
	}
	var cEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, raw, &cEnv)
	if cEnv.Code != 100409 {
		t.Fatalf("[R38] expected code 100409, got %d", cEnv.Code)
	}

	// Triggering with matching expected_version=2 succeeds (Run #1) and omitting it also succeeds (Run #2)
	var run1, run2 apiEnvelope[runDTO]
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{"expected_version":2}`))
	if st != http.StatusCreated {
		t.Fatalf("[R38] matching expected_version=2 expected 201, got %d body=%s", st, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &run1)

	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger run2: %d %s", st, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &run2)

	pollRunStatus(t, srv, token, run1.Data.ID, "succeeded")
	pollRunStatus(t, srv, token, run2.Data.ID, "succeeded")

	// Default list returns both runs (B13), while ?page=1&page_size=1 and ?page=2&page_size=1 paginate cleanly
	st, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/runs?page=1&page_size=1", token, nil)
	if st != http.StatusOK {
		t.Fatalf("list runs page 1: %d %s", st, string(raw))
	}
	var page1 apiEnvelope[struct {
		Items    []map[string]any `json:"items"`
		Total    int              `json:"total"`
		Page     int              `json:"page"`
		PageSize int              `json:"page_size"`
	}]
	harness.MustDecodeJSON(t, raw, &page1)
	if len(page1.Data.Items) != 1 || page1.Data.Total != 2 || page1.Data.Page != 1 || page1.Data.PageSize != 1 {
		t.Fatalf("[B13] expected page=1 page_size=1 total=2, got %+v", page1.Data)
	}

	st, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/runs?page=2&page_size=1", token, nil)
	if st != http.StatusOK {
		t.Fatalf("list runs page 2: %d %s", st, string(raw))
	}
	var page2 apiEnvelope[struct {
		Items    []map[string]any `json:"items"`
		Total    int              `json:"total"`
		Page     int              `json:"page"`
		PageSize int              `json:"page_size"`
	}]
	harness.MustDecodeJSON(t, raw, &page2)
	if len(page2.Data.Items) != 1 || page2.Data.Total != 2 || page2.Data.Page != 2 || page2.Data.PageSize != 1 {
		t.Fatalf("[B13] expected page=2 page_size=1 total=2, got %+v", page2.Data)
	}
}

// TestSpec002_B9_B14_ArtifactLimitSecurityHeadersBodyLimitAndTxPublish 验证产物安全响应头与 16MB 413 限额、全局 4MB 请求体 413 限额，以及 CompleteWorkerTask 并发冲突绝不覆盖已发布产物。
func TestSpec002_B9_B14_ArtifactLimitSecurityHeadersBodyLimitAndTxPublish(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	// 1. Oversized HTTP body (>4 MiB) MUST return 413 (100413)
	bigPayload := []byte(`{"name":"big","description":"` + strings.Repeat("x", 4*1024*1024+1024) + `","definition":{}}`)
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, bigPayload)
	if st != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >4MiB request body, got %d body=%s", st, string(raw))
	}

	// 2. Artifact security headers + >16 MiB artifact 413 limit
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(`{"name":"Art Limits WF","definition":{}}`))
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var wf apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf)
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", wf.Data.ID)

	wsDir := t.TempDir()
	actDef, _ := json.Marshal(map[string]any{
		"name":           "Art Limits WF",
		"status":         "active",
		"workspace_path": wsDir,
		"definition": map[string]any{
			"schema_version": "v1",
			"workspace":      wsDir,
			"steps": []map[string]any{
				{
					"key":  "mk_files",
					"name": "Make Files",
					"type": "command",
					"with": map[string]any{"cmd": "printf '<h1>hi</h1>' > page.html && dd if=/dev/zero of=huge.bin bs=1048576 count=17 2>/dev/null"},
				},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, actDef)
	if st != http.StatusOK {
		t.Fatalf("activate wf: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wfPath+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger wf: %d %s", st, string(raw))
	}
	var run1 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run1)
	pollRunStatus(t, srv, token, run1.Data.ID, "succeeded")

	// Small HTML artifact returns 200 WITH defense-in-depth headers
	st, hdr, body := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/page.html", run1.Data.ID), token, nil)
	if st != http.StatusOK || string(body) != "<h1>hi</h1>" {
		t.Fatalf("read page.html: status=%d body=%q", st, string(body))
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options: nosniff, got %q", hdr.Get("X-Content-Type-Options"))
	}
	if !strings.Contains(hdr.Get("Content-Disposition"), "attachment") {
		t.Fatalf("expected Content-Disposition attachment, got %q", hdr.Get("Content-Disposition"))
	}
	if hdr.Get("Content-Security-Policy") == "" {
		t.Fatalf("expected Content-Security-Policy sandbox header on artifact response")
	}

	// 17 MiB artifact exceeds 16 MiB limit -> 413 (100413)
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/huge.bin", run1.Data.ID), token, nil)
	if st != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for 17MiB artifact, got %d body=%s", st, string(raw))
	}

	// 3. CompleteWorkerTask row lock + in-tx artifact publish: concurrent conflicting completion MUST NOT overwrite winning artifact
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"tx-pub"}`))
	if st != http.StatusCreated {
		t.Fatalf("enroll token: %d %s", st, string(raw))
	}
	var et struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &et)
	enrBody, _ := json.Marshal(map[string]any{
		"enroll_token": et.Data.Token,
		"name":         "tx-pub-worker",
		"work_root":    "/tmp/ff-txpub-work",
		"runtimes":     []map[string]any{{"cli_type": "claude", "binary_path": "/bin/echo", "version": "1.0", "available": true}},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrBody)
	if st != http.StatusCreated {
		t.Fatalf("enroll: %d %s", st, string(raw))
	}
	var enrolled struct {
		Data struct {
			WorkerID    int64  `json:"worker_id"`
			WorkerToken string `json:"worker_token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &enrolled)

	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(`{"name":"Tx Publish WF","definition":{}}`))
	if st != http.StatusCreated {
		t.Fatalf("create tx wf: %d %s", st, string(raw))
	}
	var wf2 apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &wf2)
	wf2Path := fmt.Sprintf("/api/v1/workflows/%d", wf2.Data.ID)
	act2, _ := json.Marshal(map[string]any{
		"name":           "Tx Publish WF",
		"status":         "active",
		"worker_id":      enrolled.Data.WorkerID,
		"workspace_path": t.TempDir(),
		"workspace_mode": "isolated_copy",
		"definition": map[string]any{
			"schema_version": "v1",
			"steps": []map[string]any{
				{
					"key":     "produce",
					"name":    "Produce",
					"type":    "command",
					"with":    map[string]any{"cmd": "echo hi"},
					"outputs": map[string]any{"out": map[string]any{"from": "file", "path": "out/result.txt"}},
				},
			},
		},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPut, wf2Path, token, act2)
	if st != http.StatusOK {
		t.Fatalf("activate tx wf: %d %s", st, string(raw))
	}
	st, _, raw = srv.DoJSON(t, http.MethodPost, wf2Path+"/runs", token, []byte(`{}`))
	if st != http.StatusCreated {
		t.Fatalf("trigger tx wf: %d %s", st, string(raw))
	}
	var run2 apiEnvelope[runDTO]
	harness.MustDecodeJSON(t, raw, &run2)

	pollPath := fmt.Sprintf("/api/v1/workers/%d/poll", enrolled.Data.WorkerID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, pollPath, enrolled.Data.WorkerToken, []byte(`{"timeout_sec":5}`))
	if st != http.StatusOK {
		t.Fatalf("poll: %d %s", st, string(raw))
	}
	var polled struct {
		Data struct {
			Task *struct {
				ID      int64  `json:"id"`
				LeaseID string `json:"lease_id"`
			} `json:"task"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &polled)
	if polled.Data.Task == nil {
		t.Fatalf("expected claimed task")
	}

	compPath := fmt.Sprintf("/api/v1/workers/%d/tasks/%d/complete", enrolled.Data.WorkerID, polled.Data.Task.ID)
	// First completion succeeds with "WINNER-V1"
	st, _, raw = srv.DoJSON(t, http.MethodPost, compPath, enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0,"artifacts":[{"path":"out/result.txt","content":"WINNER-V1"}]}`, polled.Data.Task.LeaseID)))
	if st != http.StatusOK {
		t.Fatalf("winner complete: %d %s", st, string(raw))
	}
	// Conflicting completion with "LOSER-V2" MUST return 409 AND MUST NOT overwrite out/result.txt!
	st, _, raw = srv.DoJSON(t, http.MethodPost, compPath, enrolled.Data.WorkerToken, []byte(fmt.Sprintf(`{"status":"succeeded","lease_id":%q,"exit_code":0,"artifacts":[{"path":"out/result.txt","content":"LOSER-V2"}]}`, polled.Data.Task.LeaseID)))
	if st != http.StatusConflict {
		t.Fatalf("conflicting complete expected 409, got %d body=%s", st, string(raw))
	}
	pollRunStatus(t, srv, token, run2.Data.ID, "succeeded")
	st, _, artData := srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/artifacts/out/result.txt", run2.Data.ID), token, nil)
	if st != http.StatusOK || string(artData) != "WINNER-V1" {
		t.Fatalf("expected winning artifact WINNER-V1 preserved, got status=%d data=%q", st, string(artData))
	}
}
