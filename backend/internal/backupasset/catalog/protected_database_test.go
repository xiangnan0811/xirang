package catalog

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

func TestProtectedDatabaseIsHiddenFromCatalog(t *testing.T) {
	db, _ := openCatalogBehaviorSQLite(t)
	now := time.Date(2026, 7, 17, 13, 0, 0, 0, time.UTC)
	fixture := seedCatalogOwnershipFixture(t, db, now)
	var point model.RecoveryPoint
	if err := db.First(&point, "id = ?", fixture.ownedPointID).Error; err != nil {
		t.Fatal(err)
	}
	if point.ProducingTaskID == nil || point.ProducingTaskRunID == nil {
		t.Fatal("fixture point lacks task or run")
	}
	repositoryID := strings.Repeat("1", 32)
	artifact := model.DatabaseBackupArtifact{ID: strings.Repeat("a", 32), TaskID: *point.ProducingTaskID, RunID: *point.ProducingTaskRunID, NodeID: point.ProducingNodeIDSnapshot, RepositoryID: repositoryID, PointID: fixture.ownedPointID, CreatedAt: now}
	if err := db.Create(&artifact).Error; err != nil {
		t.Fatal(err)
	}
	generation := seedCatalogServiceGeneration(t, db, fixture.ownedPointID, 1, true, GenerationComplete, now)
	entry := seedCatalogServiceEntry(t, db, generation, strings.Repeat("b", 64), nil, "database-backup.sql", "database-backup.sql", backupasset.CatalogEntryFile, 42, now)
	service := newCatalogServiceForTest(t, db, now)
	ctx := context.Background()
	admin := AuthorizationScope{Role: "admin", UserID: 1}
	summary, err := service.RepositorySummary(ctx, repositoryID, admin)
	if err != nil || summary.RecoveryPointCount != 7 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	page, err := service.ListRecoveryPoints(ctx, repositoryID, admin, RecoveryPointListRequest{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.ID == fixture.ownedPointID {
			t.Fatal("protected point appeared in catalog listing")
		}
	}
	points, err := service.loadFileSourcePoints(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, point := range points {
		if point.ID == fixture.ownedPointID {
			t.Fatal("protected point appeared in file sources")
		}
	}
	if _, err := service.GetRecoveryPoint(ctx, fixture.ownedPointID, admin); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("get protected point: %v", err)
	}
	if _, err := service.GetCatalogStatus(ctx, fixture.ownedPointID, admin); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("get protected status: %v", err)
	}
	if _, err := service.diffFileSourceSnapshot(ctx, "", admin, FileSourceDiffRequest{BaseRecoveryPointID: fixture.ownedPointID, CompareRecoveryPointID: fixture.unlinkedPointID}, 1, nil, nil, nil); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("compare protected point: %v", err)
	}
	if _, err := service.GetEntry(ctx, fixture.ownedPointID, entry.EntryID, admin); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("get protected entry: %v", err)
	}
}
