package api

import (
	"net/http"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

func TestLinkedManualBackupRouter(t *testing.T) {
	for _, tc := range []struct {
		name, user string
		query      func(string) string
		linked     bool
		want       int
	}{
		{"admin", "admin", func(r string) string { return "?mode=backup&expected_linked_revision=" + r }, true, http.StatusAccepted},
		{"operator", "operator", func(r string) string { return "?mode=backup&expected_linked_revision=" + r }, true, http.StatusForbidden},
		{"missing session", "", func(r string) string { return "?mode=backup&expected_linked_revision=" + r }, true, http.StatusUnauthorized},
		{"missing link", "admin", func(r string) string { return "?mode=backup&expected_linked_revision=" + r }, false, http.StatusConflict},
		{"stale revision", "admin", func(string) string { return "?mode=backup&expected_linked_revision=1" }, true, http.StatusConflict},
		{"empty revision", "admin", func(string) string { return "?mode=backup&expected_linked_revision=" }, true, http.StatusBadRequest},
		{"noncanonical revision", "admin", func(r string) string { return "?mode=backup&expected_linked_revision=0" + r }, true, http.StatusBadRequest},
		{"duplicate revision", "admin", func(r string) string {
			return "?mode=backup&expected_linked_revision=" + r + "&expected_linked_revision=" + r
		}, true, http.StatusBadRequest},
		{"missing mode", "admin", func(r string) string { return "?expected_linked_revision=" + r }, true, http.StatusBadRequest},
		{"other mode", "admin", func(r string) string { return "?mode=other&expected_linked_revision=" + r }, true, http.StatusBadRequest},
		{"duplicate mode", "admin", func(r string) string { return "?mode=backup&mode=other&expected_linked_revision=" + r }, true, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := manualBackupRouterFixture(t)
			if err := fixture.db.AutoMigrate(&model.TaskRepositoryLink{}); err != nil {
				t.Fatal(err)
			}
			node := seedEmergencyBackupNode(t, fixture.db, 100)
			taskEntity := seedEmergencyBackupTask(t, fixture.db, 500, node.ID, true)
			if err := fixture.db.Model(&taskEntity).Updates(map[string]any{"rsync_source": "/source", "rsync_target": "/target"}).Error; err != nil {
				t.Fatal(err)
			}
			if err := fixture.db.First(&taskEntity, taskEntity.ID).Error; err != nil {
				t.Fatal(err)
			}
			if tc.user == "operator" {
				if err := fixture.db.Create(&model.NodeOwner{NodeID: node.ID, UserID: fixture.users["operator"].ID}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if tc.linked {
				link := model.TaskRepositoryLink{ID: "link", TaskID: &taskEntity.ID, RepositoryID: "repository", PublicationMode: string(backupasset.PublicationLegacyMutable), LinkedAt: time.Now().UTC()}
				if err := fixture.db.Create(&link).Error; err != nil {
					t.Fatal(err)
				}
			}
			response := manualBackupTriggerRequest(t, fixture, taskEntity.ID, tc.query(task.TaskRevision(taskEntity)), fixture.tokens[tc.user], "")
			if response.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", response.Code, tc.want, response.Body.String())
			}
			if tc.want != http.StatusAccepted {
				assertNoEmergencyBackupExecution(t, fixture, taskEntity.ID)
				return
			}
			if count := countTaskRuns(t, fixture.db, taskEntity.ID); count != 1 {
				t.Fatalf("one confirmed backup created %d runs", count)
			}
			var run model.TaskRun
			if err := fixture.db.Where("task_id = ?", taskEntity.ID).First(&run).Error; err != nil || !run.ManualBackupOnly || run.TriggerType != "manual" {
				t.Fatalf("expected restricted run: %+v err=%v", run, err)
			}
		})
	}
}
