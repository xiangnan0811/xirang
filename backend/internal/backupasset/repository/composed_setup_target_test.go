package repository

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

func TestActivateComposedBackupCreatesOwnedManualTaskNamespace(t *testing.T) {
	db, service, task, _ := composedSetupFixture(t)
	base := filepath.Join(filepath.Dir(task.RsyncTarget), "backup")
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatal(err)
	}
	previous := composedTargetBase
	composedTargetBase = func() (string, error) { return base, nil }
	t.Cleanup(func() { composedTargetBase = previous })
	namespace := filepath.Join(base, ".xirang", "manual", "tasks")
	if _, err := os.Lstat(filepath.Join(base, ".xirang")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("namespace unexpectedly exists: %v", err)
	}
	target := filepath.Join(namespace, strings.Repeat("a", 32))
	if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("rsync_target", target).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); err != nil {
		t.Fatalf("setup with absent namespace: %v", err)
	}
	for _, path := range []string{filepath.Join(base, ".xirang"), filepath.Join(base, ".xirang", "manual"), namespace} {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("owned parent %s: info=%v err=%v", path, info, err)
		}
	}
	if _, err := loadExactManagedRsyncPublicationRuntime(context.Background(), db, task.ID); err != nil {
		t.Fatalf("managed runtime rejected namespace target: %v", err)
	}
}

func TestActivateComposedBackupRejectsSymlinkedNamespace(t *testing.T) {
	db, service, task, _ := composedSetupFixture(t)
	dir := filepath.Dir(task.RsyncTarget)
	base := filepath.Join(dir, "backup")
	elsewhere := filepath.Join(dir, "elsewhere")
	for _, path := range []string{base, elsewhere} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(elsewhere, filepath.Join(base, ".xirang")); err != nil {
		t.Fatal(err)
	}
	previous := composedTargetBase
	composedTargetBase = func() (string, error) { return base, nil }
	t.Cleanup(func() { composedTargetBase = previous })
	target := filepath.Join(base, ".xirang", "manual", "tasks", strings.Repeat("b", 32))
	if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("rsync_target", target).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("symlinked namespace accepted: %v", err)
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Fatalf("setup wrote through symlink: entries=%v err=%v", entries, err)
	}
}

func TestActivateComposedBackupWithRegularFileSource(t *testing.T) {
	for _, placement := range []string{"sibling", "beside-parent"} {
		t.Run(placement, func(t *testing.T) {
			db, service, task, _ := composedSetupFixture(t)
			base := filepath.Dir(task.RsyncTarget)
			if placement == "beside-parent" {
				parent := filepath.Join(base, "parent")
				if err := os.Mkdir(parent, 0o700); err != nil {
					t.Fatal(err)
				}
				task.RsyncTarget = filepath.Join(parent, "managed")
			}
			source := filepath.Join(base, "source-file")
			if err := os.WriteFile(source, []byte("source"), 0o600); err != nil {
				t.Fatal(err)
			}
			encoded, err := backupsource.Encode(backupsource.Config{Version: 1, Sources: []backupsource.Source{{ID: "files", Kind: backupsource.KindFiles, Path: source, Output: "files"}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Updates(map[string]any{"rsync_target": task.RsyncTarget, "backup_sources_json": encoded}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); err != nil {
				t.Fatalf("activate with regular file source: %v", err)
			}
			if _, err := loadExactManagedRsyncPublicationRuntime(context.Background(), db, task.ID); err != nil {
				t.Fatalf("managed runtime rejected activation: %v", err)
			}
		})
	}
}

func TestActivateComposedBackupRejectsRegularFileInsideTarget(t *testing.T) {
	db, service, task, _ := composedSetupFixture(t)
	if err := os.Mkdir(task.RsyncTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(task.RsyncTarget, "source")
	if err := os.WriteFile(source, []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	encoded, err := backupsource.Encode(backupsource.Config{Version: 1, Sources: []backupsource.Source{{ID: "files", Kind: backupsource.KindFiles, Path: source, Output: "files"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("backup_sources_json", encoded).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("overlapping file source accepted: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(task.RsyncTarget, "repository.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("overlapping target was bootstrapped: %v", err)
	}
}
