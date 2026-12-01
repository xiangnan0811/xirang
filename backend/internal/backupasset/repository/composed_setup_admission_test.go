package repository

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

func TestComposedSetupRejectsExistingRunBeforeCreatingRoot(t *testing.T) {
	db, service, task, _ := composedSetupFixture(t)
	if err := db.Create(&model.TaskRun{TaskID: task.ID, Status: "failed"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("historical run accepted: %v", err)
	}
	if _, err := os.Lstat(task.RsyncTarget); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target created for non-fresh task: %v", err)
	}
}

func TestComposedSetupHonorsTargetPolicyBeforeCreatingRoot(t *testing.T) {
	_, service, task, _ := composedSetupFixture(t)
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", filepath.Join(filepath.Dir(task.RsyncTarget), "different"))
	if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); !errors.Is(err, backupasset.ErrForbidden) {
		t.Fatalf("target policy ignored: %v", err)
	}
	if _, err := os.Lstat(task.RsyncTarget); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target created outside policy: %v", err)
	}
}
