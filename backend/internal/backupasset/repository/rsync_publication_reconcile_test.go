package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/rs/zerolog"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
)

func TestRsyncCommittedComposedNamespaceWarning(t *testing.T) {
	for _, tc := range []struct {
		name     string
		composed bool
		proof    string
		wantWarn bool
	}{
		{name: "missing composed proof", composed: true, wantWarn: true},
		{name: "composed proof present", composed: true, proof: "sealed-proof"},
		{name: "ordinary point without proof", wantWarn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, claim, markerKey, fact := namespaceWarningFixture(t, tc.composed, tc.proof)
			var output bytes.Buffer
			oldLogger := logger.Log
			logger.Log = zerolog.New(&output)
			t.Cleanup(func() { logger.Log = oldLogger })

			outcome, err := fixture.service.commitReconciledRsyncManifest(context.Background(), claim, fixture.binding, markerKey, fact)
			if err != nil || outcome.State != backupasset.RecoveryPointCommitted {
				t.Fatalf("commit: outcome=%+v err=%v", outcome, err)
			}
			if _, err := fixture.service.commitReconciledRsyncManifest(context.Background(), claim, fixture.binding, markerKey, fact); err == nil {
				t.Fatal("replayed claim unexpectedly committed")
			}
			if !tc.wantWarn {
				if output.Len() != 0 {
					t.Fatalf("unexpected warning: %s", output.String())
				}
				return
			}
			var event map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil {
				t.Fatalf("expected exactly one JSON warning: %s: %v", output.String(), err)
			}
			reason := "composed_source_namespace_missing"
			if !tc.composed {
				reason = "rsync_source_namespace_missing"
			}
			if event["level"] != "warn" || event["module"] != "backup_repository" || event["reason"] != reason ||
				event["point_id"] != claim.point.ID || event["task_run_id"] != float64(claim.attempt.TaskRunID) {
				t.Fatalf("unexpected warning fields: %v", event)
			}
			if len(event) != 6 {
				t.Fatalf("unexpected warning fields: %v", event)
			}
		})
	}
}

func TestRsyncComposedNamespaceWarningOnlyAfterCommit(t *testing.T) {
	fixture, claim, markerKey, fact := namespaceWarningFixture(t, true, "")
	// A deferred foreign key forces the SQL COMMIT itself to fail after the
	// publication transaction has completed all of its ordinary writes.
	for _, statement := range []string{
		`CREATE TABLE warning_test_parent (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE warning_test_child (parent_id INTEGER REFERENCES warning_test_parent(id) DEFERRABLE INITIALLY DEFERRED)`,
		`CREATE TRIGGER warning_test_commit_failure AFTER UPDATE OF state ON recovery_points WHEN NEW.state = 'committed' BEGIN INSERT INTO warning_test_child(parent_id) VALUES (1); END`,
	} {
		if err := fixture.db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	var output bytes.Buffer
	oldLogger := logger.Log
	logger.Log = zerolog.New(&output)
	t.Cleanup(func() { logger.Log = oldLogger })
	if _, err := fixture.service.commitReconciledRsyncManifest(context.Background(), claim, fixture.binding, markerKey, fact); err == nil {
		t.Fatal("expected deferred constraint to reject commit")
	}
	if output.Len() != 0 {
		t.Fatalf("failed commit emitted a warning: %s", output.String())
	}
}

func TestRsyncComposedNamespaceWarningConcurrentClaims(t *testing.T) {
	fixture, claim, markerKey, fact := namespaceWarningFixture(t, true, "")
	var output bytes.Buffer
	oldLogger := logger.Log
	logger.Log = zerolog.New(zerolog.SyncWriter(&output))
	t.Cleanup(func() { logger.Log = oldLogger })

	start := make(chan struct{})
	results := make(chan error, 2)
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			_, err := fixture.service.commitReconciledRsyncManifest(context.Background(), claim, fixture.binding, markerKey, fact)
			results <- err
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent commits succeeded %d times", successes)
	}
	var event map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil || event["reason"] != "composed_source_namespace_missing" {
		t.Fatalf("expected one warning after concurrent commits: %s: %v", output.String(), err)
	}
}

func namespaceWarningFixture(t *testing.T, composed bool, proof string) (*rsyncPublicationFixture, rsyncVerifyingClaim, []byte, provider.RsyncTreeReconcileV1) {
	t.Helper()
	fixture := newRsyncPublicationFixture(t)
	execution, err := fixture.service.Prepare(context.Background(), fixture.run())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = execution.Abandon(backupasset.ErrPublicationSessionAbandoned) })
	state := execution.(*rsyncPublicationExecution)
	markerKey, err := fixture.service.rsyncMarkerKey(context.Background(), fixture.repository.ID)
	if err != nil {
		t.Fatal(err)
	}
	commit := provider.RsyncTreeCommitV1{
		LayoutVersion: 1, RepositoryID: state.attempt.RepositoryID, TaskRepositoryLinkID: state.attempt.TaskRepositoryLinkID,
		RecoveryPointID: state.attempt.RecoveryPointID, AttemptID: state.attempt.AttemptID, PublicationMode: state.attempt.PublicationMode,
		ManifestDigestAlgorithm: "sha256", ManifestDigest: strings.Repeat("1", 64), ManifestEntryCount: 1, LogicalBytes: 42,
		FidelityDigest: strings.Repeat("2", 64), SourceFingerprint: managedRsyncSourceFingerprint(markerKey, fixture.binding, state.attempt.RecoveryPointID),
		ProviderCommittedAt: fixture.now, CommitMarkerDigest: strings.Repeat("3", 64), ChildFenceDigest: rsyncChildFenceDigest(markerKey, state.childFence),
		PointDeadlineAt: state.attempt.PointDeadlineAt, RenameVerified: true, DirectoryFsyncVerified: true,
	}
	if _, err := execution.RecordProviderCommit(context.Background(), provider.NewRsyncTreeProviderCommit(commit)); err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", state.attempt.RecoveryPointID).
		Updates(map[string]any{"composed_source": composed, "encrypted_source_namespace": proof}).Error; err != nil {
		t.Fatal(err)
	}
	claim, err := fixture.service.claimRsyncVerifyingPoint(context.Background(), state.attempt.RecoveryPointID)
	if err != nil {
		t.Fatal(err)
	}
	fact := provider.RsyncTreeReconcileV1{
		State: provider.RsyncTreeReconcileFinal, Commit: &commit,
		Manifest: &provider.RsyncTreeManifestV1{
			DigestAlgorithm: commit.ManifestDigestAlgorithm, Digest: commit.ManifestDigest, EntryCount: commit.ManifestEntryCount,
			LogicalBytes: commit.LogicalBytes, FidelityDigest: commit.FidelityDigest,
		},
	}
	return fixture, claim, markerKey, fact
}
