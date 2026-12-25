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

// seedDatabaseHostDrift models a legacy single-file export followed by failed
// attempts that never began writing after the node's address changed.
func seedDatabaseHostDrift(t *testing.T, fx *rcloneHTTPFixture, root string, payload []byte) (model.Task, model.TaskRun, string) {
	t.Helper()
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", root)
	node := model.Node{Name: "drift-node", Host: "192.0.2.10", Port: 22, AuthType: "key", Username: "backup", BackupDir: "database"}
	cred := model.AppCredential{Name: "drift-credential", Type: "docker-postgres", Config: `{"container_name":"database","user":"postgres"}`}
	for _, row := range []any{&node, &cred} {
		if err := fx.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	p := model.Policy{Name: "drift-policy", SourcePath: "/tmp/xirang-docker-pg-backup.sql", TargetPath: root, AppProfile: cred.Type, AppCredentialID: &cred.ID, CronSpec: "0 2 29 * *"}
	if err := fx.db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	if err := fx.db.Create(&model.PolicyNode{PolicyID: p.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	path := policy.PolicyNodeTargetPath(p.TargetPath, p.ID, node.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, payload, 0600); err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: 2, Name: "drift-task", Source: "policy", NodeID: node.ID, PolicyID: &p.ID, RsyncTarget: path, RsyncSource: p.SourcePath, CronSpec: p.CronSpec, ExecutorType: "rsync", Status: "failed"}
	if err := fx.db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := fx.db.Preload("Node").Preload("Policy").First(&task, task.ID).Error; err != nil {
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
	run := model.TaskRun{ID: 6, TaskID: task.ID, NodeIDSnapshot: node.ID, TriggerType: "manual", Status: "success", VerifyStatus: "passed", BackupGenerationState: model.TaskRunGenerationStateVerified, BackupCaptureLayout: "single_file", BackupCaptureRoot: sidecar, BackupCaptureManifest: manifest, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
	if err := fx.db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	if err := fx.db.Model(&node).Update("host", "192.0.2.20").Error; err != nil {
		t.Fatal(err)
	}
	if err := fx.db.Preload("Node").Preload("Policy").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	fingerprint := model.TaskRunBackupConfigFingerprint(task)
	if fingerprint == run.BackupConfigFingerprint {
		t.Fatal("host change did not change fingerprint")
	}
	for _, id := range []uint{15, 16, 17, 23, 24} {
		attempt := model.TaskRun{ID: id, TaskID: task.ID, NodeIDSnapshot: node.ID, TriggerType: "manual", Status: "failed", BackupGenerationState: model.TaskRunGenerationStateNoStart, BackupConfigFingerprint: fingerprint}
		if err := fx.db.Create(&attempt).Error; err != nil {
			t.Fatal(err)
		}
	}
	return task, run, path
}

type databaseDriftRepairView struct {
	State, Reason, Revision string
	CanRepair               bool   `json:"can_repair"`
	ConfigurationChanged    bool   `json:"configuration_changed"`
	NewLocation             string `json:"new_location"`
	OldCopy                 *struct {
		RunID                uint   `json:"run_id"`
		Integrity            string `json:"integrity"`
		ConfigurationChanged bool   `json:"configuration_changed"`
	} `json:"old_copy"`
}

func TestDatabaseRepairHostDriftRejectsUnsafeEvidence(t *testing.T) {
	for _, scenario := range []string{"same-size-corruption", "changed-size", "missing-file", "later-uncertain-write", "missing-record", "missing-manifest", "retarget", "shared-target", "different-node", "revoked-binding", "custom-hook"} {
		t.Run(scenario, func(t *testing.T) {
			fx := newRcloneHTTPFixture(t, "", nil)
			payload := []byte("SELECT 'old database';\n")
			task, run, path := seedDatabaseHostDrift(t, fx, t.TempDir(), payload)
			endpoint := fmt.Sprintf("/api/v1/tasks/%d/database-repair", task.ID)
			var before databaseDriftRepairView
			fx.request("GET", endpoint, nil, 200, &before)
			if !before.CanRepair || !before.ConfigurationChanged || before.OldCopy == nil || !before.OldCopy.ConfigurationChanged || before.OldCopy.RunID != run.ID {
				t.Fatalf("drift preview: %+v", before)
			}
			expectedTarget := path
			expectedReason := ""
			switch scenario {
			case "same-size-corruption":
				if err := os.WriteFile(path, bytes.Repeat([]byte{'x'}, len(payload)), 0600); err != nil {
					t.Fatal(err)
				}
				var verified databaseDriftRepairView
				fx.request("POST", endpoint+"/verify", map[string]any{}, 200, &verified)
				if verified.OldCopy == nil || verified.OldCopy.Integrity != "failed" {
					t.Fatalf("corrupt copy verified: %+v", verified)
				}
				fx.request("GET", endpoint, nil, 200, &before)
			case "changed-size":
				expectedReason = "copy_unavailable"
				if err := os.WriteFile(path, append(payload, 'x'), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing-file":
				expectedReason = "copy_unavailable"
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "later-uncertain-write":
				expectedReason = "evidence_conflict"
				attempt := model.TaskRun{ID: 25, TaskID: task.ID, NodeIDSnapshot: task.NodeID, TriggerType: "manual", Status: "failed", BackupGenerationState: model.TaskRunGenerationStateUnknown}
				if err := fx.db.Create(&attempt).Error; err != nil {
					t.Fatal(err)
				}
			case "missing-record":
				expectedReason = "evidence_missing"
				if err := fx.db.Delete(&run).Error; err != nil {
					t.Fatal(err)
				}
			case "missing-manifest":
				expectedReason = "evidence_missing"
				if err := fx.db.Model(&run).Update("backup_capture_manifest", "").Error; err != nil {
					t.Fatal(err)
				}
			case "shared-target":
				expectedReason = "evidence_conflict"
				other := model.Task{Name: "different writer", NodeID: task.NodeID, ExecutorType: "rsync", RsyncSource: "/srv/other", RsyncTarget: filepath.Dir(path), Status: "success"}
				if err := fx.db.Create(&other).Error; err != nil {
					t.Fatal(err)
				}
			case "different-node":
				expectedReason = "evidence_conflict"
				other := model.Node{Name: "unrelated-node", Host: "192.0.2.50", Port: 22, AuthType: "key", Username: "backup", BackupDir: "other"}
				if err := fx.db.Create(&other).Error; err != nil {
					t.Fatal(err)
				}
				if err := fx.db.Create(&model.PolicyNode{PolicyID: *task.PolicyID, NodeID: other.ID}).Error; err != nil {
					t.Fatal(err)
				}
				if err := fx.db.Model(&model.Task{}).Where("id = ?", task.ID).Update("node_id", other.ID).Error; err != nil {
					t.Fatal(err)
				}
			case "revoked-binding":
				expectedReason = "manual_review"
				if err := fx.db.Where("policy_id = ?", *task.PolicyID).Delete(&model.PolicyNode{}).Error; err != nil {
					t.Fatal(err)
				}
			case "custom-hook":
				expectedReason = "manual_review"
				if err := fx.db.Model(&model.Policy{}).Where("id = ?", *task.PolicyID).Update("pre_hook", "echo custom").Error; err != nil {
					t.Fatal(err)
				}
			case "retarget":
				expectedReason = "evidence_conflict"
				expectedTarget = filepath.Join(filepath.Dir(path), "different-target")
				if err := os.WriteFile(expectedTarget, payload, 0600); err != nil {
					t.Fatal(err)
				}
				if err := fx.db.Model(&task).Update("rsync_target", expectedTarget).Error; err != nil {
					t.Fatal(err)
				}
			}
			fx.request("POST", endpoint+"/artifact", map[string]any{}, 409, nil)
			fx.request("POST", endpoint, map[string]any{"revision": before.Revision, "resume_schedule": false}, 409, nil)
			var after model.Task
			if err := fx.db.First(&after, task.ID).Error; err != nil || after.RsyncTarget != expectedTarget {
				t.Fatalf("unsafe repair changed target: %+v err=%v", after, err)
			}
			if _, err := os.Stat(before.NewLocation); !os.IsNotExist(err) {
				t.Fatalf("unsafe repair created destination: %v", err)
			}
			if scenario != "same-size-corruption" {
				var blocked databaseDriftRepairView
				fx.request("GET", endpoint, nil, 200, &blocked)
				if blocked.CanRepair || blocked.State != "blocked" || blocked.Reason != expectedReason {
					t.Fatalf("unsafe evidence accepted: %+v", blocked)
				}
			}
		})
	}
}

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
	fx.request("GET", path, nil, 200, &preview)
	confirm["revision"] = preview.Revision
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
