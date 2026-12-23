package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
	"xirang/backend/internal/profile"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/testutil"
)

func profileTaskFixture(t *testing.T, db *gorm.DB, node model.Node, id, config, pre, post string) model.Task {
	t.Helper()
	if err := db.AutoMigrate(&model.AppCredential{}, &model.PolicyNode{}); err != nil {
		t.Fatal(err)
	}
	node.Name = "export-node"
	credential := model.AppCredential{Type: id, Name: "export-test", Config: config}
	for _, row := range []any{&node, &credential} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	p := model.Policy{Name: "database", SourcePath: t.TempDir() + "/", TargetPath: t.TempDir(), AppProfile: id, AppCredentialID: &credential.ID, PreHook: pre, PostHook: post, CronSpec: "0 2 * * *"}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PolicyNode{NodeID: node.ID, PolicyID: p.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return policy.SyncPolicyTasks(tx, nil, p, []uint{node.ID}) }); err != nil {
		t.Fatal(err)
	}
	var task model.Task
	if err := db.Preload("Node").Preload("Policy").Where("policy_id = ?", p.ID).First(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Policy{}).Where("id = ?", p.ID).Updates(map[string]any{"verify_enabled": false, "max_retries": 0}).Error; err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(task.RsyncSource, "ordinary"), []byte("ordinary"), 0600); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestProfileExportPolicyBinding(t *testing.T) {
	db := openManagerTestDB(t)
	pre, post, err := profile.RenderHooks("mysql", map[string]any{"host": "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	task := profileTaskFixture(t, db, model.Node{Host: "127.0.0.1", AuthType: "key"}, "mysql", `{"host":"127.0.0.1"}`, pre, post)
	m := &Manager{db: db}
	original := *task.Policy
	for _, tc := range []struct {
		name, pre, post string
		automatic       bool
		wantPost        string
	}{
		{"old", pre, post, true, ""}, {"blank", "", "", true, ""}, {"custom_post", pre, "echo end", true, "echo end"}, {"custom_pre", "echo start", post, false, ""}, {"both", "echo start", "echo end", false, "echo end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := original
			p.PreHook = tc.pre
			p.PostHook = tc.post
			if err := db.Save(&p).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.First(&p, p.ID).Error; err != nil {
				t.Fatal(err)
			}
			copy := task
			copy.Policy = &p
			export, err := m.prepareProfileExport(context.Background(), &copy)
			if err != nil || (export != nil) != tc.automatic || p.PostHook != tc.wantPost || (!tc.automatic && p.PreHook != tc.pre) || (tc.automatic && p.PreHook != "") {
				t.Fatalf("hook classification failed, export=%v err=%v", export != nil, err)
			}
		})
	}
	if _, err := m.prepareProfileExport(context.Background(), &task); err == nil {
		t.Fatal("stale hooks accepted after replacement")
	}
	if err := db.Save(&original).Error; err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"manual", "empty-host", "wrong-type", "removed"} {
		t.Run(name, func(t *testing.T) {
			copy := task
			p := *task.Policy
			copy.Policy = &p
			switch name {
			case "manual":
				copy.Source = "manual"
			case "empty-host":
				copy.Node.Host = ""
			case "wrong-type":
				if err := db.Model(&model.AppCredential{}).Where("id = ?", *p.AppCredentialID).Update("type", "redis").Error; err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := db.Model(&model.AppCredential{}).Where("id = ?", *p.AppCredentialID).Update("type", "mysql").Error; err != nil {
						t.Fatal(err)
					}
				})
			case "removed":
				if err := db.Where("policy_id = ?", p.ID).Delete(&model.PolicyNode{}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if _, err := m.prepareProfileExport(context.Background(), &copy); err == nil {
				t.Fatal("unauthorized database export accepted")
			}
		})
	}
}

// Scope the fixture command to the disposable SSH key's server. Rsync still
// uses its real protocol, and no database client on the host is invoked.
func profileSSHNode(t *testing.T, script string) model.Node {
	t.Helper()
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("sshd not installed")
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	dir := t.TempDir()
	force := filepath.Join(dir, "session")
	wrapper := filepath.Join(dir, "sshd")
	for file, body := range map[string]string{force: `case "$SSH_ORIGINAL_COMMAND" in
  'sh -s') ` + script + ` ;;
  *) exec sh -c "$SSH_ORIGINAL_COMMAND" ;;
esac`, wrapper: fmt.Sprintf(`exec %s -o %s "$@"`, executor.ShellEscape(sshd), executor.ShellEscape("ForceCommand="+force))} {
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return testutil.StartRsyncSSHServer(t, wrapper)
}

func runProfileBackup(t *testing.T, m *Manager, task model.Task) model.TaskRun {
	t.Helper()
	runID, err := m.TriggerManual(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	m.taskWG.Wait()
	return waitTaskRunTerminal(t, m.db, runID)
}

func TestProfileExportCancellation(t *testing.T) {
	db := openManagerTestDB(t)
	started := filepath.Join(t.TempDir(), "writing")
	node := profileSSHNode(t, `cat >/dev/null; printf %s `+executor.ShellEscape(profile.ExportStart+"partial")+`; touch `+executor.ShellEscape(started)+`; exec sleep 5`)
	task := profileTaskFixture(t, db, node, "mysql", `{"host":"127.0.0.1"}`, "", "")
	manager := NewManager(db, executor.NewFactory("rsync"), nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	runID, err := manager.TriggerManual(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			run := waitTaskRunTerminal(t, db, runID)
			t.Fatalf("export did not start: %s", run.LastError)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := manager.Cancel(task.ID); err != nil {
		t.Fatal(err)
	}
	manager.taskWG.Wait()
	run := waitTaskRunTerminal(t, db, runID)
	if run.Status != model.TaskRunStatusCanceled || run.BackupGenerationState == model.TaskRunGenerationStateVerified {
		t.Fatalf("unexpected cancellation result %s %s", run.Status, run.LastError)
	}
	if _, err := os.Stat(filepath.Join(task.RsyncTarget, ".xirang-mysql.sql")); !os.IsNotExist(err) {
		t.Fatalf("canceled export published: %v", err)
	}
}

// Simulate a destination that loses only the export after a real exit-zero copy.
type missingExportFactory struct{ executor.Factory }

type missingExportExecutor struct{ executor.Executor }

func (f missingExportFactory) ResolveRsyncBackupCapture(c *executor.RsyncBackupCapture) executor.Executor {
	return missingExportExecutor{c}
}

func (e missingExportExecutor) Run(ctx context.Context, task model.Task, logf executor.LogFunc, progress executor.ProgressFunc) (int, error) {
	code, err := e.Executor.Run(ctx, task, logf, progress)
	if err == nil && code == 0 {
		err = os.Remove(filepath.Join(task.RsyncTarget, ".xirang-mysql.sql"))
	}
	return code, err
}

func TestProfileExportRedisTaskResult(t *testing.T) {
	for _, tc := range []struct{ id, marker, code, advice string }{
		{"redis", profile.RedisDenied, "XR-REDIS-001", "权限不足"},
		{"docker-redis", profile.RedisSaveFailed, "XR-REDIS-002", "快照目录的写入权限"},
		{"redis", "ERR NOPERM private-response", "XR-REDIS-003", "无法确认原因"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			db := openManagerTestDB(t)
			node := profileSSHNode(t, `cat >/dev/null; echo private-response >&2; printf %s `+executor.ShellEscape(profile.ExportStart+tc.marker)+`; exit 1`)
			task := profileTaskFixture(t, db, node, tc.id, `{"container_name":"test-only","password":"SYNTHETIC_CREDENTIAL"}`, "", "")
			manager := NewManager(db, executor.NewFactory("rsync"), nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			run := runProfileBackup(t, manager, task)
			var stored model.Task
			if err := db.First(&stored, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			message := SanitizeRuntimeEvidenceForRead(run.LastError)
			if run.Status != "failed" || stored.LastError != message || !strings.HasPrefix(message, "["+tc.code+"] ") || !strings.Contains(message, tc.advice) || !strings.Contains(message, "本次备份未发布") {
				t.Fatalf("unexpected task outcome %s %s", run.Status, message)
			}
			for _, s := range []string{"private-response", "SYNTHETIC_CREDENTIAL", "redis-cli", "NOPERM", "磁盘已满"} {
				if strings.Contains(message, s) {
					t.Fatal("sensitive or unsupported response in task error")
				}
			}
			if _, err := os.Stat(filepath.Join(task.RsyncTarget, "ordinary")); !os.IsNotExist(err) {
				t.Fatal("failed database export fell back to live transfer")
			}
		})
	}
}

func TestProfileExportManager(t *testing.T) {
	for _, mode := range []string{"success", "collision", "empty", "failed", "missing", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			db := openManagerTestDB(t)
			command := `cat >/dev/null; printf %s ` + executor.ShellEscape(profile.ExportStart+"new marker"+profile.ExportEnd)
			switch mode {
			case "empty":
				command = `cat >/dev/null; printf %s ` + executor.ShellEscape(profile.ExportStart+profile.ExportEnd)
			case "failed":
				command += `; exit 9`
			case "timeout":
				command += `; exec sleep 3`
			}
			node := profileSSHNode(t, command)
			pre, post, err := profile.RenderHooks("mysql", map[string]any{"host": "127.0.0.1"})
			if err != nil {
				t.Fatal(err)
			}
			task := profileTaskFixture(t, db, node, "mysql", `{"host":"127.0.0.1"}`, pre, post)
			const filename = ".xirang-mysql.sql"
			if mode == "collision" {
				if err := os.WriteFile(filepath.Join(task.RsyncSource, filename), []byte("stale"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "timeout" {
				if err := db.Model(&model.Policy{}).Where("id = ?", *task.PolicyID).Update("hook_timeout_seconds", 1).Error; err != nil {
					t.Fatal(err)
				}
			}
			factory := executor.NewFactory("rsync")
			if mode == "missing" {
				factory = missingExportFactory{factory}
			}
			manager := NewManager(db, factory, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			manager.hookRunFunc = func(context.Context, model.Task, string) error {
				t.Error("historical fixed-path hook executed")
				return errors.New("unexpected hook")
			}
			run := runProfileBackup(t, manager, task)
			if mode == "success" {
				if run.Status != "success" || run.VerifyStatus != "passed" || run.BackupGenerationState != model.TaskRunGenerationStateVerified {
					t.Fatalf("%s: %s", run.Status, run.LastError)
				}
				assertStableCaptureFile(t, filepath.Join(task.RsyncTarget, filename), "new marker")
				assertStableCaptureFile(t, filepath.Join(task.RsyncTarget, "ordinary"), "ordinary")
				if _, err := os.Stat(filepath.Join(task.RsyncSource, filename)); !os.IsNotExist(err) {
					t.Fatalf("export written on live source: %v", err)
				}
			} else {
				if run.Status != "failed" || !strings.Contains(run.LastError, "数据库") || run.BackupGenerationState == model.TaskRunGenerationStateVerified {
					t.Fatalf("unexpected %s generation %s: %s", run.Status, run.BackupGenerationState, run.LastError)
				}
				if mode == "missing" && run.BackupGenerationState != model.TaskRunGenerationStateDirty {
					t.Fatalf("missing export did not retain dirty generation: %s", run.BackupGenerationState)
				}
				if mode == "missing" {
					assertStableCaptureFile(t, filepath.Join(task.RsyncTarget, "ordinary"), "ordinary")
				} else if _, err := os.Stat(filepath.Join(task.RsyncTarget, "ordinary")); !os.IsNotExist(err) {
					t.Fatalf("live fallback after export failure: %v", err)
				}
			}
		})
	}
}
