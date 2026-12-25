package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
)

func TestDatabaseRepairWithoutManagedAssets(t *testing.T) {
	fx := newRcloneHTTPFixture(t, "", nil)
	db := fx.db
	fx.router = NewRouter(Dependencies{DB: db, JWTManager: fx.jwt, SettingsService: fx.setting})
	root := t.TempDir()
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", root)
	node := model.Node{Name: "database-node", Host: "127.0.0.1", Port: 22, AuthType: "key", Username: "backup", BackupDir: "database"}
	cred := model.AppCredential{Name: "database-credential", Type: "postgres", Config: `{"user":"postgres"}`}
	for _, row := range []any{&node, &cred} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	p := model.Policy{Name: "database-policy", SourcePath: "", BackupScope: "database_only", TargetPath: root, AppProfile: cred.Type, AppCredentialID: &cred.ID, CronSpec: "0 2 29 * *"}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: p.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "database-task", Source: "policy", NodeID: node.ID, PolicyID: &p.ID, RsyncTarget: filepath.Join(root, "target"), CronSpec: p.CronSpec, ExecutorType: "rsync", Status: "pending", Enabled: true}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/tasks/%d/database-repair", task.ID)
	var view struct {
		State, Revision string
		CanRepair       bool `json:"can_repair"`
	}
	fx.request("GET", path, nil, 200, &view)
	if !view.CanRepair {
		t.Fatalf("unmanaged installation: %+v", view)
	}
	fx.request("POST", path, map[string]any{"revision": view.Revision, "resume_schedule": true}, 200, &view)
	if view.State != "ready" {
		t.Fatalf("prepared task: %+v", view)
	}
	if err := db.First(&task, task.ID).Error; err != nil || !task.Enabled || task.NextRunAt == nil {
		t.Fatalf("schedule not restored: %v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("disabled installation unexpectedly registered assets")
	}
}

func TestDatabaseRepairRuntimePreservesOriginal(t *testing.T) {
	fx := newRcloneHTTPFixture(t, "", nil)
	db := fx.db
	root := t.TempDir()
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", root)
	old := filepath.Join(root, "2")
	payload := []byte("SELECT 'old database';\n")
	if err := os.WriteFile(old, payload, 0600); err != nil {
		t.Fatal(err)
	}
	initial, err := os.Stat(old)
	if err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "database-node", Host: "127.0.0.1", Port: 22, AuthType: "key", Username: "backup", BackupDir: "database"}
	cred := model.AppCredential{Name: "database-credential", Type: "docker-postgres", Config: `{"container_name":"database","user":"postgres"}`}
	for _, row := range []any{&node, &cred} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	p := model.Policy{Name: "database-policy", SourcePath: "/tmp/xirang-docker-pg-backup.sql", TargetPath: root, AppProfile: cred.Type, AppCredentialID: &cred.ID, CronSpec: "0 2 29 * *"}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: p.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "database-task", Source: "policy", NodeID: node.ID, PolicyID: &p.ID, RsyncTarget: old, RsyncSource: p.SourcePath, CronSpec: p.CronSpec, ExecutorType: "rsync", Status: "failed"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").Preload("Policy").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	manifest, err := model.EncodeRsyncCaptureManifest(model.RsyncCaptureManifest{Layout: "single_file", Entries: []model.RsyncCaptureManifestEntry{{Kind: "file", Size: int64(len(payload)), SHA256: fmt.Sprintf("%x", sha256.Sum256(payload))}}})
	if err != nil {
		t.Fatal(err)
	}
	sidecar, err := model.EncodeRsyncCaptureRootSidecar("")
	if err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: task.ID, TriggerType: "manual", Status: "success", VerifyStatus: "passed", BackupGenerationState: "verified", BackupCaptureLayout: "single_file", BackupCaptureRoot: sidecar, BackupCaptureManifest: manifest, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/tasks/%d/database-repair", task.ID)
	type response struct {
		State, Reason, Revision string
		Old                     *struct {
			Run       uint `json:"run_id"`
			Integrity string
		} `json:"old_copy"`
		New string `json:"new_location"`
	}
	queued := model.TaskCronOccurrence{TaskID: task.ID, State: model.TaskCronOccurrenceStateQueued, ScheduledAt: time.Now().UTC().Truncate(time.Second)}
	if err := db.Create(&queued).Error; err != nil {
		t.Fatal(err)
	}
	var preview response
	fx.request("GET", path, nil, 200, &preview)
	if preview.State != "available" || preview.Old == nil || preview.Old.Run != run.ID || preview.New == old {
		t.Fatalf("wrong preview %+v", preview)
	}
	if _, err := os.Stat(preview.New); !os.IsNotExist(err) {
		t.Fatal("preview created a directory")
	}
	confirm := map[string]any{"revision": preview.Revision, "resume_schedule": false}
	fx.request("POST", path, map[string]any{"revision": "stale", "resume_schedule": false}, 409, nil)
	if err := os.WriteFile(old, bytes.Repeat([]byte{'x'}, len(payload)), 0600); err != nil {
		t.Fatal(err)
	}
	fx.request("POST", path, confirm, 409, nil)
	if err := os.WriteFile(old, payload, 0600); err != nil {
		t.Fatal(err)
	}
	var verified response
	fx.request("POST", path+"/verify", map[string]any{}, 200, &verified)
	if verified.Old == nil || verified.Old.Integrity != "passed" {
		t.Fatal("original proof mismatch")
	}
	// An orphaned directory after a failed commit must not be reused or removed.
	orphan := preview.New
	if err := os.Mkdir(orphan, 0700); err != nil {
		t.Fatal(err)
	}
	fx.request("POST", path, confirm, 409, nil)
	fx.request("GET", path, nil, 200, &preview)
	if preview.New == orphan || preview.State != "available" {
		t.Fatal("retry stranded by orphaned directory")
	}
	confirm["revision"] = preview.Revision
	var result response
	fx.request("POST", path, confirm, 200, &result)
	if result.State != "ready" || result.Old == nil || result.Old.Run != run.ID {
		t.Fatalf("unexpected repair %+v", result)
	}
	fx.request("POST", path, confirm, 409, nil)
	if err := db.First(&queued, queued.ID).Error; err != nil || queued.State != model.TaskCronOccurrenceStateCanceled {
		t.Fatalf("stale occurrence: %v %s", err, queued.State)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatal("orphan was removed")
	}
	var after model.Task
	if err := db.Preload("Policy").First(&after, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Enabled || after.RsyncSource != "" || after.Policy.BackupScope != "database_only" || after.CronSpec != p.CronSpec || after.RsyncTarget != preview.New {
		t.Fatalf("task wasn't switched safely")
	}
	if err := repository.CheckDatabaseRepairBinding(context.Background(), db, after); err != nil {
		t.Fatal(err)
	}
	if err := policy.ValidateProtectedTargets(db, []policy.TargetOwner{{TaskID: task.ID, Target: old}}); err == nil {
		t.Fatal("old file was reusable")
	}
	var count int64
	if err := db.Model(&model.TaskRun{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatal("repair ran a backup")
	}
	fx.request("POST", path+"/verify", map[string]any{}, 200, &verified)
	if verified.Old == nil || verified.Old.Integrity != "passed" {
		t.Fatal("after repair evidence was lost")
	}
	if err := db.Model(&p).Updates(map[string]any{"backup_scope": "database_and_files", "source_path": "/srv/app"}).Error; err != nil {
		t.Fatal(err)
	}
	var updated response
	fx.request("GET", path, nil, 200, &updated)
	if updated.Old == nil || updated.Old.Run != run.ID {
		t.Fatal("policy scope hid protected file")
	}
	var artifact struct {
		ID string `json:"artifact_id"`
	}
	fx.request("POST", path+"/artifact", map[string]any{}, 200, &artifact)
	if len(artifact.ID) != 32 {
		t.Fatal("missing protected identity")
	}
	actual, err := os.Stat(old)
	if err != nil || !os.SameFile(initial, actual) {
		t.Fatal("original inode changed")
	}
	data, err := os.ReadFile(old)
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatal("original bytes changed")
	}
}
