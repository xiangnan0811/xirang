package api

import (
	"net/http"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

func TestLinkedManualBackupBusyConflicts(t *testing.T) {
	for _, state := range []string{"paused", "running", "retrying", "queued", "node busy"} {
		for _, conditional := range []bool{true, false} {
			t.Run(state+map[bool]string{true: " conditional", false: " ordinary"}[conditional], func(t *testing.T) {
				fixture := manualBackupRouterFixture(t)
				if err := fixture.db.AutoMigrate(&model.TaskRepositoryLink{}); err != nil {
					t.Fatal(err)
				}
				node := seedEmergencyBackupNode(t, fixture.db, 100)
				taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
				if err := fixture.db.Model(&taskEntity).Updates(map[string]any{"rsync_source": "/source", "rsync_target": "/target"}).Error; err != nil {
					t.Fatal(err)
				}
				link := model.TaskRepositoryLink{ID: "link", TaskID: &taskEntity.ID, RepositoryID: "repository", PublicationMode: string(backupasset.PublicationLegacyMutable), LinkedAt: time.Now().UTC()}
				if err := fixture.db.Create(&link).Error; err != nil {
					t.Fatal(err)
				}
				existing := int64(0)
				switch state {
				case "paused":
					if err := fixture.db.Model(&taskEntity).Update("enabled", false).Error; err != nil {
						t.Fatal(err)
					}
				case "running", "retrying":
					if err := fixture.db.Model(&taskEntity).Update("status", state).Error; err != nil {
						t.Fatal(err)
					}
				case "queued":
					run := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: model.TaskRunStatusPending}
					if err := fixture.db.Create(&run).Error; err != nil {
						t.Fatal(err)
					}
					existing = 1
				case "node busy":
					other := seedEmergencyBackupTask(t, fixture.db, 501, node.ID, true)
					if err := fixture.db.Model(&other).Update("status", "running").Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := fixture.db.First(&taskEntity, taskEntity.ID).Error; err != nil {
					t.Fatal(err)
				}
				query := "?mode=backup"
				want := http.StatusBadRequest
				if conditional {
					query += "&expected_linked_revision=" + task.TaskRevision(taskEntity)
					want = http.StatusConflict
				}
				if state == "retrying" && !conditional {
					return
				} // Ordinary backup has no retry-state restriction.
				resp := manualBackupTriggerRequest(t, fixture, taskEntity.ID, query, fixture.tokens["admin"], "")
				if resp.Code != want {
					t.Fatalf("status=%d want=%d body=%s", resp.Code, want, resp.Body.String())
				}
				if count := countTaskRuns(t, fixture.db, taskEntity.ID); count != existing {
					t.Fatalf("run count=%d want=%d", count, existing)
				}
				if calls := fixture.executor.snapshotCalls(); len(calls) != 0 {
					t.Fatalf("unexpected executions %v", calls)
				}
			})
		}
	}
}
