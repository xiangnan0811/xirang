package handlers

import (
	"net/http"
	"testing"
)

func TestBackupGAReportEmitsEmptyCollectionsAndNullTime(t *testing.T) {
	for _, endpoint := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/settings/backup-assets/ga/readiness"},
		{http.MethodPost, "/api/v1/settings/backup-assets/ga/inventory"},
	} {
		response := performBackupGAHandlerRequest(t, &backupGAServiceFake{report: existingGAReport()}, "admin", endpoint.method, endpoint.path, "")
		payload := decodeBackupGAEnvelope(t, response)
		if payload["last_checked_at"] != nil || len(payload["issues"].([]any)) != 0 || len(payload["actions"].([]any)) != 0 {
			t.Fatalf("%s empty runtime fields=%v", endpoint.path, payload)
		}
	}
}
