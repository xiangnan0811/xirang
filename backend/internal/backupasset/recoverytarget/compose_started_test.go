package recoverytarget

import (
	"encoding/json"
	"testing"
)

func TestComposeReceiptPreservesStoppedAndUnknownState(t *testing.T) {
	for _, tc := range []struct {
		name    string
		started *bool
	}{
		{name: "running", started: new(true)},
		{name: "stopped", started: new(false)},
		{name: "unknown", started: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := LaunchServiceEvidence{Service: "app", Started: tc.started}
			data, err := json.Marshal(original)
			if err != nil {
				t.Fatal(err)
			}
			var roundTrip LaunchServiceEvidence
			if err := json.Unmarshal(data, &roundTrip); err != nil {
				t.Fatal(err)
			}
			if (roundTrip.Started == nil) != (tc.started == nil) || (tc.started != nil && *roundTrip.Started != *tc.started) {
				t.Fatalf("startup state did not survive receipt encoding: %s", data)
			}
		})
	}
}
