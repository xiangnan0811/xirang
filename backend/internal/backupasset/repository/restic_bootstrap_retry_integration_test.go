package repository

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/testutil"
)

func TestResticBootstrapFailureRetryRequiresOriginalIdentity(t *testing.T) {
	binary := os.Getenv("RESTIC_TEST_BINARY")
	if binary == "" {
		t.Skip("set RESTIC_TEST_BINARY to a local Restic executable")
	}
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("sshd unavailable")
	}
	root := t.TempDir()
	wrapper := filepath.Join(root, "restic")
	interrupted := filepath.Join(root, "interrupted")
	script := `#!/bin/sh
for arg do
  if [ "$arg" = cat ] && mkdir ` + executor.ShellEscape(interrupted) + ` 2>/dev/null; then exit 255; fi
done
exec ` + executor.ShellEscape(binary) + ` "$@"
`
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RESTIC_BINARY", wrapper)
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	db := autoLinkIntegrationDB(t)
	serializeFirstBackupTestDB(t, db)
	prepareComposedPublicationTables(t, db)
	fixture := newPublicationFixtureWithDB(t, db, true, publication.AdmissionManaged, time.Now().UTC())
	if err := db.Delete(&fixture.taskRun).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&fixture.repository).Error; err != nil {
		t.Fatal(err)
	}
	node := testutil.StartRsyncSSHServer(t, sshd)
	node.ID, node.Name = fixture.node.ID, fixture.node.Name
	if err := db.Save(&node).Error; err != nil {
		t.Fatal(err)
	}
	source, target := filepath.Join(root, "missing-source"), filepath.Join(root, "repository")
	if err := db.Model(&model.Task{}).Where("id = ?", fixture.task.ID).Updates(map[string]any{"rsync_source": source, "rsync_target": target}).Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, fixture.task.ID, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	run := func() model.TaskRun {
		t.Helper()
		// FinishedAt is durable before the worker releases its local claim.
		// Join it and retry with a fresh manager using only persisted proof.
		manager := task.NewManager(db, executor.NewFactory("rsync"), nil, nil, nil, nil, 2, 2)
		manager.SetPublicationCoordinator(fixture.service)
		defer func() {
			if err := manager.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		}()
		id, err := manager.TriggerManualBackup(ctx, fixture.task.ID, 1, "admin")
		if err != nil {
			t.Fatal(err)
		}
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			var result model.TaskRun
			if err := db.First(&result, id).Error; err != nil {
				t.Fatal(err)
			}
			if result.FinishedAt != nil {
				return result
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-ticker.C:
			}
		}
	}
	first := run()
	if first.Status != model.TaskRunStatusFailed {
		t.Fatalf("first status=%s error=%s", first.Status, first.LastError)
	}
	if _, err := os.Stat(interrupted); err != nil {
		t.Fatalf("first config read was not interrupted: %v", err)
	}
	var grant autoLinkGrant
	if err := db.First(&grant, "task_id = ?", fixture.task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(grant.TargetIdentity, "restic:") || !isLowerHex64(strings.TrimPrefix(grant.TargetIdentity, "restic:")) {
		t.Fatalf("missing initialization proof: %q", grant.TargetIdentity)
	}
	if failed := run(); failed.Status != model.TaskRunStatusFailed {
		t.Fatalf("missing source should fail after reconnect: %s", failed.Status)
	}
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "payload"), []byte("retry data"), 0600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(root, "foreign")
	cmd := exec.Command(binary, "init", "-r", foreign)
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD=FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("foreign init: %v: %s", err, out)
	}
	before := resticRepositoryContents(t, foreign)
	original := filepath.Join(root, "original")
	if err := os.Rename(target, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, target); err != nil {
		t.Fatal(err)
	}
	wrong := run()
	if wrong.Status != model.TaskRunStatusFailed || !strings.Contains(wrong.LastError, "身份已变化") {
		t.Fatalf("foreign status=%s error=%s", wrong.Status, wrong.LastError)
	}
	if after := resticRepositoryContents(t, foreign); !reflect.DeepEqual(before, after) {
		t.Fatal("foreign repository changed")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, target); err != nil {
		t.Fatal(err)
	}
	retry := run()
	if retry.Status != model.TaskRunStatusSuccess {
		t.Fatalf("retry status=%s error=%s", retry.Status, retry.LastError)
	}
}
