package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

func TestSourceHistoryAndTaskProjectionSQLitePostgres(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			t.Run("snapshot", func(t *testing.T) { testSourceHistory(t, engine) })
			t.Run("projection", func(t *testing.T) { testTaskSourceProjection(t, engine) })
			t.Run("cache", func(t *testing.T) { testCachedTaskResponses(t, engine) })
		})
	}
}

func sourceHistoryFixture(t *testing.T, engine string) taskFailureSummaryTestFixture {
	t.Helper()
	f := newTaskFailureSummaryTestFixture(t, engine)
	if err := f.db.AutoMigrate(&model.TaskCacheSourceNode{}, &model.Policy{}, &model.TaskTrafficSample{}, &model.TrafficSampleSourceNode{}, &model.RestoreDrillEvidence{}, &model.Alert{}, &model.AlertSourceNode{}); err != nil {
		t.Fatal(err)
	}
	for _, o := range []model.NodeOwner{{NodeID: f.nodeB.ID, UserID: f.operatorB.ID}, {NodeID: f.nodeA.ID, UserID: f.emptyOperator.ID}, {NodeID: f.nodeB.ID, UserID: f.emptyOperator.ID}} {
		if err := f.db.Create(&o).Error; err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func readAsSourceOwner(t *testing.T, db *gorm.DB, actor uint, now time.Time, uri string, out any) {
	t.Helper()
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "operator")
		c.Set(middleware.CtxUserID, actor)
		c.Next()
	})
	tasks := NewTaskHandler(db, nil)
	r.GET("/tasks", tasks.List)
	r.GET("/tasks/:id", tasks.Get)
	r.GET("/traffic", NewOverviewTrafficHandler(db, func() time.Time { return now }).Get)
	r.GET("/nodes/:id/summary", NewNodeSummaryHandler(db).Get)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, uri, nil))
	var resp struct {
		Data json.RawMessage `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil || json.Unmarshal(resp.Data, out) != nil {
		t.Fatalf("GET %s status=%d response=%s", uri, w.Code, w.Body.String())
	}
}

func testSourceHistory(t *testing.T, engine string) {
	f := sourceHistoryFixture(t, engine)
	db := f.db
	// A current task with a different primary, a deleted task and a v2 task
	// edited back to v1 all retain their original event attribution.
	entity := createTaskFailureSummaryTask(t, db, "moved", f.nodeA.ID, "failed")
	started, finished := f.now.Add(-15*time.Minute), f.now.Add(-10*time.Minute)
	failed := model.TaskRun{TaskID: entity.ID, Status: "failed", TriggerType: "manual", StartedAt: &started, FinishedAt: &finished}
	running := model.TaskRun{TaskID: entity.ID, Status: "running", TriggerType: "manual"}
	for _, run := range []*model.TaskRun{&failed, &running} {
		if err := db.Create(run).Error; err != nil {
			t.Fatal(err)
		}
	}
	sample := model.TaskTrafficSample{TaskID: entity.ID, NodeID: f.nodeA.ID, RunStartedAt: started, SampledAt: finished, ThroughputMbps: 12}
	if err := db.Create(&sample).Error; err != nil {
		t.Fatal(err)
	}
	check := func(user uint, want int) {
		t.Helper()
		assertTaskFailureSummary(t, performTaskFailureSummaryHandlerRequest(t, f.handler, "operator", user, "/summary", nil), int64(want))
		var traffic overviewTrafficResponse
		readAsSourceOwner(t, db, user, f.now, "/traffic", &traffic)
		var starts, ends, samples int
		for _, p := range traffic.Points {
			starts += p.StartedCount
			ends += p.FailedCount
			samples += p.SampleCount
		}
		if starts != want || ends != want || samples != want {
			t.Fatalf("operator=%d starts=%d failures=%d samples=%d want=%d", user, starts, ends, samples, want)
		}
		var summary nodeSummaryResponse
		node := f.nodeA.ID
		if user == f.operatorB.ID {
			node = f.nodeB.ID
		}
		readAsSourceOwner(t, db, user, f.now, fmt.Sprintf("/nodes/%d/summary", node), &summary)
		if summary.RunningTasks != int64(want) {
			t.Fatalf("operator=%d running=%d want=%d", user, summary.RunningTasks, want)
		}
	}
	matrix := func(a int) {
		t.Helper()
		check(f.operatorA.ID, a)
		check(f.operatorB.ID, 0)
		check(f.emptyOperator.ID, 1)
	}
	if err := db.Model(&entity).Update("node_id", f.nodeB.ID).Error; err != nil {
		t.Fatal(err)
	}
	matrix(1)
	if err := db.Model(&entity).Updates(map[string]any{"executor_type": "composed", "backup_sources_json": fmt.Sprintf(`{"version":2,"sources":[{"id":"app","kind":"files","node_id":%d,"path":"/app","output":"app"}]}`, f.nodeA.ID)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskBackupSourceNode{TaskID: entity.ID, NodeID: f.nodeA.ID}).Error; err != nil {
		t.Fatal(err)
	}
	matrix(0)
	if err := db.Where("task_id = ?", entity.ID).Delete(&model.TaskBackupSourceNode{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&entity).Updates(map[string]any{"node_id": f.nodeA.ID, "executor_type": "composed", "backup_sources_json": `{"version":1,"sources":[{"id":"app","kind":"files","path":"/app","output":"app"}]}`}).Error; err != nil {
		t.Fatal(err)
	}
	for _, run := range []uint{failed.ID, running.ID} {
		for _, node := range []uint{f.nodeA.ID, f.nodeB.ID} {
			if err := db.Create(&model.TaskRunSourceNode{RunID: run, NodeID: node}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	matrix(0)
	// AutoMigrate infers a Task association. The shipped task_runs schema
	// deliberately retains historical rows without a live task (migration 6).
	if engine == "postgres" {
		if err := db.Migrator().DropConstraint(&model.TaskRun{}, "fk_task_runs_task"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Delete(&entity).Error; err != nil {
		t.Fatal(err)
	}
	matrix(0)
	if err := db.Where("run_id IN ?", []uint{failed.ID, running.ID}).Delete(&model.TaskRunSourceNode{}).Error; err != nil {
		t.Fatal(err)
	}
	matrix(1)
}

func testCachedTaskResponses(t *testing.T, engine string) {
	f := sourceHistoryFixture(t, engine)
	// The production task writer and the revision predicate use UTC. SQLite
	// compares the stored timestamp including its offset, unlike PostgreSQL.
	db := f.db.Session(&gorm.Session{NowFunc: func() time.Time { return time.Now().UTC() }})
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "/srv")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "/backup")
	if err := db.Exec(`CREATE TABLE backup_asset_auto_links(task_id BIGINT PRIMARY KEY, actor_id BIGINT NOT NULL, target_identity TEXT NOT NULL DEFAULT '')`).Error; err != nil {
		t.Fatal(err)
	}
	started := f.now.Add(-time.Hour)
	for i, want := range []string{"pending", "success"} {
		entity := model.Task{Name: fmt.Sprintf("edited-%d", i), NodeID: f.nodeA.ID, ExecutorType: "composed", RsyncTarget: fmt.Sprintf("/backup/test-%d", i), BackupSourcesJSON: `{"version":1,"sources":[{"id":"app","kind":"files","path":"/srv/app","output":"app"}]}`, Status: "failed", LastError: "private failure", LastRunAt: &started, RetryCount: 3, VerifyStatus: "failed"}
		if err := db.Create(&entity).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&entity).Update("enabled", false).Error; err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			prior := model.TaskRun{TaskID: entity.ID, Status: "success", TriggerType: "manual", FinishedAt: &started, VerifyStatus: "passed"}
			if err := db.Create(&prior).Error; err != nil {
				t.Fatal(err)
			}
		}
		run := model.TaskRun{TaskID: entity.ID, Status: "failed", TriggerType: "manual", StartedAt: &started, FinishedAt: &f.now, VerifyStatus: "failed"}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		for _, nodeID := range []uint{f.nodeA.ID, f.nodeB.ID} {
			if err := db.Create(&model.TaskRunSourceNode{RunID: run.ID, NodeID: nodeID}).Error; err != nil {
				t.Fatal(err)
			}
		}
		seedCachedFields(t, db, entity.ID, run.ID, f.nodeA.ID, f.nodeB.ID)
		for _, purged := range []bool{false, true} {
			if purged {
				if err := db.Where("run_id = ?", run.ID).Delete(&model.TaskRunSourceNode{}).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Delete(&run).Error; err != nil {
					t.Fatal(err)
				}
			}
			for _, actor := range []uint{f.operatorA.ID, f.emptyOperator.ID} {
				var raw model.Task
				if err := db.First(&raw, entity.ID).Error; err != nil {
					t.Fatal(err)
				}
				if raw.Enabled || raw.Status != "failed" || raw.LastError != "private failure" || raw.RetryCount != 3 {
					t.Fatal("display changed scheduling or cached state")
				}
				router := gin.New()
				router.Use(func(c *gin.Context) {
					c.Set(middleware.CtxRole, "operator")
					c.Set(middleware.CtxUserID, actor)
					c.Next()
				})
				router.PUT("/tasks/:id", NewTaskHandler(db, nil).Update)
				path := fmt.Sprintf("/tasks/%d", entity.ID)
				name := fmt.Sprintf("cache-%d-%d-%t", i, actor, purged)
				body := fmt.Sprintf(`{"expected_revision":%q,"name":%q}`, task.TaskRevision(raw), name)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest(http.MethodPut, path, strings.NewReader(body)))
				var updated struct {
					Data taskResponse `json:"data"`
				}
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &updated) != nil || updated.Data.Name != name || updated.Data.HasActiveRun != nil {
					t.Fatalf("rename: %d %s", w.Code, w.Body.String())
				}
				var detail taskResponse
				readAsSourceOwner(t, db, actor, f.now, path, &detail)
				var listed []taskResponse
				readAsSourceOwner(t, db, actor, f.now, "/tasks?keyword="+name, &listed)
				if len(listed) != 1 {
					t.Fatalf("rename not visible to owner: %d", len(listed))
				}
				var filtered []taskResponse
				readAsSourceOwner(t, db, actor, f.now, "/tasks?status=failed&keyword="+name, &filtered)
				full := actor == f.emptyOperator.ID
				if full != (len(filtered) == 1) {
					t.Fatalf("cache leaked or missing in filtered list: full=%t purged=%t", full, purged)
				}
				for _, row := range []taskResponse{updated.Data, detail, listed[0]} {
					if full {
						if row.Status != "failed" || row.LastRunAt == nil || row.LastError != "private failure" || row.RetryCount != 3 {
							t.Fatalf("full access lost: purged=%t", purged)
						}
					} else if row.Status != want || row.LastError != "" || row.RetryCount != 0 || row.LastRunAt != nil || row.VerifyStatus == "failed" {
						t.Fatalf("incorrect projected cache status=%s want=%s purged=%t", row.Status, want, purged)
					}
				}
			}
		}
	}
}

func seedCachedFields(t *testing.T, db *gorm.DB, taskID, runID uint, nodes ...uint) {
	t.Helper()
	var rows []model.TaskCacheSourceNode
	for _, nodeID := range nodes {
		for _, field := range []string{"status", "last_error", "last_run_at", "verify_status", "retry_count"} {
			rows = append(rows, model.TaskCacheSourceNode{TaskID: taskID, RunID: runID, NodeID: nodeID, Field: field})
		}
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
}

func testTaskSourceProjection(t *testing.T, engine string) {
	f := sourceHistoryFixture(t, engine)
	db := f.db
	early, late := f.now.Add(-time.Hour), f.now.Add(-time.Minute)
	entities := make([]model.Task, 3)
	var prior, latest uint
	for i := range entities {
		entity := &entities[i]
		*entity = model.Task{Name: fmt.Sprintf("projection-%d", i), NodeID: f.nodeA.ID, ExecutorType: "composed", BackupSourcesJSON: `{"version":1,"sources":[{"id":"app","kind":"files","path":"/app","output":"app"}]}`, Status: "failed", LastRunAt: &late, LastError: "unavailable-run", VerifyStatus: "failed", RetryCount: 2}
		if i == 2 {
			entity.Status = "running"
		}
		if err := db.Create(entity).Error; err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			visible := model.TaskRun{TaskID: entity.ID, Status: "success", TriggerType: "manual", FinishedAt: &early, DurationMs: 17, VerifyStatus: "passed"}
			if err := db.Create(&visible).Error; err != nil {
				t.Fatal(err)
			}
			prior = visible.ID
		}
		hidden := model.TaskRun{TaskID: entity.ID, Status: entity.Status, TriggerType: "manual", VerifyStatus: "failed", StartedAt: &late, Progress: 83}
		if i != 2 {
			hidden.FinishedAt = &late
			hidden.DurationMs = 99
		}
		if err := db.Create(&hidden).Error; err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			latest = hidden.ID
		}
		seedCachedFields(t, db, entity.ID, hidden.ID, f.nodeA.ID, f.nodeB.ID)
		for _, node := range []uint{f.nodeA.ID, f.nodeB.ID} {
			if err := db.Create(&model.TaskRunSourceNode{RunID: hidden.ID, NodeID: node}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, user := range []uint{f.operatorA.ID, f.emptyOperator.ID} {
		var filtered []taskResponse
		readAsSourceOwner(t, db, user, f.now, "/tasks?status=failed&sort=-recent_activity", &filtered)
		if user == f.operatorA.ID && len(filtered) != 0 || user == f.emptyOperator.ID && len(filtered) != 2 {
			t.Fatalf("status filter leaked or hid execution for %d: %d", user, len(filtered))
		}
		var list []taskResponse
		readAsSourceOwner(t, db, user, f.now, "/tasks?sort=-last_finished_at", &list)
		if len(list) != 3 {
			t.Fatalf("missing tasks: %d", len(list))
		}
		if user == f.operatorA.ID && list[0].ID != entities[1].ID {
			t.Fatal("sorting included an invisible terminal run")
		}
		for _, item := range list {
			var detail taskResponse
			readAsSourceOwner(t, db, user, f.now, fmt.Sprintf("/tasks/%d", item.ID), &detail)
			for _, row := range []taskResponse{item, detail} {
				if row.HasActiveRun == nil {
					t.Fatal("missing activity projection")
				}
				if user == f.emptyOperator.ID {
					if row.ID == entities[1].ID && (row.LastFinishedRunID == nil || *row.LastFinishedRunID != latest || row.LastDurationMs == nil || *row.LastDurationMs != 99) {
						t.Fatal("full owner lost latest run")
					}
					if row.ID == entities[2].ID && (!*row.HasActiveRun || row.Progress == nil || *row.Progress != 83 || row.ActiveStartedAt == nil) {
						t.Fatal("full owner lost active execution")
					}
					continue
				}
				if *row.HasActiveRun || row.Progress != nil || row.ActiveStartedAt != nil || row.ActiveRunStatus != nil || row.LastRunAt != nil || row.LastError != "" || row.RetryCount != 0 || row.Status == "running" || row.Status == "failed" {
					t.Fatalf("hidden activity leaked for %d", row.ID)
				}
				if row.ID == entities[1].ID {
					if row.LastFinishedRunID == nil || *row.LastFinishedRunID != prior || row.LastFinishedStatus == nil || *row.LastFinishedStatus != "success" || row.LastDurationMs == nil || *row.LastDurationMs != 17 || row.LastFinishedAt == nil || !row.LastFinishedAt.Equal(early) || row.VerifyStatus != "passed" {
						t.Fatal("latest authorized terminal metadata missing")
					}
				} else if row.LastFinishedRunID != nil || row.LastFinishedAt != nil || row.LastDurationMs != nil || row.LastFinishedStatus != nil || row.VerifyStatus != "none" {
					t.Fatal("invisible sole run leaked")
				}
			}
		}
	}
}
