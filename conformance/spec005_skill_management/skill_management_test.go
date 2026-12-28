package spec005_skill_management

import (
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/richard667/forgeflow/conformance/harness"
)

type apiEnvelope struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

type skillFileDTO struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type skillDTO struct {
	ID          int64          `json:"id"`
	Key         string         `json:"key"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Content     string         `json:"content"`
	Files       []skillFileDTO `json:"files"`
	CreatedAt   string         `json:"created_at"`
	UpdatedAt   string         `json:"updated_at"`
}

type skillSingleResp struct {
	apiEnvelope
	Data skillDTO `json:"data"`
}

type skillListResp struct {
	apiEnvelope
	Data struct {
		Items []skillDTO `json:"items"`
		Total int        `json:"total"`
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

func TestSpec005_E1_Unauthorized(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")

	status, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/skills", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d body=%s", status, string(raw))
	}
	var env apiEnvelope
	harness.MustDecodeJSON(t, raw, &env)
	if env.Code != 100401 {
		t.Fatalf("expected code 100401, got %d", env.Code)
	}
}

func TestSpec005_B1_B2_B3_B4_SkillCRUD(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "tester")

	// Empty list returns [] not null (B2)
	status, _, raw := srv.DoJSON(t, http.MethodGet, "/api/v1/skills", token, nil)
	if status != http.StatusOK {
		t.Fatalf("list empty skills expected 200, got %d body=%s", status, string(raw))
	}
	var emptyList skillListResp
	harness.MustDecodeJSON(t, raw, &emptyList)
	if emptyList.Data.Items == nil || len(emptyList.Data.Items) != 0 || emptyList.Data.Total != 0 {
		t.Fatalf("expected non-nil empty items & total=0, got %+v", emptyList.Data)
	}

	// Create valid skill with files (B1)
	createBody := mustReadFixture(t, "create_valid_skill.json")
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/skills", token, createBody)
	if status != http.StatusCreated {
		t.Fatalf("create skill expected 201, got %d body=%s", status, string(raw))
	}
	var created skillSingleResp
	harness.MustDecodeJSON(t, raw, &created)
	if created.Data.ID <= 0 || created.Data.Key != "go-code-review" || len(created.Data.Files) != 2 {
		t.Fatalf("unexpected created skill: %+v", created.Data)
	}

	// List with keyword filter (B2)
	status, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/skills?keyword=评审", token, nil)
	if status != http.StatusOK {
		t.Fatalf("list filtered skills expected 200, got %d body=%s", status, string(raw))
	}
	var listed skillListResp
	harness.MustDecodeJSON(t, raw, &listed)
	if listed.Data.Total != 1 || len(listed.Data.Items) != 1 || listed.Data.Items[0].Key != "go-code-review" {
		t.Fatalf("unexpected filtered skills: %+v", listed.Data)
	}

	// Get & Update skill (B3)
	getPath := fmt.Sprintf("/api/v1/skills/%d", created.Data.ID)
	status, _, raw = srv.DoJSON(t, http.MethodGet, getPath, token, nil)
	if status != http.StatusOK {
		t.Fatalf("get skill expected 200, got %d body=%s", status, string(raw))
	}

	updateBody := mustReadFixture(t, "update_skill.json")
	status, _, raw = srv.DoJSON(t, http.MethodPut, getPath, token, updateBody)
	if status != http.StatusOK {
		t.Fatalf("update skill expected 200, got %d body=%s", status, string(raw))
	}
	var updated skillSingleResp
	harness.MustDecodeJSON(t, raw, &updated)
	if updated.Data.Name != "Go 代码评审规范 v2" || len(updated.Data.Files) != 1 {
		t.Fatalf("unexpected updated skill: %+v", updated.Data)
	}

	// Delete skill (B4)
	status, _, raw = srv.DoJSON(t, http.MethodDelete, getPath, token, nil)
	if status != http.StatusOK {
		t.Fatalf("delete skill expected 200, got %d body=%s", status, string(raw))
	}

	// Confirm 404 after delete (E3)
	status, _, raw = srv.DoJSON(t, http.MethodGet, getPath, token, nil)
	if status != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d body=%s", status, string(raw))
	}
	_ = []struct{ spec string }{{spec: "B1"}, {spec: "B2"}, {spec: "B3"}, {spec: "B4"}}
}

func TestSpec005_E2_E3_ValidationAndConflicts(t *testing.T) {
	harness.ResetDB(t, "")
	srv := harness.StartServer(t, "")
	token := srv.SignToken(t, "tester")

	// Path traversal rejected (E2)
	badBody := mustReadFixture(t, "create_invalid_traversal.json")
	status, _, raw := srv.DoJSON(t, http.MethodPost, "/api/v1/skills", token, badBody)
	if status != http.StatusBadRequest {
		t.Fatalf("expected 400 for path traversal, got %d body=%s", status, string(raw))
	}
	var env apiEnvelope
	harness.MustDecodeJSON(t, raw, &env)
	if env.Code != 100400 {
		t.Fatalf("expected code 100400, got %d", env.Code)
	}

	// Duplicate key rejected with 409 (E3)
	validBody := mustReadFixture(t, "create_valid_skill.json")
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/skills", token, validBody)
	if status != http.StatusCreated {
		t.Fatalf("first create expected 201, got %d body=%s", status, string(raw))
	}
	status, _, raw = srv.DoJSON(t, http.MethodPost, "/api/v1/skills", token, validBody)
	if status != http.StatusConflict {
		t.Fatalf("duplicate key expected 409, got %d body=%s", status, string(raw))
	}
	harness.MustDecodeJSON(t, raw, &env)
	if env.Code != 100409 {
		t.Fatalf("expected code 100409, got %d", env.Code)
	}

	// Non-existent ID returns 404 (E3)
	status, _, raw = srv.DoJSON(t, http.MethodGet, "/api/v1/skills/999999", token, nil)
	if status != http.StatusNotFound {
		t.Fatalf("expected 404, got %d body=%s", status, string(raw))
	}
	_ = []struct{ spec string }{{spec: "E2"}, {spec: "E3"}}
}
