package repository

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func TestAutomationRiskIncludesPausedLegacyAndExcludesExactBindings(t *testing.T) {
	db := newRepositoryTestDB(t)
	ctx := context.Background()
	exactRsync := seedTask(t, db, "rsync", t.TempDir(), "")
	rsync := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	if _, err := rsync.Connect(ctx, ConnectRequest{TaskID: exactRsync.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	exactRclone := seedTask(t, db, "rclone", "remote:backup", `{}`)
	rclone := newRepositoryServiceForTest(t, db, backupasset.ProviderRclone, scopedObservationProber(backupasset.ProviderRclone))
	if _, err := rclone.Connect(ctx, ConnectRequest{TaskID: exactRclone.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	restic := seedTask(t, db, "restic", "/repo", `{"repository_password":"test"}`)
	paused := seedTask(t, db, "rsync", t.TempDir(), "")
	if err := db.Model(&model.Task{}).Where("id = ?", paused.ID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	archived := seedTask(t, db, "rclone", "remote:archived", `{}`)
	if err := db.Model(&model.Task{}).Where("id = ?", archived.ID).Update("archived_at", time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	seedTask(t, db, "command", "", "")
	got, err := AutomationRisk(ctx, db)
	if err != nil || !reflect.DeepEqual(got, []uint{restic.ID, paused.ID}) {
		t.Fatalf("risk=%v err=%v", got, err)
	}
}

func TestBlockedBackupTasksDistinguishesAdmissionFromFutureRisk(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	restic := seedTask(t, db, "restic", "/repo", `{"repository_password":"test"}`)
	rsync := seedTask(t, db, "rsync", t.TempDir(), "")
	if got, err := BlockedBackupTasks(ctx, db, false); err != nil || len(got) != 0 {
		t.Fatalf("pristine disabled blocked=%v err=%v", got, err)
	}
	if got, err := ActivationRisk(ctx, db); err != nil || !reflect.DeepEqual(got, []uint{restic.ID}) {
		t.Fatalf("activation risk=%v err=%v", got, err)
	}
	if got, err := AutomationRisk(ctx, db); err != nil || !reflect.DeepEqual(got, []uint{restic.ID, rsync.ID}) {
		t.Fatalf("protected history risk=%v err=%v", got, err)
	}
	if got, err := BlockedBackupTasks(ctx, db, true); err != nil || !reflect.DeepEqual(got, []uint{restic.ID}) {
		t.Fatalf("managed blocked=%v err=%v", got, err)
	}
	now := time.Now().UTC()
	insertManagedHistoryLatchFixture(t, db, "installation", "", now)
	if got, err := BlockedBackupTasks(ctx, db, false); err != nil || !reflect.DeepEqual(got, []uint{restic.ID, rsync.ID}) {
		t.Fatalf("history disabled blocked=%v err=%v", got, err)
	}
	if got, err := AutomationRisk(ctx, db); err != nil || len(got) != 0 {
		t.Fatalf("already blocked tasks must not be future risk: %v err=%v", got, err)
	}
}

func TestBlockedBackupTasksReportsUnavailableSharedResticOwner(t *testing.T) {
	runBlockedBackupTasksReportsUnavailableSharedResticOwner(t, newRepositoryTestDB(t))
}

func TestBlockedBackupTasksReportsUnavailableSharedResticOwnerPostgres(t *testing.T) {
	db := newImportPostgresTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.Task{}, &model.TaskRun{}, &model.TaskCronOccurrence{}, &model.RepositoryAccessBinding{}, &model.TaskRepositoryLink{}, &model.RecoveryPoint{}, &model.DatabaseBackupArtifact{}, &model.RecoveryPointRcloneNativeVersion{}, &model.RecoveryPointManifest{}, &model.RecoveryPointLease{}, &model.RecoveryPointLifecycleAttempt{}, &model.BackupAssetManagedHistoryLatch{}, &model.CatalogGeneration{}, &model.CatalogEntry{}, &model.CatalogCandidateSweep{}, &model.NodeOwner{}, &model.WrappedDomainKey{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.CatalogCandidateSweep{ID: 1, Revision: 1}).Error; err != nil {
		t.Fatal(err)
	}
	runBlockedBackupTasksReportsUnavailableSharedResticOwner(t, db)
}

func runBlockedBackupTasksReportsUnavailableSharedResticOwner(t *testing.T, db *gorm.DB) {
	t.Helper()
	ctx := context.Background()
	owner := seedTask(t, db, "restic", "/repo-owner", `{"repository_password":"test"}`)
	other := seedTask(t, db, "restic", "/repo-other", `{"repository_password":"test"}`)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("c", 64)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)})
	first, err := connectFirstBeforeFixtureTask(t, service, owner, other, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(ctx, ConnectRequest{TaskID: other.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", other.ID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	for _, managed := range []bool{false, true} {
		if got, err := BlockedBackupTasks(ctx, db, managed); err != nil || len(got) != 0 {
			t.Fatalf("healthy shared binding managed=%t blocked=%v err=%v", managed, got, err)
		}
	}
	now := time.Now().UTC()
	if err := db.Model(&model.Task{}).Where("id = ?", owner.ID).Update("archived_at", now).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ? AND repository_id = ?", owner.ID, first.Repository.ID).Update("unlinked_at", now).Error; err != nil {
		t.Fatal(err)
	}
	for _, managed := range []bool{false, true} {
		if got, err := BlockedBackupTasks(ctx, db, managed); err != nil || !reflect.DeepEqual(got, []uint{other.ID}) {
			t.Fatalf("archived owner managed=%t blocked=%v err=%v", managed, got, err)
		}
	}
	if err := db.Model(&model.Task{}).Where("id = ?", owner.ID).Update("archived_at", nil).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ? AND repository_id = ?", owner.ID, first.Repository.ID).Update("unlinked_at", nil).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := BlockedBackupTasks(ctx, db, true); err != nil || len(got) != 0 {
		t.Fatalf("restored owner blocked=%v err=%v", got, err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", owner.ID).Update("executor_type", "command").Error; err != nil {
		t.Fatal(err)
	}
	if got, err := BlockedBackupTasks(ctx, db, true); err != nil || !reflect.DeepEqual(got, []uint{other.ID}) {
		t.Fatalf("owner provider drift blocked=%v err=%v", got, err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", owner.ID).Update("executor_type", "restic").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RepositoryAccessBinding{}).Where("repository_id = ?", first.Repository.ID).Update("status", "revoked").Error; err != nil {
		t.Fatal(err)
	}
	if got, err := BlockedBackupTasks(ctx, db, true); err != nil || !reflect.DeepEqual(got, []uint{owner.ID, other.ID}) {
		t.Fatalf("missing active binding blocked=%v err=%v", got, err)
	}
}

func TestActivationRiskIncludesExactLegacyResticBinding(t *testing.T) {
	db := newRepositoryTestDB(t)
	ctx := context.Background()
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"test"}`)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("a", 64)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)})
	connected, err := service.Connect(ctx, ConnectRequest{TaskID: task.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.BackupRepository{}).Where("id = ?", connected.Repository.ID).Update("version_mode", string(backupasset.VersionMutableHead)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", task.ID).Update("publication_mode", string(backupasset.PublicationLegacyMutable)).Error; err != nil {
		t.Fatal(err)
	}
	resolver, err := NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	if allowed, err := resolver.legacyFallbackAllowed(ctx, task); err != nil || !allowed {
		t.Fatalf("legacy execution allowed=%t err=%v", allowed, err)
	}
	if got, err := ActivationRisk(ctx, db); err != nil || !reflect.DeepEqual(got, []uint{task.ID}) {
		t.Fatalf("linked Restic activation risk=%v err=%v", got, err)
	}
	if got, err := AutomationRisk(ctx, db); err != nil || !reflect.DeepEqual(got, []uint{task.ID}) {
		t.Fatalf("linked Restic automation risk=%v err=%v", got, err)
	}
}

func TestFirstProtectedLinkPreservesExactMutableBackup(t *testing.T) {
	db := newRepositoryTestDB(t)
	ctx := context.Background()
	mutable := seedTask(t, db, "rsync", t.TempDir(), "")
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	if _, err := service.Connect(ctx, ConnectRequest{TaskID: mutable.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	restic := seedTask(t, db, "restic", "/repo", `{"repository_password":"test"}`)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("a", 64)
	service = newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)})
	if _, err := service.Connect(ctx, ConnectRequest{TaskID: restic.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	resolver, err := NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	if allowed, err := resolver.legacyFallbackAllowed(ctx, mutable); err != nil || !allowed {
		t.Fatalf("exact mutable backup was blocked: allowed=%t err=%v", allowed, err)
	}
}

func TestConnectProtectedLinkBlocksOtherSafeLegacyTask(t *testing.T) {
	db := newRepositoryTestDB(t)
	ctx := context.Background()
	first := seedTask(t, db, "restic", "/repo-a", `{"repository_password":"test"}`)
	second := seedTask(t, db, "rsync", t.TempDir(), "")
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("a", 64)
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	if _, err := service.Connect(ctx, ConnectRequest{TaskID: first.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("expected conflict for task %d, got %v", second.ID, err)
	}
	if prober.calls != 0 {
		t.Fatalf("provider was probed before checking legacy risk: %d", prober.calls)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("link count=%d err=%v", count, err)
	}
	if err := db.Model(&model.BackupRepository{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("repository count=%d err=%v", count, err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return lockAndGuardAutomation(ctx, tx, second.ID) }); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("activation guard must protect other task: %v", err)
	}
}
