package repository

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func composedSetupFixture(t *testing.T) (*gorm.DB, *Service, model.Task, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	encoded, err := backupsource.Encode(backupsource.Config{Version: 1, Sources: []backupsource.Source{{ID: "files", Kind: backupsource.KindFiles, Path: source, Output: "files"}}})
	if err != nil {
		t.Fatal(err)
	}
	db := newRepositoryTestDB(t)
	task := seedTask(t, db, backupsource.ExecutorType, filepath.Join(root, "managed"), "")
	if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Updates(map[string]any{"enabled": false, "rsync_source": "", "backup_sources_json": encoded}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	service.admission = &rsyncVersioningTransitioner{}
	return db, service, task, source
}

func composedRevision(task model.Task) string {
	return strconv.FormatInt(task.UpdatedAt.UnixNano(), 10)
}

func TestActivateComposedBackupCreatesManagedBindingWithoutBaseline(t *testing.T) {
	db, service, task, _ := composedSetupFixture(t)
	if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", task.ID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if link.PublicationMode != string(backupasset.PublicationVersionedFullCopy) || link.EncryptedLegacyLocator != "" {
		t.Fatalf("unexpected link: %+v", link)
	}
	var repository model.BackupRepository
	if err := db.First(&repository, "id = ?", link.RepositoryID).Error; err != nil {
		t.Fatal(err)
	}
	if repository.ProviderKind != string(backupasset.ProviderRsync) || repository.VersionMode != string(backupasset.VersionFullCopyTree) || repository.ImmutabilityLevel != string(backupasset.ImmutabilityXirangManaged) {
		t.Fatalf("unexpected repository: %+v", repository)
	}
	var binding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", repository.ID, bindingStatusActive).First(&binding).Error; err != nil {
		t.Fatal(err)
	}
	stored, err := decodeStoredBindingDocument(binding.EncryptedConfig)
	if err != nil || stored.ManagedRsyncV2 == nil || stored.V1 != nil {
		t.Fatalf("invalid managed binding: %v", err)
	}
	if stored.ManagedRsyncV2.ManagedRootLocator != task.RsyncTarget || stored.ManagedRsyncV2.PreflightID == "" || stored.ManagedRsyncV2.PreflightDigest == "" {
		t.Fatal("managed binding lacks root or preflight provenance")
	}
	if stored.ManagedRsyncV2.RootIdentityScheme != provider.RsyncRootIdentityDurableV1 {
		t.Fatalf("composed binding root scheme = %q", stored.ManagedRsyncV2.RootIdentityScheme)
	}
	document := *stored.ManagedRsyncV2
	legacy := document
	legacy.RootIdentityScheme = ""
	payload, err := encodeManagedRsyncBindingDocumentV2(legacy)
	if err != nil || strings.Contains(payload, "root_identity_scheme") {
		t.Fatalf("legacy binding encoding: %q %v", payload, err)
	}
	decoded, err := decodeManagedRsyncBindingDocumentV2(payload)
	if err != nil || decoded != legacy {
		t.Fatalf("legacy binding round trip: %v", err)
	}
	unknown := document
	unknown.RootIdentityScheme = "unknown"
	if _, err := encodeManagedRsyncBindingDocumentV2(unknown); err == nil {
		t.Fatal("unknown root identity scheme accepted")
	}
	wrongMode := document
	wrongMode.PublicationMode = backupasset.PublicationVersionedHardlink
	if _, err := encodeManagedRsyncBindingDocumentV2(wrongMode); err == nil {
		t.Fatal("hardlink mode accepted for composed binding")
	}
	var current model.Task
	if err := db.First(&current, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if current.Enabled || current.BackupSourcesJSON != task.BackupSourcesJSON {
		t.Fatal("setup changed source configuration or enabled the task")
	}
	if _, err := loadExactManagedRsyncPublicationRuntime(context.Background(), db, task.ID); err != nil {
		t.Fatalf("managed publication runtime rejected setup: %v", err)
	}
	var count int64
	if err := db.Model(&model.RecoveryPoint{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("setup created point count %d: %v", count, err)
	}
	if err := db.Model(&model.TaskRun{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("setup created run count %d: %v", count, err)
	}
	if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("stale setup retry: %v", err)
	}
}

func TestActivateComposedBackupRevalidatesRevisionAndRetriesOwnedRoot(t *testing.T) {
	db, service, task, _ := composedSetupFixture(t)
	service.beforePreflightCommit = func() {
		if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("name", "changed").Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("concurrent task edit: %v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("failed setup persisted link: %d %v", count, err)
	}
	if _, err := os.Stat(task.RsyncTarget); err != nil {
		t.Fatalf("owned bootstrap missing: %v", err)
	}
	service.beforePreflightCommit = nil
	if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); err != nil {
		t.Fatalf("retry of owned root: %v", err)
	}
}

func TestActivateComposedBackupRejectsSourceOverlapBeforeBootstrap(t *testing.T) {
	db, service, task, source := composedSetupFixture(t)
	target := filepath.Join(source, "managed")
	if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("rsync_target", target).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.ActivateComposedBackup(context.Background(), task.ID, composedRevision(task), RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("source overlap: %v", err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("overlapping target was created: %v", err)
	}
}

func TestComposedBindingNeverUsesLegacyTaskLocator(t *testing.T) {
	task := model.Task{ID: 1, NodeID: 1, ExecutorType: backupsource.ExecutorType, RsyncTarget: "/tmp/target"}
	if got := bindingProviderForTask(task); got != backupasset.ProviderRsync {
		t.Fatalf("provider = %q", got)
	}
	if _, _, err := bindingFromTask(task, model.Node{ID: 1}, make([]byte, provider.IdentitySaltBytes)); !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
		t.Fatalf("legacy binding accepted composed task: %v", err)
	}
}
