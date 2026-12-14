//go:build linux

package capabilities

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDefinitionRepairSameFingerprint(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	accept := func(DefinitionSet) error { return nil }
	if _, err := store.initialize(seed, accept); err != nil {
		t.Fatal(err)
	}
	source := definitionFixtureSource(t, store.root, 2, now.Add(-time.Hour), "active")
	status, err := store.stage(source, seed, accept)
	if err != nil {
		t.Fatal(err)
	}
	active := status.Candidate
	status, err = store.confirm(active.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	previous := status.Previous
	newer := definitionFixtureSource(t, store.root, 3, now.Add(-time.Minute), "unconfirmed")
	status, err = store.stage(newer, seed, accept)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.discard(status.Candidate.Fingerprint); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.bundle(active.Fingerprint), "clamav", "daily.cvd")
	if err = os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("damaged"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	oldReader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = oldReader.Close() }()
	oldDirectory, err := os.Open(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = oldDirectory.Close() }()
	status, err = store.rollback(seed, accept)
	if err != nil || !status.ActiveInvalid || status.Candidate.Fingerprint != "" {
		t.Fatalf("invalidate: %+v %v", status, err)
	}
	verified := 0
	store.verifySignature = func(string) error { verified++; return nil }
	_, err = store.stage(source, seed, func(DefinitionSet) error { return context.Canceled })
	if !errors.Is(err, context.Canceled) || verified != 3 {
		t.Fatalf("cancel repair: %v, verifications %d", err, verified)
	}
	if _, _, err := store.inspect(active.Fingerprint, seed); err == nil {
		t.Fatal("canceled trial left repaired bundle published")
	}
	persisted, err := store.read()
	if err != nil || !persisted.ActiveInvalid || persisted.Candidate.Fingerprint != "" {
		t.Fatalf("canceled repair changed status: %+v %v", persisted, err)
	}
	verified = 0
	status, err = store.stage(source, seed, func(set DefinitionSet) error {
		if !sameDefinition(set, active) {
			t.Fatal("trial received wrong identity")
		}
		_, _, err := store.inspect(set.Fingerprint, seed)
		return err
	})
	if err != nil || verified != 3 || !status.ActiveInvalid || !sameDefinition(status.Candidate, active) {
		t.Fatalf("repair: %+v %v verifications=%d", status, err, verified)
	}
	fd, err := unix.Openat(int(oldDirectory.Fd()), "daily.cvd", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("old scanner cannot open its database: %v", err)
	}
	_ = unix.Close(fd)
	old, err := io.ReadAll(oldReader)
	if err != nil || string(old) != "damaged" {
		t.Fatalf("old reader changed: %q %v", old, err)
	}
	status, err = store.confirm(active.Fingerprint)
	if err != nil || status.ActiveInvalid || status.Candidate.Fingerprint != "" || !sameDefinition(status.Previous, previous) {
		t.Fatalf("confirm repair: %+v %v", status, err)
	}
	if _, err = store.stage(source, seed, accept); err != nil {
		t.Fatalf("unchanged repaired active: %v", err)
	}
	replay := definitionFixtureSource(t, store.root, 2, now.Add(-time.Hour), "replay")
	if _, err = store.stage(replay, seed, accept); err == nil {
		t.Fatal("repair lowered watermark")
	}
}

func TestDefinitionUnchangedSourceRequiresIntactActive(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	accept := func(DefinitionSet) error { return nil }
	if _, err := store.initialize(seed, accept); err != nil {
		t.Fatal(err)
	}
	source := definitionFixtureSource(t, store.root, 2, now.Add(-time.Hour), "unchanged")
	status, err := store.stage(source, seed, accept)
	if err != nil {
		t.Fatal(err)
	}
	status, err = store.confirm(status.Candidate.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	store.verifySignature = func(string) error { calls++; return nil }
	status, err = store.stage(source, seed, func(DefinitionSet) error { t.Fatal("unchanged scan"); return nil })
	if err != nil || calls != 0 || status.Candidate.Fingerprint != "" {
		t.Fatalf("unchanged check: %+v %v calls=%d", status, err, calls)
	}
	path := filepath.Join(store.bundle(status.Active.Fingerprint), "clamav", "daily.cvd")
	if err = os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("damaged"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err = store.stage(source, seed, accept); err == nil || calls != 3 {
		t.Fatalf("corrupted active skipped validation: %v calls=%d", err, calls)
	}
}

func TestDefinitionRollbackCancellationLeavesStatus(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	accept := func(DefinitionSet) error { return nil }
	if _, err := store.initialize(seed, accept); err != nil {
		t.Fatal(err)
	}
	for version := 2; version <= 3; version++ {
		source := definitionFixtureSource(t, store.root, version, now.Add(time.Duration(-4+version)*time.Hour), "version")
		status, err := store.stage(source, seed, accept)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.confirm(status.Candidate.Fingerprint); err != nil {
			t.Fatal(err)
		}
	}
	before, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.rollback(seed, func(DefinitionSet) error { return context.DeadlineExceeded }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("rollback cancellation: %v", err)
	}
	after, err := store.read()
	before.ActiveInvalid = true
	if err != nil || after.DefinitionStatus != before.DefinitionStatus {
		t.Fatalf("cancelled rollback lost invalidation or changed candidate: %+v %v", after.DefinitionStatus, err)
	}
}

func TestDefinitionCancellationPreservesCandidate(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	accept := func(DefinitionSet) error { return nil }
	if _, err := store.initialize(seed, accept); err != nil {
		t.Fatal(err)
	}
	source := definitionFixtureSource(t, store.root, 2, now.Add(-time.Hour), "candidate")
	status, err := store.stage(source, seed, accept)
	if err != nil {
		t.Fatal(err)
	}
	before := status.Candidate
	if _, err = store.initialize(seed, func(DefinitionSet) error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatalf("initialize cancellation: %v", err)
	}
	after, err := store.read()
	if err != nil || !sameDefinition(after.Candidate, before) || after.ActiveInvalid {
		t.Fatalf("candidate lost: %+v %v", after, err)
	}
}
