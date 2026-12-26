package retention

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func TestRetentionWorkerClaimLeaseDrain(t *testing.T) {
	runRetentionWorkerClaimLeaseDrain(t, nil)
}

func TestRetentionWorkerClaimLeaseDrainPostgres(t *testing.T) {
	requireRetentionBehaviorPostgresDSN(t)
	runRetentionWorkerClaimLeaseDrain(t, newLifecycleCoordinatorPostgresTestDB(t))
}

func runRetentionWorkerClaimLeaseDrain(t *testing.T, db *gorm.DB) {
	t.Helper()
	fixture := newRetentionWorkerFixture(t, retentionWorkerFixtureOptions{
		enabled: true, interval: 30 * time.Second, batchSize: 1, eligiblePoints: 1, db: db,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	selection, err := fixture.worker.policies.Select(ctx, SelectionRequest{
		PolicyID: fixture.policyID, ExpectedRevision: 1, EvaluatedAt: fixture.clock, Limit: 1,
	})
	if err != nil || len(selection.Points) != 1 {
		t.Fatalf("select point: selection=%+v err=%v", selection, err)
	}
	request := ClaimRequest{RecoveryPointID: selection.Points[0].RecoveryPointID,
		Operation: backupasset.LifecycleRetentionExpire, PolicySelection: &selection}

	inTransaction := make(chan struct{})
	continueTransaction := make(chan struct{})
	fixture.worker.SetClaimAdmission(func(ctx context.Context, _ *gorm.DB, _ string) error {
		close(inTransaction)
		select {
		case <-continueTransaction:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	type releaseResult struct {
		count int64
		err   error
	}
	released := make(chan releaseResult, 1)
	secondAcquiring := make(chan struct{})
	drainDone := make(chan struct{})
	denied := errors.New("claim admission closed")
	var acquisitions atomic.Int32
	fixture.worker.SetClaimLease(func(ctx context.Context) (func(), error) {
		if acquisitions.Add(1) == 1 {
			return func() {
				var count int64
				err := fixture.db.Model(&model.RecoveryPointLifecycleAttempt{}).Count(&count).Error
				released <- releaseResult{count: count, err: err}
			}, nil
		}
		if acquisitions.Load() == 2 {
			close(secondAcquiring)
		}
		select {
		case <-drainDone:
			return nil, denied
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	firstDone := make(chan error, 1)
	go func() { firstDone <- fixture.worker.selectAndClaim(ctx, 1) }()
	select {
	case <-inTransaction:
	case <-ctx.Done():
		t.Fatal("claim did not enter transaction")
	}

	// The closing transition waits for the admitted claim; later claims wait at admission.
	go func() {
		result := <-released
		released <- result
		close(drainDone)
	}()
	claimCtx, cancelClaim := context.WithCancel(ctx)
	secondDone := make(chan error, 1)
	go func() { _, err := fixture.worker.claim(claimCtx, request); secondDone <- err }()
	select {
	case <-secondAcquiring:
	case <-ctx.Done():
		t.Fatal("new claim did not reach admission")
	}
	select {
	case <-drainDone:
		t.Fatal("drain completed while the claim transaction was still open")
	default:
	}
	cancelClaim()
	if err := <-secondDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting claim error=%v, want cancellation", err)
	}
	close(continueTransaction)
	if err := <-firstDone; err != nil {
		t.Fatalf("admitted claim: %v", err)
	}
	select {
	case <-drainDone:
	case <-ctx.Done():
		t.Fatal("drain did not finish after claim")
	}
	result := <-released
	if result.err != nil || result.count != 1 {
		t.Fatalf("lease released before committed claim was visible: count=%d err=%v", result.count, result.err)
	}
	if _, err := fixture.worker.claim(ctx, request); !errors.Is(err, denied) {
		t.Fatalf("claim after drain error=%v, want admission rejection", err)
	}
	if err := fixture.worker.settleClaimed(ctx, 1); err != nil {
		t.Fatalf("settle previously admitted claim: %v", err)
	}
	var attempt model.RecoveryPointLifecycleAttempt
	if err := fixture.db.First(&attempt).Error; err != nil {
		t.Fatal(err)
	}
	if attempt.Phase == string(backupasset.LifecyclePhaseSelected) {
		t.Fatal("settlement did not advance the existing claim")
	}
	if count := fixture.countAttempts(t); count != 1 {
		t.Fatalf("attempt count=%d, want only the admitted claim", count)
	}
}

func TestRetentionWorkerClaimLeaseReleasedOnTransactionError(t *testing.T) {
	fixture := newRetentionWorkerFixture(t, retentionWorkerFixtureOptions{
		enabled: true, interval: 30 * time.Second, batchSize: 1, eligiblePoints: 1,
	})
	denied := errors.New("transaction admission rejected")
	fixture.worker.SetClaimAdmission(func(context.Context, *gorm.DB, string) error { return denied })
	var releases int
	fixture.worker.SetClaimLease(func(context.Context) (func(), error) {
		return func() { releases++ }, nil
	})
	if err := fixture.worker.selectAndClaim(context.Background(), 1); !errors.Is(err, denied) {
		t.Fatalf("claim error=%v, want transaction rejection", err)
	}
	if releases != 1 || fixture.countAttempts(t) != 0 {
		t.Fatalf("releases=%d attempts=%d, want one release and no claim", releases, fixture.countAttempts(t))
	}
}
