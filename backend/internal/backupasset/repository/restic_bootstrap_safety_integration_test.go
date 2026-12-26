package repository

import (
	"context"
	"crypto/sha256"
	"fmt"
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

// Exercise actual Restic commands over SSH through the manager and coordinator.
// The repository is deliberately absent from this installation's database.
func TestResticFirstBackupRejectsExistingAlias(t *testing.T) {
	binary := os.Getenv("RESTIC_TEST_BINARY")
	if binary == "" {
		t.Skip("set RESTIC_TEST_BINARY to a local Restic executable")
	}
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("sshd unavailable")
	}
	t.Setenv("RESTIC_BINARY", binary)
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")

	for _, scenario := range []struct {
		name          string
		wrongPassword bool
		legacy        bool
	}{
		{name: "existing alias"},
		{name: "existing alias wrong credentials", wrongPassword: true},
		{name: "legacy existing alias", legacy: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			db := autoLinkIntegrationDB(t)
			serializeFirstBackupTestDB(t, db)
			prepareComposedPublicationTables(t, db)
			mode := publication.AdmissionManaged
			if scenario.legacy {
				mode = publication.AdmissionPristineLegacy
			}
			fixture := newPublicationFixtureWithDB(t, db, !scenario.legacy, mode, time.Now().UTC())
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
			root := t.TempDir()
			source, target, alias := filepath.Join(root, "source"), filepath.Join(root, "protected"), filepath.Join(root, "alias")
			if err := os.Mkdir(source, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(source, "payload"), []byte("protected data"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, alias); err != nil {
				t.Fatal(err)
			}
			runRestic := func(args ...string) {
				t.Helper()
				cmd := exec.Command(binary, append([]string{"-r", target}, args...)...)
				cmd.Env = append(os.Environ(), "RESTIC_PASSWORD=FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("restic %v: %v: %s", args, err, out)
				}
			}
			runRestic("init")
			runRestic("backup", source)
			before := resticRepositoryContents(t, target)
			if err := os.WriteFile(filepath.Join(source, "payload"), []byte("new data"), 0600); err != nil {
				t.Fatal(err)
			}
			updates := map[string]any{"rsync_source": source, "rsync_target": alias}
			if scenario.wrongPassword {
				updates["executor_config"] = `{"repository_password":"FAKE_WRONG_PASSWORD_FOR_TEST_ONLY"}`
			}
			if err := db.Model(&model.Task{}).Where("id = ?", fixture.task.ID).Updates(updates).Error; err != nil {
				t.Fatal(err)
			}
			autoLinkIntegrationGrant(t, db, fixture.task.ID, 1)
			manager := task.NewManager(db, executor.NewFactory("rsync"), nil, nil, nil, nil, 2, 2)
			manager.SetPublicationCoordinator(fixture.service)
			t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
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
					if scenario.legacy {
						if result.Status != model.TaskRunStatusSuccess {
							t.Fatalf("legacy status=%s error=%s", result.Status, result.LastError)
						}
					} else {
						want := "目标已存在"
						if scenario.wrongPassword {
							want = "检查 restic 仓库失败"
						}
						if result.Status != model.TaskRunStatusFailed || !strings.Contains(result.LastError, want) {
							t.Fatalf("bootstrap status=%s error=%s, want %q", result.Status, result.LastError, want)
						}
					}
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-ticker.C:
				}
			}
			after := resticRepositoryContents(t, target)
			if !scenario.legacy && !reflect.DeepEqual(before, after) {
				t.Fatal("rejected bootstrap modified protected repository")
			}
			if scenario.legacy && reflect.DeepEqual(before, after) {
				t.Fatal("legacy backup did not write to existing repository")
			}
		})
	}
}

func resticRepositoryContents(t *testing.T, root string) map[string]string {
	t.Helper()
	contents := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		contents[relative] = fmt.Sprintf("%x", sha256.Sum256(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return contents
}
