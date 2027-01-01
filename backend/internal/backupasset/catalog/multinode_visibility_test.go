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

func TestMultinodeVisibilityCatalogConsumers(t *testing.T) {
	db, _ := openCatalogBehaviorSQLite(t)
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	fixture := seedFileSourceOwnershipFixture(t, db, now)
	var point model.RecoveryPoint
	if err := db.First(&point, "id = ?", fixture.ownedPointID).Error; err != nil {
		t.Fatal(err)
	}
	var task model.Task
	if err := db.First(&task, *point.ProducingTaskID).Error; err != nil {
		t.Fatal(err)
	}
	b := seedCatalogOwnershipNode(t, db, 6301, "secondary-b", now)
	c := seedCatalogOwnershipNode(t, db, 6302, "secondary-c", now)
	for _, row := range []any{
		&model.TaskBackupSourceNode{TaskID: task.ID, NodeID: b.ID},
		&model.TaskRunSourceNode{RunID: *point.ProducingTaskRunID, NodeID: task.NodeID},
		&model.TaskRunSourceNode{RunID: *point.ProducingTaskRunID, NodeID: b.ID},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	generation := seedCatalogServiceGeneration(t, db, point.ID, 1, true, GenerationComplete, now)
	entry := seedCatalogServiceEntry(t, db, generation, strings.Repeat("a", 64), nil, "private.txt", "private.txt", backupasset.CatalogEntryFile, 4, now)
	service := newCatalogServiceForTest(t, db, now)
	ctx := context.Background()
	admin := AuthorizationScope{Role: "admin", UserID: 1}
	operator := AuthorizationScope{Role: "operator", UserID: fixture.operatorID}
	resolved, err := service.ResolveFileSourceRecoveryPoint(ctx, point.ID, admin)
	if err != nil {
		t.Fatal(err)
	}
	check := func(stage string, visible bool) {
		t.Helper()
		page, err := service.ListFileSourceVersions(ctx, resolved.BackupSetID, operator, FileSourcePageRequest{Limit: 10})
		found := false
		for _, item := range page.Items {
			if item.RecoveryPointID == point.ID {
				found = true
			}
		}
		if visible && (err != nil || !found) {
			t.Fatalf("%s versions=%+v err=%v", stage, page, err)
		}
		if !visible && (found || (err != nil && !errors.Is(err, backupasset.ErrNotFound))) {
			t.Fatalf("%s leaked versions=%+v err=%v", stage, page, err)
		}
		got, err := service.GetEntry(ctx, point.ID, entry.EntryID, operator)
		if visible && (err != nil || got.EntryID != entry.EntryID) {
			t.Fatalf("%s entry=%+v err=%v", stage, got, err)
		}
		if !visible && !errors.Is(err, backupasset.ErrNotFound) {
			t.Fatalf("%s entry err=%v", stage, err)
		}
		points, err := service.ListRecoveryPoints(ctx, point.RepositoryID, operator, RecoveryPointListRequest{Limit: 10, Sort: RecoveryPointSortCapturedDesc})
		if err != nil {
			t.Fatal(err)
		}
		found = false
		for _, item := range points.Items {
			if item.ID == point.ID {
				found = true
			}
		}
		if found != visible {
			t.Fatalf("%s recovery points=%+v", stage, points)
		}
	}
	own := func(node uint) {
		t.Helper()
		if err := db.Create(&model.NodeOwner{NodeID: node, UserID: fixture.operatorID, CreatedAt: now}).Error; err != nil {
			t.Fatal(err)
		}
	}
	revoke := func(node uint) {
		t.Helper()
		if err := db.Where("node_id = ? AND user_id = ?", node, fixture.operatorID).Delete(&model.NodeOwner{}).Error; err != nil {
			t.Fatal(err)
		}
	}
	check("A only", false)
	own(b.ID)
	check("A and B", true)
	revoke(b.ID)
	check("B revoked", false)
	own(b.ID)
	if err := db.Where("task_id = ? AND node_id = ?", task.ID, b.ID).Delete(&model.TaskBackupSourceNode{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskBackupSourceNode{TaskID: task.ID, NodeID: c.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check("source edited to C", false)
	own(c.ID)
	check("A B and C", true)
	revoke(b.ID)
	check("old run still requires B", false)
	own(b.ID)
	check("historical source restored", true)
	// Legacy runs have no frozen source rows: only the current source set applies.
	lineage, err := backupasset.DecodePublicationLineage(point.LineageJSON)
	if err != nil {
		t.Fatal(err)
	}
	var repo model.BackupRepository
	var link model.TaskRepositoryLink
	if err := db.First(&repo, "id = ?", point.RepositoryID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&link, "id = ?", lineage.TaskRepositoryLinkID).Error; err != nil {
		t.Fatal(err)
	}
	legacyRun := seedCatalogOwnershipRun(t, db, task.ID, now.Add(time.Minute))
	legacy := seedFileSourceTaskPoint(t, db, 901, repo, task, legacyRun, link, backupasset.PointNativeSnapshot, "", now.Add(time.Minute))
	revoke(b.ID)
	versions, err := service.ListFileSourceVersions(ctx, resolved.BackupSetID, operator, FileSourcePageRequest{Limit: 10})
	if err != nil || len(versions.Items) != 1 || versions.Items[0].RecoveryPointID != legacy.ID {
		t.Fatalf("legacy/current sources versions=%+v err=%v", versions, err)
	}
}
