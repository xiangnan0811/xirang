package repository

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

func TestComposedLifecycleDeleteAfterRenameAndArchive(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	db, setup, configured, source := composedSetupFixture(t)
	prepareComposedPublicationTables(t, db)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := setup.ActivateComposedBackup(ctx, configured.ID, composedRevision(configured), RequestContext{}); err != nil {
		t.Fatal(err)
	}
	manager, publisher := composedPublicationManager(t, db, setup, nil)
	if err := manager.Resume(configured.ID); err != nil {
		t.Fatal(err)
	}
	publish := func(contents string) model.RecoveryPoint {
		t.Helper()
		if err := os.WriteFile(filepath.Join(source, "payload"), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		runID, err := manager.TriggerManualBackup(ctx, configured.ID, 1, "admin")
		if err != nil {
			t.Fatal(err)
		}
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			var run model.TaskRun
			if err := db.First(&run, runID).Error; err != nil {
				t.Fatal(err)
			}
			if run.FinishedAt != nil {
				if run.Status != model.TaskRunStatusSuccess {
					t.Fatalf("publication failed: %s %s", run.Status, run.LastError)
				}
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-ticker.C:
			}
		}
		// A terminal TaskRun can be visible before its worker releases the run slot.
		if err := manager.Shutdown(ctx); err != nil {
			t.Fatalf("drain backup run %d: %v", runID, err)
		}
		var point model.RecoveryPoint
		if err := db.Where("producing_task_run_id = ?", runID).First(&point).Error; err != nil {
			t.Fatal(err)
		}
		if result, err := publisher.ProcessPoint(ctx, point.ID); err != nil || result.State != backupasset.RecoveryPointCommitted {
			t.Fatalf("commit point: %+v %v", result, err)
		}
		if err := db.First(&point, "id = ?", point.ID).Error; err != nil {
			t.Fatal(err)
		}
		return point
	}
	older := publish("older")
	if err := db.Model(&model.Task{}).Where("id = ?", configured.ID).Update("name", "renamed-composed-task").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Node{}).Where("id = ?", configured.NodeID).Update("name", "renamed-composed-node").Error; err != nil {
		t.Fatal(err)
	}
	manager, publisher = composedPublicationManager(t, db, setup, nil)
	newer := publish("newer")
	var link model.TaskRepositoryLink
	if err := db.Where("repository_id = ?", older.RepositoryID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if older.ID == newer.ID || older.ProducingTaskNameSnapshot != link.TaskNameSnapshot || older.ProducingNodeNameSnapshot != link.NodeNameSnapshot ||
		newer.ProducingTaskNameSnapshot != "renamed-composed-task" || newer.ProducingNodeNameSnapshot != "renamed-composed-node" ||
		newer.ProducingTaskNameSnapshot == link.TaskNameSnapshot || newer.ProducingNodeNameSnapshot == link.NodeNameSnapshot {
		t.Fatalf("publication snapshots do not reflect activation and rename: older=%+v newer=%+v link=%+v", older, newer, link)
	}
	if _, err := task.NewArchiveService(task.ArchiveDependencies{DB: db}).Archive(ctx, configured.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&link, "id = ?", link.ID).Error; err != nil || link.TaskID != nil || link.UnlinkedAt == nil {
		t.Fatalf("archive did not retain unlinked lineage: %+v %v", link, err)
	}
	var repository model.BackupRepository
	if err := db.First(&repository, "id = ?", older.RepositoryID).Error; err != nil {
		t.Fatal(err)
	}
	deletion := newLifecycleDeleteService(t, publisher, time.Now())
	resolve := func(point model.RecoveryPoint) (provider.DeletePointRequest, error) {
		return deletion.ResolveLifecycleDeletePoint(ctx, strings.Repeat("e", 32), point, repository)
	}
	for _, point := range []model.RecoveryPoint{older, newer} {
		request, err := resolve(point)
		if err != nil {
			t.Fatalf("resolve archived point %s: %v", point.ID, err)
		}
		access, ok := request.Snapshot.Access.AdapterData.(provider.RsyncPointDeletionAccess)
		if !ok || request.Point.Native != point.ID || access.Attempt.RecoveryPointID != point.ID ||
			access.Attempt.TaskRepositoryLinkID != link.ID || request.Snapshot.Access.TaskID != configured.ID ||
			request.Snapshot.Access.NodeID != configured.NodeID || access.ManagedRoot != configured.RsyncTarget {
			t.Fatalf("wrong deletion authority for point %s: %+v", point.ID, request)
		}
	}
	for _, test := range []struct {
		name   string
		mutate func(*model.RecoveryPoint)
	}{
		{"point node", func(point *model.RecoveryPoint) { point.ProducingNodeIDSnapshot++ }},
		{"task", func(point *model.RecoveryPoint) { id := *point.ProducingTaskID + 1; point.ProducingTaskID = &id }},
		{"task run", func(point *model.RecoveryPoint) { point.ProducingTaskRunID = older.ProducingTaskRunID }},
		{"lineage", func(point *model.RecoveryPoint) { point.LineageJSON = older.LineageJSON }},
		{"point locator", func(point *model.RecoveryPoint) { point.EncryptedProviderLocator = older.EncryptedProviderLocator }},
		{"source", func(point *model.RecoveryPoint) { point.SourceFingerprint = strings.Repeat("f", 64) }},
		{"composed marker", func(point *model.RecoveryPoint) { point.ComposedSource = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			point := newer
			test.mutate(&point)
			if _, err := resolve(point); !errors.Is(err, provider.ErrDeletePointIdentityConflict) {
				t.Fatalf("identity mismatch error=%v", err)
			}
		})
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", link.ID).Update("node_id_snapshot", configured.NodeID+1).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := resolve(newer); !errors.Is(err, provider.ErrDeletePointIdentityConflict) {
		t.Fatalf("link node mismatch error=%v", err)
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", link.ID).Update("node_id_snapshot", configured.NodeID).Error; err != nil {
		t.Fatal(err)
	}
	var bindingRow model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", repository.ID, bindingStatusActive).First(&bindingRow).Error; err != nil {
		t.Fatal(err)
	}
	stored, err := decodeStoredBindingDocument(bindingRow.EncryptedConfig)
	if err != nil || stored.ManagedRsyncV2 == nil {
		t.Fatalf("decode retained binding: %v", err)
	}
	changedBinding := *stored.ManagedRsyncV2
	changedBinding.TaskRepositoryLinkID = strings.Repeat("a", 32)
	changedPayload, err := encodeManagedRsyncBindingDocumentV2(changedBinding)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RepositoryAccessBinding{}).Where("id = ?", bindingRow.ID).Update("encrypted_config", changedPayload).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := resolve(newer); !errors.Is(err, provider.ErrDeletePointIdentityConflict) {
		t.Fatalf("binding link mismatch error=%v", err)
	}
	if err := db.Model(&model.RepositoryAccessBinding{}).Where("id = ?", bindingRow.ID).Update("encrypted_config", bindingRow.EncryptedConfig).Error; err != nil {
		t.Fatal(err)
	}
	request, err := resolve(newer)
	if err != nil {
		t.Fatal(err)
	}
	deleter, err := provider.NewRsyncPointDeleter(time.Now)
	if err != nil {
		t.Fatal(err)
	}
	result, err := provider.ExecuteDeletePoint(ctx, deleter, request)
	if err != nil || result.Outcome != provider.DeletePointDeleted {
		t.Fatalf("delete renamed point: %+v %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(configured.RsyncTarget, "points", newer.ID)); !os.IsNotExist(err) {
		t.Fatalf("newer point remains after deletion: %v", err)
	}
	if contents, err := os.ReadFile(filepath.Join(configured.RsyncTarget, "points", older.ID, "tree", "files", "payload")); err != nil || string(contents) != "older" {
		t.Fatalf("deletion changed older point: %q %v", contents, err)
	}
}
