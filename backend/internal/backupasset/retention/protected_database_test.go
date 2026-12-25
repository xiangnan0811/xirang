package retention

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

func TestProtectedDatabaseRejectsPurgeAndRetirement(t *testing.T) {
	fixture := newExplicitPurgeFixture(t)
	if err := fixture.db.AutoMigrate(&model.DatabaseBackupArtifact{}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", fixture.oldPoint.ID).Updates(map[string]any{
		"semantics": backupasset.PointMutableHead, "state": backupasset.RecoveryPointObserved,
	}).Error; err != nil {
		t.Fatal(err)
	}
	artifact := model.DatabaseBackupArtifact{ID: strings.Repeat("a", 32), TaskID: 1, RunID: 1, NodeID: 1, RepositoryID: fixture.repositoryID, PointID: fixture.oldPoint.ID, CreatedAt: fixture.clock}
	if err := fixture.db.Create(&artifact).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	actor := backupasset.AuditActor{UserID: 1, Username: "admin", Role: "admin"}
	holds := mustNewLifecycleHoldService(t, fixture.db, func() time.Time { return fixture.clock })
	if _, err := holds.List(ctx, actor, fixture.oldPoint.ID); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("protected hold list: %v", err)
	}
	_, err := fixture.purge.Preview(ctx, PreviewPurgeRequest{Actor: actor, RepositoryID: fixture.repositoryID, RecoveryPointIDs: []string{fixture.oldPoint.ID}})
	if !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("protected purge preview: %v", err)
	}
	_, err = fixture.purge.coordinator.Claim(ctx, ClaimRequest{RecoveryPointID: fixture.oldPoint.ID, Operation: backupasset.LifecycleMutableRetire, MutablePoint: &MutableRetirementSnapshot{PointRevision: 1, CapabilityRevision: 1}})
	if !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("protected retirement: %v", err)
	}
	assertNoClaimedAttempts(t, fixture.db)
}
