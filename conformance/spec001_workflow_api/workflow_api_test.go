package spec001_workflow_api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/richard667/forgeflow/conformance/harness"
)

type apiEnvelope[T any] struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
	Data      T      `json:"data"`
}

type probeData struct {
	Status string `json:"status"`
}

type workflowDTO struct {
	ID          int64  `json:"id"`
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Version     int32  `json:"version"`
}

type listData struct {
	Items      []workflowDTO `json:"items"`
	NextCursor string        `json:"next_cursor"`
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func TestSpec001_B1_HealthzLiveness(t *testing.T) {
	srv := harness.StartServer(t, "")
	status, hdr, body := srv.DoJSON(t, http.MethodGet, "/healthz", "", nil)
	if status != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", status, string(body))
	}
	var env apiEnvelope[probeData]
	harness.MustDecodeJSON(t, body, &env)
	if env.Code != 0 || env.Data.Status != "alive" || env.RequestID == "" {
		t.Fatalf("unexpected healthz response: %+v", env)
	}
	if hdr.Get("X-Request-ID") != env.RequestID {
		t.Fatalf("request_id header mismatch: header=%q body=%q", hdr.Get("X-Request-ID"), env.RequestID)
	}
}

func TestSpec001_B2_ReadyzWithDB(t *testing.T) {
	srv := harness.StartServer(t, "")
	status, _, body := srv.DoJSON(t, http.MethodGet, "/readyz", "", nil)
	if status != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", status, string(body))
	}
	var env apiEnvelope[probeData]
	harness.MustDecodeJSON(t, body, &env)
	if env.Code != 0 || env.Data.Status != "ready" {
		t.Fatalf("unexpected readyz response: %+v", env)
	}
}

func TestSpec001_E1_ReadyzUnavailable(t *testing.T) {
	// 指向不可达端口，验证 readiness 返回 503 + 100503。
	srv := harness.StartServer(t, "postgres://postgres:postgres@127.0.0.1:1/forgeflow?sslmode=disable&connect_timeout=1")
	status, _, body := srv.DoJSON(t, http.MethodGet, "/readyz", "", nil)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d: %s", status, string(body))
	}
	var env apiEnvelope[any]
	harness.MustDecodeJSON(t, body, &env)
	if env.Code != 100503 {
		t.Fatalf("expected business code 100503, got %d", env.Code)
	}
}

func TestSpec001_E2_Unauthorized(t *testing.T) {
	srv := harness.StartServer(t, "")
	cases := []struct {
		name  string
		spec  string
		token string
	}{
		{name: "missing_token", spec: "E2", token: ""},
		{name: "invalid_token", spec: "E2", token: "not-a-valid-jwt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows", tc.token, nil)
			if status != http.StatusUnauthorized {
				t.Fatalf("expected 401, got %d: %s", status, string(body))
			}
			var env apiEnvelope[any]
			harness.MustDecodeJSON(t, body, &env)
			if env.Code != 100401 {
				t.Fatalf("expected code 100401, got %d", env.Code)
			}
		})
	}
}

func TestSpec001_E3_InvalidInputFixtures(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "tester")

	cases := []struct {
		name    string
		spec    string
		fixture string
	}{
		{name: "missing_name", spec: "E3", fixture: "create_invalid_missing_name.json"},
		{name: "non_object_definition", spec: "E3", fixture: "create_invalid_definition.json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, readFixture(t, tc.fixture))
			if status != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", status, string(body))
			}
			var env apiEnvelope[any]
			harness.MustDecodeJSON(t, body, &env)
			if env.Code != 100400 {
				t.Fatalf("expected code 100400, got %d", env.Code)
			}
		})
	}
}

func TestSpec001_B3_B4_B5_B6_E4_WorkflowCRUDLifecycle(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "release-bot")

	// B5: 空结果必须返回 [] 而非 null
	emptyStatus, _, emptyRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows?keyword=non-existent-kw", token, nil)
	if emptyStatus != http.StatusOK {
		t.Fatalf("[B5] expected 200 on empty list, got %d: %s", emptyStatus, string(emptyRaw))
	}
	if !bytes.Contains(emptyRaw, []byte(`"items":[]`)) {
		t.Fatalf("[B5] expected empty items as [], got %s", string(emptyRaw))
	}

	// B3: 创建第一条模板
	createBody := readFixture(t, "create_valid.json")
	status, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, createBody)
	if status != http.StatusCreated {
		t.Fatalf("[B3] expected 201, got %d: %s", status, string(raw))
	}
	var created apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &created)
	if created.Data.ID <= 0 || created.Data.Status != "draft" || created.Data.Version != 1 {
		t.Fatalf("[B3] unexpected created workflow: %+v", created.Data)
	}

	// 创建第二条模板以验证 cursor 分页顺序
	secondStatus, _, secondRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, readFixture(t, "create_valid_second.json"))
	if secondStatus != http.StatusCreated {
		t.Fatalf("[B3] expected 201 for second workflow, got %d: %s", secondStatus, string(secondRaw))
	}
	var second apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, secondRaw, &second)

	// E4: 重复 key 返回 409 + 100409
	dupStatus, _, dupRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, createBody)
	if dupStatus != http.StatusConflict {
		t.Fatalf("[E4] expected 409 on duplicate key, got %d: %s", dupStatus, string(dupRaw))
	}
	var dupEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, dupRaw, &dupEnv)
	if dupEnv.Code != 100409 {
		t.Fatalf("[E4] expected code 100409, got %d", dupEnv.Code)
	}

	// B4: 按 ID 查询
	idPath := fmt.Sprintf("/api/v1/workflows/%d", created.Data.ID)
	getStatus, getHdr, getRaw := srv.DoJSON(t, http.MethodGet, idPath, token, nil)
	if getStatus != http.StatusOK {
		t.Fatalf("[B4] expected 200, got %d: %s", getStatus, string(getRaw))
	}
	var fetched apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, getRaw, &fetched)
	if fetched.Data.Key != "backend-release" || getHdr.Get("X-Request-ID") != fetched.RequestID {
		t.Fatalf("[B4] unexpected get response: %+v", fetched)
	}

	// E4: 查询不存在的 ID 返回 404 + 100404
	notFoundStatus, _, notFoundRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows/999999999", token, nil)
	if notFoundStatus != http.StatusNotFound {
		t.Fatalf("[E4] expected 404, got %d: %s", notFoundStatus, string(notFoundRaw))
	}
	var nfEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, notFoundRaw, &nfEnv)
	if nfEnv.Code != 100404 {
		t.Fatalf("[E4] expected code 100404, got %d", nfEnv.Code)
	}

	// E4: 更新不存在的 ID 返回 404 + 100404
	updNFStatus, _, updNFRaw := srv.DoJSON(t, http.MethodPut, "/api/v1/workflows/999999999", token, readFixture(t, "update_valid.json"))
	if updNFStatus != http.StatusNotFound {
		t.Fatalf("[E4] expected 404 on PUT unknown id, got %d: %s", updNFStatus, string(updNFRaw))
	}
	var updNFEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, updNFRaw, &updNFEnv)
	if updNFEnv.Code != 100404 {
		t.Fatalf("[E4] expected code 100404 on PUT unknown id, got %d", updNFEnv.Code)
	}

	// B6: 更新模板并自增版本号
	updStatus, _, updRaw := srv.DoJSON(t, http.MethodPut, idPath, token, readFixture(t, "update_valid.json"))
	if updStatus != http.StatusOK {
		t.Fatalf("[B6] expected 200, got %d: %s", updStatus, string(updRaw))
	}
	var updated apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, updRaw, &updated)
	if updated.Data.Version != 2 || updated.Data.Status != "active" {
		t.Fatalf("[B6] expected version=2 status=active, got %+v", updated.Data)
	}

	// B5: 状态过滤 + cursor 游标分页按 (created_at DESC, id DESC) 严格排序
	page1Status, _, page1Raw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows?limit=1", token, nil)
	if page1Status != http.StatusOK {
		t.Fatalf("[B5] expected 200 on page1, got %d: %s", page1Status, string(page1Raw))
	}
	var page1 apiEnvelope[listData]
	harness.MustDecodeJSON(t, page1Raw, &page1)
	if len(page1.Data.Items) != 1 || page1.Data.Items[0].ID != second.Data.ID || page1.Data.NextCursor == "" {
		t.Fatalf("[B5] unexpected page1: %+v", page1.Data)
	}

	page2Status, _, page2Raw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows?limit=1&cursor="+page1.Data.NextCursor, token, nil)
	if page2Status != http.StatusOK {
		t.Fatalf("[B5] expected 200 on page2, got %d: %s", page2Status, string(page2Raw))
	}
	var page2 apiEnvelope[listData]
	harness.MustDecodeJSON(t, page2Raw, &page2)
	if len(page2.Data.Items) != 1 || page2.Data.Items[0].ID != created.Data.ID || page2.Data.NextCursor != "" {
		t.Fatalf("[B5] unexpected page2: %+v", page2.Data)
	}

	activeStatus, _, activeRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows?status=active&limit=10", token, nil)
	if activeStatus != http.StatusOK {
		t.Fatalf("[B5] expected 200 on status=active, got %d: %s", activeStatus, string(activeRaw))
	}
	var listed apiEnvelope[listData]
	harness.MustDecodeJSON(t, activeRaw, &listed)
	if len(listed.Data.Items) != 1 || listed.Data.Items[0].ID != created.Data.ID {
		t.Fatalf("[B5] expected only 1 active workflow, got %+v", listed.Data.Items)
	}
}

func TestSpec001_B7_B8_AuthLoginAndMe(t *testing.T) {
	srv := harness.StartServer(t, "")

	// E3 / 缺失字段返回 400
	badSt, _, _ := srv.DoJSON(t, http.MethodPost, "/api/v1/auth/login", "", []byte(`{"username":"admin"}`))
	if badSt != http.StatusBadRequest {
		t.Fatalf("[B7] expected 400 on missing password, got %d", badSt)
	}

	// E2 / 错误凭据返回 401 + 100401
	wrongSt, _, wrongRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/auth/login", "", []byte(`{"username":"admin","password":"wrong"}`))
	if wrongSt != http.StatusUnauthorized {
		t.Fatalf("[E2] expected 401 on wrong password, got %d: %s", wrongSt, string(wrongRaw))
	}
	var wrongEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, wrongRaw, &wrongEnv)
	if wrongEnv.Code != 100401 {
		t.Fatalf("[E2] expected 100401, got %d", wrongEnv.Code)
	}

	// B7 / 默认开发账号登录成功签发 JWT
	loginSt, _, loginRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/auth/login", "", []byte(`{"username":"admin","password":"admin123"}`))
	if loginSt != http.StatusOK {
		t.Fatalf("[B7] expected 200 on login, got %d: %s", loginSt, string(loginRaw))
	}
	var loginEnv apiEnvelope[struct {
		Token     string `json:"token"`
		Username  string `json:"username"`
		ExpiresIn int    `json:"expires_in"`
	}]
	harness.MustDecodeJSON(t, loginRaw, &loginEnv)
	if loginEnv.Data.Token == "" || loginEnv.Data.Username != "admin" || loginEnv.Data.ExpiresIn <= 0 {
		t.Fatalf("[B7] unexpected login response: %+v", loginEnv.Data)
	}

	// B8 / 使用签发的 JWT 访问 /api/v1/auth/me
	meSt, _, meRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/auth/me", loginEnv.Data.Token, nil)
	if meSt != http.StatusOK {
		t.Fatalf("[B8] expected 200 on /auth/me, got %d: %s", meSt, string(meRaw))
	}
	var meEnv apiEnvelope[struct {
		Username string `json:"username"`
	}]
	harness.MustDecodeJSON(t, meRaw, &meEnv)
	if meEnv.Data.Username != "admin" {
		t.Fatalf("[B8] expected username admin, got %+v", meEnv.Data)
	}

	// E2 / 未鉴权访问 /api/v1/auth/me 返回 401
	unauthMeSt, _, _ := srv.DoJSON(t, http.MethodGet, "/api/v1/auth/me", "", nil)
	if unauthMeSt != http.StatusUnauthorized {
		t.Fatalf("[E2] expected 401 on unauth /auth/me, got %d", unauthMeSt)
	}
}

func TestSpec001_B9_WorkflowWorkerAndWorkspaceBinding(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "tester")

	// Enroll a worker first
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll-tokens", token, []byte(`{"note":"b9"}`))
	if st != http.StatusCreated {
		t.Fatalf("create enroll token: %d %s", st, string(raw))
	}
	var et struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &et)
	enrollPayload, _ := json.Marshal(map[string]any{
		"enroll_token": et.Data.Token,
		"name":         "wf-bound-worker",
		"labels":       []string{"mac"},
		"runtimes":     []map[string]any{{"cli_type": "claude", "binary_path": "/usr/bin/claude", "version": "1.0", "available": true}},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workers/enroll", "", enrollPayload)
	if st != http.StatusCreated {
		t.Fatalf("enroll worker: %d %s", st, string(raw))
	}
	var enrolled struct {
		Data struct {
			WorkerID int64 `json:"worker_id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &enrolled)

	// Invalid worker_id rejected with 400
	badBody, _ := json.Marshal(map[string]any{
		"key":            "wf-bad-worker",
		"name":           "Bad Worker WF",
		"worker_id":      999999,
		"workspace_path": "/tmp/proj",
		"workspace_mode": "in_place",
		"definition":     map[string]any{},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, badBody)
	if st != http.StatusBadRequest {
		t.Fatalf("[B9] unknown worker_id expected 400, got %d body=%s", st, string(raw))
	}

	// Valid worker_id + workspace_path + workspace_mode persisted & returned
	createBody, _ := json.Marshal(map[string]any{
		"key":            "wf-bound-ok",
		"name":           "Bound Worker WF",
		"worker_id":      enrolled.Data.WorkerID,
		"workspace_path": "/tmp/demo-repo",
		"workspace_mode": "in_place",
		"definition":     map[string]any{},
	})
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, createBody)
	if st != http.StatusCreated {
		t.Fatalf("[B9] create bound workflow expected 201, got %d body=%s", st, string(raw))
	}
	var created struct {
		Data struct {
			ID            int64  `json:"id"`
			WorkerID      *int64 `json:"worker_id"`
			WorkspacePath string `json:"workspace_path"`
			WorkspaceMode string `json:"workspace_mode"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &created)
	if created.Data.WorkerID == nil || *created.Data.WorkerID != enrolled.Data.WorkerID ||
		created.Data.WorkspacePath != "/tmp/demo-repo" || created.Data.WorkspaceMode != "in_place" {
		t.Fatalf("[B9] unexpected bound workflow DTO: %+v", created.Data)
	}
}

// TestSpec001_E3_R29_WhitespaceOnlyNameRejected 验证全空格工作流名称在创建和更新时均返回 400（R29）。
func TestSpec001_E3_R29_WhitespaceOnlyNameRejected(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	badCreate := []byte(`{"name":"    ","definition":{}}`)
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, badCreate)
	if st != http.StatusBadRequest {
		t.Fatalf("[R29] whitespace-only name on create expected 400, got %d body=%s", st, string(raw))
	}

	okCreate := []byte(`{"name":"Valid WF","definition":{}}`)
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, okCreate)
	if st != http.StatusCreated {
		t.Fatalf("create valid wf: %d %s", st, string(raw))
	}
	var created struct {
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	harness.MustDecodeJSON(t, raw, &created)

	badUpd := []byte(`{"name":"   \t  ","status":"draft","definition":{}}`)
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%d", created.Data.ID), token, badUpd)
	if st != http.StatusBadRequest {
		t.Fatalf("[R29] whitespace-only name on update expected 400, got %d body=%s", st, string(raw))
	}
}

// TestSpec001_B6_F16_R38_OptimisticLockExpectedVersion 验证 Workflow 更新的可选 expected_version 乐观锁冲突保护（F16 / R38）。
func TestSpec001_B6_F16_R38_OptimisticLockExpectedVersion(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "admin")

	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(`{"name":"Optimistic Lock WF","definition":{}}`))
	if st != http.StatusCreated {
		t.Fatalf("create wf: %d %s", st, string(raw))
	}
	var created apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &created)
	if created.Data.Version != 1 {
		t.Fatalf("expected initial version 1, got %d", created.Data.Version)
	}
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", created.Data.ID)

	// 1. expected_version=1 匹配 -> 成功升至 v2
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, []byte(`{"name":"Updated v2","status":"draft","definition":{},"expected_version":1}`))
	if st != http.StatusOK {
		t.Fatalf("[F16] update with matching expected_version=1 expected 200, got %d body=%s", st, string(raw))
	}
	var upd2 apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &upd2)
	if upd2.Data.Version != 2 {
		t.Fatalf("[F16] expected version 2, got %d", upd2.Data.Version)
	}

	// 2. 过期的 expected_version=1 -> 拒绝并返回 409/100409，不静默覆盖 v2
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, []byte(`{"name":"Stale overwrite","status":"draft","definition":{},"expected_version":1}`))
	if st != http.StatusConflict {
		t.Fatalf("[F16] stale expected_version=1 expected 409, got %d body=%s", st, string(raw))
	}
	var conflictEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, raw, &conflictEnv)
	if conflictEnv.Code != 100409 {
		t.Fatalf("[F16] expected code 100409, got %d", conflictEnv.Code)
	}

	// 3. 向后兼容：省略 expected_version 仍可正常更新至 v3
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, []byte(`{"name":"Compat v3","status":"draft","definition":{}}`))
	if st != http.StatusOK {
		t.Fatalf("[F16] backward-compat update without expected_version expected 200, got %d body=%s", st, string(raw))
	}
	var upd3 apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &upd3)
	if upd3.Data.Version != 3 {
		t.Fatalf("[F16] expected version 3, got %d", upd3.Data.Version)
	}

	// 4. 不存在的 workflow ID 带 expected_version 仍返回 404
	st, _, _ = srv.DoJSON(t, http.MethodPut, "/api/v1/workflows/999999", token, []byte(`{"name":"Ghost","status":"draft","definition":{},"expected_version":1}`))
	if st != http.StatusNotFound {
		t.Fatalf("[F16] missing workflow expected 404, got %d", st)
	}
}
