package spec001_workflow_api_test

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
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
	ID               int64  `json:"id"`
	Key              string `json:"key"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	Status           string `json:"status"`
	Version          int32  `json:"version"`
	DefaultProjectID *int64 `json:"default_project_id"`
}

type listData struct {
	Items    []workflowDTO `json:"items"`
	Total    int           `json:"total"`
	Page     int           `json:"page"`
	PageSize int           `json:"page_size"`
}

type userDTO struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Disabled    bool   `json:"disabled"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

type loginData struct {
	Token     string `json:"token"`
	ExpiresIn int    `json:"expires_in"`
	User      struct {
		ID          int64  `json:"id"`
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
	} `json:"user"`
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
	// 指向不可达端口，验证 readiness 返回 503 + 100503，但 /healthz 仍返回 200。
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
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	missingVerTok := srv.SignRawToken(t, jwt.MapClaims{
		"sub":      "1",
		"username": "admin",
		"iss":      "forgeflow",
		"exp":      time.Now().Add(time.Hour).Unix(),
	})
	wrongIssTok := srv.SignRawToken(t, jwt.MapClaims{
		"sub":      "1",
		"username": "admin",
		"ver":      1,
		"iss":      "other-issuer",
		"exp":      time.Now().Add(time.Hour).Unix(),
	})
	cases := []struct {
		name  string
		spec  string
		token string
	}{
		{name: "missing_token", spec: "E2", token: ""},
		{name: "invalid_token", spec: "E2", token: "not-a-valid-jwt"},
		{name: "missing_ver_claim", spec: "E2", token: missingVerTok},
		{name: "wrong_issuer", spec: "E2", token: wrongIssTok},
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
	token := srv.SignToken(t, "admin")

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

func TestSpec001_B3_B4_B5_B6_E4_WorkflowCRUDAndPagePagination(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "release-bot")

	// B5: 空结果必须返回 [] 而非 null，并包含 page/page_size/total
	emptyStatus, _, emptyRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows?keyword=non-existent-kw", token, nil)
	if emptyStatus != http.StatusOK {
		t.Fatalf("[B5] expected 200 on empty list, got %d: %s", emptyStatus, string(emptyRaw))
	}
	if !bytes.Contains(emptyRaw, []byte(`"items":[]`)) {
		t.Fatalf("[B5] expected empty items as [], got %s", string(emptyRaw))
	}
	if bytes.Contains(emptyRaw, []byte(`"next_cursor"`)) {
		t.Fatalf("[B5] next_cursor must not appear in page-based response: %s", string(emptyRaw))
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

	// 创建第二条模板以验证 page/page_size 排序与翻页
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

	// E4: 查询/更新不存在的 ID 返回 404 + 100404
	notFoundStatus, _, notFoundRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows/999999999", token, nil)
	if notFoundStatus != http.StatusNotFound {
		t.Fatalf("[E4] expected 404, got %d: %s", notFoundStatus, string(notFoundRaw))
	}
	var nfEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, notFoundRaw, &nfEnv)
	if nfEnv.Code != 100404 {
		t.Fatalf("[E4] expected code 100404, got %d", nfEnv.Code)
	}

	updNFStatus, _, updNFRaw := srv.DoJSON(t, http.MethodPut, "/api/v1/workflows/999999999", token, readFixture(t, "update_valid.json"))
	if updNFStatus != http.StatusNotFound {
		t.Fatalf("[E4] expected 404 on PUT unknown id, got %d: %s", updNFStatus, string(updNFRaw))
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

	// B5: 统一服务端页码分页 (page / page_size / total) 按 (created_at DESC, id DESC) 排序
	p1St, _, p1Raw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows?page=1&page_size=1", token, nil)
	if p1St != http.StatusOK {
		t.Fatalf("[B5] expected 200 on page 1, got %d: %s", p1St, string(p1Raw))
	}
	var page1 apiEnvelope[listData]
	harness.MustDecodeJSON(t, p1Raw, &page1)
	if page1.Data.Total != 2 || page1.Data.Page != 1 || page1.Data.PageSize != 1 ||
		len(page1.Data.Items) != 1 || page1.Data.Items[0].ID != second.Data.ID {
		t.Fatalf("[B5] unexpected page1: %+v", page1.Data)
	}

	p2St, _, p2Raw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows?page=2&page_size=1", token, nil)
	if p2St != http.StatusOK {
		t.Fatalf("[B5] expected 200 on page 2, got %d: %s", p2St, string(p2Raw))
	}
	var page2 apiEnvelope[listData]
	harness.MustDecodeJSON(t, p2Raw, &page2)
	if page2.Data.Total != 2 || page2.Data.Page != 2 || page2.Data.PageSize != 1 ||
		len(page2.Data.Items) != 1 || page2.Data.Items[0].ID != created.Data.ID {
		t.Fatalf("[B5] unexpected page2: %+v", page2.Data)
	}

	// B5 + E3: 非法分页参数（page=0 / page_size=101 / 旧 cursor 参数）拒绝 400
	for _, badQuery := range []string{
		"/api/v1/workflows?page=0",
		"/api/v1/workflows?page_size=0",
		"/api/v1/workflows?page_size=101",
		"/api/v1/workflows?cursor=abc",
	} {
		bst, _, braw := srv.DoJSON(t, http.MethodGet, badQuery, token, nil)
		if bst != http.StatusBadRequest {
			t.Fatalf("[E3] %s expected 400, got %d: %s", badQuery, bst, string(braw))
		}
	}

	activeStatus, _, activeRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/workflows?status=active&page=1&page_size=10", token, nil)
	if activeStatus != http.StatusOK {
		t.Fatalf("[B5] expected 200 on status=active, got %d: %s", activeStatus, string(activeRaw))
	}
	var listed apiEnvelope[listData]
	harness.MustDecodeJSON(t, activeRaw, &listed)
	if listed.Data.Total != 1 || len(listed.Data.Items) != 1 || listed.Data.Items[0].ID != created.Data.ID {
		t.Fatalf("[B5] expected only 1 active workflow, got %+v", listed.Data)
	}
}

func TestSpec001_B7_B8_AuthLoginMeAndPasswordChange(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")

	// E3 / 缺失字段返回 400
	badSt, _, _ := srv.DoJSON(t, http.MethodPost, "/api/v1/auth/login", "", []byte(`{"username":"admin"}`))
	if badSt != http.StatusBadRequest {
		t.Fatalf("[B7] expected 400 on missing password, got %d", badSt)
	}

	// E2 / 错误凭据与不存在用户返回完全一致的 401 + 100401
	wrongSt, _, wrongRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/auth/login", "", []byte(`{"username":"admin","password":"wrong"}`))
	ghostSt, _, ghostRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/auth/login", "", []byte(`{"username":"no_such_user","password":"wrong"}`))
	if wrongSt != http.StatusUnauthorized || ghostSt != http.StatusUnauthorized {
		t.Fatalf("[E2] expected 401 on invalid login, got wrong=%d ghost=%d", wrongSt, ghostSt)
	}
	var wrongEnv, ghostEnv apiEnvelope[any]
	harness.MustDecodeJSON(t, wrongRaw, &wrongEnv)
	harness.MustDecodeJSON(t, ghostRaw, &ghostEnv)
	if wrongEnv.Code != 100401 || ghostEnv.Code != 100401 || wrongEnv.Message != ghostEnv.Message {
		t.Fatalf("[E2] invalid user and wrong password must share identical 401 error: wrong=%+v ghost=%+v", wrongEnv, ghostEnv)
	}

	// B7 / 默认开发账号登录（大小写不敏感 ADMIN -> admin），返回 user 对象
	loginSt, _, loginRaw := srv.DoJSON(t, http.MethodPost, "/api/v1/auth/login", "", []byte(`{"username":"ADMIN","password":"admin123"}`))
	if loginSt != http.StatusOK {
		t.Fatalf("[B7] expected 200 on login, got %d: %s", loginSt, string(loginRaw))
	}
	var loginEnv apiEnvelope[loginData]
	harness.MustDecodeJSON(t, loginRaw, &loginEnv)
	if loginEnv.Data.Token == "" || loginEnv.Data.User.ID <= 0 ||
		loginEnv.Data.User.Username != "admin" || loginEnv.Data.User.Role != "admin" ||
		loginEnv.Data.ExpiresIn <= 0 {
		t.Fatalf("[B7] unexpected login response: %+v", loginEnv.Data)
	}
	oldToken := loginEnv.Data.Token

	// B8 / 使用签发的 JWT 访问 /api/v1/auth/me
	meSt, _, meRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/auth/me", oldToken, nil)
	if meSt != http.StatusOK {
		t.Fatalf("[B8] expected 200 on /auth/me, got %d: %s", meSt, string(meRaw))
	}
	var meEnv apiEnvelope[struct {
		ID          int64  `json:"id"`
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
	}]
	harness.MustDecodeJSON(t, meRaw, &meEnv)
	if meEnv.Data.ID != loginEnv.Data.User.ID || meEnv.Data.Username != "admin" || meEnv.Data.Role != "admin" {
		t.Fatalf("[B8] unexpected /auth/me response: %+v", meEnv.Data)
	}

	// B8 + E3 / 改密校验：旧密码错误 / 过短(<8) / 过长(>72字节) 均返回 400
	tooLongPass := strings.Repeat("a", 73)
	for _, body := range []string{
		`{"old_password":"wrong","new_password":"newpassword123"}`,
		`{"old_password":"admin123","new_password":"short"}`,
		fmt.Sprintf(`{"old_password":"admin123","new_password":%q}`, tooLongPass),
	} {
		st, _, raw := srv.DoJSON(t, http.MethodPut, "/api/v1/auth/password", oldToken, []byte(body))
		if st != http.StatusBadRequest {
			t.Fatalf("[B8/E3] invalid password change expected 400, got %d: %s", st, string(raw))
		}
	}

	// B8 / 合法改密返回新 JWT，且旧 JWT 立即因 token_version 递增失效（401）
	pwSt, _, pwRaw := srv.DoJSON(t, http.MethodPut, "/api/v1/auth/password", oldToken, []byte(`{"old_password":"admin123","new_password":"newAdminPass123"}`))
	if pwSt != http.StatusOK {
		t.Fatalf("[B8] password change expected 200, got %d: %s", pwSt, string(pwRaw))
	}
	var pwEnv apiEnvelope[struct {
		Token     string `json:"token"`
		ExpiresIn int    `json:"expires_in"`
	}]
	harness.MustDecodeJSON(t, pwRaw, &pwEnv)
	if pwEnv.Data.Token == "" || pwEnv.Data.ExpiresIn <= 0 {
		t.Fatalf("[B8] unexpected password change response: %+v", pwEnv.Data)
	}

	// 旧 token 立即 401
	staleSt, _, staleRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/auth/me", oldToken, nil)
	if staleSt != http.StatusUnauthorized {
		t.Fatalf("[E2/I4] old JWT after password change expected 401, got %d: %s", staleSt, string(staleRaw))
	}
	// 新 token 有效
	freshSt, _, freshRaw := srv.DoJSON(t, http.MethodGet, "/api/v1/auth/me", pwEnv.Data.Token, nil)
	if freshSt != http.StatusOK {
		t.Fatalf("[B8] new JWT after password change expected 200, got %d: %s", freshSt, string(freshRaw))
	}
}

func TestSpec001_B9_E4_E5_TeamUsersCRUDRoleRevocationAndLastAdminGuard(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	adminToken := srv.Login(t, "admin", "admin123")

	// B9: 管理员创建 member 成员（fixture 中 username 为 "Alice"，自动规范化为小写 "alice"，且绝不回显密码）
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/users", adminToken, readFixture(t, "create_user_member.json"))
	if st != http.StatusCreated {
		t.Fatalf("[B9] create member expected 201, got %d: %s", st, string(raw))
	}
	if bytes.Contains(raw, []byte("password123")) || bytes.Contains(raw, []byte("password_hash")) {
		t.Fatalf("[B9] user response leaked password: %s", string(raw))
	}
	var alice apiEnvelope[userDTO]
	harness.MustDecodeJSON(t, raw, &alice)
	if alice.Data.ID <= 0 || alice.Data.Username != "alice" || alice.Data.DisplayName != "Alice Dev" || alice.Data.Role != "member" || alice.Data.Disabled {
		t.Fatalf("[B9] unexpected created member DTO: %+v", alice.Data)
	}

	// E4: 大小写不敏感重复 username 返回 409/100409
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/users", adminToken, readFixture(t, "create_user_member.json"))
	if st != http.StatusConflict {
		t.Fatalf("[E4] duplicate username expected 409, got %d: %s", st, string(raw))
	}

	// E3: 非法字段校验（空 display_name、密码超 72 字节、非法 role）
	for _, bad := range []string{
		`{"username":"x1","display_name":"   ","password":"password123","role":"member"}`,
		fmt.Sprintf(`{"username":"x2","display_name":"X","password":%q,"role":"member"}`, strings.Repeat("p", 73)),
		`{"username":"x3","display_name":"X","password":"password123","role":"superadmin"}`,
		`{"username":"bad user!","display_name":"X","password":"password123","role":"member"}`,
	} {
		bst, _, braw := srv.DoJSON(t, http.MethodPost, "/api/v1/users", adminToken, []byte(bad))
		if bst != http.StatusBadRequest {
			t.Fatalf("[E3] expected 400 on %s, got %d: %s", bad, bst, string(braw))
		}
	}

	// B9: 管理员查询全量成员列表
	st, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/users", adminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("[B9] list users expected 200, got %d: %s", st, string(raw))
	}
	var listEnv apiEnvelope[struct {
		Items []userDTO `json:"items"`
		Total int       `json:"total"`
	}]
	harness.MustDecodeJSON(t, raw, &listEnv)
	if listEnv.Data.Total != 2 || len(listEnv.Data.Items) != 2 {
		t.Fatalf("[B9] expected 2 users, got %+v", listEnv.Data)
	}

	// 定位 seed admin ID
	var adminID int64
	for _, u := range listEnv.Data.Items {
		if u.Username == "admin" {
			adminID = u.ID
		}
	}
	if adminID <= 0 {
		t.Fatalf("seed admin not found in user list: %+v", listEnv.Data.Items)
	}

	// E5: 普通 member 登录后不能调用 /api/v1/users*（返回 403/100403），也不能调用 Worker 管理写接口（403）
	memberToken := srv.Login(t, "alice", "password123")
	for _, check := range []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodGet, "/api/v1/users", nil},
		{http.MethodPost, "/api/v1/users", readFixture(t, "create_user_admin.json")},
		{http.MethodPut, fmt.Sprintf("/api/v1/users/%d", alice.Data.ID), []byte(`{"display_name":"Hack","role":"admin","disabled":false}`)},
		{http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", adminID), nil},
		{http.MethodPost, "/api/v1/workers/enroll-tokens", []byte(`{"note":"forbidden"}`)},
	} {
		fst, _, fraw := srv.DoJSON(t, check.method, check.path, memberToken, check.body)
		if fst != http.StatusForbidden {
			t.Fatalf("[E5] member %s %s expected 403, got %d: %s", check.method, check.path, fst, string(fraw))
		}
		var fEnv apiEnvelope[any]
		harness.MustDecodeJSON(t, fraw, &fEnv)
		if fEnv.Code != 100403 {
			t.Fatalf("[E5] expected code 100403, got %d", fEnv.Code)
		}
	}

	// B9 + I4: 管理员将 alice 升级为 admin -> alice 旧 JWT 立即失效（401），重新登录后具备 admin 权限
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", alice.Data.ID), adminToken, []byte(`{"display_name":"Alice Admin","role":"admin","disabled":false}`))
	if st != http.StatusOK {
		t.Fatalf("[B9] promote alice expected 200, got %d: %s", st, string(raw))
	}
	oldMemberSt, _, _ := srv.DoJSON(t, http.MethodGet, "/api/v1/auth/me", memberToken, nil)
	if oldMemberSt != http.StatusUnauthorized {
		t.Fatalf("[I4/E2] old token after role change expected 401, got %d", oldMemberSt)
	}
	aliceAdminToken := srv.Login(t, "alice", "password123")
	st, _, _ = srv.DoJSON(t, http.MethodGet, "/api/v1/users", aliceAdminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("[B9] promoted alice expected 200 on /users, got %d", st)
	}

	// B9 + I4: 管理员禁用 alice -> aliceAdminToken 立即失效（401）且无法登录（401）
	st, _, raw = srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", alice.Data.ID), adminToken, []byte(`{"display_name":"Alice Admin","role":"admin","disabled":true}`))
	if st != http.StatusOK {
		t.Fatalf("[B9] disable alice expected 200, got %d: %s", st, string(raw))
	}
	disSt, _, _ := srv.DoJSON(t, http.MethodGet, "/api/v1/auth/me", aliceAdminToken, nil)
	if disSt != http.StatusUnauthorized {
		t.Fatalf("[I4/E2] disabled user token expected 401, got %d", disSt)
	}
	disLoginSt, _, _ := srv.DoJSON(t, http.MethodPost, "/api/v1/auth/login", "", []byte(`{"username":"alice","password":"password123"}`))
	if disLoginSt != http.StatusUnauthorized {
		t.Fatalf("[I4/E2] disabled user login expected 401, got %d", disLoginSt)
	}

	// E4 + I4: 仅剩 1 名活跃 admin 时，禁止降级、禁用或删除自己（均 409）
	demoteSt, _, demoteRaw := srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", adminID), adminToken, []byte(`{"display_name":"Admin","role":"member","disabled":false}`))
	if demoteSt != http.StatusConflict {
		t.Fatalf("[E4] demoting last active admin expected 409, got %d: %s", demoteSt, string(demoteRaw))
	}
	disableSelfSt, _, _ := srv.DoJSON(t, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", adminID), adminToken, []byte(`{"display_name":"Admin","role":"admin","disabled":true}`))
	if disableSelfSt != http.StatusConflict {
		t.Fatalf("[E4] disabling last active admin expected 409, got %d", disableSelfSt)
	}
	delSelfSt, _, _ := srv.DoJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", adminID), adminToken, nil)
	if delSelfSt != http.StatusConflict {
		t.Fatalf("[E4] deleting self expected 409, got %d", delSelfSt)
	}

	// B9 + E4: 删除 alice 成功，删除不存在用户返回 404
	delSt, _, delRaw := srv.DoJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", alice.Data.ID), adminToken, nil)
	if delSt != http.StatusOK {
		t.Fatalf("[B9] delete alice expected 200, got %d: %s", delSt, string(delRaw))
	}
	delNFSt, _, _ := srv.DoJSON(t, http.MethodDelete, "/api/v1/users/999999", adminToken, nil)
	if delNFSt != http.StatusNotFound {
		t.Fatalf("[E4] delete unknown user expected 404, got %d", delNFSt)
	}
}

func TestSpec001_E6_LoginRateLimit(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		LoginRateLimitRPS:   0.1,
		LoginRateLimitBurst: 2,
	})

	var saw429 bool
	for i := 0; i < 4; i++ {
		st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/auth/login", "", []byte(`{"username":"admin","password":"wrong"}`))
		if st == http.StatusTooManyRequests {
			var env apiEnvelope[any]
			harness.MustDecodeJSON(t, raw, &env)
			if env.Code != 100429 {
				t.Fatalf("[E6] expected code 100429 on 429, got %d: %s", env.Code, string(raw))
			}
			saw429 = true
			break
		}
	}
	if !saw429 {
		t.Fatalf("[E6] expected login rate limit to return 429 within 4 requests when burst=2")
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

	// 3. 省略 expected_version 仍可正常更新至 v3
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, []byte(`{"name":"Compat v3","status":"draft","definition":{}}`))
	if st != http.StatusOK {
		t.Fatalf("[F16] update without expected_version expected 200, got %d body=%s", st, string(raw))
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

// TestSpec001_B3_B5_B6_E3_PureTemplateDefaultProjectAndRejectDeprecatedFields 验证纯流程模板 default_project_id、project_id 过滤，以及拒绝已废弃的模板级仓库绑定字段（RFC 001 / Spec 001 B3/B5/B6/E3）。
func TestSpec001_B3_B5_B6_E3_PureTemplateDefaultProjectAndRejectDeprecatedFields(t *testing.T) {
	harness.ResetDB(t, "")
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "demo-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	srv := harness.StartServerWithOptions(t, harness.ServerOptions{
		WorkerAllowedRoots: []string{allowedRoot},
	})
	token := srv.Login(t, "admin", "admin123")

	// Wait for builtin local worker to come online
	var builtinWorkerID int64
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/workers", token, nil)
		if st == http.StatusOK {
			var wEnv apiEnvelope[struct {
				Items []struct {
					ID        int64  `json:"id"`
					IsBuiltin bool   `json:"is_builtin"`
					Status    string `json:"status"`
				} `json:"items"`
			}]
			harness.MustDecodeJSON(t, raw, &wEnv)
			for _, w := range wEnv.Data.Items {
				if w.IsBuiltin && w.Status == "online" {
					builtinWorkerID = w.ID
					break
				}
			}
			if builtinWorkerID > 0 {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if builtinWorkerID == 0 {
		t.Fatalf("builtin local worker did not come online")
	}

	// Create a Project for default_project_id testing
	projPayload := fmt.Sprintf(`{"key":"spec001-proj","name":"Spec 001 Repo","worker_id":%d,"repo_path":%q}`, builtinWorkerID, repoDir)
	st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/projects", token, []byte(projPayload))
	if st != http.StatusCreated {
		t.Fatalf("create project: %d %s", st, string(raw))
	}
	var proj apiEnvelope[struct {
		ID int64 `json:"id"`
	}]
	harness.MustDecodeJSON(t, raw, &proj)

	// E3: Reject deprecated template-level fields (worker_id / workspace_path / workspace_mode) on POST and non-existent default_project_id
	for _, tc := range []struct {
		name string
		body string
	}{
		{"deprecated_worker_id", fmt.Sprintf(`{"name":"Legacy","worker_id":%d,"definition":{}}`, builtinWorkerID)},
		{"deprecated_workspace_path", `{"name":"Legacy","workspace_path":"/tmp/x","definition":{}}`},
		{"deprecated_workspace_mode", `{"name":"Legacy","workspace_mode":"in_place","definition":{}}`},
		{"missing_default_project_id", `{"name":"GhostProj","default_project_id":999999,"definition":{}}`},
	} {
		t.Run("create_"+tc.name, func(t *testing.T) {
			st, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(tc.body))
			if st != http.StatusBadRequest {
				t.Fatalf("[E3] %s expected 400, got %d: %s", tc.name, st, string(raw))
			}
		})
	}

	// B3: Create workflow with valid default_project_id
	createBody := fmt.Sprintf(`{"name":"Template With Project","default_project_id":%d,"definition":{}}`, proj.Data.ID)
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(createBody))
	if st != http.StatusCreated {
		t.Fatalf("[B3] create workflow with default_project_id expected 201, got %d: %s", st, string(raw))
	}
	var created apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &created)
	if created.Data.DefaultProjectID == nil || *created.Data.DefaultProjectID != proj.Data.ID {
		t.Fatalf("[B3] expected default_project_id=%d, got %+v", proj.Data.ID, created.Data)
	}

	// Create another workflow without default_project_id
	st, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/workflows", token, []byte(`{"name":"Template Without Project","definition":{}}`))
	if st != http.StatusCreated {
		t.Fatalf("create second workflow: %d %s", st, string(raw))
	}

	// B5: Filter workflows by ?project_id=<id>
	st, _, raw = srv.DoJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/workflows?project_id=%d", proj.Data.ID), token, nil)
	if st != http.StatusOK {
		t.Fatalf("[B5] filter by project_id expected 200, got %d: %s", st, string(raw))
	}
	var filtered apiEnvelope[listData]
	harness.MustDecodeJSON(t, raw, &filtered)
	if filtered.Data.Total != 1 || len(filtered.Data.Items) != 1 || filtered.Data.Items[0].ID != created.Data.ID {
		t.Fatalf("[B5] expected 1 workflow for project_id=%d, got %+v", proj.Data.ID, filtered.Data)
	}

	// E3: Reject deprecated fields on PUT as well
	wfPath := fmt.Sprintf("/api/v1/workflows/%d", created.Data.ID)
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, []byte(`{"name":"Legacy Upd","status":"draft","workspace_path":"/tmp/x","definition":{}}`))
	if st != http.StatusBadRequest {
		t.Fatalf("[E3] PUT with deprecated workspace_path expected 400, got %d: %s", st, string(raw))
	}

	// B6: Update default_project_id to null succeeds and increments version
	st, _, raw = srv.DoJSON(t, http.MethodPut, wfPath, token, []byte(`{"name":"Unbound Template","status":"draft","default_project_id":null,"definition":{}}`))
	if st != http.StatusOK {
		t.Fatalf("[B6] clear default_project_id expected 200, got %d: %s", st, string(raw))
	}
	var cleared apiEnvelope[workflowDTO]
	harness.MustDecodeJSON(t, raw, &cleared)
	if cleared.Data.DefaultProjectID != nil || cleared.Data.Version != 2 {
		t.Fatalf("[B6] expected cleared default_project_id & version=2, got %+v", cleared.Data)
	}
}
