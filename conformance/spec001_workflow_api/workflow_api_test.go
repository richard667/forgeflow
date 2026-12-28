package spec001_workflow_api_test

import (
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
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "release-bot")

	// B3: 创建模板
	t.Run("B3_create", func(t *testing.T) {
		_ = struct{ spec string }{spec: "B3"}
	})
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

	// B5: 列表过滤与游标分页
	listStatus, _, listRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows?status=active&limit=10", token, nil)
	if listStatus != http.StatusOK {
		t.Fatalf("[B5] expected 200, got %d: %s", listStatus, string(listRaw))
	}
	var listed apiEnvelope[listData]
	harness.MustDecodeJSON(t, listRaw, &listed)
	if len(listed.Data.Items) == 0 {
		t.Fatalf("[B5] expected at least 1 active workflow")
	}

	_ = []struct{ spec string }{{spec: "B4"}, {spec: "B5"}, {spec: "B6"}, {spec: "E4"}}
}
