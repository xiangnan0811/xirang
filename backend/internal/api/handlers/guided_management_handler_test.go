package handlers

import (
	"net/http"
	"strings"
	"testing"
)

func TestGuidedManagementIsValidatedAndPassedToIntent(t *testing.T) {
	planID, preflightID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	service := &guidedHandlerFake{launchDigest: strings.Repeat("d", 64)}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	path := "/api/v1/recovery-plans/" + planID + "/guided-intent"
	body := `{"schema_version":1,"expected_plan_revision":"1","preflight_id":"` + preflightID + `","destination":"app","start_after_restore":true,"management":"compose"}`
	response := guidedHandlerRequest(router, http.MethodPost, path, body, false)
	if response.Code != http.StatusOK || service.lastRequest.Management != "compose" {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	response = guidedHandlerRequest(router, http.MethodPost, path, strings.Replace(body, `"compose"`, `"other"`, 1), false)
	if response.Code != http.StatusBadRequest || service.intentCalls != 1 {
		t.Fatalf("invalid management status=%d calls=%d", response.Code, service.intentCalls)
	}
	response = guidedHandlerRequest(router, http.MethodPost, path, strings.Replace(body, `"compose"`, `null`, 1), false)
	if response.Code != http.StatusBadRequest || service.intentCalls != 1 {
		t.Fatalf("null management status=%d calls=%d", response.Code, service.intentCalls)
	}
}
