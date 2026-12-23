package catalog

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func composedRunTestLineage(t *testing.T, taskID, runID uint, linkID string, now time.Time) string {
	t.Helper()
	lineage, err := backupasset.DecodePublicationLineage(catalogOwnershipLineage(t, taskID, runID, linkID, now))
	if err != nil {
		t.Fatal(err)
	}
	lineage.PublicationMode = string(backupasset.PublicationVersionedFullCopy)
	lineage.TagCodecVersion = 0
	raw, err := backupasset.EncodePublicationLineage(lineage)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func prepareComposedRunTestPoint(t *testing.T, db *gorm.DB, point *model.RecoveryPoint, now time.Time) {
	t.Helper()
	lineage, err := backupasset.DecodePublicationLineage(point.LineageJSON)
	if err != nil {
		t.Fatal(err)
	}
	point.LineageJSON = composedRunTestLineage(t, lineage.TaskID, lineage.TaskRunID, lineage.TaskRepositoryLinkID, now)
	if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", lineage.TaskRepositoryLinkID).
		Updates(map[string]any{"publication_mode": backupasset.PublicationVersionedFullCopy, "encrypted_legacy_locator": ""}).Error; err != nil {
		t.Fatal(err)
	}
}

func TestBrowsableComposedPointForRun(t *testing.T) {
	db, _ := openCatalogBehaviorSQLite(t)
	now := time.Date(2026, 7, 17, 13, 0, 0, 0, time.UTC)
	fixture := seedCatalogOwnershipFixture(t, db, now)
	service := newCatalogServiceForTest(t, db, now)
	var owned, unowned, malformed model.RecoveryPoint
	for id, point := range map[string]*model.RecoveryPoint{
		fixture.ownedPointID: &owned, fixture.unownedPointID: &unowned, fixture.malformedPointID: &malformed,
	} {
		if err := db.First(point, "id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.TaskRun{}).Where("id = ?", *point.ProducingTaskRunID).Update("node_id_snapshot", point.ProducingNodeIDSnapshot).Error; err != nil {
			t.Fatal(err)
		}
		if id != fixture.malformedPointID {
			prepareComposedRunTestPoint(t, db, point, now)
		}
		if err := db.Delete(point).Error; err != nil {
			t.Fatal(err)
		}
	}
	clone := func(point model.RecoveryPoint, id string) model.RecoveryPoint {
		t.Helper()
		point.ID = strings.Repeat(id, 32)
		point.ComposedSource = true
		point.Semantics = string(backupasset.PointXirangManifest)
		point.SourceFingerprint = strings.Repeat(id, 64)
		if err := db.Create(&point).Error; err != nil {
			t.Fatal(err)
		}
		return point
	}
	owned = clone(owned, "a")
	unowned = clone(unowned, "b")
	malformed = clone(malformed, "c")
	seedCatalogServiceGeneration(t, db, owned.ID, 1, true, GenerationComplete, now)
	seedCatalogServiceGeneration(t, db, unowned.ID, 1, true, GenerationComplete, now)
	seedCatalogServiceGeneration(t, db, malformed.ID, 1, true, GenerationComplete, now)
	operator := AuthorizationScope{Role: "operator", UserID: fixture.operatorID}
	admin := AuthorizationScope{Role: "admin", UserID: 1}
	lookup := func(scope AuthorizationScope, taskID, runID uint, want string) {
		t.Helper()
		got, err := service.BrowsableComposedPointForRun(context.Background(), scope, taskID, runID)
		if err != nil || got != want {
			t.Fatalf("lookup task=%d run=%d scope=%+v: got %q, err=%v, want %q", taskID, runID, scope, got, err, want)
		}
	}
	lookup(operator, *owned.ProducingTaskID, *owned.ProducingTaskRunID, owned.ID)
	lookup(admin, *owned.ProducingTaskID, *owned.ProducingTaskRunID, owned.ID)
	lookup(operator, *unowned.ProducingTaskID, *unowned.ProducingTaskRunID, "")
	lookup(operator, *malformed.ProducingTaskID, *malformed.ProducingTaskRunID, "")
	lookup(AuthorizationScope{Role: "viewer", UserID: fixture.operatorID}, *owned.ProducingTaskID, *owned.ProducingTaskRunID, "")
	lookup(AuthorizationScope{Role: "admin"}, *owned.ProducingTaskID, *owned.ProducingTaskRunID, "")
	if err := db.Model(&model.BackupRepository{}).Where("id = ?", owned.RepositoryID).Update("status", backupasset.RepositoryOffline).Error; err != nil {
		t.Fatal(err)
	}
	lookup(admin, *owned.ProducingTaskID, *owned.ProducingTaskRunID, "")
	if err := db.Model(&model.BackupRepository{}).Where("id = ?", owned.RepositoryID).Update("status", backupasset.RepositoryOnline).Error; err != nil {
		t.Fatal(err)
	}
	lookup(admin, *owned.ProducingTaskID, *unowned.ProducingTaskRunID, "")
	newRun := seedCatalogOwnershipRun(t, db, *owned.ProducingTaskID, now.Add(time.Minute))
	lookup(admin, *owned.ProducingTaskID, newRun.ID, "")

	// An ordinary version is bound to the exact run and cannot be returned as composed.
	ordinaryRun := seedCatalogOwnershipRun(t, db, *owned.ProducingTaskID, now.Add(2*time.Minute))
	if err := db.Model(&ordinaryRun).Update("node_id_snapshot", owned.ProducingNodeIDSnapshot).Error; err != nil {
		t.Fatal(err)
	}
	lineage, err := backupasset.DecodePublicationLineage(owned.LineageJSON)
	if err != nil {
		t.Fatal(err)
	}
	ordinary := owned
	ordinary.ProducingTaskRunID = &ordinaryRun.ID
	ordinary.LineageJSON = composedRunTestLineage(t, *owned.ProducingTaskID, ordinaryRun.ID, lineage.TaskRepositoryLinkID, now)
	ordinary.ID = strings.Repeat("9", 32)
	ordinary.ComposedSource = false
	ordinary.SourceFingerprint = strings.Repeat("9", 64)
	if err := db.Create(&ordinary).Error; err != nil {
		t.Fatal(err)
	}
	seedCatalogServiceGeneration(t, db, ordinary.ID, 1, true, GenerationComplete, now)
	if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", lineage.TaskRepositoryLinkID).Update("publication_mode", backupasset.PublicationVersionedHardlink).Error; err != nil {
		t.Fatal(err)
	}
	if id, err := service.BrowsableRsyncPointForRun(context.Background(), operator, *owned.ProducingTaskID, ordinaryRun.ID); err != nil || id != ordinary.ID {
		t.Fatalf("ordinary exact run: %q, %v", id, err)
	}
	if id, err := service.BrowsableRsyncPointForRun(context.Background(), admin, *owned.ProducingTaskID, newRun.ID); err != nil || id != "" {
		t.Fatalf("substituted another run: %q, %v", id, err)
	}

	if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", lineage.TaskRepositoryLinkID).Update("publication_mode", backupasset.PublicationVersionedFullCopy).Error; err != nil {
		t.Fatal(err)
	}
	// A composed point without an active complete Catalog is not yet browsable.
	pending := owned
	pending.ProducingTaskRunID = &newRun.ID
	ownedLineage, err := backupasset.DecodePublicationLineage(owned.LineageJSON)
	if err != nil {
		t.Fatal(err)
	}
	pending.LineageJSON = composedRunTestLineage(t, *owned.ProducingTaskID, newRun.ID, ownedLineage.TaskRepositoryLinkID, now)
	pending = clone(pending, "d")
	lookup(admin, *owned.ProducingTaskID, newRun.ID, "")
	seedCatalogServiceGeneration(t, db, pending.ID, 1, false, GenerationPartial, now)
	lookup(admin, *owned.ProducingTaskID, newRun.ID, "")

	// Multiple eligible points are ambiguous, regardless of their readiness.
	if err := db.Exec("DROP INDEX idx_recovery_points_producing_task_run_unique").Error; err != nil {
		t.Fatal(err)
	}
	clone(owned, "e")
	lookup(admin, *owned.ProducingTaskID, *owned.ProducingTaskRunID, "")

	service.featureEnabled = func() (bool, error) { return false, nil }
	lookup(admin, *unowned.ProducingTaskID, *unowned.ProducingTaskRunID, "")
	failure := errors.New("feature setting failure")
	service.featureEnabled = func() (bool, error) { return false, failure }
	if _, err := service.BrowsableComposedPointForRun(context.Background(), admin, *unowned.ProducingTaskID, *unowned.ProducingTaskRunID); !errors.Is(err, failure) {
		t.Fatalf("expected feature setting error, got %v", err)
	}
}

func TestBrowsableComposedPointFiltersNonPublicStatesAndSemantics(t *testing.T) {
	db, _ := openCatalogBehaviorSQLite(t)
	now := time.Date(2026, 7, 17, 13, 0, 0, 0, time.UTC)
	fixture := seedCatalogOwnershipFixture(t, db, now)
	var base model.RecoveryPoint
	if err := db.First(&base, "id = ?", fixture.ownedPointID).Error; err != nil {
		t.Fatal(err)
	}
	prepareComposedRunTestPoint(t, db, &base, now)
	baseLineage, err := backupasset.DecodePublicationLineage(base.LineageJSON)
	if err != nil {
		t.Fatal(err)
	}
	service := newCatalogServiceForTest(t, db, now)
	if got, err := service.BrowsableComposedPointForRun(context.Background(), AuthorizationScope{Role: "admin", UserID: 1}, *base.ProducingTaskID, *base.ProducingTaskRunID); err != nil || got != "" {
		t.Fatalf("noncomposed point returned %q, err=%v", got, err)
	}
	for index, tc := range []struct {
		name      string
		semantics backupasset.PointVersionSemantics
		state     backupasset.RecoveryPointState
		physical  backupasset.PhysicalAvailability
	}{
		{"preparing", backupasset.PointXirangManifest, backupasset.RecoveryPointPreparing, backupasset.PhysicalOnline},
		{"expired", backupasset.PointXirangManifest, backupasset.RecoveryPointExpired, backupasset.PhysicalOnline},
		{"degraded", backupasset.PointXirangManifest, backupasset.RecoveryPointDegraded, backupasset.PhysicalOnline},
		{"native snapshot", backupasset.PointNativeSnapshot, backupasset.RecoveryPointCommitted, backupasset.PhysicalOnline},
		{"offline point", backupasset.PointXirangManifest, backupasset.RecoveryPointCommitted, backupasset.PhysicalOffline},
		{"mutable", backupasset.PointMutableHead, backupasset.RecoveryPointObserved, backupasset.PhysicalOnline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := seedCatalogOwnershipRun(t, db, *base.ProducingTaskID, now)
			point := base
			point.ID = strings.Repeat(string(rune('a'+index)), 32)
			point.SourceFingerprint = strings.Repeat(string(rune('a'+index)), 64)
			point.ComposedSource = true
			point.ProducingTaskRunID = &run.ID
			point.LineageJSON = composedRunTestLineage(t, *base.ProducingTaskID, run.ID, baseLineage.TaskRepositoryLinkID, now)
			point.Semantics, point.State = string(tc.semantics), string(tc.state)
			point.PhysicalAvailability = string(tc.physical)
			if err := db.Create(&point).Error; err != nil {
				t.Fatal(err)
			}
			seedCatalogServiceGeneration(t, db, point.ID, 1, true, GenerationComplete, now)
			got, err := service.BrowsableComposedPointForRun(context.Background(), AuthorizationScope{Role: "admin", UserID: 1}, *base.ProducingTaskID, run.ID)
			if err != nil || got != "" {
				t.Fatalf("got %q, err=%v", got, err)
			}
		})
	}
}

func TestBrowsableComposedPointRequiresExactLineageForAllRoles(t *testing.T) {
	db, _ := openCatalogBehaviorSQLite(t)
	now := time.Date(2026, 7, 17, 13, 0, 0, 0, time.UTC)
	fixture := seedCatalogOwnershipFixture(t, db, now)
	var point, unowned, archived, unlinked model.RecoveryPoint
	for id, target := range map[string]*model.RecoveryPoint{
		fixture.ownedPointID: &point, fixture.unownedPointID: &unowned,
		fixture.archivedPointID: &archived, fixture.unlinkedPointID: &unlinked,
	} {
		if err := db.First(target, "id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.TaskRun{}).Where("id = ?", *target.ProducingTaskRunID).Update("node_id_snapshot", target.ProducingNodeIDSnapshot).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Delete(target).Error; err != nil {
			t.Fatal(err)
		}
		prepareComposedRunTestPoint(t, db, target, now)
		target.ComposedSource = true
		target.Semantics = string(backupasset.PointXirangManifest)
		if err := db.Create(target).Error; err != nil {
			t.Fatal(err)
		}
		seedCatalogServiceGeneration(t, db, target.ID, 1, true, GenerationComplete, now)
	}
	lineage, err := backupasset.DecodePublicationLineage(point.LineageJSON)
	if err != nil {
		t.Fatal(err)
	}
	otherLineage, err := backupasset.DecodePublicationLineage(unowned.LineageJSON)
	if err != nil {
		t.Fatal(err)
	}
	archivedLineage, err := backupasset.DecodePublicationLineage(archived.LineageJSON)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", archivedLineage.TaskRepositoryLinkID).
		Updates(map[string]any{"task_id": nil, "unlinked_at": now}).Error; err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		mutate func(*testing.T, *gorm.DB)
	}{
		{"malformed lineage", func(t *testing.T, tx *gorm.DB) {
			if err := tx.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("lineage_json", "{}").Error; err != nil {
				t.Fatal(err)
			}
		}},
		{"lineage task mismatch", func(t *testing.T, tx *gorm.DB) {
			raw := composedRunTestLineage(t, *unowned.ProducingTaskID, *point.ProducingTaskRunID, lineage.TaskRepositoryLinkID, now)
			if err := tx.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("lineage_json", raw).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{"lineage run mismatch", func(t *testing.T, tx *gorm.DB) {
			raw := composedRunTestLineage(t, *point.ProducingTaskID, *unowned.ProducingTaskRunID, lineage.TaskRepositoryLinkID, now)
			if err := tx.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("lineage_json", raw).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{"run task mismatch", func(t *testing.T, tx *gorm.DB) {
			// Model inconsistent legacy evidence without weakening the fixture schema outside this transaction.
			if err := tx.Exec("DROP TRIGGER trg_backup_asset_recovery_task_runs_node_snapshot_immutable").Error; err != nil {
				t.Fatal(err)
			}
			if err := tx.Model(&model.TaskRun{}).Where("id = ?", *point.ProducingTaskRunID).Update("task_id", *unowned.ProducingTaskID).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{"run node mismatch", func(t *testing.T, tx *gorm.DB) {
			if err := tx.Exec("DROP TRIGGER trg_backup_asset_recovery_task_runs_node_snapshot_immutable").Error; err != nil {
				t.Fatal(err)
			}
			if err := tx.Model(&model.TaskRun{}).Where("id = ?", *point.ProducingTaskRunID).Update("node_id_snapshot", point.ProducingNodeIDSnapshot+1).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{"link task mismatch", func(t *testing.T, tx *gorm.DB) {
			raw := composedRunTestLineage(t, *point.ProducingTaskID, *point.ProducingTaskRunID, otherLineage.TaskRepositoryLinkID, now)
			if err := tx.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("lineage_json", raw).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{"missing link", func(t *testing.T, tx *gorm.DB) {
			raw := composedRunTestLineage(t, *point.ProducingTaskID, *point.ProducingTaskRunID, strings.Repeat("f", 32), now)
			if err := tx.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("lineage_json", raw).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{"detached active link", func(t *testing.T, tx *gorm.DB) {
			if err := tx.Model(&model.TaskRepositoryLink{}).Where("id = ?", lineage.TaskRepositoryLinkID).Update("task_id", nil).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{"link publication mode mismatch", func(t *testing.T, tx *gorm.DB) {
			if err := tx.Model(&model.TaskRepositoryLink{}).Where("id = ?", lineage.TaskRepositoryLinkID).Update("publication_mode", backupasset.PublicationNativeSnapshot).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{"matching native snapshot mode", func(t *testing.T, tx *gorm.DB) {
			raw := catalogOwnershipLineage(t, *point.ProducingTaskID, *point.ProducingTaskRunID, lineage.TaskRepositoryLinkID, now)
			if err := tx.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("lineage_json", raw).Error; err != nil {
				t.Fatal(err)
			}
			if err := tx.Model(&model.TaskRepositoryLink{}).Where("id = ?", lineage.TaskRepositoryLinkID).Update("publication_mode", backupasset.PublicationNativeSnapshot).Error; err != nil {
				t.Fatal(err)
			}
			visible, err := NewOwnership(tx)
			if err != nil {
				t.Fatal(err)
			}
			ids, err := visible.AuthorizedPointIDs(context.Background(), AuthorizationScope{Role: "operator", UserID: fixture.operatorID}, []string{point.ID})
			if err != nil || len(ids) != 1 || ids[0] != point.ID {
				t.Fatalf("operator historical visibility=%v err=%v", ids, err)
			}
		}},
		{"link repository mismatch", func(t *testing.T, tx *gorm.DB) {
			other := seedCatalogOwnershipRepository(t, tx, strings.Repeat("e", 32), now)
			if err := tx.Model(&model.TaskRepositoryLink{}).Where("id = ?", lineage.TaskRepositoryLinkID).Update("repository_id", other.ID).Error; err != nil {
				t.Fatal(err)
			}
		}},
		{"link node mismatch", func(t *testing.T, tx *gorm.DB) {
			if err := tx.Model(&model.TaskRepositoryLink{}).Where("id = ?", lineage.TaskRepositoryLinkID).Update("node_id_snapshot", point.ProducingNodeIDSnapshot+1).Error; err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			defer tx.Rollback()
			tc.mutate(t, tx)
			service := newCatalogServiceForTest(t, tx, now)
			for _, scope := range []AuthorizationScope{{Role: "admin", UserID: 1}, {Role: "operator", UserID: fixture.operatorID}} {
				got, err := service.BrowsableComposedPointForRun(context.Background(), scope, *point.ProducingTaskID, *point.ProducingTaskRunID)
				if err != nil || got != "" {
					t.Fatalf("scope=%+v got=%q err=%v", scope, got, err)
				}
			}
			visible, err := service.ownership.AuthorizedPointIDs(context.Background(), AuthorizationScope{Role: "admin", UserID: 1}, []string{point.ID})
			if err != nil || len(visible) != 1 || visible[0] != point.ID {
				t.Fatalf("admin historical visibility=%v err=%v", visible, err)
			}
		})
	}
	service := newCatalogServiceForTest(t, db, now)
	for _, tc := range []struct {
		name  string
		point model.RecoveryPoint
		scope AuthorizationScope
		want  bool
	}{
		{"retained link admin", unlinked, AuthorizationScope{Role: "admin", UserID: 1}, true},
		{"retained link operator", unlinked, AuthorizationScope{Role: "operator", UserID: fixture.operatorID}, true},
		{"archived detached link admin", archived, AuthorizationScope{Role: "admin", UserID: 1}, true},
		{"archived detached link operator", archived, AuthorizationScope{Role: "operator", UserID: fixture.operatorID}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := service.BrowsableComposedPointForRun(context.Background(), tc.scope, *tc.point.ProducingTaskID, *tc.point.ProducingTaskRunID)
			want := ""
			if tc.want {
				want = tc.point.ID
			}
			if err != nil || got != want {
				t.Fatalf("got=%q err=%v want=%q", got, err, want)
			}
		})
	}
}
