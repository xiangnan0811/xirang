package api

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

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
}
