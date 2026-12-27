package retention

import (
	"context"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

// A managed claim and its eventual provider outcome do not establish ownership
// of historical snapshots represented by the same Task's legacy alert.
func TestManagedExpiryPreservesLegacyAlertThroughFailureAndCompletion(t *testing.T) {
	db := newLifecycleCoordinatorTestDB(t)
	clock := time.Date(2026, 8, 17, 14, 0, 0, 0, time.UTC)
	repositoryID, linkID, policyID := testOpaqueID(9750), testOpaqueID(9751), testOpaqueID(9752)
	pointIDs := []string{testOpaqueID(9753), testOpaqueID(9754)}
	taskID := uint(42)
	seedRetentionUsersAndRepository(t, db, repositoryID)
	seedManagedTaskPolicyBinding(t, db, taskID, 91)
	if err := db.AutoMigrate(&model.Alert{}); err != nil {
		t.Fatal(err)
	}
	alert := model.Alert{NodeID: 1, TaskID: &taskID, Status: "acked", Severity: "warning", ErrorCode: "XR-RETN-LEGACY-42", Message: "unknown legacy history", TriggeredAt: clock}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskRepositoryLink{
		ID: linkID, TaskID: &taskID, RepositoryID: repositoryID,
		TaskNameSnapshot: "managed task", NodeIDSnapshot: 1, NodeNameSnapshot: "node",
		PublicationMode: string(backupasset.PublicationNativeSnapshot), LinkedAt: clock, CreatedAt: clock, UpdatedAt: clock,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.BackupRetentionPolicy{
		ID: policyID, ScopeKind: string(backupasset.RetentionPolicyScopeTaskLink), ScopeID: linkID,
		Revision: 1, RulesJSON: `{"version":1,"count":{"keep_latest":1}}`,
		Status: string(backupasset.RetentionPolicyActive), CreatedBy: 1, UpdatedBy: 1, CreatedAt: clock, UpdatedAt: clock,
	}).Error; err != nil {
		t.Fatal(err)
	}
	for index, id := range pointIDs {
		point := newSelectionPoint(id, repositoryID, &taskID, clock.Add(time.Duration(index)*time.Minute), 2)
		point.LineageJSON = testRetentionLineage(t, taskID, linkID, clock)
		point.EncryptedProviderLocator = `{"snapshot":"private-exact-point"}`
		if err := db.Create(&point).Error; err != nil {
			t.Fatal(err)
		}
	}
	leases, err := backupasset.NewLeaseService(db, func() time.Time { return clock }, backupasset.LeaseConfig{
		Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	deleter := &lifecycleDeletionFake{prepareErr: backupasset.ErrProviderUnavailable}
	coordinator, err := NewCoordinator(CoordinatorDependencies{
		DB: db, Leases: leases, Holds: mustNewLifecycleHoldService(t, db, func() time.Time { return clock }),
		Now: func() time.Time { return clock }, LeaseOwnerID: "legacy-alert-lifecycle-test",
		Admissions: &lifecycleAdmissionFake{}, Cleanup: &lifecycleCleanupFake{}, Deleter: deleter, RetryDelay: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	policies, err := NewPolicyService(PolicyServiceDependencies{DB: db, Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	facade, err := NewManagedTaskRetentionFacade(ManagedTaskRetentionFacadeDependencies{
		DB: db, Policies: policies, Coordinator: coordinator, Now: func() time.Time { return clock },
	})
	if err != nil {
		t.Fatal(err)
	}
	assertAcknowledged := func() {
		t.Helper()
		var got model.Alert
		if err := db.First(&got, alert.ID).Error; err != nil {
			t.Fatal(err)
		}
		if got.TaskID == nil || *got.TaskID != taskID || got.Status != "acked" || got.Message != alert.Message {
			t.Fatalf("legacy alert changed: %+v", got)
		}
	}
	if err := facade.EnforceManagedRetention(context.Background(), task.ManagedRecoveryPointRetentionRequest{
		TaskID: taskID, PolicyID: 91, RepositoryID: repositoryID, RecoveryPointIDs: pointIDs,
	}); err != nil {
		t.Fatalf("submit managed retention: %v", err)
	}
	var stored model.RecoveryPointLifecycleAttempt
	if err := db.First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.RecoveryPointID != pointIDs[0] {
		t.Fatalf("claimed point=%s, want same task's point=%s", stored.RecoveryPointID, pointIDs[0])
	}
	var claimed model.RecoveryPoint
	if err := db.First(&claimed, "id = ?", stored.RecoveryPointID).Error; err != nil {
		t.Fatal(err)
	}
	if claimed.ProducingTaskID == nil || *claimed.ProducingTaskID != taskID {
		t.Fatalf("claimed point does not belong to alerted task: %+v", claimed.ProducingTaskID)
	}
	assertAcknowledged()
	attemptID := stored.ID
	for _, phase := range []backupasset.LifecyclePhase{
		backupasset.LifecyclePhaseRevoking, backupasset.LifecyclePhaseDraining,
		backupasset.LifecyclePhaseCleaning, backupasset.LifecyclePhaseProviderDelete,
	} {
		attempt, err := coordinator.Advance(context.Background(), attemptID)
		if err != nil || attempt.Phase != phase {
			t.Fatalf("advance to %s: attempt=%+v err=%v", phase, attempt, err)
		}
		assertAcknowledged()
	}
	attempt, err := coordinator.Advance(context.Background(), attemptID)
	if err != nil || attempt.Phase != backupasset.LifecyclePhaseBlocked || attempt.BlockedReason != backupasset.LifecycleBlockedProviderUnavailable {
		t.Fatalf("unavailable after claim: attempt=%+v err=%v", attempt, err)
	}
	assertAcknowledged()
	clock = attempt.RetryAt.UTC().Add(time.Second)
	deleter.prepareErr = nil
	deleter.result = PointDeletionResult{Outcome: PointDeletionAlreadyAbsent, ReceiptDigest: strings.Repeat("5", 64)}
	for _, phase := range []backupasset.LifecyclePhase{
		backupasset.LifecyclePhaseProviderDelete, backupasset.LifecyclePhaseTombstoning, backupasset.LifecyclePhaseComplete,
	} {
		attempt, err = coordinator.Advance(context.Background(), attemptID)
		if err != nil || attempt.Phase != phase {
			t.Fatalf("retry to %s: attempt=%+v err=%v", phase, attempt, err)
		}
		assertAcknowledged()
	}
}
