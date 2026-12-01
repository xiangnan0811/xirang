package task

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/repository"
	gormrepo "xirang/backend/internal/repository/gorm"
)

func TestValidateComposedTaskBoundaries(t *testing.T) {
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "/srv")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "/backup")
	raw, err := backupsource.Encode(backupsource.Config{Version: 1, Sources: []backupsource.Source{{ID: "files", Kind: backupsource.KindFiles, Path: "/srv/data", Output: "files"}}})
	if err != nil {
		t.Fatal(err)
	}
	base := CreateTaskInput{Name: "test", NodeID: 1, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: raw, RsyncTarget: "/backup/task"}
	if err := ValidateTaskInput(base); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*CreateTaskInput){
		func(in *CreateTaskInput) { in.RsyncSource = "/srv/data" },
		func(in *CreateTaskInput) { id := uint(1); in.PolicyID = &id },
		func(in *CreateTaskInput) { id := uint(1); in.DependsOnTaskID = &id },
		func(in *CreateTaskInput) { in.Command = "echo x" },
		func(in *CreateTaskInput) { in.RsyncTarget = "/elsewhere" },
		func(in *CreateTaskInput) {
			in.BackupSourcesJSON = `{"version":1,"sources":[{"id":"files","kind":"files","path":"/elsewhere","output":"files"}]}`
		},
	} {
		candidate := base
		mutate(&candidate)
		if err := ValidateTaskInput(candidate); err == nil {
			t.Fatalf("accepted invalid input: %+v", candidate)
		}
	}
}

func TestComposedTaskUpdateProtectsRepositoryIdentity(t *testing.T) {
	for _, tc := range []struct {
		name string
		open func(*testing.T) *gorm.DB
	}{
		{"sqlite", openManagerTestDB},
		{"postgres", func(t *testing.T) *gorm.DB {
			dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
			if dsn == "" {
				t.Skip("TEST_POSTGRES_DSN is not configured")
			}
			return openTaskTerminalPostgresDB(t, dsn)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := tc.open(t)
			api, original, otherNode, sourceUpdate := composedUpdateFixture(t, db)
			ctx := context.Background()
			newTarget := "/backup/before-activation"
			updated, err := api.UpdateTask(ctx, original.ID, UpdateTaskInput{
				ExpectedRevision: TaskRevision(original), NodeID: &otherNode.ID, RsyncTarget: &newTarget,
			})
			if err != nil {
				t.Fatalf("update before activation: %v", err)
			}
			if updated.NodeID != otherNode.ID || updated.RsyncTarget != newTarget {
				t.Fatalf("pre-activation identity not saved: %+v", updated)
			}
			if TaskRevision(updated) == TaskRevision(original) {
				t.Fatal("pre-activation edit did not advance revision")
			}
			link := model.TaskRepositoryLink{ID: "link", TaskID: &updated.ID, RepositoryID: "repo", PublicationMode: "versioned_full_copy", LinkedAt: time.Now().UTC()}
			if err := db.Create(&link).Error; err != nil {
				t.Fatalf("create activated link: %v", err)
			}
			if err := db.Exec("INSERT INTO task_backup_source_credentials (task_id, credential_id) VALUES (?, ?)", updated.ID, 123).Error; err != nil {
				t.Fatal(err)
			}
			changedTarget := "/backup/after-activation"
			for _, tc := range []struct {
				name  string
				input UpdateTaskInput
			}{
				{"node", UpdateTaskInput{NodeID: &original.NodeID}},
				{"target with source edit", UpdateTaskInput{RsyncTarget: &changedTarget, BackupSourcesJSON: &sourceUpdate}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					tc.input.ExpectedRevision = TaskRevision(updated)
					if _, err := api.UpdateTask(ctx, updated.ID, tc.input); !IsTaskValidationError(err) {
						t.Fatalf("identity update error = %v, want validation error", err)
					}
					var persisted model.Task
					if err := db.First(&persisted, updated.ID).Error; err != nil {
						t.Fatal(err)
					}
					if persisted.NodeID != updated.NodeID || persisted.RsyncTarget != updated.RsyncTarget || persisted.BackupSourcesJSON != updated.BackupSourcesJSON || TaskRevision(persisted) != TaskRevision(updated) {
						t.Fatalf("rejected edit changed task: %+v", persisted)
					}
					var refs int64
					if err := db.Table("task_backup_source_credentials").Where("task_id = ?", updated.ID).Count(&refs).Error; err != nil || refs != 1 {
						t.Fatalf("rejected edit changed credential references: count=%d error=%v", refs, err)
					}
				})
			}
			beforeSourceEdit := updated
			updated, err = api.UpdateTask(ctx, updated.ID, UpdateTaskInput{
				ExpectedRevision: TaskRevision(updated), NodeID: &updated.NodeID,
				RsyncTarget: &updated.RsyncTarget, BackupSourcesJSON: &sourceUpdate,
			})
			if err != nil || updated.BackupSourcesJSON != sourceUpdate {
				t.Fatalf("source edit with unchanged identity: task=%+v error=%v", updated, err)
			}
			var refs int64
			if err := db.Table("task_backup_source_credentials").Where("task_id = ?", updated.ID).Count(&refs).Error; err != nil || refs != 0 {
				t.Fatalf("source edit did not synchronize credential references: count=%d error=%v", refs, err)
			}
			if _, err := api.UpdateTask(ctx, updated.ID, UpdateTaskInput{ExpectedRevision: TaskRevision(beforeSourceEdit), BackupSourcesJSON: &beforeSourceEdit.BackupSourcesJSON}); !errors.Is(err, ErrTaskRevisionConflict) {
				t.Fatalf("stale source edit error = %v, want revision conflict", err)
			}
			now := time.Now().UTC()
			if err := db.Model(&link).Update("unlinked_at", now).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := api.UpdateTask(ctx, updated.ID, UpdateTaskInput{ExpectedRevision: TaskRevision(updated), RsyncTarget: &changedTarget}); !IsTaskValidationError(err) {
				t.Fatalf("unlinked history target update error = %v, want validation error", err)
			}
			ordinary := model.Task{Name: "ordinary", NodeID: original.NodeID, ExecutorType: "rsync", RsyncSource: "/srv/ordinary", RsyncTarget: "/backup/ordinary", Status: string(StatusPending)}
			if err := db.Create(&ordinary).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.First(&ordinary, ordinary.ID).Error; err != nil {
				t.Fatal(err)
			}
			ordinaryLink := model.TaskRepositoryLink{ID: "ordinary-link", TaskID: &ordinary.ID, RepositoryID: "ordinary-repo", PublicationMode: "legacy_mutable", LinkedAt: time.Now().UTC()}
			if err := db.Create(&ordinaryLink).Error; err != nil {
				t.Fatal(err)
			}
			ordinaryTarget := "/backup/ordinary-edited"
			ordinaryUpdated, err := api.UpdateTask(ctx, ordinary.ID, UpdateTaskInput{ExpectedRevision: TaskRevision(ordinary), NodeID: &otherNode.ID, RsyncTarget: &ordinaryTarget})
			if err != nil || ordinaryUpdated.NodeID != otherNode.ID || ordinaryUpdated.RsyncTarget != ordinaryTarget {
				t.Fatalf("ordinary task identity edit: task=%+v error=%v", ordinaryUpdated, err)
			}
		})
	}
}

func composedUpdateFixture(t *testing.T, db *gorm.DB) (*TaskApiService, model.Task, model.Node, string) {
	t.Helper()
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "/srv")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "/backup")
	if err := db.AutoMigrate(&model.TaskRepositoryLink{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE task_backup_source_credentials (task_id bigint NOT NULL, credential_id bigint NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "composed-node", Host: "127.0.0.1", Port: 22, Username: "root", AuthType: "key", BackupDir: "composed-node"}
	otherNode := model.Node{Name: "composed-other", Host: "127.0.0.2", Port: 22, Username: "root", AuthType: "key", BackupDir: "composed-other"}
	for _, n := range []*model.Node{&node, &otherNode} {
		if err := db.Create(n).Error; err != nil {
			t.Fatal(err)
		}
	}
	encodeSource := func(path string) string {
		raw, err := backupsource.Encode(backupsource.Config{Version: 1, Sources: []backupsource.Source{{ID: "files", Kind: backupsource.KindFiles, Path: path, Output: "files"}}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	taskEntity := model.Task{Name: "composed", NodeID: node.ID, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: encodeSource("/srv/first"), RsyncTarget: "/backup/initial", Status: string(StatusPending)}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	api := NewTaskApiService(gormrepo.NewTaskRepository(db), gormrepo.NewNodeRepository(db), gormrepo.NewPolicyRepository(db), nil)
	return api, taskEntity, otherNode, encodeSource("/srv/second")
}

// The activation transaction creates its link while holding the Task lock.
// Pause the edit at that lock to prove it observes the committed link even when
// the activation did not change the revision in this deliberately narrow fixture.
func TestComposedTaskUpdateWaitsForActivationHistoryPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	db := openTaskTerminalPostgresDB(t, dsn)
	_, taskEntity, _, _ := composedUpdateFixture(t, db)
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	t.Cleanup(func() { tx.Rollback() })
	var locked model.Task
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	link := model.TaskRepositoryLink{ID: "race-link", TaskID: &taskEntity.ID, RepositoryID: "race-repo", PublicationMode: "versioned_full_copy", LinkedAt: time.Now().UTC()}
	if err := tx.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	repo := &composedLockSignalRepository{TaskRepository: gormrepo.NewTaskRepository(db), entered: entered}
	api := NewTaskApiService(repo, gormrepo.NewNodeRepository(db), gormrepo.NewPolicyRepository(db), nil)
	result := make(chan error, 1)
	go func() {
		target := "/backup/raced"
		_, err := api.UpdateTask(context.Background(), taskEntity.ID, UpdateTaskInput{ExpectedRevision: TaskRevision(taskEntity), RsyncTarget: &target})
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("edit did not reach task lock")
	}
	select {
	case err := <-result:
		t.Fatalf("edit returned before activation committed: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !IsTaskValidationError(err) {
			t.Fatalf("edit after activation error = %v, want validation error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("edit did not finish after activation commit")
	}
	var persisted model.Task
	if err := db.First(&persisted, taskEntity.ID).Error; err != nil || persisted.RsyncTarget != taskEntity.RsyncTarget {
		t.Fatalf("activation race changed target: task=%+v error=%v", persisted, err)
	}
}

type composedLockSignalRepository struct {
	repository.TaskRepository
	entered chan struct{}
}

func (r *composedLockSignalRepository) RunInTransaction(ctx context.Context, fn func(context.Context, repository.TaskRepository) error) error {
	return r.TaskRepository.RunInTransaction(ctx, func(ctx context.Context, tx repository.TaskRepository) error {
		return fn(ctx, &composedLockSignalTx{TaskRepository: tx, entered: r.entered})
	})
}

type composedLockSignalTx struct {
	repository.TaskRepository
	entered chan struct{}
}

func (r *composedLockSignalTx) LockTaskUpdateReferences(ctx context.Context, taskID, nodeID uint, policyID *uint) error {
	close(r.entered)
	return r.TaskRepository.LockTaskUpdateReferences(ctx, taskID, nodeID, policyID)
}

func (r *composedLockSignalTx) HasTaskRepositoryHistory(ctx context.Context, taskID uint) (bool, error) {
	return r.TaskRepository.(composedHistoryRepository).HasTaskRepositoryHistory(ctx, taskID)
}
