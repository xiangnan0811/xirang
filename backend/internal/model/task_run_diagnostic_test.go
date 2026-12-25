package model

import (
	"strings"
	"testing"
)

func TestTaskRunDiagnosticFiltersUnknownValuesAndRetainsFalse(t *testing.T) {
	no := false
	raw := EncodeTaskRunDiagnostic(TaskRunDiagnostic{Stage: "admission", Reason: "/private/token", WriteStarted: &no})
	if strings.Contains(raw, "private") {
		t.Fatalf("unknown diagnostic value exposed: %s", raw)
	}
	got := DecodeTaskRunDiagnostic(raw)
	if got == nil || got.Stage != "admission" || got.Reason != "" || got.WriteStarted == nil || *got.WriteStarted || got.Verified != nil {
		t.Fatalf("unexpected diagnostic: %+v", got)
	}
	for _, raw := range []string{"", "not-json", `{"stage":"/private/path"}`} {
		if got := DecodeTaskRunDiagnostic(raw); got != nil {
			t.Fatalf("unexpected diagnostic from %q: %+v", raw, got)
		}
	}
}
