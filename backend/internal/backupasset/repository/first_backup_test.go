package repository

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
)

func TestPristineResticBackupRejectsUnapprovedOrAmbiguousScope(t *testing.T) {
	for _, scenario := range []string{"no grant", "revoked grant", "scope changed", "other task", "previous association", "managed history"} {
		t.Run(scenario, func(t *testing.T) {
			db := autoLinkIntegrationDB(t)
			fixture := newPublicationFixtureWithDB(t, db, true, publication.AdmissionManaged, time.Now().UTC())
			markManualBackupPublicationRun(t, db, fixture.taskRun.ID, fixture.task)
			if scenario == "previous association" {
				fixture.connectExactResticBinding(t)
				now := time.Now().UTC()
				if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", fixture.link.ID).Update("unlinked_at", now).Error; err != nil {
					t.Fatal(err)
				}
			} else if scenario == "managed history" {
				seedManagedHistoryPoint(t, db, strings.Repeat("9", 32), fixture.repository.ID, backupasset.PointNativeSnapshot, backupasset.RecoveryPointCommitted, time.Now().UTC())
			} else if err := db.Delete(&fixture.repository).Error; err != nil {
				t.Fatal(err)
			}
			if scenario != "no grant" {
				autoLinkIntegrationGrant(t, db, fixture.task.ID, 1)
			}
			switch scenario {
			case "revoked grant":
				autoLinkIntegrationGrant(t, db, fixture.task.ID, 0)
			case "scope changed":
				if err := db.Model(&model.Task{}).Where("id = ?", fixture.task.ID).Update("rsync_source", "/changed").Error; err != nil {
					t.Fatal(err)
				}
			case "other task":
				seedTask(t, db, "restic", fixture.task.RsyncTarget, `{"repository_password":"other"}`)
			}
			if execution, err := fixture.service.Prepare(context.Background(), fixture.run()); err == nil {
				_ = execution.CompleteCompatibility(context.Background())
				t.Fatal("unapproved first backup was admitted")
			}
			if fixture.prober.calls != 0 || fixture.admission.closedCount() != 1 {
				t.Fatal("rejected run reached the provider or retained admission")
			}
		})
	}
}

func TestPristineResticFirstBackupPostgres(t *testing.T) {
	db := openProducerRetentionIntegrationDB(t, "postgres")
	if err := db.Create(&model.User{ID: 1, Username: "first-backup-admin", Role: "admin", PasswordHash: "unused"}).Error; err != nil {
		t.Fatal(err)
	}
	fixture := newPublicationFixtureWithDB(t, db, true, publication.AdmissionManaged, time.Now().UTC())
	if err := db.Delete(&fixture.repository).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&fixture.taskRun).Error; err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC()
	fixture.taskRun = model.TaskRun{TaskID: fixture.task.ID, NodeIDSnapshot: fixture.task.NodeID, ExecutorTypeSnapshot: fixture.task.ExecutorType, TriggerType: "manual", Status: model.TaskRunStatusRunning, ManualBackupOnly: true, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(fixture.task), StartedAt: &started}
	if err := db.Create(&fixture.taskRun).Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, fixture.task.ID, 1)
	execution, err := fixture.service.Prepare(context.Background(), fixture.run())
	if err != nil {
		t.Fatal(err)
	}
	if execution.Mode() != publication.ModeResticBootstrap {
		t.Fatalf("first backup mode=%s", execution.Mode())
	}
	if fixture.admission.closedCount() != 0 {
		t.Fatal("bootstrap admission released before execution completed")
	}
	bootstrap, ok := execution.(publication.ResticBootstrapExecution)
	if !ok {
		t.Fatal("bootstrap authorization is unavailable")
	}
	identity := "restic:" + strings.Repeat("a", 64)
	if err := db.Model(&model.User{}).Where("id = ?", 1).Update("role", "user").Error; err != nil {
		t.Fatal(err)
	}
	if err := bootstrap.ConfirmResticBootstrap(context.Background(), identity); err == nil {
		t.Fatal("demoted administrator authorized bootstrap proof")
	}
	if err := db.Model(&model.User{}).Where("id = ?", 1).Update("role", "admin").Error; err != nil {
		t.Fatal(err)
	}
	if err := bootstrap.ConfirmResticBootstrap(context.Background(), identity); err != nil {
		t.Fatal(err)
	}
	var grant autoLinkGrant
	if err := db.First(&grant, "task_id = ?", fixture.task.ID).Error; err != nil || grant.TargetIdentity != identity {
		t.Fatalf("bootstrap proof=%q error=%v", grant.TargetIdentity, err)
	}
	if err := execution.CompleteCompatibility(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fixture.admission.closedCount() != 1 {
		t.Fatal("bootstrap admission not released after execution completed")
	}
}

func TestIsolatedRsyncBootstrapRejectsUnsafeCases(t *testing.T) {
	for _, scenario := range []string{"existing data", "existing empty", "prior run", "revoked grant", "scope changed during probe", "protected overlap", "disabled overlap", "single file", "missing layout", "remote writer"} {
		t.Run(scenario, func(t *testing.T) {
			db := autoLinkIntegrationDB(t)
			fixture := newPublicationFixtureWithDB(t, db, scenario != "disabled overlap", publication.AdmissionManaged, time.Now().UTC())
			fixture.connectExactLegacyRsyncBinding(t)
			if err := db.Delete(&fixture.repository).Error; err != nil {
				t.Fatal(err)
			}
			var protected model.TaskRepositoryLink
			if err := db.Where("task_id = ?", fixture.task.ID).First(&protected).Error; err != nil {
				t.Fatal(err)
			}
			seedManagedHistoryPoint(t, db, strings.Repeat("9", 32), protected.RepositoryID, backupasset.PointXirangManifest, backupasset.RecoveryPointCommitted, time.Now().UTC())
			if scenario == "disabled overlap" {
				fixture.admission.mode = publication.AdmissionRollbackSafe
			}
			root := t.TempDir()
			target := filepath.Join(root, "target")
			if scenario == "single file" || scenario == "missing layout" {
				target = filepath.Join(root, "missing-parent", "target")
			}
			if scenario == "protected overlap" || scenario == "disabled overlap" {
				target = filepath.Join(protected.EncryptedLegacyLocator, "target")
			}
			if scenario == "existing data" || scenario == "existing empty" {
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
				if scenario == "existing data" {
					if err := os.WriteFile(filepath.Join(target, "foreign"), []byte("keep"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			configured := seedTask(t, db, "rsync", target, "")
			source := "/source/"
			if scenario == "single file" {
				source = filepath.Join(root, "single-file")
				if err := os.WriteFile(source, []byte("source data"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := db.Model(&model.Node{}).Where("id = ?", configured.NodeID).Update("host", "").Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Model(&configured).Update("rsync_source", source).Error; err != nil {
				t.Fatal(err)
			}
			if scenario == "remote writer" {
				seedTask(t, db, "rclone", "remote:other", "")
			}
			if err := db.Preload("Node").First(&configured, configured.ID).Error; err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "single file":
				configured.RsyncCaptureLayout = model.TaskRunCaptureLayoutSingleFile
			case "missing layout":
				configured.RsyncCaptureLayout = ""
			default:
				configured.RsyncCaptureLayout = model.TaskRunCaptureLayoutDirectoryContents
			}
			autoLinkIntegrationGrant(t, db, configured.ID, 1)
			if scenario == "revoked grant" {
				autoLinkIntegrationGrant(t, db, configured.ID, 0)
			}
			if scenario == "prior run" {
				if err := db.Create(&model.TaskRun{TaskID: configured.ID, NodeIDSnapshot: configured.NodeID, Status: model.TaskRunStatusRunning}).Error; err != nil {
					t.Fatal(err)
				}
			}
			run := model.TaskRun{TaskID: configured.ID, NodeIDSnapshot: configured.NodeID, ExecutorTypeSnapshot: configured.ExecutorType, TriggerType: "manual", Status: model.TaskRunStatusRunning, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(configured)}
			if err := db.Create(&run).Error; err != nil {
				t.Fatal(err)
			}
			prober := scopedObservationProber(backupasset.ProviderRsync)
			if scenario == "scope changed during probe" {
				probe := prober.probe
				prober.probe = func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
					if err := db.Model(&model.Task{}).Where("id = ?", configured.ID).Update("rsync_source", "/changed").Error; err != nil {
						return provider.RepositoryObservation{}, err
					}
					return probe(binding)
				}
			}
			repository, _ := autoLinkIntegrationService(t, db, backupasset.ProviderRsync, prober)
			fixture.service.SetBootstrapRepository(repository)
			request := publication.Run{Task: configured, TaskRunID: run.ID, Audit: backupasset.PublicationAuditContext{Actor: backupasset.AuditActor{UserID: 1, Role: "admin"}, CorrelationID: "first-backup-test"}}
			if execution, err := fixture.service.Prepare(context.Background(), request); err == nil {
				_ = execution.CompleteCompatibility(context.Background())
				t.Fatal("unsafe first backup was admitted")
			}
			if scenario == "scope changed during probe" && prober.calls != 1 {
				t.Fatalf("scope race did not reach the probe: %d", prober.calls)
			}
			if scenario == "single file" || scenario == "missing layout" {
				if _, err := os.Lstat(filepath.Dir(target)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("uncertain file target parent created: %v", err)
				}
			}
			if scenario == "existing data" {
				data, err := os.ReadFile(filepath.Join(target, "foreign"))
				if err != nil || string(data) != "keep" {
					t.Fatalf("foreign data changed: %q, %v", data, err)
				}
			}
			var links int64
			if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", configured.ID).Count(&links).Error; err != nil || links != 0 {
				t.Fatalf("unsafe target acquired %d links: %v", links, err)
			}
		})
	}
}

func TestIsolatedRsyncProbeFailureCanRetryAndGrantScopeControlsIdentity(t *testing.T) {
	for _, probeErr := range []error{context.Canceled, errors.New("probe failed")} {
		t.Run(probeErr.Error(), func(t *testing.T) {
			testIsolatedRsyncProbeRetry(t, probeErr)
		})
	}
}

func testIsolatedRsyncProbeRetry(t *testing.T, probeErr error) {
	t.Helper()
	db := autoLinkIntegrationDB(t)
	fixture := newPublicationFixtureWithDB(t, db, false, publication.AdmissionRollbackSafe, time.Now().UTC())
	fixture.connectExactLegacyRsyncBinding(t)
	if err := db.Delete(&fixture.repository).Error; err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	configured := seedTask(t, db, "rsync", target, "")
	if err := db.Model(&configured).Update("rsync_source", "/source").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&configured, configured.ID).Error; err != nil {
		t.Fatal(err)
	}
	configured.RsyncCaptureLayout = model.TaskRunCaptureLayoutDirectoryRoot
	autoLinkIntegrationGrant(t, db, configured.ID, 1)
	prober := scopedObservationProber(backupasset.ProviderRsync)
	probe := prober.probe
	prober.probe = func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		return provider.RepositoryObservation{}, probeErr
	}
	repository, _ := autoLinkIntegrationService(t, db, backupasset.ProviderRsync, prober)
	fixture.service.SetBootstrapRepository(repository)
	createRun := func() model.TaskRun {
		t.Helper()
		run := model.TaskRun{TaskID: configured.ID, NodeIDSnapshot: configured.NodeID, ExecutorTypeSnapshot: configured.ExecutorType, TriggerType: "manual", Status: model.TaskRunStatusRunning, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(configured)}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		return run
	}
	orphan := filepath.Join(filepath.Dir(target), ".xirang-first-orphan")
	if err := os.Mkdir(orphan, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "foreign"), []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	previous := createRun()
	if err := db.Model(&previous).Update("status", model.TaskRunStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	first := createRun()
	request := publication.Run{Task: configured, TaskRunID: first.ID, Audit: backupasset.PublicationAuditContext{Actor: backupasset.AuditActor{UserID: 1, Role: "admin"}, CorrelationID: "first-backup-test"}}
	if err := fixture.service.authorizeIsolatedRsyncBackup(context.Background(), request); !errors.Is(err, probeErr) {
		t.Fatalf("probe error=%v", err)
	}
	if data, err := os.ReadFile(filepath.Join(orphan, "foreign")); err != nil || string(data) != "untouched" {
		t.Fatalf("uncommitted stage was adopted or altered: %q, %v", data, err)
	}
	var grant autoLinkGrant
	if err := db.First(&grant, "task_id = ?", configured.ID).Error; err != nil || grant.TargetIdentity == "" {
		t.Fatalf("identity not committed before failed probe: %+v, %v", grant, err)
	}
	identity := grant.TargetIdentity
	parts := strings.Split(identity, "|")
	if len(parts) != 2 {
		t.Fatalf("invalid staged identity %q", identity)
	}
	stage := filepath.Join(filepath.Dir(target), parts[1])
	// Recreate the state after the identity commit but before publication.
	if err := os.Rename(target, stage); err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, configured.ID, 1)
	if err := db.First(&grant, "task_id = ?", configured.ID).Error; err != nil || grant.TargetIdentity != identity {
		t.Fatalf("unchanged scope lost identity: %+v, %v", grant, err)
	}
	if err := db.Model(&first).Update("status", model.TaskRunStatusCanceled).Error; err != nil {
		t.Fatal(err)
	}
	prober.probe = probe
	second := createRun()
	request.TaskRunID = second.ID
	if err := os.Rename(stage, stage+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.authorizeIsolatedRsyncBackup(context.Background(), request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("replacement stage accepted: %v", err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replacement stage published: %v", err)
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stage+"-original", stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "foreign"), []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.authorizeIsolatedRsyncBackup(context.Background(), request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("existing publication target accepted: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "foreign")); err != nil || string(data) != "untouched" {
		t.Fatalf("existing publication target changed: %q, %v", data, err)
	}
	if err := os.Remove(filepath.Join(target, "foreign")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.authorizeIsolatedRsyncBackup(context.Background(), request); err != nil {
		t.Fatalf("retry rejected: %v", err)
	}
	if err := os.Rename(target, target+"-offline"); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&configured).Update("rsync_source", "/changed/").Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, configured.ID, 1)
	if err := db.First(&grant, "task_id = ?", configured.ID).Error; err != nil || grant.TargetIdentity != identity {
		t.Fatalf("reauthorized same target lost identity: %+v, %v", grant, err)
	}
	if err := os.Rename(target+"-offline", target); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&second).Update("status", model.TaskRunStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	third := createRun()
	request.Task = configured
	request.TaskRunID = third.ID
	if err := fixture.service.authorizeIsolatedRsyncBackup(context.Background(), request); err != nil {
		t.Fatalf("reauthorized same target rejected: %v", err)
	}
	if err := db.Model(&third).Update("status", model.TaskRunStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(target, target+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&configured).Update("rsync_source", "/changed-again/").Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, configured.ID, 1)
	if err := db.First(&grant, "task_id = ?", configured.ID).Error; err != nil || grant.TargetIdentity != identity || verifiedIsolatedRsyncTarget(configured, grant.TargetIdentity) {
		t.Fatalf("reauthorization did not fence replaced target: %+v, %v", grant, err)
	}
	fourth := createRun()
	request.Task = configured
	request.TaskRunID = fourth.ID
	if err := fixture.service.authorizeIsolatedRsyncBackup(context.Background(), request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("reauthorization adopted replaced target: %v", err)
	}
}

func TestVerifiedIsolatedRsyncTargetRejectsFIFO(t *testing.T) {
	binary, err := exec.LookPath("mkfifo")
	if err != nil {
		t.Skip("mkfifo unavailable")
	}
	root := filepath.Join(t.TempDir(), "target")
	if err := exec.Command(binary, root).Run(); err != nil {
		t.Fatal(err)
	}
	task := model.Task{ExecutorType: "rsync", RsyncTarget: root}
	result := make(chan bool, 1)
	go func() { result <- verifiedIsolatedRsyncTarget(task, "1:1:1:1:1|"+isolatedStagePrefix(root)+"test") }()
	select {
	case matched := <-result:
		if matched {
			t.Fatal("FIFO matched a directory identity")
		}
	case <-time.After(time.Second):
		if file, err := os.OpenFile(root, os.O_RDWR, 0); err == nil {
			_ = file.Close()
		}
		t.Fatal("FIFO target caused a blocking open")
	}
}

func TestAutoLinkGrantRsyncIdentityRefreshPostgres(t *testing.T) {
	db := openProducerRetentionIntegrationDB(t, "postgres")
	if err := db.Create(&model.User{ID: 1, Username: "rsync-identity-admin", Role: "admin", PasswordHash: "unused"}).Error; err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	physical, err := isolatedRsyncDirectoryIdentity(file)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "rsync", target, "")
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	identity := physical + "|" + isolatedStagePrefix(target) + "test"
	if err := db.Model(&autoLinkGrant{}).Where("task_id = ?", task.ID).Update("target_identity", identity).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Update("rsync_source", "/new-source/").Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	var grant autoLinkGrant
	if err := db.First(&grant, "task_id = ?", task.ID).Error; err != nil || grant.TargetIdentity != identity {
		t.Fatalf("same physical target lost identity: %+v, %v", grant, err)
	}
	if err := os.Rename(target, target+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Update("rsync_source", "/another-source/").Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	if err := db.First(&grant, "task_id = ?", task.ID).Error; err != nil || grant.TargetIdentity != identity || verifiedIsolatedRsyncTarget(task, grant.TargetIdentity) {
		t.Fatalf("replacement was not fenced: %+v, %v", grant, err)
	}
	if err := db.Model(&task).Update("rsync_target", target+"-new").Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	if err := db.First(&grant, "task_id = ?", task.ID).Error; err != nil || grant.TargetIdentity != unverifiedRsyncTarget {
		t.Fatalf("new path inherited previous proof: %+v, %v", grant, err)
	}
}

func TestAutoLinkGrantDoesNotTransferResticIdentityAcrossScopes(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	task := seedTask(t, db, "restic", "/repository", "")
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	identity := "restic:" + strings.Repeat("a", 64)
	if err := db.Model(&autoLinkGrant{}).Where("task_id = ?", task.ID).Update("target_identity", identity).Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	var grant autoLinkGrant
	if err := db.First(&grant, "task_id = ?", task.ID).Error; err != nil || grant.TargetIdentity != identity {
		t.Fatalf("unchanged restic grant lost identity: %+v, %v", grant, err)
	}
	if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Update("password", "FAKE_CHANGED_PASSWORD_FOR_TEST_ONLY").Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	if err := db.First(&grant, "task_id = ?", task.ID).Error; err != nil || grant.TargetIdentity != "" {
		t.Fatalf("restic proof transferred to changed credentials: %+v, %v", grant, err)
	}
}
