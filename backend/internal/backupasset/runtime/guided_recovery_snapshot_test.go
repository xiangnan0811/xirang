package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recovery"
)

func TestGuidedPlanSnapshotRequiresOwnerAndGuidedProvenance(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_plans (id TEXT, requester_id INTEGER, endpoint TEXT, repository_id TEXT, recovery_point_id TEXT, catalog_generation_id TEXT, source_revision_digest TEXT, source_revision_kind TEXT, immutable_locator_digest TEXT, immutable_manifest_digest TEXT, observation_fingerprint TEXT, observed_at DATETIME, encrypted_source_locator TEXT, selection_digest TEXT, binding_digest TEXT, target_mode TEXT, conflict_policy TEXT, state TEXT, transition_revision INTEGER)`,
		`CREATE TABLE backup_asset_recovery_plan_items (id TEXT, plan_id TEXT, ordinal INTEGER, recovery_point_id TEXT, catalog_generation_id TEXT, entry_id TEXT, entry_type TEXT, source_fingerprint TEXT, relative_path_digest TEXT)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	id := strings.Repeat("a", 32)
	if err := db.Exec(`INSERT INTO backup_asset_recovery_plans (id, requester_id, endpoint, binding_digest, target_mode, conflict_policy) VALUES (?, ?, ?, ?, ?, ?)`, id, 7, recovery.GuidedPlanEndpoint, strings.Repeat("b", 64), string(recovery.TargetModeIsolated), string(recovery.ConflictFailOnConflict)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := loadGuidedPlanSnapshot(context.Background(), db, 8, id); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("foreign owner: %v", err)
	}
	if _, err := loadGuidedPlanSnapshot(context.Background(), db, 7, id); !errors.Is(err, recovery.ErrRecoverySourceChanged) {
		t.Fatalf("empty binding: %v", err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_plans SET endpoint = ? WHERE id = ?", "/api/v1/recovery-plans", id).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := loadGuidedPlanSnapshot(context.Background(), db, 7, id); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("legacy plan: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := loadGuidedPlanSnapshot(ctx, db, 7, id); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled snapshot: %v", err)
	}
}
