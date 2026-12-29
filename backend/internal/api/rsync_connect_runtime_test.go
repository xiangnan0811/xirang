package api

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/backupasset/ga"
	"xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/model"
)

func TestReviewedRsyncDirectoryConnectHTTP(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", root)
	fx := newRcloneHTTPFixture(t, "", nil)
	node := model.Node{Name: "source", Host: "192.0.2.10", Port: 22, AuthType: "key", Username: "backup"}
	if err := fx.db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"old", "new"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	task := model.Task{Name: "manual", Source: "manual", NodeID: node.ID, ExecutorType: "rsync", RsyncSource: "/srv/data/", RsyncTarget: filepath.Join(root, "old"), Status: "failed"}
	if err := fx.db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	review := func() map[string]any {
		var detail struct{ Revision string }
		fx.request("GET", fmt.Sprintf("/api/v1/tasks/%d", task.ID), nil, 200, &detail)
		return map[string]any{"task_id": task.ID, "expected_revision": detail.Revision}
	}
	// Exercise the same inventory producer and paginated API that supply the task link.
	dispatcher := alerting.NewDispatcher(fx.db, nil, nil)
	if err := dispatcher.ReconcileAssetAlerts(t.Context(), "partial", []ga.Issue{{Code: "backup_blocked", TaskIDs: []uint{task.ID}}}); err != nil {
		t.Fatal(err)
	}
	var alerts []struct {
		ID        uint `json:"id"`
		TaskID    uint `json:"task_id"`
		Retryable bool `json:"retryable"`
	}
	fx.request("GET", fmt.Sprintf("/api/v1/alerts?task_id=%d", task.ID), nil, 200, &alerts)
	if len(alerts) != 1 || alerts[0].TaskID != task.ID || alerts[0].Retryable {
		t.Fatalf("expected a read-only task link: %+v", alerts)
	}
	fx.request("POST", fmt.Sprintf("/api/v1/alerts/%d/ack", alerts[0].ID), nil, 200, nil)
	file := filepath.Join(root, "new", "original.txt")
	if err := os.WriteFile(file, []byte("original data"), 0600); err != nil {
		t.Fatal(err)
	}
	const connect = "/api/v1/backup-repositories/connect"
	stale := review()
	if err := fx.db.Model(&task).Update("rsync_target", filepath.Join(root, "new")).Error; err != nil {
		t.Fatal(err)
	}
	fx.request("POST", connect, stale, 409, nil)
	var result repository.ConnectResult
	fx.request("POST", connect, review(), 200, &result)
	if result.MutablePoint == nil || result.Repository.ID == "" || result.MutablePoint.RepositoryID != result.Repository.ID {
		t.Fatal("connection did not return a browsable source for the reviewed repository")
	}
	if count := countTaskRuns(t, fx.db, task.ID); count != 0 {
		t.Fatalf("acknowledgement and link alone started %d runs", count)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "original data" {
		t.Fatalf("original file changed during link: %v", err)
	}
}
