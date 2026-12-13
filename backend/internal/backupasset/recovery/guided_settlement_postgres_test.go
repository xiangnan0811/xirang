package recovery

import (
	"context"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/model"
)

type guidedSettlementRaceKey struct{}

// The successful execution path holds the plan before it locks the job. A
// concurrent expiry must be able to wait for that plan without holding job.
func TestGuidedExpirySettlementPostgresPlanFirst(t *testing.T) {
	base := newAuthorizationReceiptPostgresMigrationServiceFixtureWithDeleteCount(t, AuthorizationReceiptWriteAuthorize, false, false, 0)
	fixture, request := guidedStartFixtureFromService(t, base)
	started, err := fixture.service.StartGuidedRecovery(context.Background(), request)
	if err != nil {
		t.Fatalf("start guided recovery: %v", err)
	}
	coordinator := newRecoveryWorkerCoordinator(t, fixture)
	claim, found, err := coordinator.ClaimNext(context.Background(), "guided-expiry-race")
	if err != nil || !found || claim.JobID != started.JobID {
		t.Fatalf("claim: found=%t err=%v", found, err)
	}
	fixture.now = claim.AbsoluteDeadline

	holder := fixture.db.Begin()
	if holder.Error != nil {
		t.Fatal(holder.Error)
	}
	defer holder.Rollback()
	var plan model.BackupAssetRecoveryPlan
	if err := holder.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", request.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}

	arrived := make(chan struct{})
	var once sync.Once
	const callback = "test:guided-expiry-plan-lock-race"
	if err := fixture.db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Context.Value(guidedSettlementRaceKey{}) != nil && tx.Statement.Table == (model.BackupAssetRecoveryPlan{}).TableName() {
			once.Do(func() { close(arrived) })
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := fixture.db.Callback().Query().Remove(callback); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), guidedSettlementRaceKey{}, true), 6*time.Second)
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		result <- coordinator.settleExpiredGuidedJob(ctx, claim.JobID)
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-arrived:
	case <-ctx.Done():
		t.Fatal("settlement did not reach plan lock")
	}

	jobCtx, cancelJob := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelJob()
	var job model.BackupAssetRecoveryJob
	if err := holder.WithContext(jobCtx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", claim.JobID).Take(&job).Error; err != nil {
		t.Fatalf("settlement locked job before plan: %v", err)
	}
	if err := holder.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("settle expiry: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("settlement did not complete after plan release")
	}
}
