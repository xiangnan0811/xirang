package handlers

import (
	"net/http"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recovery"
)

func TestGuidedHistoryValidatesFiltersAndOwner(t *testing.T) {
	service := &guidedHandlerFake{}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	for _, query := range []string{"?status=other", "?status=all&status=active", "?limit=101", "?task_id=-1", "?target_node_id=0", "?from=bad", "?q=%20x", "?unexpected=1", "?recovery_point_id=invalid"} {
		response := guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs"+query, "", false)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("query %q: status=%d body=%s", query, response.Code, response.Body.String())
		}
	}
	if service.historyCalls != 0 {
		t.Fatal("invalid filter reached service")
	}
	response := guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs?status=history&target_node_id=9&task_id=3&limit=2&q=backup", "", false)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"items":[]`) || service.historyOwner != 7 || service.historyFilter.TaskID != 3 || service.historyFilter.TargetNodeID != 9 || service.historyFilter.Limit != 2 {
		t.Fatalf("status=%d body=%s filter=%+v", response.Code, response.Body.String(), service.historyFilter)
	}
	operator := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "operator")
	response = guidedHandlerRequest(operator, http.MethodGet, "/api/v1/recovery-jobs", "", false)
	if response.Code != http.StatusForbidden || service.historyCalls != 1 {
		t.Fatal("non-admin reached history")
	}
}

func TestGuidedActionUsesCurrentOwnerAndMasksMissingJob(t *testing.T) {
	service := &guidedHandlerFake{}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	id := strings.Repeat("a", 32)
	for _, path := range []string{"/api/v1/recovery-jobs/" + id + "/recheck", "/api/v1/recovery-plans/" + id + "/launch-preview"} {
		response := guidedHandlerRequest(router, http.MethodPost, path, `{}`, false)
		if response.Code != http.StatusOK || service.probeOwner != 7 || service.probeID != id || !strings.Contains(response.Body.String(), `"schema_version":1`) {
			t.Fatalf("path=%s status=%d body=%s", path, response.Code, response.Body.String())
		}
	}
	service.err = recovery.ErrRecoveryAPIConflict
	response := guidedHandlerRequest(router, http.MethodPost, "/api/v1/recovery-plans/"+id+"/launch-preview", `{}`, false)
	if response.Code != http.StatusConflict {
		t.Fatalf("preflight conflict status=%d body=%s", response.Code, response.Body.String())
	}
	service.err = backupasset.ErrNotFound
	response = guidedHandlerRequest(router, http.MethodPost, "/api/v1/recovery-jobs/"+id+"/recheck", `{}`, false)
	if response.Code != http.StatusNotFound {
		t.Fatalf("foreign job status=%d", response.Code)
	}
	calls := service.probeCalls
	operator := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "operator")
	response = guidedHandlerRequest(operator, http.MethodPost, "/api/v1/recovery-jobs/"+id+"/recheck", `{}`, false)
	if response.Code != http.StatusForbidden || service.probeCalls != calls {
		t.Fatal("non-admin reached probe")
	}
}

func TestGuidedActionRejectsInvalidBodyBeforeService(t *testing.T) {
	service := &guidedHandlerFake{}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	id := strings.Repeat("a", 32)
	for _, path := range []string{"/api/v1/recovery-jobs/" + id + "/recheck", "/api/v1/recovery-plans/" + id + "/launch-preview"} {
		for _, body := range []string{"null", `{"unexpected":true}`, `{} {}`} {
			response := guidedHandlerRequest(router, http.MethodPost, path, body, false)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("path=%s body=%s status=%d", path, body, response.Code)
			}
		}
	}
}
