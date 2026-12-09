package task

import (
	"context"
	"strings"
	"testing"

	backuprepository "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/model"
)

func TestReservedRuntimePathsFenceActualTaskExecution(t *testing.T) {
	for _, tc := range []struct {
		name       string
		executor   string
		host       string
		source     string
		target     string
		editSource bool
		blocked    bool
	}{
		{name: "source edited to enclosing path", executor: "rsync", source: "/data", editSource: true, blocked: true},
		{name: "remote source with local enclosing target", executor: "rsync", host: "remote.example", source: "/remote/source", target: "/data", blocked: true},
		{name: "remote restic source and repository", executor: "restic", host: "remote.example", source: "/data", target: "/data"},
		{name: "ordinary disjoint local task", executor: "rsync"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openManagerTestDB(t)
			source, target := tc.source, tc.target
			if source == "" {
				// The stub executor leaves the empty destination unchanged. Copying
				// directory contents makes that a valid empty capture target.
				source = t.TempDir() + "/"
			}
			if target == "" {
				target = t.TempDir()
			}
			node := model.Node{Name: "reservation-node", Host: tc.host, Port: 22, Username: "root", AuthType: "key"}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			initialSource := source
			if tc.editSource {
				initialSource = t.TempDir()
			}
			taskEntity := model.Task{Name: "reservation-task", NodeID: node.ID, ExecutorType: tc.executor,
				Status: string(StatusPending), Enabled: true, RsyncSource: initialSource, RsyncTarget: target}
			if err := db.Create(&taskEntity).Error; err != nil {
				t.Fatal(err)
			}
			if tc.editSource {
				if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("rsync_source", source).Error; err != nil {
					t.Fatal(err)
				}
			}
			exec := &successExecutor{}
			manager := NewManager(db, stubExecutorFactory{executor: exec}, nil, nil, nil, nil, 8, 90)
			shutdownManagerOnCleanup(t, manager)
			manager.SetReservedRuntimeSourceValidator(func(ctx context.Context, operand string) error {
				return backuprepository.ValidateReservedRuntimeSourceSeparation(ctx, "/data/.xirang-asset-runtime/derived", operand)
			})
			runID := createTestTaskRun(t, db, taskEntity.ID, "manual")
			manager.runTask(taskEntity.ID, runID, "manual", generateChainRunID())
			_, run := loadSourceCompletionState(t, db, taskEntity.ID, runID)
			if tc.blocked {
				if exec.Calls() != 0 || run.Status != model.TaskRunStatusFailed || !strings.Contains(run.LastError, "重叠或无法证明归属") {
					t.Fatalf("protected task reached executor or lacked conflict: calls=%d status=%s error=%q", exec.Calls(), run.Status, run.LastError)
				}
			} else if exec.Calls() != 1 || run.Status != model.TaskRunStatusSuccess {
				t.Fatalf("disjoint or remote task rejected: calls=%d status=%s error=%q", exec.Calls(), run.Status, run.LastError)
			}
		})
	}
}

func TestReservedRuntimePathsClassifyRemoteRsyncAndComposedSources(t *testing.T) {
	manager := &Manager{}
	manager.SetReservedRuntimeSourceValidator(func(ctx context.Context, operand string) error {
		return backuprepository.ValidateReservedRuntimeSourceSeparation(ctx, "/data/.xirang-asset-runtime/export", operand)
	})
	remote := model.Task{ExecutorType: "rsync", RsyncSource: "/data", RsyncTarget: t.TempDir(), Node: model.Node{Host: "remote.example"}}
	if err := manager.validateReservedRuntimeTaskPaths(context.Background(), remote); err != nil {
		t.Fatalf("remote source treated as local: %v", err)
	}
	composed := model.Task{ExecutorType: "composed", BackupSourcesJSON: `{"version":1,"sources":[{"id":"files","kind":"files","path":"/data","output":"files"}]}`}
	if err := manager.validateReservedRuntimeTaskPaths(context.Background(), composed); err == nil {
		t.Fatal("local composed source enclosing the store was accepted")
	}
	composed.Node.Host = "remote.example"
	if err := manager.validateReservedRuntimeTaskPaths(context.Background(), composed); err != nil {
		t.Fatalf("remote composed source treated as local: %v", err)
	}
}
