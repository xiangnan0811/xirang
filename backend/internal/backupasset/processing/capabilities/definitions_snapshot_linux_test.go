//go:build linux

package capabilities

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefinitionSnapshotAndRestartCandidate(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	accept := func(DefinitionSet) error { return nil }
	if _, err := store.initialize(seed, accept); err != nil {
		t.Fatal(err)
	}
	source := definitionFixtureSource(t, store.root, 2, now.Add(-time.Hour), "snapshot")
	original := filepath.Join(source, "daily.cvd")
	changed := false
	store.verifySignature = func(path string) error {
		if !changed {
			changed = true
			if err := os.WriteFile(original, definitionFixtureCVD("daily.cvd", 9, now, "replaced"), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	status, err := store.stage(source, seed, accept)
	if err != nil || status.Candidate.DailyVersion != 2 {
		t.Fatalf("snapshot was replaced: %+v %v", status, err)
	}
	set := status.Candidate
	actual, _, err := store.inspect(set.Fingerprint, seed)
	if err != nil || !sameDefinition(actual, set) {
		t.Fatalf("snapshot invalid: %+v %v", actual, err)
	}
	status, err = store.initialize(seed, func(DefinitionSet) error { return ErrInvalidInvocation })
	if err != nil || status.Candidate.Fingerprint != "" || status.Active.Fingerprint != seed {
		t.Fatalf("restart accepted failed trial scan: %+v %v", status, err)
	}
	if _, err = os.Stat(store.bundle(set.Fingerprint)); !os.IsNotExist(err) {
		t.Fatalf("unconfirmed candidate not cleaned: %v", err)
	}
}

func TestDefinitionRejectsForgedOuterVersion(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	accept := func(DefinitionSet) error { return nil }
	if _, err := store.initialize(seed, accept); err != nil {
		t.Fatal(err)
	}
	source := definitionFixtureSource(t, store.root, 2, now.Add(-time.Hour), "authentic")
	path := filepath.Join(source, "daily.cvd")
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	payload = bytes.Replace(payload, []byte(":2:1:90:"), []byte(":3:1:90:"), 1)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err = store.stage(source, seed, accept); err == nil {
		t.Fatal("accepted outer version not authenticated by archive")
	}
	status, err := store.read()
	if err != nil || status.Active.Fingerprint != seed || status.Candidate.Fingerprint != "" {
		t.Fatalf("forged header changed status: %+v %v", status, err)
	}
}

func TestDefinitionCandidateDiscardPreservesWatermark(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	accept := func(DefinitionSet) error { return nil }
	if _, err := store.initialize(seed, accept); err != nil {
		t.Fatal(err)
	}
	source := definitionFixtureSource(t, store.root, 3, now.Add(-time.Hour), "candidate")
	status, err := store.stage(source, seed, accept)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.discard(seed); err == nil {
		t.Fatal("discard accepted wrong fingerprint")
	}
	status, err = store.discard(status.Candidate.Fingerprint)
	if err != nil || status.Candidate.Fingerprint != "" || status.Active.Fingerprint != seed {
		t.Fatalf("discard: %+v %v", status, err)
	}
	replay := definitionFixtureSource(t, store.root, 2, now.Add(-2*time.Hour), "replay")
	if _, err := store.stage(replay, seed, accept); err == nil {
		t.Fatal("discard lost anti-replay watermark")
	}
}
