package repository

import (
	"context"
	"encoding/json"
	"errors"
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
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/testutil"
)

func serializeFirstBackupTestDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	// Keep the shared-memory database alive if cancellation retires the worker
	// connection. The anchor occupies one slot, leaving one serialized worker
	// connection to avoid SQLITE_LOCKED on concurrent table access.
	sqlDB.SetMaxOpenConns(2)
	anchor, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = anchor.Close() })
}

func TestFirstBackupTestDBSurvivesConnectionRecycling(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	serializeFirstBackupTestDB(t, db)
	configured := seedTask(t, db, "rsync", "/target", "")
	manager := task.NewManager(db, executor.NewFactory("rsync"), nil, nil, nil, nil, 2, 2)
	if err := manager.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	// Retire the worker connection after the manager stops, as cancellation can.
	sqlDB.SetMaxIdleConns(0)
	var got model.Task
	if err := db.First(&got, configured.ID).Error; err != nil {
		t.Fatalf("task after connection recycling: %v", err)
	}
	if got.Name != configured.Name || got.RsyncTarget != configured.RsyncTarget {
		t.Fatalf("task after connection recycling = %+v, want name %q and target %q", got, configured.Name, configured.RsyncTarget)
	}
}

func awaitFirstBackup(t *testing.T, ctx context.Context, db *gorm.DB, id uint) model.TaskRun {
	t.Helper()
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		var run model.TaskRun
		if err := db.First(&run, id).Error; err != nil {
			t.Fatal(err)
		}
		if run.FinishedAt != nil {
			if run.Status != model.TaskRunStatusSuccess {
				t.Fatalf("backup status=%s error=%s", run.Status, run.LastError)
			}
			return run
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
}

func TestFirstResticBackupThroughManagerAndCoordinator(t *testing.T) {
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
	node.ID = fixture.node.ID
	node.Name = fixture.node.Name
	if err := db.Save(&node).Error; err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "repository")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "payload"), []byte("first backup"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", fixture.task.ID).Updates(map[string]any{"rsync_source": source, "rsync_target": target}).Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, fixture.task.ID, 1)
	manager := task.NewManager(db, executor.NewFactory("rsync"), nil, nil, nil, nil, 2, 2)
	manager.SetPublicationCoordinator(fixture.service)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	id, err := manager.TriggerManualBackup(ctx, fixture.task.ID, 1, "admin")
	if err != nil {
		t.Fatal(err)
	}
	awaitFirstBackup(t, ctx, db, id)
	if _, err := os.Stat(filepath.Join(target, "config")); err != nil {
		t.Fatalf("repository not initialized: %v", err)
	}
	transport, err := provider.NewSSHCommandTransport(sshutil.NewNodeDialer(nil), 1, provider.ToolBinaries{Restic: binary})
	if err != nil {
		t.Fatal(err)
	}
	limits, err := provider.NewMetadataOperationLimits(time.Minute, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := provider.NewResticAdapter(transport, provider.NewCursorCodec(backupasset.NewKeyring(db, time.Now), time.Now, time.Hour), limits, 100, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		return adapter.Probe(ctx, binding, limits)
	}}
	service, _ := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	if err := os.Rename(target, target+"-original"); err != nil {
		t.Fatal(err)
	}
	initReplacement := exec.Command(binary, "-r", target, "init")
	initReplacement.Env = append(os.Environ(), "RESTIC_PASSWORD=FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY")
	if err := initReplacement.Run(); err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("replacement repository was not rejected: %v", err)
	}
	var links int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", fixture.task.ID).Count(&links).Error; err != nil || links != 0 {
		t.Fatalf("replacement acquired links=%d error=%v", links, err)
	}
	if err := os.Rename(target, target+"-replacement"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(target+"-original", target); err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); err != nil {
		t.Fatal(err)
	}
	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", fixture.task.ID).First(&link).Error; err != nil || link.PublicationMode != string(backupasset.PublicationNativeSnapshot) {
		t.Fatalf("native association=%+v error=%v", link, err)
	}
	cmd := exec.Command(binary, "-r", target, "snapshots", "--json")
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD=FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY")
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var snapshots []json.RawMessage
	if err := json.Unmarshal(output, &snapshots); err != nil || len(snapshots) != 1 {
		t.Fatalf("snapshots=%d error=%v", len(snapshots), err)
	}
}

func TestFirstIsolatedRsyncBackupThroughManagerAndCoordinator(t *testing.T) {
	testFirstIsolatedRsyncBackup(t, true, false, true)
}

func TestFirstIsolatedRsyncBackupWhileDisabled(t *testing.T) {
	for _, contents := range []bool{true, false} {
		name := "directory-root"
		if contents {
			name = "directory-contents"
		}
		t.Run(name, func(t *testing.T) { testFirstIsolatedRsyncBackup(t, false, false, contents) })
	}
}

func TestFirstIsolatedRsyncBackupFromSSH(t *testing.T) {
	for _, contents := range []bool{true, false} {
		name := "directory-root"
		if contents {
			name = "directory-contents"
		}
		t.Run(name, func(t *testing.T) { testFirstIsolatedRsyncBackup(t, false, true, contents) })
	}
}

func testFirstIsolatedRsyncBackup(t *testing.T, enabled, remote, contents bool) {
	t.Helper()
	binary, err := exec.LookPath("rsync")
	if err != nil {
		t.Skip("rsync unavailable")
	}
	db := autoLinkIntegrationDB(t)
	serializeFirstBackupTestDB(t, db)
	prepareComposedPublicationTables(t, db)
	mode := publication.AdmissionManaged
	if !enabled {
		mode = publication.AdmissionRollbackSafe
	}
	fixture := newPublicationFixtureWithDB(t, db, enabled, mode, time.Now().UTC())
	fixture.connectExactLegacyRsyncBinding(t)
	if err := db.Delete(&fixture.repository).Error; err != nil {
		t.Fatal(err)
	}
	var protected model.TaskRepositoryLink
	if err := db.Where("task_id = ?", fixture.task.ID).First(&protected).Error; err != nil {
		t.Fatal(err)
	}
	seedManagedHistoryPoint(t, db, strings.Repeat("9", 32), protected.RepositoryID, backupasset.PointXirangManifest, backupasset.RecoveryPointCommitted, time.Now().UTC())
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "new-target")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "payload"), []byte("isolated backup"), 0600); err != nil {
		t.Fatal(err)
	}
	configured := seedTask(t, db, "rsync", target, "")
	if remote {
		sshd, err := exec.LookPath("sshd")
		if err != nil {
			t.Skip("sshd unavailable")
		}
		helper := os.Getenv(rsyncconfinement.HelperPathEnv)
		if helper == "" {
			t.Skip("rsync confinement helper unavailable")
		}
		t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
		t.Setenv(rsyncconfinement.RemoteHelperPathEnv, helper)
		t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, root)
		t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, root)
		node := testutil.StartRsyncSSHServer(t, sshd)
		node.ID = configured.NodeID
		node.Name = "remote-rsync-source"
		if err := db.Save(&node).Error; err != nil {
			t.Fatal(err)
		}
	} else if err := db.Model(&model.Node{}).Where("id = ?", configured.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	sourceOperand := source
	backupFile := filepath.Join(target, "source", "payload")
	if contents {
		sourceOperand += string(os.PathSeparator)
		backupFile = filepath.Join(target, "payload")
	}
	if err := db.Model(&configured).Update("rsync_source", sourceOperand).Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, configured.ID, 1)
	limits, err := provider.NewMetadataOperationLimits(time.Minute, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := provider.NewRsyncAdapter(provider.NewCursorCodec(backupasset.NewKeyring(db, time.Now), time.Now, time.Hour), limits, 100, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		return adapter.Probe(context.Background(), binding, limits)
	}}
	repository, _ := autoLinkIntegrationService(t, db, backupasset.ProviderRsync, prober)
	fixture.service.SetBootstrapRepository(repository)
	newManager := func() *task.Manager {
		manager := task.NewManager(db, executor.NewFactory(binary), nil, nil, nil, nil, 2, 2)
		manager.SetPublicationCoordinator(fixture.service)
		t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
		return manager
	}
	manager := newManager()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id, err := manager.TriggerManualBackup(ctx, configured.ID, 1, "admin")
	if err != nil {
		t.Fatal(err)
	}
	awaitFirstBackup(t, ctx, db, id)
	if data, err := os.ReadFile(backupFile); err != nil || string(data) != "isolated backup" {
		t.Fatalf("backup payload=%q error=%v", data, err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", configured.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("premature links=%d error=%v", count, err)
	}
	if !enabled {
		if err := manager.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		manager = newManager()
		if err := os.WriteFile(filepath.Join(source, "payload"), []byte("second backup"), 0600); err != nil {
			t.Fatal(err)
		}
		second, err := manager.TriggerManualBackup(ctx, configured.ID, 1, "admin")
		if err != nil {
			t.Fatal(err)
		}
		awaitFirstBackup(t, ctx, db, second)
		if data, err := os.ReadFile(backupFile); err != nil || string(data) != "second backup" {
			t.Fatalf("second backup payload=%q error=%v", data, err)
		}
		if err := db.AutoMigrate(&model.RecoveryPointLifecycleTombstone{}); err != nil {
			t.Fatal(err)
		}
		if blocked, err := BlockedBackupTasks(ctx, db, false); err != nil || len(blocked) != 0 {
			t.Fatalf("healthy disabled task reported as blocked: %v/%v", blocked, err)
		}
		if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", configured.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("disabled backups acquired links=%d error=%v", count, err)
		}
		if err := manager.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.Node{}).Where("id = ?", configured.NodeID).Update("name", "reauthorized-node").Error; err != nil {
			t.Fatal(err)
		}
		autoLinkIntegrationGrant(t, db, configured.ID, 1)
		manager = newManager()
		third, err := manager.TriggerManualBackup(ctx, configured.ID, 1, "admin")
		if err != nil {
			t.Fatal(err)
		}
		awaitFirstBackup(t, ctx, db, third)
		if err := manager.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		manager = newManager()
		if err := os.Rename(target, target+"-original"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(target, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, "foreign"), []byte("untouched"), 0600); err != nil {
			t.Fatal(err)
		}
		if blocked, err := BlockedBackupTasks(ctx, db, false); err != nil || len(blocked) != 1 || blocked[0] != configured.ID {
			t.Fatalf("replacement was not reported: %v/%v", blocked, err)
		}
		calls := prober.calls
		if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, configured.ID, 0) }); err != nil {
			t.Fatal(err)
		}
		if err := repository.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) || AutoConnectReason(err) != "authorization" || prober.calls != calls {
			t.Fatalf("revoked task: expected authorization block without probing, got %v, calls=%d (was %d)", err, prober.calls, calls)
		}
		autoLinkIntegrationGrant(t, db, configured.ID, 1)
		if err := repository.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) || AutoConnectReason(err) != "risk_or_identity_changed" {
			t.Fatalf("replaced target: expected identity block before probe, got %v", err)
		}
		if prober.calls != calls {
			t.Fatal("replaced target was probed")
		}
		if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", configured.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("replacement acquired links=%d error=%v", count, err)
		}
		fourth, err := manager.TriggerManualBackup(ctx, configured.ID, 1, "admin")
		if err == nil {
			ticker := time.NewTicker(15 * time.Millisecond)
			defer ticker.Stop()
			for {
				var run model.TaskRun
				if err := db.First(&run, fourth).Error; err != nil {
					t.Fatal(err)
				}
				if run.FinishedAt != nil {
					if run.Status == model.TaskRunStatusSuccess {
						t.Fatal("replacement directory was accepted")
					}
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-ticker.C:
				}
			}
		}
		if data, err := os.ReadFile(filepath.Join(target, "foreign")); err != nil || string(data) != "untouched" {
			t.Fatalf("replacement data=%q error=%v", data, err)
		}
		if err := manager.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(target, "foreign")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(target+"-original", target); err != nil {
			t.Fatal(err)
		}
		manager = newManager()
		fifth, err := manager.TriggerManualBackup(ctx, configured.ID, 1, "admin")
		if err != nil {
			t.Fatal(err)
		}
		awaitFirstBackup(t, ctx, db, fifth)
		if err := manager.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		calls = prober.calls
		probe := prober.probe
		prober.probe = func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
			observation, err := probe(binding)
			if err != nil {
				return observation, err
			}
			if err := os.Rename(target, target+"-original"); err != nil {
				return observation, err
			}
			if err := os.Mkdir(target, 0700); err != nil {
				return observation, err
			}
			return observation, nil
		}
		if err := repository.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("replacement during probe was not rejected: %v", err)
		}
		if prober.calls != calls+1 {
			t.Fatalf("race did not reach probe: calls=%d before=%d", prober.calls, calls)
		}
		if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", configured.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("probe race acquired links=%d error=%v", count, err)
		}
		if err := db.Model(&model.Node{}).Where("id = ?", configured.NodeID).Update("name", "reauthorized-after-replacement").Error; err != nil {
			t.Fatal(err)
		}
		autoLinkIntegrationGrant(t, db, configured.ID, 1)
		var grant autoLinkGrant
		if err := db.First(&grant, "task_id = ?", configured.ID).Error; err != nil || grant.TargetIdentity == "" || verifiedIsolatedRsyncTarget(configured, grant.TargetIdentity) {
			t.Fatalf("replacement was not fenced by new grant: %+v, %v", grant, err)
		}
		calls = prober.calls
		if err := repository.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) || AutoConnectReason(err) != "risk_or_identity_changed" {
			t.Fatalf("unverified target: expected identity block before probe, got %v", err)
		}
		if prober.calls != calls {
			t.Fatal("unverified reauthorized target was probed")
		}
		if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", configured.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("reauthorized replacement acquired links=%d error=%v", count, err)
		}
		return
	}
	if err := repository.AutoConnect(ctx); err != nil {
		t.Fatal(err)
	}
	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ?", configured.ID).First(&link).Error; err != nil || link.PublicationMode != string(backupasset.PublicationLegacyMutable) {
		t.Fatalf("mutable association=%+v error=%v", link, err)
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("repository_id = ? AND semantics = ?", link.RepositoryID, backupasset.PointMutableHead).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("verified mutable points=%d error=%v", count, err)
	}
}
