package repository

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

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
)

func autoLinkIntegrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newRepositoryTestDB(t)
	if err := db.Create(&model.User{ID: 1, Username: "admin", Role: "admin", PasswordHash: "unused"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&autoLinkGrant{}, &model.BackupAssetConfigImportRef{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE backup_repository_import_candidates (repository_id TEXT NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func autoLinkIntegrationGrant(t *testing.T, db *gorm.DB, taskID, actorID uint) {
	t.Helper()
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(context.Background(), tx, taskID, actorID) }); err != nil {
		t.Fatal(err)
	}
}

func autoLinkIntegrationService(t *testing.T, db *gorm.DB, kind backupasset.ProviderKind, prober *scriptedProber) (*Service, *int) {
	t.Helper()
	service := newRepositoryServiceForTest(t, db, kind, prober)
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	wakes := new(int)
	service.SetAutoConnectWake(func() { *wakes++ })
	return service, wakes
}

func autoLinkIntegrationCounts(t *testing.T, db *gorm.DB) [4]int64 {
	t.Helper()
	var counts [4]int64
	for i, entity := range []any{&model.BackupRepository{}, &model.RepositoryAccessBinding{}, &model.TaskRepositoryLink{}, &model.RecoveryPoint{}} {
		if err := db.Model(entity).Count(&counts[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	return counts
}

func TestAutoLinkIntegrationRsyncAfterSuccessfulBackup(t *testing.T) {
	binary, err := exec.LookPath("rsync")
	if err != nil {
		t.Skip("rsync is not installed")
	}
	db := autoLinkIntegrationDB(t)
	serializeFirstBackupTestDB(t, db)
	prepareComposedPublicationTables(t, db)
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "payload"), []byte("real backup\n"), 0600); err != nil {
		t.Fatal(err)
	}
	configured := seedTask(t, db, "rsync", target, "")
	if err := db.Model(&model.Node{}).Where("id = ?", configured.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&configured).Update("rsync_source", source+string(os.PathSeparator)).Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, configured.ID, 1)
	manager := task.NewManager(db, executor.NewFactory(binary), nil, nil, nil, nil, 2, 2)
	publicationFixture := newPublicationFixtureWithDB(t, db, true, publication.AdmissionManaged, time.Now().UTC())
	manager.SetPublicationCoordinator(publicationFixture.service)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	t.Cleanup(func() {
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := manager.Shutdown(shutdown); err != nil {
			t.Error(err)
		}
	})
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
			if run.Status != model.TaskRunStatusSuccess || run.BackupConfigFingerprint == "" {
				t.Fatalf("backup run: status=%s error=%s fingerprint=%q", run.Status, run.LastError, run.BackupConfigFingerprint)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(filepath.Join(target, "payload"))
	if err != nil || string(payload) != "real backup\n" {
		t.Fatalf("backup payload=%q error=%v", payload, err)
	}
	limits, err := provider.NewMetadataOperationLimits(time.Minute, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now
	adapter, err := provider.NewRsyncAdapter(provider.NewCursorCodec(backupasset.NewKeyring(db, now), now, time.Hour), limits, 100, now)
	if err != nil {
		t.Fatal(err)
	}
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		return adapter.Probe(ctx, binding, limits)
	}}
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRsync, prober)
	if err := service.AutoConnect(ctx); err != nil {
		t.Fatal(err)
	}
	if got := autoLinkIntegrationCounts(t, db); got != [4]int64{2, 1, 1, 1} {
		t.Fatalf("association counts=%v", got)
	}
	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ?", configured.ID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if link.PublicationMode != string(backupasset.PublicationLegacyMutable) {
		t.Fatalf("publication mode=%s", link.PublicationMode)
	}
	if err := service.AutoConnect(ctx); err != nil {
		t.Fatal(err)
	}
	if got := autoLinkIntegrationCounts(t, db); got != [4]int64{2, 1, 1, 1} || *wakes != 1 || prober.calls != 1 {
		t.Fatalf("duplicate counts=%v wakes=%d probes=%d", got, *wakes, prober.calls)
	}
	if _, err := service.Disconnect(ctx, link.RepositoryID, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	before := autoLinkIntegrationCounts(t, db)
	if err := service.AutoConnect(ctx); err != nil {
		t.Fatal(err)
	}
	var repo model.BackupRepository
	if err := db.First(&repo, "id = ?", link.RepositoryID).Error; err != nil {
		t.Fatal(err)
	}
	if got := autoLinkIntegrationCounts(t, db); got != before || repo.Status != string(backupasset.RepositoryDisconnected) || *wakes != 1 || prober.calls != 1 {
		t.Fatalf("disconnected counts=%v status=%s wakes=%d probes=%d", got, repo.Status, *wakes, prober.calls)
	}
	var binding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ?", link.RepositoryID).First(&binding).Error; err != nil {
		t.Fatal(err)
	}
	var point model.RecoveryPoint
	if err := db.Where("repository_id = ?", link.RepositoryID).First(&point).Error; err != nil {
		t.Fatal(err)
	}
	if binding.Status != bindingStatusRevoked || binding.RevokedAt == nil || point.PhysicalAvailability != string(backupasset.PhysicalOffline) {
		t.Fatalf("disconnected binding=%s revoked=%v point=%s", binding.Status, binding.RevokedAt, point.PhysicalAvailability)
	}
	payload, err = os.ReadFile(filepath.Join(target, "payload"))
	if err != nil || string(payload) != "real backup\n" {
		t.Fatalf("association changed backup: %q error=%v", payload, err)
	}
}

func TestAutoLinkRcloneOnlyLatestVerifiedGeneration(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	configured := seedTask(t, db, "rclone", "remote:approved", `{}`)
	if err := db.Model(&configured).Update("rsync_source", "/source").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&configured, configured.ID).Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, configured.ID, 1)
	probe := scopedObservationProber(backupasset.ProviderRclone)
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRclone, probe)
	for i, state := range []string{model.TaskRunGenerationStateVerified, model.TaskRunGenerationStateDirty, model.TaskRunGenerationStateVerified} {
		run := model.TaskRun{TaskID: configured.ID, NodeIDSnapshot: configured.NodeID, Status: model.TaskRunStatusSuccess, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(configured), BackupGenerationState: state}
		model.SetTaskRunResourceIdentity(&run, configured)
		if state == model.TaskRunGenerationStateDirty {
			run.Status = model.TaskRunStatusFailed
		}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			continue
		}
		if err := service.AutoConnect(context.Background()); err != nil {
			t.Fatal(err)
		}
		if probe.calls != i-1 || *wakes != i-1 {
			t.Fatalf("generation %s: probes=%d connections=%d", state, probe.calls, *wakes)
		}
	}
	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ?", configured.ID).First(&link).Error; err != nil || link.PublicationMode != string(backupasset.PublicationLegacyMutable) {
		t.Fatalf("mutable linkage %v/%v", link.PublicationMode, err)
	}
}

func TestAutoLinkResticRequiresSuccessfulCurrentRun(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	configured := seedTask(t, db, "restic", "/empty", `{"repository_password":"test"}`)
	autoLinkIntegrationGrant(t, db, configured.ID, 1)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("a", 64)
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)}
	service, _ := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	if err := service.AutoConnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if prober.calls != 0 || autoLinkIntegrationCounts(t, db) != [4]int64{} {
		t.Fatal("empty Restic repository was automatically connected")
	}
	seedAutoLinkResticSuccess(t, db, configured.ID)
	if err := db.Create(&model.TaskRun{TaskID: configured.ID, NodeIDSnapshot: configured.NodeID, TriggerType: "manual", Status: model.TaskRunStatusFailed}).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if prober.calls != 1 || autoLinkIntegrationCounts(t, db) != [4]int64{1, 1, 1, 0} {
		t.Fatal("successful Restic backup was not connected")
	}
}

func TestAutoLinkIntegrationResticAtomicAndRisk(t *testing.T) {
	for _, scenario := range []string{"success", "commit failure", "unapproved risk", "revoked"} {
		t.Run(scenario, func(t *testing.T) {
			db := autoLinkIntegrationDB(t)
			first := seedTask(t, db, "restic", "/first", `{"repository_password":"first"}`)
			second := seedTask(t, db, "restic", "/second", `{"repository_password":"second"}`)
			seedAutoLinkResticSuccess(t, db, first.ID)
			seedAutoLinkResticSuccess(t, db, second.ID)
			autoLinkIntegrationGrant(t, db, first.ID, 1)
			if scenario != "unapproved risk" {
				autoLinkIntegrationGrant(t, db, second.ID, 1)
			}
			if scenario == "revoked" {
				autoLinkIntegrationGrant(t, db, second.ID, 0)
			}
			if scenario == "commit failure" {
				if err := db.Exec(`CREATE TRIGGER fail_second_auto_link BEFORE INSERT ON task_repository_links WHEN (SELECT COUNT(*) FROM task_repository_links) = 1 BEGIN SELECT RAISE(ABORT, 'injected link failure'); END`).Error; err != nil {
					t.Fatal(err)
				}
			}
			prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
				identity := fmt.Sprintf("%064x", binding.TaskID)
				return testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+identity), nil
			}}
			service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
			err := service.AutoConnect(context.Background())
			if scenario == "commit failure" && (err == nil || !strings.Contains(err.Error(), "injected link failure") || prober.calls != 2) {
				t.Fatalf("injected second-link failure: error=%v probes=%d", err, prober.calls)
			}
			if scenario == "success" && err != nil {
				t.Fatal(err)
			}
			if (scenario == "unapproved risk" || scenario == "revoked") && !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("incomplete authorization was not reported: %v", err)
			}
			want := [4]int64{}
			if scenario == "success" {
				want = [4]int64{2, 2, 2, 0}
			}
			if got := autoLinkIntegrationCounts(t, db); got != want {
				t.Fatalf("counts=%v want=%v error=%v", got, want, err)
			}
			if scenario == "success" {
				var links []model.TaskRepositoryLink
				if err := db.Order("task_id").Find(&links).Error; err != nil {
					t.Fatal(err)
				}
				if len(links) != 2 || links[0].TaskID == nil || *links[0].TaskID != first.ID || links[1].TaskID == nil || *links[1].TaskID != second.ID || links[0].PublicationMode != string(backupasset.PublicationNativeSnapshot) || links[1].PublicationMode != string(backupasset.PublicationNativeSnapshot) || links[0].RepositoryID == links[1].RepositoryID || *wakes != 1 {
					t.Fatalf("links=%+v wakes=%d", links, *wakes)
				}
			} else if *wakes != 0 {
				t.Fatalf("unexpected wake=%d", *wakes)
			}
			if (scenario == "unapproved risk" || scenario == "revoked") && prober.calls != 0 {
				t.Fatalf("probed incomplete authorized set %d times", prober.calls)
			}
		})
	}
}
