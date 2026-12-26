package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
)

func seedAutoLinkResticSuccess(t *testing.T, db *gorm.DB, taskID uint) {
	t.Helper()
	var task model.Task
	if err := db.Preload("Node").First(&task, taskID).Error; err != nil {
		t.Fatal(err)
	}
	if task.PolicyID != nil {
		var policy model.Policy
		if err := db.First(&policy, *task.PolicyID).Error; err != nil {
			t.Fatal(err)
		}
		task.Policy = &policy
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, TriggerType: "manual", Status: model.TaskRunStatusSuccess, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
}

func TestAutoConnectDoesNotProbeIncompleteLegacyRisk(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: 1, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	approved := seedTask(t, db, "restic", "/approved", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, approved.ID)
	seedTask(t, db, "restic", "/unapproved", `{"repository_password":"secret"}`)
	prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
		t.Fatal("incomplete legacy risk was probed")
		return provider.RepositoryObservation{}, nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	ctx := context.Background()
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, approved.ID, 1) }); err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("incomplete legacy risk error=%v", err)
	}
}

func TestAutoConnectRejectsTaskRebindingDuringProbe(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: 1, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "restic", "/approved", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	var probed string
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("e", 64)
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		probed = binding.Locator
		if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("rsync_target", "/operator-changed").Error; err != nil {
			return provider.RepositoryObservation{}, err
		}
		return testObservation(backupasset.ProviderRestic, identity), nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	ctx := context.Background()
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 1) }); err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("rebound scope accepted: %v", err)
	}
	if probed != "/approved" {
		t.Fatalf("unapproved locator probed: %q", probed)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("rebound task was linked")
	}
}

func TestAutoConnectRechecksDisabledSettingAfterProbe(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: 1, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	enabled := true
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("d", 64)
	prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
		enabled = false
		return testObservation(backupasset.ProviderRestic, identity), nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error {
		if !enabled {
			return backupasset.ErrForbidden
		}
		return nil
	})
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	ctx := context.Background()
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 1) }); err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrForbidden) {
		t.Fatalf("disabled during probe: %v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("disabled automatic connection committed")
	}
}

func TestAutoConnectRollsBackWholeRiskGroup(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.BackupAssetConfigImportRef{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE backup_repository_import_candidates (repository_id TEXT NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	importedIdentity := provider.NativeResticIdentityPrefix + strings.Repeat("b", 64)
	freshIdentity := provider.NativeResticIdentityPrefix + strings.Repeat("c", 64)
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		identity := importedIdentity
		if binding.Locator == "/fresh" {
			identity = freshIdentity
		}
		return testObservation(backupasset.ProviderRestic, identity), nil
	}}
	if err := db.Create(&model.User{ID: 1, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	wakes := 0
	service.SetAutoConnectWake(func() { wakes++ })
	ctx := context.Background()
	owner := seedTask(t, db, "restic", "/owner", `{"repository_password":"owner"}`)
	connected, err := service.Connect(ctx, ConnectRequest{TaskID: owner.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_repository_import_candidates (repository_id) VALUES (?)`, connected.Repository.ID).Error; err != nil {
		t.Fatal(err)
	}
	fresh := seedTask(t, db, "restic", "/fresh", `{"repository_password":"fresh"}`)
	imported := seedTask(t, db, "restic", "/imported", `{"repository_password":"imported"}`)
	seedAutoLinkResticSuccess(t, db, fresh.ID)
	seedAutoLinkResticSuccess(t, db, imported.ID)
	for _, id := range []uint{fresh.ID, imported.ID} {
		if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, id, 1) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("batch error=%v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id IN ?", []uint{fresh.ID, imported.ID}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 || wakes != 0 {
		t.Fatalf("failed batch committed links=%d wake=%d", count, wakes)
	}
}

func TestAutoConnectSharedResticRejectsImportedRepository(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.BackupAssetConfigImportRef{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE backup_repository_import_candidates (repository_id TEXT NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("a", 64)
	if err := db.Create(&model.User{ID: 1, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)})
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	wakes := 0
	service.SetAutoConnectWake(func() { wakes++ })
	ctx := context.Background()
	first := seedTask(t, db, "restic", "/first", `{"repository_password":"first"}`)
	if _, err := service.Connect(ctx, ConnectRequest{TaskID: first.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	second := seedTask(t, db, "restic", "/second", `{"repository_password":"second"}`)
	seedAutoLinkResticSuccess(t, db, second.ID)
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, second.ID, 1) }); err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); err != nil {
		t.Fatal(err)
	}
	var links []model.TaskRepositoryLink
	if err := db.Where("task_id IN ? AND unlinked_at IS NULL", []uint{first.ID, second.ID}).Find(&links).Error; err != nil {
		t.Fatal(err)
	}
	if len(links) != 2 || links[0].RepositoryID != links[1].RepositoryID || wakes != 1 {
		t.Fatalf("shared links=%+v wake=%d", links, wakes)
	}
	third := seedTask(t, db, "restic", "/third", `{"repository_password":"third"}`)
	seedAutoLinkResticSuccess(t, db, third.ID)
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, third.ID, 1) }); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_repository_import_candidates (repository_id) VALUES (?)`, links[0].RepositoryID).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("imported repository auto-connect error=%v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", third.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 || wakes != 1 {
		t.Fatalf("imported repository was linked or woke: links=%d wakes=%d", count, wakes)
	}
}

func TestAutoLinkAuthorizationFencesScopeAndRuns(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "rsync", "/srv/backup", "")
	if err := db.First(&task.Node, task.NodeID).Error; err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: model.TaskRunStatusSuccess, BackupGenerationState: model.TaskRunGenerationStateVerified, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
	if err := db.Create(&model.User{ID: 7, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 7) }); err != nil {
		t.Fatal(err)
	}
	var grant autoLinkGrant
	if err := db.First(&grant, "task_id = ?", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	request := ConnectRequest{TaskID: task.ID, autoLinkFingerprint: grant.Fingerprint}
	service := &Service{db: db, autoConnectAdmission: func(context.Context, *gorm.DB) error { return nil }}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("unproven backup accepted: %v", err)
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); err != nil {
		t.Fatalf("approved scope rejected: %v", err)
	}
	if err := db.Create(&model.User{ID: 9, Username: "owner", Role: "operator", PasswordHash: "unused"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: task.NodeID, UserID: 9}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("owner change accepted: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 7) }); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&grant, "task_id = ?", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	request.autoLinkFingerprint = grant.Fingerprint
	active := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: "running"}
	if err := db.Create(&active).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("active run accepted: %v", err)
	}
	if err := db.Delete(&active).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return validateAutoLinkCommit(tx, request, task, model.BackupRepository{}, false)
	}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("unproven repository accepted: %v", err)
	}
	now := time.Now().UTC()
	link := model.TaskRepositoryLink{ID: strings.Repeat("a", 32), TaskID: &task.ID, RepositoryID: strings.Repeat("b", 32), PublicationMode: "legacy_mutable", LinkedAt: now, UnlinkedAt: &now}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("disconnected task reconnected: %v", err)
	}
	if err := db.Delete(&link).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.User{}).Where("id = ?", 7).Update("role", "operator").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, backupasset.ErrForbidden) {
		t.Fatalf("demoted issuer remained valid: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 0) }); err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("revoked scope accepted: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 7) }); !errors.Is(err, backupasset.ErrForbidden) {
		t.Fatalf("demoted actor granted authorization: %v", err)
	}
}
