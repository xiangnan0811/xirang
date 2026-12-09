package handlers

import (
	"net/http"
	"testing"

	"xirang/backend/internal/backupasset/ga"
)

func TestBackupGAReportCanEnableUsesReadinessGate(t *testing.T) {
	cases := []struct {
		name   string
		change func(*ga.ReadinessSnapshot)
		want   bool
	}{
		{"unacknowledged", func(*ga.ReadinessSnapshot) {}, false},
		{"prior empty enablement", func(s *ga.ReadinessSnapshot) { s.PriorEmptyEnablement = true }, true},
		{"current acknowledgment", func(s *ga.ReadinessSnapshot) {
			s.Status = ga.ReadinessAcknowledged
			s.AcknowledgedDigest = s.InventoryDigest
		}, true},
		{"stale acknowledgment", func(s *ga.ReadinessSnapshot) { s.Status = ga.ReadinessAcknowledged; s.AcknowledgedDigest = "old" }, false},
		{"prior empty with bad keys", func(s *ga.ReadinessSnapshot) { s.PriorEmptyEnablement = true; s.KeyDomainsReady = false }, false},
		{"prior empty with bad root", func(s *ga.ReadinessSnapshot) { s.PriorEmptyEnablement = true; s.ExportRootValid = false }, false},
		{"prior empty with incomplete inventory", func(s *ga.ReadinessSnapshot) { s.PriorEmptyEnablement = true; s.InventoryComplete = false }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := existingGAReport()
			tc.change(&report.Snapshot)
			for _, endpoint := range []struct{ method, path string }{
				{http.MethodGet, "/api/v1/settings/backup-assets/ga/readiness"},
				{http.MethodPost, "/api/v1/settings/backup-assets/ga/inventory"},
			} {
				response := performBackupGAHandlerRequest(t, &backupGAServiceFake{report: report}, "admin", endpoint.method, endpoint.path, "")
				payload := decodeBackupGAEnvelope(t, response)
				if got, ok := payload["can_enable"].(bool); !ok || got != tc.want {
					t.Fatalf("%s can_enable=%v, want %t", endpoint.path, payload["can_enable"], tc.want)
				}
			}
		})
	}
}
