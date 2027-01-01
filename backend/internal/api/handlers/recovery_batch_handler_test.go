package handlers

import (
	"net/http"
	"strings"
	"testing"

	"gorm.io/gorm"
	backupruntime "xirang/backend/internal/backupasset/runtime"
)

func TestRecoveryFollowupExplicitDirectoryScope(t *testing.T) {
	req := recoveryFollowupRequest{SchemaVersion: 1, Action: "create", ExpectedTaskRevision: "123"}
	if req.valid() {
		t.Fatal("implicit directory-only copy accepted")
	}
	req.Scope = "directory_only"
	if !req.valid() {
		t.Fatal("explicit directory-only copy refused")
	}
	req.Action = "migrate"
	if req.valid() {
		t.Fatal("directory-only migration accepted")
	}
	req.Scope = ""
	if !req.valid() {
		t.Fatal("equivalent migration refused")
	}
}
func TestRecoveryBatchHandlerBoundary(t *testing.T) {
	h := NewRecoveryBatchHandler(&gorm.DB{}, &backupruntime.Runtime{}, nil)
	url := "/api/v1/recovery-jobs/" + strings.Repeat("a", 32) + "/followup"
	for _, role := range []string{"operator", "admin"} {
		router := guidedHandlerRouter(nil, nil, role)
		router.POST(batchPreflightPath, h.Preflight)
		router.POST(batchFollowupPath, h.Followup)
		router.GET(batchFollowupPath, h.GetFollowup)
		for _, tc := range []struct {
			method, url, body string
			status            int
		}{
			{http.MethodPost, batchPreflightPath, `{"schema_version":1,"items":[]}`, 400},
			{http.MethodPost, url, `{"schema_version":1,"action":"migrate"}`, 400},
			{http.MethodPost, url, `{"schema_version":1,"action":"create","expected_task_revision":"123","directory":"/unauthorized"}`, 400},
			{http.MethodPost, url, `{"schema_version":1,"action":"restore_only","action":"create"}`, 400},
			{http.MethodGet, url, "", 503},
		} {
			want := tc.status
			if role != "admin" {
				want = 403
			}
			resp := guidedHandlerRequest(router, tc.method, tc.url, tc.body, false)
			if resp.Code != want || strings.Contains(resp.Body.String(), "unauthorized") {
				t.Fatalf("%s %s %d: %s", role, tc.url, resp.Code, resp.Body)
			}
		}
	}
}
