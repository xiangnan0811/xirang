package ga

import (
	"errors"
	"testing"
)

func TestEnablementRequiresCompleteReadyInventory(t *testing.T) {
	ready := ReadinessSnapshot{Class: InstallationExisting, Status: ReadinessReady, InventoryComplete: true, InventoryDigest: "current-digest", ExportRootValid: true, KeyDomainsReady: true}
	for _, tc := range []struct {
		name    string
		change  func(*ReadinessSnapshot)
		allowed bool
	}{
		{"existing", func(*ReadinessSnapshot) {}, true},
		{"fresh", func(s *ReadinessSnapshot) { s.Class = InstallationFresh }, true},
		{"historically acknowledged", func(s *ReadinessSnapshot) { s.Status = ReadinessAcknowledged }, true},
		{"incomplete", func(s *ReadinessSnapshot) { s.InventoryComplete = false }, false},
		{"missing digest", func(s *ReadinessSnapshot) { s.InventoryDigest = "" }, false},
		{"invalid root", func(s *ReadinessSnapshot) { s.ExportRootValid = false }, false},
		{"unavailable keys", func(s *ReadinessSnapshot) { s.KeyDomainsReady = false }, false},
		{"blocked", func(s *ReadinessSnapshot) { s.Status = ReadinessBlocked }, false},
		{"unknown class", func(s *ReadinessSnapshot) { s.Class = "unknown" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := ready
			tc.change(&snapshot)
			err := EvaluateEnablement(snapshot)
			if tc.allowed && err != nil || !tc.allowed && !errors.Is(err, ErrEnablementBlocked) {
				t.Fatalf("snapshot=%+v err=%v allowed=%t", snapshot, err, tc.allowed)
			}
		})
	}
}
