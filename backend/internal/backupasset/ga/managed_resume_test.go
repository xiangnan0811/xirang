package ga

import (
	"context"
	"errors"
	"testing"
	"time"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func managedResumeFixture(t *testing.T) (*gorm.DB, *InventoryService, *DatabaseReadiness) {
	t.Helper()
	db := openInventoryTestDB(t)
	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	service := NewInventoryService(InventoryDependencies{DB: db, Now: func() time.Time { now = now.Add(time.Second); return now }})
	ctx := context.Background()
	first, err := service.DryRun(ctx)
	if err != nil || first.Class != InstallationFresh {
		t.Fatalf("fresh inventory=%+v err=%v", first, err)
	}
	ready := NewDatabaseReadiness(DatabaseReadinessDependencies{DB: db, ExportValid: alwaysReady, KeysReady: alwaysReady})
	snapshot, err := ready.CurrentReadiness(ctx)
	if err != nil || EvaluateEnablement(snapshot) != nil {
		t.Fatalf("fresh readiness=%+v err=%v", snapshot, err)
	}
	if err := service.MaterializeReadiness(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if err := service.RecordEnablementSucceeded(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.BackupAssetManagedHistoryLatch{ID: "installation", Scope: "installation", FirstSemantics: "native_snapshot", FirstOrigin: "publication", FirstSeenAt: now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		document, err := service.DryRun(ctx)
		if err != nil || document.Class != InstallationExisting || document.Digest != first.Digest {
			t.Fatalf("managed inventory=%+v err=%v", document, err)
		}
	}
	return db, service, ready
}

func alwaysReady(context.Context) (bool, error) { return true, nil }

func TestManagedResumeAfterPersistedFreshEnablement(t *testing.T) {
	db, _, ready := managedResumeFixture(t)
	snapshot, err := ready.CurrentReadiness(context.Background())
	if err != nil || snapshot.Class != InstallationExisting || snapshot.Status != ReadinessReady || EvaluateEnablement(snapshot) != nil {
		t.Fatalf("managed readiness=%+v err=%v", snapshot, err)
	}
	var installation model.BackupAssetInstallation
	if err := db.Where("slot = ?", 1).First(&installation).Error; err != nil {
		t.Fatal(err)
	}
	if installation.EnablementSucceededAt == nil || !installation.EnablementSucceededAt.Equal(time.Date(2026, 8, 20, 12, 0, 3, 0, time.UTC)) || installation.AckActorID != nil || installation.AckAt != nil {
		t.Fatalf("installation=%+v", installation)
	}
}

func TestManagedResumeRejectsInsufficientEvidence(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*gorm.DB, *DatabaseReadiness) error
		want   error
	}{
		{"noncanonical digest", func(db *gorm.DB, _ *DatabaseReadiness) error {
			if err := db.Model(&model.BackupAssetInventoryRun{}).Where("status = ?", InventoryRunComplete).Update("digest", "other").Error; err != nil {
				return err
			}
			return db.Model(&model.BackupAssetInstallation{}).Where("slot = ?", 1).Update("inventory_digest", "other").Error
		}, ErrEnablementBlocked},
		{"missing counts", changeLatestCounts(`{}`), ErrEnablementBlocked},
		{"null counts", changeLatestCounts(`null`), ErrEnablementBlocked},
		{"malformed counts", changeLatestCounts(`{`), ErrEnablementBlocked},
		{"failed latest", changeLatestRun("status", InventoryRunFailed), ErrEnablementBlocked},
		{"running latest", changeLatestRun("status", InventoryRunRunning), ErrEnablementBlocked},
		{"error category", changeLatestRun("error_category", InventoryErrorFailed), ErrEnablementBlocked},
		{"mismatched latest", changeLatestRun("digest", "other"), ErrEnablementBlocked},
		{"invalid root", func(_ *gorm.DB, ready *DatabaseReadiness) error {
			ready.exportValid = func(context.Context) (bool, error) { return false, nil }
			return nil
		}, ErrEnablementBlocked},
		{"invalid keys", func(_ *gorm.DB, ready *DatabaseReadiness) error {
			ready.keysReady = func(context.Context) (bool, error) { return false, nil }
			return nil
		}, ErrEnablementBlocked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, _, ready := managedResumeFixture(t)
			if err := tc.mutate(db, ready); err != nil {
				t.Fatal(err)
			}
			snapshot, err := ready.CurrentReadiness(context.Background())
			if err != nil || !errors.Is(EvaluateEnablement(snapshot), tc.want) {
				t.Fatalf("snapshot=%+v readiness error=%v, gate=%v, want %v", snapshot, err, EvaluateEnablement(snapshot), tc.want)
			}
		})
	}
}

func changeLatestCounts(counts string) func(*gorm.DB, *DatabaseReadiness) error {
	return changeLatestRun("counts_json", counts)
}
func changeLatestRun(field string, value any) func(*gorm.DB, *DatabaseReadiness) error {
	return func(db *gorm.DB, _ *DatabaseReadiness) error {
		var run model.BackupAssetInventoryRun
		if err := db.Order("created_at DESC, id DESC").First(&run).Error; err != nil {
			return err
		}
		return db.Model(&run).Update(field, value).Error
	}
}

func TestManagedResumeAcceptsChangedInventoryAndPreservesHistoricalAcknowledgment(t *testing.T) {
	db, _, ready := managedResumeFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Add(time.Hour)
	actor := uint(7)
	if err := db.Model(&model.BackupAssetInstallation{}).Where("slot = ?", 1).Updates(map[string]any{"readiness": string(ReadinessAcknowledged), "ack_actor_id": actor, "ack_at": now}).Error; err != nil {
		t.Fatal(err)
	}
	changed := NewInventoryService(InventoryDependencies{DB: db, Source: staticInventorySource{facts: InventoryFacts{HasManagedHistory: true, Tasks: []TaskFact{{TaskID: 42, ExecutorType: "command"}}}}, Now: func() time.Time { now = now.Add(time.Second); return now }})
	if _, err := changed.DryRun(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot, err := ready.CurrentReadiness(ctx)
	if err != nil || EvaluateEnablement(snapshot) != nil {
		t.Fatalf("changed readiness=%+v err=%v", snapshot, err)
	}
	var installation model.BackupAssetInstallation
	if err := db.Where("slot = ?", 1).First(&installation).Error; err != nil {
		t.Fatal(err)
	}
	if installation.AckActorID == nil || *installation.AckActorID != actor || installation.AckAt == nil {
		t.Fatalf("historical acknowledgment changed: %+v", installation)
	}
}
