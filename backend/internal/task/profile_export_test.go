package task

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
	"xirang/backend/internal/profile"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/testutil"
)

func profileTaskFixture(t *testing.T, db *gorm.DB, node model.Node, id, config, pre, post string) model.Task {
	t.Helper()
	if !db.Migrator().HasTable(&model.AppCredential{}) || !db.Migrator().HasTable(&model.PolicyNode{}) {
		if err := db.AutoMigrate(&model.AppCredential{}, &model.PolicyNode{}); err != nil {
			t.Fatal(err)
		}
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

func TestDatabaseWriterSeparatesGeneratedAndCustomHooks(t *testing.T) {
	db := openManagerTestDB(t)
	pre, post, err := profile.RenderHooks("mysql", map[string]any{"host": "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	tsk := profileTaskFixture(t, db, model.Node{Host: "192.0.2.10", AuthType: "key"}, "mysql", `{"host":"127.0.0.1"}`, pre, post)
	tsk.RsyncSource = "/tmp/xirang-mysql-backup.sql"
	tsk.Policy.SourcePath = tsk.RsyncSource
	owner := policy.TargetOwner{TaskID: tsk.ID, PolicyID: tsk.Policy.ID, NodeID: tsk.NodeID, Target: tsk.RsyncTarget}
	if err := validateDatabaseWriter(db, tsk, owner, true); err == nil || !strings.Contains(err.Error(), "旧版数据库") {
		t.Fatalf("generated hook was not protected: %v", err)
	}
	if err := validateTaskTargetOwnershipTx(db, &tsk, isBackupTaskRunTrigger("restore")); err != nil {
		t.Fatalf("restore read blocked by backup-only check: %v", err)
	}
	tsk.Policy.PreHook = "echo custom"
	if err := validateDatabaseWriter(db, tsk, owner, true); err != nil {
		t.Fatalf("custom hook blocked: %v", err)
	}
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

func TestDatabaseOnlyProfileAuthorization(t *testing.T) {
	db := openManagerTestDB(t)
	task := profileTaskFixture(t, db, model.Node{Host: "127.0.0.1", AuthType: "key"}, "mysql", `{"host":"127.0.0.1"}`, "", "")
	if err := db.Model(&model.Policy{}).Where("id = ?", task.Policy.ID).Updates(map[string]any{"backup_scope": "database_only", "source_path": ""}).Error; err != nil {
		t.Fatal(err)
	}
	task.Policy.BackupScope = "database_only"
	task.Policy.SourcePath = ""
	task.RsyncSource = ""
	m := &Manager{db: db}
	for _, mode := range []string{"valid", "manual", "unbound", "custom", "source", "stale-scope", "missing-policy"} {
		t.Run(mode, func(t *testing.T) {
			copy := task
			p := *task.Policy
			copy.Policy = &p
			switch mode {
			case "manual":
				copy.Source = "manual"
			case "unbound":
				copy.PolicyID = nil
			case "custom":
				p.PreHook = "echo custom"
				if err := db.Model(&model.Policy{}).Where("id = ?", p.ID).Update("pre_hook", p.PreHook).Error; err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Model(&model.Policy{}).Where("id = ?", p.ID).Update("pre_hook", "") })
			case "source":
				copy.RsyncSource = "/tmp/unexpected"
			case "stale-scope":
				p.BackupScope = ""
			case "missing-policy":
				copy.Policy = nil
			}
			export, err := m.prepareProfileExport(context.Background(), &copy)
			if mode == "valid" {
				if err != nil || export == nil || !export.DatabaseOnly {
					t.Fatalf("valid export=%v err=%v", export, err)
				}
			} else if err == nil {
				t.Fatalf("%s accepted", mode)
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

func openDatabaseOnlyProfileDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	return openMigratedBatchCommandSkipSQLiteDB(t)
}

func prepareDatabaseOnlyProfileWriter(t *testing.T, db *gorm.DB, task model.Task) {
	t.Helper()
	if err := db.Model(&model.Policy{}).Where("id = ?", *task.PolicyID).Updates(map[string]any{"backup_scope": "database_only", "source_path": ""}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("rsync_source", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(task.RsyncTarget, 0700); err != nil {
		t.Fatal(err)
	}
	identity, err := policy.DirectoryIdentity(task.RsyncTarget)
	if err != nil {
		t.Fatal(err)
	}
	repair := model.DatabaseBackupRepair{TaskID: task.ID, NodeID: task.NodeID, PolicyID: *task.PolicyID,
		NewTarget: task.RsyncTarget, State: "ready", DirectoryIdentity: identity, WasEnabled: task.Enabled}
	if err := db.Create(&repair).Error; err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseOnlyProfileManager(t *testing.T) {
	for _, mode := range []string{"success", "empty", "failed"} {
		t.Run(mode, func(t *testing.T) {
			db := openDatabaseOnlyProfileDB(t)
			payload := "verified database dump"
			if mode == "empty" {
				payload = ""
			}
			command := `cat >/dev/null; printf %s ` + executor.ShellEscape(profile.ExportStart+payload+profile.ExportEnd)
			if mode == "failed" {
				command += `; exit 9`
			}
			node := profileSSHNode(t, command)
			task := profileTaskFixture(t, db, node, "postgres", `{"host":"127.0.0.1"}`, "", "")
			prepareDatabaseOnlyProfileWriter(t, db, task)
			manager := NewManager(db, executor.NewFactory("rsync"), nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			run := runProfileBackup(t, manager, task)
			diagnostic := model.DecodeTaskRunDiagnostic(run.DiagnosticJSON)
			if diagnostic == nil || diagnostic.BackupScope != "database_only" || diagnostic.AppProfile != "postgres" {
				t.Fatalf("invalid diagnostic: %+v", diagnostic)
			}
			filename := filepath.Join(task.RsyncTarget, ".xirang-postgres.sql")
			if mode == "success" {
				if diagnostic.Stage != "completed" || diagnostic.Reason != "success" || diagnostic.Verified == nil || !*diagnostic.Verified || diagnostic.WriteStarted == nil || !*diagnostic.WriteStarted {
					t.Fatalf("invalid success diagnostic: %+v", diagnostic)
				}
				if run.Status != "success" || run.VerifyStatus != "passed" || run.BackupGenerationState != model.TaskRunGenerationStateVerified {
					t.Fatalf("%s: %s", run.Status, run.LastError)
				}
				assertStableCaptureFile(t, filename, payload)
				entries, err := os.ReadDir(task.RsyncTarget)
				if err != nil || len(entries) != 1 {
					t.Fatalf("unexpected target entries %v: %v", entries, err)
				}
			} else {
				if diagnostic.Stage != "capture" || diagnostic.Reason != "capture_failed" || diagnostic.WriteStarted == nil || *diagnostic.WriteStarted {
					t.Fatalf("invalid failure diagnostic: %+v", diagnostic)
				}
				if run.Status != "failed" || run.BackupGenerationState == model.TaskRunGenerationStateVerified {
					t.Fatalf("%s: %s", run.Status, run.LastError)
				}
				if _, err := os.Stat(filename); !os.IsNotExist(err) {
					t.Fatalf("failed export published: %v", err)
				}
			}
		})
	}
}

// Reuse only the CI service's pinned image. Its databases and roles belong to
// other tests and must never become part of the cluster dump or restore.
func isolatedProfileCluster(t *testing.T, image, user string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "run", "--pull=never", "--rm", "-d", "--network=none",
		"-e", "POSTGRES_HOST_AUTH_METHOD=trust", "-e", "POSTGRES_USER="+user, image).Output()
	if err != nil {
		t.Fatalf("start isolated profile cluster: %v", err)
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() {
		if err := exec.Command("docker", "stop", "-t", "5", id).Run(); err != nil {
			t.Errorf("stop isolated profile cluster: %v", err)
		}
	})
	if err := exec.CommandContext(ctx, "docker", "exec", id, "sh", "-ec", `until pg_isready -q -h 127.0.0.1 -U "$POSTGRES_USER" -d postgres; do sleep 1; done`).Run(); err != nil {
		t.Fatalf("wait for isolated profile cluster: %v", err)
	}
	return id
}

// Both containers are disposable: the source is initialized as postgres and
// the fresh target as xr_restore, so every statement must import successfully.
func TestDatabaseOnlyPostgresArtifactRestore(t *testing.T) {
	source := strings.TrimSpace(os.Getenv("TEST_COMPOSED_POSTGRES_CONTAINER"))
	target := strings.TrimSpace(os.Getenv("TEST_PROFILE_RESTORE_POSTGRES_CONTAINER"))
	if target == "" && source != "" && !strings.HasPrefix(source, "-") {
		out, err := exec.CommandContext(t.Context(), "docker", "container", "inspect", "--format={{.Image}}", source).Output()
		if err != nil {
			t.Fatalf("identify PostgreSQL service image: %v", err)
		}
		image := strings.TrimSpace(string(out))
		source = isolatedProfileCluster(t, image, "postgres")
		target = isolatedProfileCluster(t, image, "xr_restore")
	}
	if source == "" || target == "" {
		t.Skip("two disposable PostgreSQL container fixtures are not configured")
	}
	if source == target || strings.HasPrefix(source, "-") || strings.HasPrefix(target, "-") {
		t.Fatal("source and restore fixtures must be different containers")
	}
	docker := func(container string, stdin []byte, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", container}, args...)...)
		cmd.Stdin = bytes.NewReader(stdin)
		return cmd.CombinedOutput()
	}
	psql := func(container, user, database, statement string) ([]byte, error) {
		return docker(container, nil, "psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-U", user, "-d", database, "-c", statement)
	}
	out, err := psql(target, "xr_restore", "postgres", "SELECT count(*) FROM pg_roles WHERE rolname = 'postgres'")
	if err != nil || strings.TrimSpace(string(out)) != "0" {
		t.Fatalf("restore fixture must be fresh and initialized with POSTGRES_USER=xr_restore: %s: %v", out, err)
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	role := "xr_business_" + suffix
	databases := []string{"xr_business_a_" + suffix, "xr_business_b_" + suffix}
	for _, fixture := range []struct{ container, user string }{{source, "postgres"}, {target, "xr_restore"}} {
		fixture := fixture
		t.Cleanup(func() {
			if out, err := psql(fixture.container, fixture.user, "postgres", "DROP ROLE IF EXISTS "+role); err != nil {
				t.Errorf("drop fixture role: %s: %v", out, err)
			}
		})
		for _, name := range databases {
			name := name
			t.Cleanup(func() {
				if out, err := psql(fixture.container, fixture.user, "postgres", "DROP DATABASE IF EXISTS "+name); err != nil {
					t.Errorf("drop fixture database: %s: %v", out, err)
				}
			})
		}
	}
	if out, err := psql(source, "postgres", "postgres", "CREATE ROLE "+role+" LOGIN"); err != nil {
		t.Fatalf("create role: %s: %v", out, err)
	}
	for i, name := range databases {
		if out, err := psql(source, "postgres", "postgres", "CREATE DATABASE "+name); err != nil {
			t.Fatalf("create database: %s: %v", out, err)
		}
		statement := fmt.Sprintf("CREATE TABLE proof (value text NOT NULL); INSERT INTO proof VALUES ('business marker %d'); GRANT SELECT, INSERT ON proof TO %s", i+1, role)
		if out, err := psql(source, "postgres", name, statement); err != nil {
			t.Fatalf("seed business database: %s: %v", out, err)
		}
	}
	db := openDatabaseOnlyProfileDB(t)
	node := profileSSHNode(t, `exec sh -s`)
	config, err := json.Marshal(map[string]string{"container_name": source, "user": "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	task := profileTaskFixture(t, db, node, "docker-postgres", string(config), "", "")
	prepareDatabaseOnlyProfileWriter(t, db, task)
	manager := NewManager(db, executor.NewFactory("rsync"), nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	run := runProfileBackup(t, manager, task)
	if run.Status != "success" || run.VerifyStatus != "passed" || run.BackupGenerationState != model.TaskRunGenerationStateVerified {
		t.Fatalf("%s: %s", run.Status, run.LastError)
	}
	artifact, err := os.ReadFile(filepath.Join(task.RsyncTarget, ".xirang-docker-postgres.sql"))
	if err != nil {
		t.Fatal(err)
	}
	corrupted := bytes.Replace(artifact, []byte("CREATE ROLE "), []byte("CREATE INVALID ROLE "), 1)
	if bytes.Equal(corrupted, artifact) {
		t.Fatal("dump has no role statement to corrupt")
	}
	if out, err := docker(target, corrupted, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "xr_restore", "-d", "postgres"); err == nil || !bytes.Contains(out, []byte("syntax error")) {
		t.Fatalf("corrupted dump did not fail on invalid SQL: %s: %v", out, err)
	}
	out, err = docker(target, artifact, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "xr_restore", "-d", "postgres")
	if err != nil {
		t.Fatalf("restore command: %s: %v", out, err)
	}
	out, err = psql(target, "xr_restore", "postgres", "SELECT rolcanlogin FROM pg_roles WHERE rolname = '"+role+"'")
	if err != nil || strings.TrimSpace(string(out)) != "t" {
		t.Fatalf("restored login role: %q: %v", out, err)
	}
	for i, name := range databases {
		statement := fmt.Sprintf("SET ROLE %s; SELECT value FROM proof; INSERT INTO proof VALUES ('write verified'); SELECT count(*) FROM proof", role)
		out, err := psql(target, "xr_restore", name, statement)
		want := fmt.Sprintf("business marker %d\n2", i+1)
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Fatalf("restored business database %s: %q: %v", name, out, err)
		}
	}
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

func TestManagedExportRetainsUnconfirmedPublicationDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cause  error
		status string
	}{
		{"lost commit", nil, "failed"},
		{"timeout", context.DeadlineExceeded, "failed"},
		{"cancel", context.Canceled, "canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			pre, post, err := profile.RenderHooks("mysql", map[string]any{"host": "127.0.0.1"})
			if err != nil {
				t.Fatal(err)
			}
			entity := profileTaskFixture(t, db, model.Node{Host: "192.0.2.10", AuthType: "key"}, "mysql", `{"host":"127.0.0.1"}`, pre, post)
			if err := db.Model(&entity).Update("executor_config", `{"version":1,"publication_mode":"versioned_hardlink"}`).Error; err != nil {
				t.Fatal(err)
			}
			runID := createTestTaskRun(t, db, entity.ID, "manual")
			session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: publicationRsyncAttempt(entity.ID, runID), rsyncInput: &provider.RsyncTreePublicationInput{ManagedRoot: t.TempDir()}, recordErr: backupasset.ErrConflict}
			worker := &evidenceExecutorFake{err: tc.cause, result: executor.PublicationExecutionResult{ExitCode: -1, Completion: backupasset.CompletionOutcomeUnknown}}
			if tc.cause == nil {
				worker.result = executor.PublicationExecutionResult{Completion: backupasset.CompletionKnownExitZero, ProviderCommit: &provider.ProviderCommit{}}
			}
			manager := NewManager(db, executorFactoryFake{executor: worker}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			manager.publicationCoordinator = &publicationCoordinatorFake{execution: session}
			manager.runTask(entity.ID, runID, "manual", generateChainRunID())
			_, run := loadSourceCompletionState(t, db, entity.ID, runID)
			diagnostic := model.DecodeTaskRunDiagnostic(run.DiagnosticJSON)
			if worker.request.RsyncTreeInput == nil || worker.request.RsyncTreeInput.DatabaseExport == nil || run.Status != tc.status || diagnostic == nil || diagnostic.Reason != "publication_unconfirmed" {
				t.Fatalf("export outcome: %s %s %+v", run.Status, run.LastError, diagnostic)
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
