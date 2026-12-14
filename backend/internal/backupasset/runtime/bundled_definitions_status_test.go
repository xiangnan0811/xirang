package runtime

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/processing/capabilities"
)

func TestBundledDefinitionsStatusProjectsOnlyConfirmedDefinitions(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	active := capabilities.DefinitionSet{Fingerprint: strings.Repeat("a", 64), DailyVersion: 12, BuiltAt: now.Add(-time.Hour)}
	candidate := capabilities.DefinitionSet{Fingerprint: strings.Repeat("b", 64), DailyVersion: 13, BuiltAt: now}
	status := capabilities.DefinitionStatus{Active: active, Candidate: candidate, CheckedAt: now, NextCheck: now.Add(time.Hour), Failure: "private /path stderr token"}
	got := projectBundledDefinitionsStatus(status, nil, now, active.Fingerprint)
	if got.State != "updating" || got.DailyVersion != 12 || got.BuiltAt == nil || !got.BuiltAt.Equal(active.BuiltAt) || !got.LastUpdateFailed {
		t.Fatalf("candidate must not replace active: %+v", got)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"private", "/path", "stderr", "token", active.Fingerprint, candidate.Fingerprint} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("status leaked %q: %s", forbidden, encoded)
		}
	}
	status.Candidate = capabilities.DefinitionSet{}
	if got := projectBundledDefinitionsStatus(status, nil, now, active.Fingerprint); got.State != "current" || !got.LastUpdateFailed {
		t.Fatalf("failed update must preserve current active status: %+v", got)
	}
	for _, test := range []struct {
		age  time.Duration
		want string
	}{
		{5*24*time.Hour - time.Second, "current"},
		{5 * 24 * time.Hour, "expiring"},
		{7*24*time.Hour - time.Second, "expiring"},
		{7 * 24 * time.Hour, "expired"},
		{-time.Second, "unavailable"},
	} {
		status.Active.BuiltAt = now.Add(-test.age)
		if got := projectBundledDefinitionsStatus(status, nil, now, active.Fingerprint); got.State != test.want {
			t.Fatalf("age %v: got %+v, want %s", test.age, got, test.want)
		}
	}
	status.Active.BuiltAt = now.Add(-8 * 24 * time.Hour)
	status.ActiveInvalid = true
	if got := projectBundledDefinitionsStatus(status, nil, now, active.Fingerprint); got.State != "unavailable" || got.BuiltAt != nil || got.DailyVersion != 0 {
		t.Fatalf("invalid active = %+v", got)
	}
	status.ActiveInvalid = false
	status.Active.BuiltAt = now.Add(-time.Hour)
	if got := projectBundledDefinitionsStatus(status, nil, now, candidate.Fingerprint); got.State != "unavailable" || got.BuiltAt != nil || got.DailyVersion != 0 {
		t.Fatalf("unconfirmed active = %+v", got)
	}
	if got := projectBundledDefinitionsStatus(status, errors.New("private error"), now, active.Fingerprint); got.State != "unavailable" || got.BuiltAt != nil || got.CheckedAt != nil {
		t.Fatalf("unreadable status = %+v", got)
	}
}
