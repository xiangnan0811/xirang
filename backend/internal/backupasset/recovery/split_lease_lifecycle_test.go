package recovery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/task"

	"gorm.io/gorm"
)

func TestSplitLeaseLifecycleClaimAndHeartbeatRequirePlanIdentity(t *testing.T) {
	fixture := newRecoveryExecutionFixture(t)
	executed, err := fixture.service.Authorize(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	var job model.BackupAssetRecoveryJob
	if err := fixture.db.Where("id = ?", executed.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	databaseNodeID := job.TargetNodeID + 1
	if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", job.PlanID).
		UpdateColumn("database_target_node_id", databaseNodeID).Error; err != nil {
		t.Fatal(err)
	}
	coordinator := newRecoveryWorkerCoordinator(t, fixture)
	if _, err := coordinator.claimJob(context.Background(), job.ID, "split-worker"); !errors.Is(err, ErrRecoveryWorkerFenceLost) {
		t.Fatalf("claim with a missing database node lease: %v", err)
	}
	if err := fixture.db.Model(&model.BackupAssetRecoveryNodeLease{}).Where("job_id = ? AND state = ?", job.ID, "active").
		UpdateColumn("database_node_id", databaseNodeID).Error; err != nil {
		t.Fatal(err)
	}
	claim, err := coordinator.claimJob(context.Background(), job.ID, "split-worker")
	if err != nil {
		t.Fatalf("claim matched split lease: %v", err)
	}
	fixture.now = fixture.now.Add(time.Minute)
	renewed, err := coordinator.Heartbeat(context.Background(), claim)
	if err != nil || !renewed.LeaseExpiresAt.After(claim.LeaseExpiresAt) {
		t.Fatalf("renew matched split lease: claim=%+v err=%v", renewed, err)
	}
	if err := fixture.db.Model(&model.BackupAssetRecoveryNodeLease{}).Where("id = ?", claim.NodeLeaseID).
		UpdateColumn("database_node_id", databaseNodeID+1).Error; err != nil {
		t.Fatal(err)
	}
	fixture.now = fixture.now.Add(time.Minute)
	if _, err := coordinator.Heartbeat(context.Background(), renewed); !errors.Is(err, ErrRecoveryWorkerFenceLost) {
		t.Fatalf("renew with a mismatched database node: %v", err)
	}
	var source model.RecoveryPointLease
	if err := fixture.db.Where("id = ?", claim.SourceFence.LeaseID).Take(&source).Error; err != nil {
		t.Fatal(err)
	}
	if !source.LeaseExpiresAt.Equal(renewed.LeaseExpiresAt) {
		t.Fatalf("failed heartbeat changed source lease expiry: %v, want %v", source.LeaseExpiresAt, renewed.LeaseExpiresAt)
	}
}

type splitLeaseTestAdmission struct{ now func() time.Time }

func (admission splitLeaseTestAdmission) AdmitRecoveryTx(ctx context.Context, tx *gorm.DB, nodeID uint) error {
	var count int64
	if err := tx.WithContext(ctx).Model(&model.BackupAssetRecoveryNodeLease{}).
		Where("(node_id = ? OR database_node_id = ?) AND state = ? AND lease_expires_at > ?", nodeID, nodeID, "active", admission.now()).
		Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return task.ErrNodeWriteConflict
	}
	return nil
}

func (admission splitLeaseTestAdmission) ReadmitRecoveryTx(ctx context.Context, tx *gorm.DB, nodeID uint, expiredID string) error {
	return admission.AdmitRecoveryTx(ctx, tx, nodeID)
}

func TestSplitLeaseLifecycleTakeoverCannotStealBusyDatabaseNode(t *testing.T) {
	fixture := newRecoveryExecutionFixture(t)
	executed, err := fixture.service.Authorize(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	var job model.BackupAssetRecoveryJob
	if err := fixture.db.Where("id = ?", executed.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	databaseNodeID := job.TargetNodeID + 1
	if err := fixture.db.AutoMigrate(&model.Node{}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.FirstOrCreate(&model.Node{ID: job.TargetNodeID, Name: "split-app", Host: "app.invalid", Username: "test", BackupDir: "app"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Create(&model.Node{ID: databaseNodeID, Name: "split-database", Host: "split.invalid", Username: "test", BackupDir: "db"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", job.PlanID).
		UpdateColumns(map[string]any{"database_target_node_id": databaseNodeID, "endpoint": GuidedPlanEndpoint}).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.BackupAssetRecoveryNodeLease{}).Where("job_id = ? AND state = ?", job.ID, "active").
		UpdateColumn("database_node_id", databaseNodeID).Error; err != nil {
		t.Fatal(err)
	}
	coordinator := newRecoveryWorkerCoordinator(t, fixture)
	coordinator.nodeAdmission = splitLeaseTestAdmission{now: func() time.Time { return fixture.now }}
	claim, err := coordinator.claimJob(context.Background(), job.ID, "split-old")
	if err != nil {
		t.Fatal(err)
	}
	fixture.now = claim.LeaseExpiresAt.Add(time.Second)
	busy := model.BackupAssetRecoveryNodeLease{
		ID: strings.Repeat("e", 32), NodeID: databaseNodeID, JobID: strings.Repeat("f", 32),
		HolderKind: "recovery_cleanup", OwnerID: "other-owner", Fence: 1, State: "active",
		LeaseExpiresAt: fixture.now.Add(time.Minute), CreatedAt: fixture.now, UpdatedAt: fixture.now,
	}
	if err := fixture.db.Create(&busy).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.takeoverJob(context.Background(), job.ID, claim.AttemptID, "split-new"); !errors.Is(err, errRecoveryWorkerClaimConflict) {
		t.Fatalf("takeover while database node is occupied: %v", err)
	}
	var oldLease model.BackupAssetRecoveryNodeLease
	if err := fixture.db.Where("id = ?", claim.NodeLeaseID).Take(&oldLease).Error; err != nil {
		t.Fatal(err)
	}
	var oldAttempt model.BackupAssetRecoveryAttempt
	if err := fixture.db.Where("id = ?", claim.AttemptID).Take(&oldAttempt).Error; err != nil {
		t.Fatal(err)
	}
	if oldLease.OwnerID != claim.WorkerID || oldLease.AttemptID == nil || *oldLease.AttemptID != claim.AttemptID ||
		oldLease.Fence != claim.NodeFence || oldAttempt.State != string(AttemptStateRunning) {
		t.Fatal("busy database node changed the expired claim")
	}
}

func TestSplitLeaseLifecycleCleanupRejectsChangedDatabaseNode(t *testing.T) {
	fixture := newRecoveryResultLifecycleFixture(t)
	published, err := fixture.service.Publish(context.Background(), fixture.publishRequest())
	if err != nil {
		t.Fatal(err)
	}
	claim, err := fixture.service.ClaimCleanup(context.Background(), ClaimRecoveryResultCleanupRequest{
		ResultSetID: published.ResultSetID, WorkerID: "split-cleanup-worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", fixture.job.PlanID).
		UpdateColumn("database_target_node_id", fixture.job.TargetNodeID+1).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.RevokeRecoveryResultCleanup(context.Background(), claim); !errors.Is(err, ErrRecoveryResultCleanupConflict) {
		t.Fatalf("cleanup with a mismatched database node: %v", err)
	}
	if fixture.contentLifecycle.revokeJobID != "" {
		t.Fatal("mismatched cleanup lease revoked result grants")
	}
}
