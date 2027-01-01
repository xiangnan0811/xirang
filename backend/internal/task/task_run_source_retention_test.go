package task

import (
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xirang/backend/internal/model"
)

// Match the production foreign-key behavior even though these task fixtures use
// AutoMigrate for their other tables.
func createRetentionSourceTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, statement := range []string{
		`CREATE TABLE task_run_source_nodes (run_id BIGINT NOT NULL REFERENCES task_runs(id) ON DELETE CASCADE, node_id BIGINT NOT NULL, pause_writers BOOLEAN NOT NULL DEFAULT false, PRIMARY KEY (run_id, node_id))`,
		`CREATE TABLE task_cache_source_nodes (task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, node_id BIGINT NOT NULL, run_id BIGINT NOT NULL, cache_field TEXT NOT NULL, PRIMARY KEY (task_id, cache_field, node_id))`,
		`CREATE TABLE alert_source_nodes (alert_id BIGINT NOT NULL REFERENCES alerts(id) ON DELETE CASCADE, node_id BIGINT NOT NULL, PRIMARY KEY (alert_id, node_id))`,
		`CREATE TABLE traffic_sample_source_nodes (sample_id BIGINT NOT NULL REFERENCES task_traffic_samples(id) ON DELETE CASCADE, node_id BIGINT NOT NULL, PRIMARY KEY (sample_id, node_id))`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("create retained source table: %v", err)
		}
	}
}

func testTaskCachePurge(t *testing.T, db *gorm.DB) {
	if err := db.AutoMigrate(&model.User{}, &model.NodeOwner{}); err != nil {
		t.Fatal(err)
	}
	primary := seedRetentionTask(t, db)
	other := seedRetentionTask(t, db)
	owner := model.User{Username: "cache-owner", Role: "operator", PasswordHash: "fixture"}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint{primary.NodeID, other.NodeID} {
		if err := db.Create(&model.NodeOwner{UserID: owner.ID, NodeID: id}).Error; err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Second)
	cutoff := old.Add(24 * time.Hour)
	manager := retentionManager(db)
	for _, prior := range []bool{false, true} {
		entity := primary
		if prior {
			entity = seedRetentionTask(t, db)
			if err := db.Create(&model.NodeOwner{UserID: owner.ID, NodeID: entity.NodeID}).Error; err != nil {
				t.Fatal(err)
			}
			previous := model.TaskRun{TaskID: entity.ID, TriggerType: "manual", Status: "success", CreatedAt: time.Now().UTC(), FinishedAt: &old}
			if err := db.Create(&previous).Error; err != nil {
				t.Fatal(err)
			}
		}
		run := seedExpiredHistoryRun(t, db, entity, old)
		if err := db.Model(&run).Update("started_at", old).Error; err != nil {
			t.Fatal(err)
		}
		for _, id := range []uint{entity.NodeID, other.NodeID} {
			if err := db.Create(&model.TaskRunSourceNode{RunID: run.ID, NodeID: id}).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			updates := map[string]any{"status": "failed", "last_run_at": old, "last_error": "cache detail", "retry_count": 4, "enabled": false, "executor_type": "composed"}
			if err := tx.Model(&entity).Updates(updates).Error; err != nil {
				return err
			}
			return updateCacheWriter(tx, entity, run.ID, updates)
		}); err != nil {
			t.Fatal(err)
		}
		check := func(want string, full bool) {
			t.Helper()
			ceiling := []uint{entity.NodeID}
			if full {
				ceiling = append(ceiling, other.NodeID)
			}
			var got string
			q := model.JoinTaskStatus(db.Model(&model.Task{}), true, owner.ID, ceiling)
			if err := q.Where("tasks.id = ?", entity.ID).Select(model.VisibleTaskStatus + " AS status").Scan(&got).Error; err != nil || got != want {
				t.Fatalf("prior=%v full=%v status=%q want=%q err=%v", prior, full, got, want, err)
			}
		}
		masked := "pending"
		if prior {
			masked = "success"
		}
		check(masked, false)
		check("failed", true)
		if n, err := manager.cleanupExpiredTaskRunBatch(cutoff); err != nil || n != 1 {
			t.Fatalf("purge=%d %v", n, err)
		}
		check(masked, false)
		check("failed", true)
		var raw model.Task
		if err := db.First(&raw, entity.ID).Error; err != nil || raw.Enabled || raw.Status != "failed" || raw.LastError != "cache detail" || raw.RetryCount != 4 || raw.LastRunAt == nil || !raw.LastRunAt.Equal(old) {
			t.Fatalf("purge changed scheduler state: %v", err)
		}
		next := model.TaskRun{TaskID: entity.ID, TriggerType: "manual", Status: "pending", CreatedAt: old}
		if err := db.Create(&next).Error; err != nil {
			t.Fatal(err)
		}
		check("pending", false)
		if err := db.Model(&next).Update("status", "canceled").Error; err != nil {
			t.Fatal(err)
		}
		if n, err := manager.cleanupExpiredTaskRunBatch(cutoff); err != nil || n != 1 {
			t.Fatalf("purge canceled=%d %v", n, err)
		}
		check(masked, false)
		replacement := seedExpiredHistoryRun(t, db, entity, old.Add(time.Minute))
		if err := db.Model(&replacement).Updates(map[string]any{"started_at": old.Add(time.Minute), "status": "success"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			updates := map[string]any{"status": "success", "last_error": "", "retry_count": 0, "last_run_at": old.Add(time.Minute)}
			if err := tx.Model(&entity).Updates(updates).Error; err != nil {
				return err
			}
			if err := tx.Create(&model.TaskRunSourceNode{RunID: replacement.ID, NodeID: entity.NodeID}).Error; err != nil {
				return err
			}
			return updateCacheWriter(tx, entity, replacement.ID, updates)
		}); err != nil {
			t.Fatal(err)
		}
		check("success", false)
		if n, err := manager.cleanupExpiredTaskRunBatch(cutoff); err != nil || n != 1 {
			t.Fatalf("purge replacement=%d %v", n, err)
		}
		check("success", false)
		var rows []model.TaskCacheSourceNode
		if err := db.Where("task_id = ? AND cache_field = ?", entity.ID, "status").Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].RunID != replacement.ID || rows[0].NodeID != entity.NodeID {
			t.Fatalf("cache not replaced: %+v %v", rows, err)
		}
	}
}

func TestTaskRunRetentionPreservesSourceAuthorization(t *testing.T) {
	db := openManagerTestDB(t)
	if err := db.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
		t.Fatal(err)
	}
	runTaskRunRetentionPreservesSourceAuthorization(t, db)
}

func TestTaskRunRetentionPreservesSourceAuthorizationPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	runTaskRunRetentionPreservesSourceAuthorization(t, openTaskRetentionPostgresDB(t, dsn))
}

func runTaskRunRetentionPreservesSourceAuthorization(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Exec(`CREATE TABLE task_backup_source_nodes (task_id BIGINT NOT NULL, node_id BIGINT NOT NULL, PRIMARY KEY (task_id, node_id))`).Error; err != nil {
		t.Fatal(err)
	}
	t.Run("task-cache", func(t *testing.T) { testTaskCachePurge(t, db) })
	taskEntity := seedRetentionTask(t, db)
	otherTask := seedRetentionTask(t, db)
	old := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Second)
	first := seedExpiredHistoryRun(t, db, taskEntity, old)
	if err := db.Model(&model.TaskRun{}).Where("id = ?", first.ID).Update("started_at", old).Error; err != nil {
		t.Fatal(err)
	}
	primary, original, replacement := taskEntity.NodeID, otherTask.NodeID, otherTask.NodeID+100000
	if err := db.Exec(`INSERT INTO task_run_source_nodes (run_id, node_id, pause_writers) VALUES (?, ?, ?), (?, ?, ?)`, first.ID, primary, false, first.ID, original, false).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO task_backup_source_nodes (task_id, node_id) VALUES (?, ?), (?, ?)`, taskEntity.ID, primary, taskEntity.ID, original).Error; err != nil {
		t.Fatal(err)
	}
	log, alert := seedRetentionLogAndAlert(t, db, taskEntity, first, "source-retention")
	sample := model.TaskTrafficSample{TaskID: taskEntity.ID, NodeID: primary, RunStartedAt: old, SampledAt: old}
	unrelated := model.TaskTrafficSample{TaskID: otherTask.ID, NodeID: otherTask.NodeID, RunStartedAt: old, SampledAt: old}
	if err := db.Create(&sample).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&unrelated).Error; err != nil {
		t.Fatal(err)
	}
	// The current configuration changes before the historical run expires.
	if err := db.Exec(`UPDATE task_backup_source_nodes SET node_id = ? WHERE task_id = ? AND node_id = ?`, replacement, taskEntity.ID, original).Error; err != nil {
		t.Fatal(err)
	}
	// Fill the first page, then create a second run with the same start time.
	// Its overlapping and distinct sources must merge on the next page.
	for i := 1; i < defaultSampleCleanupBatchSize; i++ {
		if err := db.Exec(`INSERT INTO task_runs (task_id, node_id_snapshot, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, taskEntity.ID, primary, model.TaskRunStatusFailed, old, old).Error; err != nil {
			t.Fatalf("create batch filler %d: %v", i, err)
		}
	}
	second := seedExpiredHistoryRun(t, db, taskEntity, old)
	if err := db.Model(&model.TaskRun{}).Where("id = ?", second.ID).Update("started_at", old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO task_run_source_nodes (run_id, node_id, pause_writers) VALUES (?, ?, ?), (?, ?, ?)`, second.ID, original, false, second.ID, replacement, false).Error; err != nil {
		t.Fatal(err)
	}
	legacy := seedExpiredHistoryRun(t, db, otherTask, old)
	if err := db.Model(&model.TaskRun{}).Where("id = ?", legacy.ID).Update("started_at", old).Error; err != nil {
		t.Fatal(err)
	}
	noConsumer := seedExpiredHistoryRun(t, db, taskEntity, old)
	if err := db.Exec(`INSERT INTO task_run_source_nodes (run_id, node_id, pause_writers) VALUES (?, ?, ?)`, noConsumer.ID, replacement+1, false).Error; err != nil {
		t.Fatal(err)
	}

	assertAlertVisible := func(retained bool, owned []uint, want int64) {
		t.Helper()
		condition := `NOT EXISTS (SELECT 1 FROM task_run_source_nodes AS source WHERE source.run_id = alerts.task_run_id AND source.node_id NOT IN ?)`
		if retained {
			condition = `NOT EXISTS (SELECT 1 FROM alert_source_nodes AS source WHERE source.alert_id = alerts.id AND source.node_id NOT IN ?)`
		}
		var got int64
		if err := db.Model(&model.Alert{}).Where("alerts.id = ?", alert.ID).Where(condition, owned).Count(&got).Error; err != nil || got != want {
			t.Fatalf("alert retained=%v owned %v visible=%d, want %d: %v", retained, owned, got, want, err)
		}
	}
	assertSampleVisible := func(id uint, owned []uint, want int64) {
		t.Helper()
		var got int64
		q := db.Model(&model.TaskTrafficSample{}).Where("task_traffic_samples.id = ?", id)
		if err := model.ScopeTrafficRunSources(q, owned).Count(&got).Error; err != nil || got != want {
			t.Fatalf("sample %d owned %v visible=%d, want %d: %v", id, owned, got, want, err)
		}
	}
	assertAlertVisible(false, []uint{primary, replacement}, 0)
	assertAlertVisible(false, []uint{primary, original, replacement}, 1)
	assertSampleVisible(sample.ID, []uint{primary, replacement}, 0)
	assertSampleVisible(sample.ID, []uint{primary, original, replacement}, 1)
	assertSampleVisible(unrelated.ID, []uint{otherTask.NodeID}, 1)

	manager := retentionManager(db)
	cutoff := old.Add(24 * time.Hour)
	deleted, err := manager.cleanupExpiredTaskRunBatch(cutoff)
	if err != nil || deleted != defaultSampleCleanupBatchSize {
		t.Fatalf("first cleanup deleted=%d: %v", deleted, err)
	}
	assertAlertVisible(true, []uint{primary, replacement}, 0)
	assertAlertVisible(true, []uint{primary, original, replacement}, 1)
	assertSampleVisible(sample.ID, []uint{primary, replacement}, 0)
	assertSampleVisible(sample.ID, []uint{primary, original, replacement}, 1)
	deleted, err = manager.cleanupExpiredTaskRunBatch(cutoff)
	if err != nil || deleted != 3 {
		t.Fatalf("second cleanup deleted=%d: %v", deleted, err)
	}
	assertSampleVisible(sample.ID, []uint{primary, replacement}, 0)
	assertSampleVisible(sample.ID, []uint{primary, original, replacement}, 1)
	assertSampleVisible(unrelated.ID, []uint{otherTask.NodeID}, 1)
	if retentionTaskRunCount(t, db, legacy.ID) != 0 {
		t.Fatal("legacy run survived cleanup")
	}
	var sourceCount int64
	if err := db.Table("task_run_source_nodes").Count(&sourceCount).Error; err != nil || sourceCount != 0 {
		t.Fatalf("run source rows after cleanup=%d: %v", sourceCount, err)
	}
	var storedAlert model.Alert
	if err := db.First(&storedAlert, alert.ID).Error; err != nil || storedAlert.TaskRunID != nil {
		t.Fatalf("alert reference after cleanup: %+v, %v", storedAlert.TaskRunID, err)
	}
	var logCount int64
	if err := db.Model(&model.TaskLog{}).Where("id = ?", log.ID).Count(&logCount).Error; err != nil || logCount != 0 {
		t.Fatalf("expired log count=%d: %v", logCount, err)
	}
	checkSources := func(table, key string, id uint, want []uint) {
		t.Helper()
		var got []uint
		if err := db.Table(table).Where(key+" = ?", id).Order("node_id").Pluck("node_id", &got).Error; err != nil {
			t.Fatal(err)
		}
		for _, node := range want {
			found := false
			for _, value := range got {
				found = found || value == node
			}
			if !found {
				t.Fatalf("%s source nodes=%v missing %d", table, got, node)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s source nodes=%v, want %v", table, got, want)
		}
	}
	checkSources("alert_source_nodes", "alert_id", alert.ID, []uint{primary, original})
	checkSources("traffic_sample_source_nodes", "sample_id", sample.ID, []uint{primary, original, replacement})
	checkSources("traffic_sample_source_nodes", "sample_id", unrelated.ID, nil)
	if err := db.Delete(&alert).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&sample).Error; err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"alert_source_nodes", "traffic_sample_source_nodes"} {
		var count int64
		if err := db.Table(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("%s rows after consumer deletion=%d: %v", table, count, err)
		}
	}
}
