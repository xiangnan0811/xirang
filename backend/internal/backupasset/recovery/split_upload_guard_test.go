package recovery

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

type blockedSplitWrite struct {
	recoveryTargetSFTPFile
	started chan struct{}
	resume  chan struct{}
	writes  atomic.Int32
}

func (f *blockedSplitWrite) Write(b []byte) (int, error) {
	if f.writes.Add(1) == 1 {
		close(f.started)
		<-f.resume
	}
	return len(b), nil
}
func TestSplitCancellationJoinsWriterSQLite(t *testing.T) {
	testSplitCancellation(t, newAuthorizationReceiptServiceFixture(t, AuthorizationReceiptExecute))
}
func TestSplitCancellationJoinsWriterPostgres(t *testing.T) {
	testSplitCancellation(t, newAuthorizationReceiptPostgresServiceFixture(t, AuthorizationReceiptExecute))
}
func testSplitCancellation(t *testing.T, fixture *authorizationReceiptServiceFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	granted, err := fixture.service.Authorize(ctx, fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	c := newRecoveryWorkerCoordinator(t, fixture)
	claim, err := c.claimJob(ctx, granted.JobID, "split-worker")
	if err != nil {
		t.Fatal(err)
	}
	initialPermit, err := c.PrepareFirstWrite(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	var job model.BackupAssetRecoveryJob
	if err := fixture.db.First(&job, "id = ?", claim.JobID).Error; err != nil {
		t.Fatal(err)
	}
	y := job.TargetNodeID + 1
	if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", job.PlanID).UpdateColumn("database_target_node_id", y).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.BackupAssetRecoveryNodeLease{}).Where("id = ?", claim.NodeLeaseID).UpdateColumn("database_node_id", y).Error; err != nil {
		t.Fatal(err)
	}
	transfer, release, err := beginSplitUpload(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	permit := GuidedDeliveryPermit{validate: func(ctx context.Context) error { return ctx.Err() }}
	transfer = context.WithValue(transfer, splitUploadPermitKey{}, permit)
	file := &blockedSplitWrite{started: make(chan struct{}), resume: make(chan struct{})}
	var resumed bool
	defer func() {
		if !resumed {
			close(file.resume)
		}
	}()
	finished := make(chan error, 1)
	go func() {
		defer release()
		chunk := make([]byte, 2<<20)
		writer := guidedObservedUploadWriter{ctx: transfer, file: file}
		for range 2 {
			if n, err := writer.Write(chunk); err != nil || n != len(chunk) {
				finished <- err
				return
			}
		}
		finished <- io.ErrUnexpectedEOF
	}()
	select {
	case <-file.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	request := CancelRecoveryJobRequest{RequesterID: fixture.request.RequesterID, JobID: job.ID, ExpectedRevision: job.TransitionRevision}
	stale := request
	stale.ExpectedRevision++
	if err := c.CancelOwnedJob(ctx, stale); !errors.Is(err, ErrRecoveryWorkerFenceLost) || transfer.Err() != nil {
		t.Fatalf("stale request interrupted upload: %v", err)
	}
	foreign := request
	foreign.RequesterID++
	if err := c.CancelOwnedJob(ctx, foreign); !errors.Is(err, ErrRecoveryWorkerObjectNotFound) || transfer.Err() != nil {
		t.Fatalf("foreign request interrupted upload: %v", err)
	}
	canceled := make(chan error, 1)
	go func() { canceled <- c.CancelOwnedJob(ctx, request) }()
	select {
	case <-transfer.Done():
	case err := <-canceled:
		t.Fatalf("returned before draining %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	admission := splitLeaseTestAdmission{now: func() time.Time { return fixture.now }}
	for _, id := range []uint{job.TargetNodeID, y} {
		if err := admission.AdmitRecoveryTx(ctx, fixture.db, id); !errors.Is(err, task.ErrNodeWriteConflict) {
			t.Fatalf("node %d released before closing write: %v", id, err)
		}
	}
	select {
	case err := <-canceled:
		t.Fatalf("premature terminal outcome %v", err)
	default:
	}
	close(file.resume)
	resumed = true
	if err := <-finished; !errors.Is(err, context.Canceled) || file.writes.Load() != 1 {
		t.Fatalf("old attempt wrote after cancel: count=%d err=%v", file.writes.Load(), err)
	}
	if err := <-canceled; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.First(&job, "id = ?", claim.JobID).Error; err != nil || job.State != string(JobStateNeedsAttention) || job.WorkspacePhase != string(WorkspacePhaseCleanupDue) {
		t.Fatalf("wrong cleanup handoff %v %s %s", err, job.State, job.WorkspacePhase)
	}
	for _, id := range []uint{job.TargetNodeID, y} {
		if err := admission.AdmitRecoveryTx(ctx, fixture.db, id); err != nil {
			t.Fatalf("node %d not released: %v", id, err)
		}
	}
	if err := initialPermit.ValidateAt(fixture.now); !errorsIsTargetPermit(err) {
		t.Fatalf("old write permit still valid: %v", err)
	}
	if _, err := c.Heartbeat(ctx, claim); !errors.Is(err, ErrRecoveryWorkerFenceLost) {
		t.Fatalf("canceled attempt renewed its lease: %v", err)
	}
}
