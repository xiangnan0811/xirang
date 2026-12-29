package recovery

import (
	"context"
	"errors"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestRecoveryWorkspaceRetryAfterRemoval(t *testing.T) {
	f := newRecoveryResultLifecycleFixture(t)
	ctx := context.Background()
	drained, _ := f.prepareWorkspaceCleanupDrained(t, "cleanup-owner")
	validated, err := f.service.ValidateRecoveryWorkspaceCleanup(ctx, drained)
	if err != nil {
		t.Fatal(err)
	}
	f.target.removal = OwnedJobDirRemoval{Complete: true, RemovedEntries: 1, ProgressDigest: framedDigest("xirang/recovery/r59-deleted-validation/v1", validated.JobID)}
	progress, err := f.service.AdvanceRecoveryWorkspaceCleanup(ctx, validated)
	if err != nil || progress.Phase != CleanupPhaseDeleted {
		t.Fatalf("removal %v %v", progress, err)
	}
	validated.Phase = CleanupPhaseDeleted
	f.target.err = ErrRecoveryTargetUnavailable
	if _, err := f.service.AdvanceRecoveryWorkspaceCleanup(ctx, validated); !errors.Is(err, ErrRecoveryTargetUnavailable) {
		t.Fatalf("missing final evidence: %v", err)
	}
	var failed model.BackupAssetRecoveryJob
	if err := f.db.Where("id = ?", validated.JobID).Take(&failed).Error; err != nil {
		t.Fatal(err)
	}
	if failed.WorkspaceCleanupReason != "access" || failed.WorkspaceCleanupRetryAt == nil || failed.WorkspaceCleanupPhase != string(CleanupPhaseDeleted) || failed.WorkspacePhase != string(WorkspacePhaseCleanupDue) {
		t.Fatal("lost final validation retry")
	}
	f.now = *failed.WorkspaceCleanupRetryAt
	f.target.err = nil
	resumed, err := f.service.ClaimWorkspaceCleanup(ctx, ClaimRecoveryWorkspaceCleanupRequest{JobID: validated.JobID, WorkerID: "new-owner"})
	if err != nil || resumed.Phase != CleanupPhaseDeleted {
		t.Fatalf("resume %v", err)
	}
	progress, err = f.service.AdvanceRecoveryWorkspaceCleanup(ctx, resumed)
	if err != nil || progress.Phase != CleanupPhaseTombstoned || f.target.removeCalls != 1 || f.target.removedValidationCalls != 2 {
		t.Fatalf("final validation replay: %v %v", progress, err)
	}
}

func TestRecoveryWorkspaceRetrySQLite(t *testing.T) {
	testWorkspaceRetry(t, newRecoveryResultLifecycleFixture(t))
}

func TestRecoveryWorkspaceRetryPostgres(t *testing.T) {
	testWorkspaceRetry(t, newRecoveryResultLifecyclePostgresFixture(t))
}

func testWorkspaceRetry(t *testing.T, f *recoveryResultLifecycleFixture) {
	t.Helper()
	ctx := context.Background()
	claim, before := f.prepareWorkspaceCleanupDrained(t, "first-owner")
	var plan model.BackupAssetRecoveryPlan
	if err := f.db.Where("id = ?", before.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	api := APIService{db: f.db, now: func() time.Time { return f.now }}
	for _, test := range []struct {
		cause  error
		reason string
		delay  time.Duration
	}{
		{errWorkspaceMarkerMissing, "marker_missing", time.Hour},
		{context.DeadlineExceeded, "timeout", 20 * time.Minute},
		{ErrRecoveryTargetUnavailable, "access", 40 * time.Minute},
		{errors.New("RAW_CLEANUP_TARGET_PRIVATE"), "unconfirmed", time.Hour},
		{errWorkspaceMissing, "workspace_missing", 8 * time.Hour},
	} {
		f.target.err = test.cause
		_, err := f.service.ValidateRecoveryWorkspaceCleanup(ctx, claim)
		assertSanitizedCleanupValidationFailure(t, err)
		var job model.BackupAssetRecoveryJob
		if err := f.db.Where("id = ?", claim.JobID).Take(&job).Error; err != nil {
			t.Fatal(err)
		}
		assertCleanupExecutionProvenanceUnchanged(t, before, job)
		if job.WorkspaceCleanupReason != test.reason || job.WorkspaceCleanupRetryAt == nil || !job.WorkspaceCleanupRetryAt.Equal(f.now.Add(test.delay)) || job.WorkspaceCleanupOwner != "" || job.WorkspaceCleanupPhase != string(CleanupPhaseDrained) || job.State != before.State || job.FailureCategory != before.FailureCategory || f.target.removeCalls != 0 {
			t.Fatalf("unexpected failure projection: %q %v", job.WorkspaceCleanupReason, job.WorkspaceCleanupRetryAt)
		}
		view, err := api.ProjectJob(ctx, plan.RequesterID, claim.JobID)
		if err != nil || view.WorkspaceCleanup == nil || view.WorkspaceCleanup.Reason != test.reason || view.WorkspaceCleanup.Status != "retry" || view.WorkspaceCleanup.RetryAt == nil || !view.WorkspaceCleanup.RetryAt.Equal(*job.WorkspaceCleanupRetryAt) {
			t.Fatalf("owner view: %v %v", view.WorkspaceCleanup, err)
		}
		if _, err := api.ProjectJob(ctx, plan.RequesterID+1, claim.JobID); !errors.Is(err, ErrRecoveryAPIObjectNotFound) {
			t.Fatalf("foreign view: %v", err)
		}
		f.now = job.WorkspaceCleanupRetryAt.Add(-time.Microsecond)
		request := ClaimRecoveryWorkspaceCleanupRequest{JobID: claim.JobID, WorkerID: "next-owner"}
		if candidates, err := f.service.ListScheduledCleanupCandidates(ctx, 1); err != nil || len(candidates) != 0 {
			t.Fatalf("early schedule: %v %v", candidates, err)
		}
		if _, err := f.service.ClaimWorkspaceCleanup(ctx, request); !errors.Is(err, ErrRecoveryResultCleanupConflict) {
			t.Fatalf("early claim: %v", err)
		}
		f.now = *job.WorkspaceCleanupRetryAt
		if candidates, err := f.service.ListScheduledCleanupCandidates(ctx, 1); err != nil || len(candidates) != 1 || candidates[0].ID != claim.JobID {
			t.Fatalf("due schedule: %v %v", candidates, err)
		}
		fresh, err := f.service.ClaimWorkspaceCleanup(ctx, request)
		if err != nil || fresh.Phase != CleanupPhaseDrained || fresh.CleanupFence <= claim.CleanupFence || fresh.NodeFence <= claim.NodeFence {
			t.Fatalf("new authority: %v", err)
		}
		if _, err := f.service.ValidateRecoveryWorkspaceCleanup(ctx, claim); !errors.Is(err, ErrRecoveryResultCleanupConflict) {
			t.Fatalf("stale validation: %v", err)
		}
		claim = fresh
	}
	f.target.err = nil
	if validated, err := f.service.ValidateRecoveryWorkspaceCleanup(ctx, claim); err != nil || validated.Phase != CleanupPhaseValidated {
		t.Fatalf("revalidation: %v", err)
	}
	view, err := api.ProjectJob(ctx, plan.RequesterID, claim.JobID)
	if err != nil || view.WorkspaceCleanup == nil || view.WorkspaceCleanup.Status != "pending" || view.WorkspaceCleanup.Reason != "" {
		t.Fatalf("stale retry: %v %v", view.WorkspaceCleanup, err)
	}
}
