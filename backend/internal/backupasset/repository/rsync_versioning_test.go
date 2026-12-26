package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/database"
	"xirang/backend/internal/model"
	gormrepo "xirang/backend/internal/repository/gorm"
	taskservice "xirang/backend/internal/task"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestRsyncVersioningPreflightClassifiesTaskPrerequisites(t *testing.T) {
	for _, mode := range []backupasset.TaskPublicationMode{backupasset.PublicationVersionedHardlink, backupasset.PublicationVersionedFullCopy} {
		for _, tc := range []struct {
			name, host, source, target, code string
			missing                          bool
			want                             error
		}{
			{"ssh_source", "example.invalid", "/source", "/local/target", "repository_connection_required", false, backupasset.ErrNotFound},
			{"source_before_target", "example.invalid", "/source", "remote:/target", "local_target_required", false, backupasset.ErrCapabilityUnavailable},
			{"ssh_relative_source", "example.invalid", "relative/source", "/local/target", "local_source_required", false, backupasset.ErrCapabilityUnavailable},
			{"ssh_raw_source", "example.invalid", "backup@example.invalid:/source", "/local/target", "local_source_required", false, backupasset.ErrCapabilityUnavailable},
			{"remote_source", "", "backup@example.invalid:/source", "/local/target", "local_source_required", false, backupasset.ErrCapabilityUnavailable},
			{"remote_source_before_target", "", "backup@example.invalid:/source", "remote:/target", "local_source_required", false, backupasset.ErrCapabilityUnavailable},
			{"remote_target", "", "/source", "remote:/target", "local_target_required", false, backupasset.ErrCapabilityUnavailable},
			{"unlinked_local", "", "/source", "/local/target", "repository_connection_required", false, backupasset.ErrNotFound},
			{"missing_task", "", "/source", "/local/target", "", true, backupasset.ErrNotFound},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				db := newRepositoryTestDB(t)
				task := seedTask(t, db, "rsync", tc.target, "")
				if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Update("host", tc.host).Error; err != nil {
					t.Fatal(err)
				}
				if task.RsyncSource != tc.source {
					if err := db.Model(&task).Update("rsync_source", tc.source).Error; err != nil {
						t.Fatal(err)
					}
				}
				service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
				service.keyring = backupasset.NewKeyring(db, nil)
				var current model.Task
				if err := db.First(&current, task.ID).Error; err != nil {
					t.Fatal(err)
				}
				revision, err := managedRsyncTaskRevision(current)
				if err != nil {
					t.Fatal(err)
				}
				id := task.ID
				if tc.missing {
					id += 100000
				}
				_, err = service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{TaskID: id, ExpectedTaskRevision: revision, RequestedMode: mode})
				if !errors.Is(err, tc.want) {
					t.Fatalf("error=%v, want %v", err, tc.want)
				}
				var reason *backupasset.RsyncVersioningPreflightError
				if errors.As(err, &reason) != (tc.code != "") || (reason != nil && string(reason.Code) != tc.code) {
					t.Fatalf("error=%v, reason=%+v, want %q", err, reason, tc.code)
				}
				if tc.name == "remote_source" {
					_, err := service.loadRsyncVersioningPreflightPlan(context.Background(), backupasset.RsyncVersioningPreflightRequest{TaskID: id, ExpectedTaskRevision: revision, RequestedMode: mode}, false)
					if !errors.Is(err, backupasset.ErrCapabilityUnavailable) || errors.As(err, &reason) {
						t.Fatalf("activation loader error=%v, want unclassified rejected remote path", err)
					}
				}
			})
		}
	}
}

func TestRsyncVersioningRemotePreflightRejectsUnprovedSourceBeforeBootstrap(t *testing.T) {
	db := newRepositoryTestDB(t)
	root := t.TempDir()
	legacy := filepath.Join(root, "legacy")
	if err := os.Mkdir(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "rsync", legacy, "")
	if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: task.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var current model.Task
	if err := db.First(&current, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	revision, err := managedRsyncTaskRevision(current)
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: task.ID, ExpectedTaskRevision: revision, RequestedMode: backupasset.PublicationVersionedFullCopy,
	})
	if !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("password-only remote source preflight err=%v", err)
	}
	if _, err := os.Stat(legacy + ".xirang-rsync-v1"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unproved remote source created a managed root: %v", err)
	}
}

func TestCreateRsyncVersioningPreflightKeepsLegacyBindingAndRedactsFilesystemFacts(t *testing.T) {
	db := newRepositoryTestDB(t)
	root := t.TempDir()
	legacyTarget := filepath.Join(root, "legacy")
	source := filepath.Join(root, "source")
	if err := os.Mkdir(legacyTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"rsync_source": source,
		"enabled":      false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	audit := &auditSpy{}
	service.audit = audit
	var current model.Task
	if err := db.First(&current, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	revision, err := managedRsyncTaskRevision(current)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.CreateRsyncVersioningPreflightForRequest(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: current.ID, ExpectedTaskRevision: revision, RequestedMode: backupasset.PublicationVersionedFullCopy,
	}, RequestContext{Actor: backupasset.AuditActor{UserID: 7, Username: "operator", Role: "operator"}, CorrelationID: "rsync-preflight-42"})
	if err != nil {
		t.Fatal(err)
	}
	if backupasset.ValidateOpaqueID(result.PreflightID) != nil || result.Mode != backupasset.PublicationVersionedFullCopy ||
		result.State != backupasset.RsyncVersioningReady || result.ReasonCode != backupasset.RsyncVersioningReasonReady ||
		result.CapabilityRevision == 0 || result.ExpiresAt.IsZero() {
		t.Fatalf("preflight result=%+v", result)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, unsafe := range []string{root, legacyTarget, source, "free_bytes", "free_inodes", "repository.json"} {
		if strings.Contains(string(encoded), unsafe) {
			t.Fatalf("safe preflight result leaked %q: %s", unsafe, encoded)
		}
	}
	if len(audit.inputs) != 1 {
		t.Fatalf("preflight audit inputs=%+v", audit.inputs)
	}
	auditPayload, err := json.Marshal(audit.inputs[0])
	if err != nil {
		t.Fatal(err)
	}
	if audit.inputs[0].Action != backupasset.AuditActionRsyncVersioningPreflight || audit.inputs[0].Outcome != backupasset.AuditOutcomeSuccess ||
		audit.inputs[0].TaskID == nil || *audit.inputs[0].TaskID != current.ID ||
		!strings.Contains(string(auditPayload), `"mode":"versioned_full_copy"`) || !strings.Contains(string(auditPayload), `"correlation_id":"rsync-preflight-42"`) {
		t.Fatalf("preflight audit=%+v", audit.inputs[0])
	}
	for _, unsafe := range []string{root, legacyTarget, source, "repository.json", "digest", "locator", "argv"} {
		if strings.Contains(string(auditPayload), unsafe) {
			t.Fatalf("preflight audit leaked %q: %s", unsafe, auditPayload)
		}
	}

	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", current.ID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if link.PublicationMode != string(backupasset.PublicationLegacyMutable) || link.EncryptedLegacyLocator != legacyTarget {
		t.Fatalf("preflight mutated legacy link: %+v", link)
	}
	var binding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", link.RepositoryID, bindingStatusActive).First(&binding).Error; err != nil {
		t.Fatal(err)
	}
	stored, err := decodeStoredBindingDocument(binding.EncryptedConfig)
	if err != nil {
		t.Fatal(err)
	}
	if stored.V1 == nil || stored.ManagedRsyncV2 != nil {
		t.Fatalf("preflight changed active binding: %+v", stored)
	}
}

func TestActivateRsyncVersioningFirstNewPointSwitchesOnlyAfterExactPreflight(t *testing.T) {
	db := newRepositoryTestDB(t)
	root := t.TempDir()
	legacyTarget := filepath.Join(root, "legacy")
	source := filepath.Join(root, "source")
	for _, path := range []string{legacyTarget, source} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"rsync_source": source,
		"enabled":      false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	transitioner := &rsyncVersioningTransitioner{beforePersist: func() error {
		var taskBeforePersist model.Task
		if err := db.First(&taskBeforePersist, taskEntity.ID).Error; err != nil {
			return err
		}
		var linkBeforePersist model.TaskRepositoryLink
		if err := db.Where("task_id = ? AND unlinked_at IS NULL", taskEntity.ID).First(&linkBeforePersist).Error; err != nil {
			return err
		}
		if taskBeforePersist.Enabled || linkBeforePersist.PublicationMode != string(backupasset.PublicationLegacyMutable) {
			return errors.New("Rsync versioning mutated state before admission drain")
		}
		return nil
	}}
	service.admission = transitioner
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var beforeTask model.Task
	if err := db.First(&beforeTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	beforeRevision, err := managedRsyncTaskRevision(beforeTask)
	if err != nil {
		t.Fatal(err)
	}
	var beforeRepository model.BackupRepository
	if err := db.Where("provider_kind = ?", backupasset.ProviderRsync).First(&beforeRepository).Error; err != nil {
		t.Fatal(err)
	}
	preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: beforeTask.ID, ExpectedTaskRevision: beforeRevision, RequestedMode: backupasset.PublicationVersionedFullCopy,
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
		TaskID: beforeTask.ID, ExpectedTaskRevision: beforeRevision, PreflightID: preflight.PreflightID,
		MigrationChoice: backupasset.RsyncVersioningFirstNewPoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.MigrationChoice != backupasset.RsyncVersioningFirstNewPoint || result.Summary.Mode != backupasset.PublicationVersionedFullCopy ||
		result.Summary.State != backupasset.RsyncVersioningReady || result.Summary.ReasonCode != backupasset.RsyncVersioningReasonReady ||
		result.Summary.SeedFullCopyRequired || result.Summary.CapabilityRevision != uint64(beforeRepository.CapabilityRevision+1) {
		t.Fatalf("activation result=%+v", result)
	}
	if transitioner.calls != 1 || !transitioner.enabled {
		t.Fatalf("activation admission transition calls=%d enabled=%t, want one managed transition", transitioner.calls, transitioner.enabled)
	}

	var activatedTask model.Task
	if err := db.First(&activatedTask, beforeTask.ID).Error; err != nil {
		t.Fatal(err)
	}
	activatedRevision, err := managedRsyncTaskRevision(activatedTask)
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.TaskRevision != strconv.FormatUint(activatedRevision, 10) {
		t.Fatalf("activation response task revision=%q, want persisted %d", result.Summary.TaskRevision, activatedRevision)
	}
	if activatedTask.Enabled || activatedTask.SkipNext || !strings.Contains(activatedTask.ExecutorConfig, `"version":1`) ||
		!strings.Contains(activatedTask.ExecutorConfig, `"publication_mode":"versioned_full_copy"`) {
		t.Fatalf("activated Task=%+v", activatedTask)
	}
	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", activatedTask.ID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if link.PublicationMode != string(backupasset.PublicationVersionedFullCopy) || link.EncryptedLegacyLocator != legacyTarget {
		t.Fatalf("activated link=%+v", link)
	}
	var repository model.BackupRepository
	if err := db.First(&repository, "id = ?", link.RepositoryID).Error; err != nil {
		t.Fatal(err)
	}
	if repository.VersionMode != string(backupasset.VersionFullCopyTree) || repository.ImmutabilityLevel != string(backupasset.ImmutabilityXirangManaged) ||
		repository.CapabilityRevision != beforeRepository.CapabilityRevision+1 {
		t.Fatalf("activated repository=%+v", repository)
	}
	beforeIdentity, afterIdentity := "", ""
	if beforeRepository.RepositoryIdentity != nil {
		beforeIdentity = *beforeRepository.RepositoryIdentity
	}
	if repository.RepositoryIdentity != nil {
		afterIdentity = *repository.RepositoryIdentity
	}
	if beforeIdentity == "" || afterIdentity == "" || afterIdentity == beforeIdentity ||
		strings.Contains(afterIdentity, legacyTarget) || strings.Contains(afterIdentity, root) {
		t.Fatalf("activated repository identity was not rebound safely: before=%q after=%q", beforeIdentity, afterIdentity)
	}
	var binding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", repository.ID, bindingStatusActive).First(&binding).Error; err != nil {
		t.Fatal(err)
	}
	stored, err := decodeStoredBindingDocument(binding.EncryptedConfig)
	if err != nil {
		t.Fatal(err)
	}
	if stored.V1 != nil || stored.ManagedRsyncV2 == nil || stored.ManagedRsyncV2.PublicationMode != backupasset.PublicationVersionedFullCopy ||
		stored.ManagedRsyncV2.RootIdentityScheme != provider.RsyncRootIdentityDurableV1 ||
		stored.ManagedRsyncV2.PreflightID != preflight.PreflightID || stored.ManagedRsyncV2.TaskRepositoryLinkID != link.ID {
		t.Fatalf("activated binding=%+v", stored)
	}
	var mutablePoints int64
	if err := db.Model(&model.RecoveryPoint{}).Where("repository_id = ? AND semantics = ?", repository.ID, backupasset.PointMutableHead).Count(&mutablePoints).Error; err != nil {
		t.Fatal(err)
	}
	if mutablePoints != 0 {
		t.Fatalf("activation retained an incompatible mutable-head point: %d", mutablePoints)
	}

	if _, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
		TaskID: beforeTask.ID, ExpectedTaskRevision: beforeRevision, PreflightID: preflight.PreflightID,
		MigrationChoice: backupasset.RsyncVersioningFirstNewPoint,
	}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("reused preflight activation error=%v, want conflict", err)
	}
}

func TestActivateRsyncVersioningHardlinkFirstNewPointRequiresFullCopySeed(t *testing.T) {
	db := newRepositoryTestDB(t)
	root := t.TempDir()
	legacyTarget := filepath.Join(root, "legacy")
	source := filepath.Join(root, "source")
	for _, path := range []string{legacyTarget, source} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"rsync_source": source,
		"enabled":      false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	service.admission = &rsyncVersioningTransitioner{}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var legacyTask model.Task
	if err := db.First(&legacyTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	revision, err := managedRsyncTaskRevision(legacyTask)
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: legacyTask.ID, ExpectedTaskRevision: revision, RequestedMode: backupasset.PublicationVersionedHardlink,
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
		TaskID: legacyTask.ID, ExpectedTaskRevision: revision, PreflightID: preflight.PreflightID,
		MigrationChoice: backupasset.RsyncVersioningFirstNewPoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.Mode != backupasset.PublicationVersionedHardlink || !result.Summary.SeedFullCopyRequired ||
		result.Summary.State != backupasset.RsyncVersioningReady {
		t.Fatalf("hardlink first-new-point activation=%+v", result)
	}
	var repository model.BackupRepository
	if err := db.Where("provider_kind = ?", backupasset.ProviderRsync).First(&repository).Error; err != nil {
		t.Fatal(err)
	}
	if repository.VersionMode != string(backupasset.VersionHardlinkTree) {
		t.Fatalf("hardlink first-new-point repository=%+v", repository)
	}
	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", legacyTask.ID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if link.PublicationMode != string(backupasset.PublicationVersionedHardlink) || link.EncryptedLegacyLocator != legacyTarget {
		t.Fatalf("hardlink first-new-point link=%+v", link)
	}
}

func TestActivateRsyncVersioningImportedBaselinePublishesFullCopyAndCommitsMigrationRun(t *testing.T) {
	db := newRepositoryTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	legacyTarget := filepath.Join(root, "legacy")
	source := filepath.Join(root, "source")
	for _, path := range []string{legacyTarget, source} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(legacyTarget, "baseline.txt"), []byte("legacy bytes stay in place"), 0o600); err != nil {
		t.Fatal(err)
	}
	taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"rsync_source": source,
		"enabled":      false,
	}).Error; err != nil {
		t.Fatal(err)
	}

	foundation := backupasset.NewFoundationService(completeRepositoryFoundationSettings(true))
	keyring := backupasset.NewKeyring(db, func() time.Time { return now })
	registry := provider.NewRegistry()
	strategy := &rsyncPublicationStrategyStub{}
	if err := registry.Register(backupasset.ProviderRsync, provider.Registration{
		Prober: scopedObservationProber(backupasset.ProviderRsync), PublicationStrategy: strategy,
	}); err != nil {
		t.Fatal(err)
	}
	history, err := NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	admission := &rsyncVersioningManagedAdmission{publicationAdmission: &publicationAdmission{
		mode: publication.AdmissionManaged, generation: 1,
	}}
	lease, err := backupasset.NewLeaseService(db, func() time.Time { return now }, backupasset.LeaseConfig{
		Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: 168 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	publisher, err := NewPublicationService(PublicationDependencies{
		DB: db, Foundation: foundation, Registry: registry, Keyring: keyring, Lease: lease,
		Admission: admission, Metrics: publication.NoopMetrics{}, History: history, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{
		DB: db, Foundation: foundation, Registry: registry, Keyring: keyring, Now: func() time.Time { return now },
		Admission: admission, History: history, Metrics: publication.NoopMetrics{},
	})
	if err != nil {
		t.Fatal(err)
	}
	service.publication = publisher
	if _, ok := service.admission.(publication.FeatureTransitioner); !ok {
		t.Fatalf("test admission %T does not implement FeatureTransitioner", service.admission)
	}

	var commit provider.RsyncTreeCommitV1
	strategy.prepare = func(_ context.Context, request provider.PublicationPrepareRequest) (provider.PreparedPublication, error) {
		attempt, err := request.Attempt.RsyncTreeAttempt()
		if err != nil {
			return provider.PreparedPublication{}, err
		}
		if request.RsyncTreeInput == nil || request.RsyncTreeInput.Source.LocalPath != legacyTarget || request.RsyncTreeInput.Source.Remote != nil ||
			attempt.PublicationMode != backupasset.PublicationVersionedFullCopy || !attempt.ImportedBaseline || attempt.SeedFullCopy {
			t.Fatalf("imported baseline strategy input=%+v attempt=%+v", request.RsyncTreeInput, attempt)
		}
		return provider.PreparedPublication{Attempt: request.Attempt, RsyncTreeInput: request.RsyncTreeInput}, nil
	}
	strategy.execute = func(_ context.Context, prepared provider.PreparedPublication, _ provider.PublicationProgress) (provider.ProviderExecutionResult, error) {
		attempt, err := prepared.Attempt.RsyncTreeAttempt()
		if err != nil {
			return provider.ProviderExecutionResult{}, err
		}
		commit = provider.RsyncTreeCommitV1{
			LayoutVersion: 1, RepositoryID: attempt.RepositoryID, TaskRepositoryLinkID: attempt.TaskRepositoryLinkID,
			RecoveryPointID: attempt.RecoveryPointID, AttemptID: attempt.AttemptID, PublicationMode: attempt.PublicationMode,
			ManifestDigestAlgorithm: "sha256", ManifestDigest: strings.Repeat("1", 64), ManifestEntryCount: 1, LogicalBytes: 42,
			FidelityDigest: strings.Repeat("2", 64), SourceFingerprint: prepared.RsyncTreeInput.SourceFingerprint,
			ProviderCommittedAt: now, CommitMarkerDigest: strings.Repeat("3", 64), ChildFenceDigest: prepared.RsyncTreeInput.ChildFenceDigest,
			PointDeadlineAt: attempt.PointDeadlineAt, RenameVerified: true, DirectoryFsyncVerified: true,
		}
		providerCommit := provider.NewRsyncTreeProviderCommit(commit)
		return provider.ProviderExecutionResult{ExitCode: 0, Completion: backupasset.CompletionKnownExitZero, ProviderCommit: &providerCommit}, nil
	}
	strategy.record = func(_ context.Context, _ provider.PreparedPublication, result provider.ProviderExecutionResult) (provider.ProviderCommit, error) {
		if result.ProviderCommit == nil {
			t.Fatal("imported baseline execute omitted provider commit")
		}
		return *result.ProviderCommit, nil
	}
	strategy.reconcile = func(_ context.Context, _ provider.PublicationReconcileRequest) (provider.PublicationReconcileResult, error) {
		return provider.PublicationReconcileResult{RsyncTree: &provider.RsyncTreeReconcileV1{
			State: provider.RsyncTreeReconcileFinal, Commit: &commit,
			Manifest: &provider.RsyncTreeManifestV1{
				DigestAlgorithm: commit.ManifestDigestAlgorithm, Digest: commit.ManifestDigest, EntryCount: commit.ManifestEntryCount,
				LogicalBytes: commit.LogicalBytes, FidelityDigest: commit.FidelityDigest,
			},
		}}, nil
	}

	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var legacyTask model.Task
	if err := db.First(&legacyTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	revision, err := managedRsyncTaskRevision(legacyTask)
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: legacyTask.ID, ExpectedTaskRevision: revision, RequestedMode: backupasset.PublicationVersionedHardlink,
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
		TaskID: legacyTask.ID, ExpectedTaskRevision: revision, PreflightID: preflight.PreflightID,
		MigrationChoice: backupasset.RsyncVersioningImportedBaseline,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.Mode != backupasset.PublicationVersionedHardlink || result.Summary.State != backupasset.RsyncVersioningCommitted ||
		result.Summary.SeedFullCopyRequired || result.MigrationChoice != backupasset.RsyncVersioningImportedBaseline {
		t.Fatalf("imported-baseline activation=%+v", result)
	}
	var taskRun model.TaskRun
	if err := db.Where("task_id = ? AND trigger_type = ?", taskEntity.ID, "migration").First(&taskRun).Error; err != nil {
		t.Fatal(err)
	}
	if taskRun.Status != "success" || taskRun.StartedAt == nil || taskRun.FinishedAt == nil || taskRun.LastError != "" {
		t.Fatalf("imported-baseline TaskRun=%+v", taskRun)
	}
	var point model.RecoveryPoint
	if err := db.Where("producing_task_run_id = ?", taskRun.ID).First(&point).Error; err != nil {
		t.Fatal(err)
	}
	if point.Semantics != string(backupasset.PointImportedBaseline) || point.State != string(backupasset.RecoveryPointCommitted) || point.ManifestDigest != commit.ManifestDigest {
		t.Fatalf("imported-baseline point=%+v", point)
	}
	var binding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", point.RepositoryID, bindingStatusActive).First(&binding).Error; err != nil {
		t.Fatal(err)
	}
	stored, err := decodeStoredBindingDocument(binding.EncryptedConfig)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ManagedRsyncV2 == nil || stored.ManagedRsyncV2.SeedFullCopyRequired {
		t.Fatalf("imported-baseline binding=%+v", stored)
	}
	var activatedTask model.Task
	if err := db.First(&activatedTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if activatedTask.Enabled {
		t.Fatalf("imported-baseline activation enabled Task=%+v", activatedTask)
	}
	contents, err := os.ReadFile(filepath.Join(legacyTarget, "baseline.txt"))
	if err != nil || string(contents) != "legacy bytes stay in place" {
		t.Fatalf("legacy target mutated contents=%q err=%v", contents, err)
	}
}

func TestPrepareRsyncVersioningRollbackPausesSeparatedManagedTask(t *testing.T) {
	db := newRepositoryTestDB(t)
	root := t.TempDir()
	legacyTarget := filepath.Join(root, "legacy")
	source := filepath.Join(root, "source")
	for _, path := range []string{legacyTarget, source} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"rsync_source": source,
		"enabled":      false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	transitioner := &rsyncVersioningTransitioner{}
	service.admission = transitioner
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var legacyTask model.Task
	if err := db.First(&legacyTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	revision, err := managedRsyncTaskRevision(legacyTask)
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: legacyTask.ID, ExpectedTaskRevision: revision, RequestedMode: backupasset.PublicationVersionedFullCopy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
		TaskID: legacyTask.ID, ExpectedTaskRevision: revision, PreflightID: preflight.PreflightID,
		MigrationChoice: backupasset.RsyncVersioningFirstNewPoint,
	}); err != nil {
		t.Fatal(err)
	}
	var activated model.Task
	if err := db.First(&activated, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", activated.ID).Updates(map[string]any{
		"enabled": true, "skip_next": true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&activated, activated.ID).Error; err != nil {
		t.Fatal(err)
	}
	rollbackRevision, err := managedRsyncTaskRevision(activated)
	if err != nil {
		t.Fatal(err)
	}

	rollbacker, ok := any(service).(interface {
		PrepareRsyncVersioningRollback(context.Context, backupasset.RsyncVersioningRollbackPreparationRequest) (backupasset.RsyncVersioningRollbackPreparationResult, error)
	})
	if !ok {
		t.Fatal("repository service does not expose Rsync rollback preparation")
	}
	result, err := rollbacker.PrepareRsyncVersioningRollback(context.Background(), backupasset.RsyncVersioningRollbackPreparationRequest{
		TaskID: activated.ID, ExpectedTaskRevision: rollbackRevision,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.Mode != backupasset.PublicationVersionedFullCopy || result.Summary.State != backupasset.RsyncVersioningRollbackPrepared ||
		result.Summary.ReasonCode != backupasset.RsyncVersioningReasonRollbackPrepared || transitioner.calls != 2 || transitioner.enabled {
		t.Fatalf("rollback preparation=%+v calls=%d enabled=%t", result, transitioner.calls, transitioner.enabled)
	}
	var prepared model.Task
	if err := db.First(&prepared, activated.ID).Error; err != nil {
		t.Fatal(err)
	}
	preparedRevision, err := managedRsyncTaskRevision(prepared)
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.TaskRevision != strconv.FormatUint(preparedRevision, 10) {
		t.Fatalf("rollback response task revision=%q, want persisted %d", result.Summary.TaskRevision, preparedRevision)
	}
	if prepared.Enabled || prepared.SkipNext || prepared.NextRunAt != nil || prepared.RsyncTarget != legacyTarget {
		t.Fatalf("rollback-prepared Task=%+v", prepared)
	}
}

func TestRsyncVersioningSummaryRedactsRootsAndFailsClosedForUnknownMode(t *testing.T) {
	db := newRepositoryTestDB(t)
	root := t.TempDir()
	legacyTarget := filepath.Join(root, "legacy")
	source := filepath.Join(root, "source")
	for _, path := range []string{legacyTarget, source} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"rsync_source": source,
		"enabled":      false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	service.admission = &rsyncVersioningTransitioner{}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var legacyTask model.Task
	if err := db.First(&legacyTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	revision, err := managedRsyncTaskRevision(legacyTask)
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: legacyTask.ID, ExpectedTaskRevision: revision, RequestedMode: backupasset.PublicationVersionedHardlink,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
		TaskID: legacyTask.ID, ExpectedTaskRevision: revision, PreflightID: preflight.PreflightID,
		MigrationChoice: backupasset.RsyncVersioningFirstNewPoint,
	}); err != nil {
		t.Fatal(err)
	}

	summarizer, ok := any(service).(interface {
		RsyncVersioningSummary(context.Context, uint) (backupasset.RsyncVersioningSummary, error)
	})
	if !ok {
		t.Fatal("repository service does not expose a safe Rsync versioning summary")
	}
	summary, err := summarizer.RsyncVersioningSummary(context.Background(), taskEntity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Mode != backupasset.PublicationVersionedHardlink || summary.State != backupasset.RsyncVersioningReady ||
		!summary.SeedFullCopyRequired || summary.ReasonCode != backupasset.RsyncVersioningReasonReady {
		t.Fatalf("managed Rsync summary=%+v", summary)
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	for _, unsafe := range []string{root, legacyTarget, source, "repository.json", "marker", "locator", "digest"} {
		if strings.Contains(string(encoded), unsafe) {
			t.Fatalf("safe summary leaked %q: %s", unsafe, encoded)
		}
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", taskEntity.ID).Update("publication_mode", "unknown_mode").Error; err != nil {
		t.Fatal(err)
	}
	summary, err = summarizer.RsyncVersioningSummary(context.Background(), taskEntity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if summary.State != backupasset.RsyncVersioningBlocked || summary.ReasonCode != backupasset.RsyncVersioningReasonUnsupported {
		t.Fatalf("unknown persisted mode summary=%+v", summary)
	}
}

type rsyncVersioningTransitioner struct {
	calls         int
	enabled       bool
	beforePersist func() error
}

type rsyncVersioningManagedAdmission struct {
	*publicationAdmission
	calls int
}

func (admission *rsyncVersioningManagedAdmission) TransitionFeature(_ context.Context, enabled bool, persist func() error) error {
	admission.calls++
	if err := persist(); err != nil {
		return err
	}
	admission.mu.Lock()
	if enabled {
		admission.mode = publication.AdmissionManaged
	} else {
		admission.mode = publication.AdmissionRollbackSafe
	}
	admission.generation++
	admission.mu.Unlock()
	return nil
}

func (admission *rsyncVersioningManagedAdmission) DrainManaged(_ context.Context, persist func() error) error {
	admission.calls++
	return persist()
}

func (*rsyncVersioningManagedAdmission) PrepareApplicationDowngrade(context.Context, func() error) error {
	return errors.New("test admission does not prepare application downgrade")
}

func (*rsyncVersioningManagedAdmission) PrepareSchemaDown(context.Context, func() error) error {
	return errors.New("test admission does not prepare schema down")
}

func (*rsyncVersioningTransitioner) Acquire(context.Context, publication.ResticOperation) (publication.AdmissionToken, error) {
	return nil, errors.New("test transitioner does not issue operation tokens")
}

func (transitioner *rsyncVersioningTransitioner) TransitionFeature(_ context.Context, enabled bool, persist func() error) error {
	transitioner.calls++
	transitioner.enabled = enabled
	if transitioner.beforePersist != nil {
		if err := transitioner.beforePersist(); err != nil {
			return err
		}
	}
	return persist()
}

func (transitioner *rsyncVersioningTransitioner) DrainManaged(_ context.Context, persist func() error) error {
	transitioner.calls++
	transitioner.enabled = true
	if transitioner.beforePersist != nil {
		if err := transitioner.beforePersist(); err != nil {
			return err
		}
	}
	return persist()
}

func (*rsyncVersioningTransitioner) PrepareApplicationDowngrade(context.Context, func() error) error {
	return errors.New("test transitioner does not prepare application downgrade")
}

func (*rsyncVersioningTransitioner) PrepareSchemaDown(context.Context, func() error) error {
	return errors.New("test transitioner does not prepare schema down")
}

type rsyncVersioningInvariantSnapshot struct {
	Task          model.Task
	Revision      uint64
	Repository    model.BackupRepository
	Link          model.TaskRepositoryLink
	Binding       model.RepositoryAccessBinding
	StoredBinding storedBindingDocument
	PointCount    int64
	MutableHead   model.RecoveryPoint
	RunCount      int64
}

func captureRsyncVersioningInvariantSnapshot(t *testing.T, db *gorm.DB, taskID uint) rsyncVersioningInvariantSnapshot {
	t.Helper()
	var snap rsyncVersioningInvariantSnapshot
	if err := db.First(&snap.Task, taskID).Error; err != nil {
		t.Fatalf("load task %d: %v", taskID, err)
	}
	rev, err := managedRsyncTaskRevision(snap.Task)
	if err != nil {
		t.Fatalf("compute task revision: %v", err)
	}
	snap.Revision = rev
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", taskID).First(&snap.Link).Error; err != nil {
		t.Fatalf("load active link: %v", err)
	}
	if err := db.First(&snap.Repository, "id = ?", snap.Link.RepositoryID).Error; err != nil {
		t.Fatalf("load repository: %v", err)
	}
	if err := db.Where("repository_id = ? AND status = ?", snap.Repository.ID, bindingStatusActive).First(&snap.Binding).Error; err != nil {
		t.Fatalf("load active binding: %v", err)
	}
	stored, err := decodeStoredBindingDocument(snap.Binding.EncryptedConfig)
	if err != nil {
		t.Fatalf("decode stored binding document: %v", err)
	}
	snap.StoredBinding = stored
	if err := db.Model(&model.RecoveryPoint{}).Where("repository_id = ?", snap.Repository.ID).Count(&snap.PointCount).Error; err != nil {
		t.Fatalf("count recovery points: %v", err)
	}
	if err := db.Where("repository_id = ? AND semantics = ?", snap.Repository.ID, string(backupasset.PointMutableHead)).First(&snap.MutableHead).Error; err != nil {
		t.Fatalf("load mutable_head recovery point: %v", err)
	}
	if err := db.Model(&model.TaskRun{}).Where("task_id = ?", taskID).Count(&snap.RunCount).Error; err != nil {
		t.Fatalf("count task runs: %v", err)
	}
	return snap
}

func assertRsyncVersioningInvariantsUnchanged(t *testing.T, db *gorm.DB, service *Service, before rsyncVersioningInvariantSnapshot, legacyTarget string) {
	t.Helper()
	after := captureRsyncVersioningInvariantSnapshot(t, db, before.Task.ID)

	beforeIdentity, afterIdentity := "", ""
	if before.Repository.RepositoryIdentity != nil {
		beforeIdentity = *before.Repository.RepositoryIdentity
	}
	if after.Repository.RepositoryIdentity != nil {
		afterIdentity = *after.Repository.RepositoryIdentity
	}

	// 1. Persistent bindings (BackupRepository, TaskRepositoryLink, RepositoryAccessBinding)
	if after.Repository.VersionMode != string(backupasset.VersionMutableHead) ||
		after.Repository.ImmutabilityLevel != string(backupasset.ImmutabilityMutable) ||
		afterIdentity != beforeIdentity ||
		after.Repository.CapabilityRevision != before.Repository.CapabilityRevision {
		t.Fatalf("repository mutated: before=%+v after=%+v", before.Repository, after.Repository)
	}
	if after.Link.ID != before.Link.ID ||
		after.Link.PublicationMode != string(backupasset.PublicationLegacyMutable) ||
		after.Link.EncryptedLegacyLocator != legacyTarget ||
		after.Link.UnlinkedAt != nil {
		t.Fatalf("task repository link mutated: before=%+v after=%+v", before.Link, after.Link)
	}
	if after.Binding.ID != before.Binding.ID ||
		after.Binding.BindingKind != "task_derived_v1" ||
		after.Binding.EncryptedConfig != before.Binding.EncryptedConfig ||
		after.StoredBinding.V1 == nil ||
		after.StoredBinding.ManagedRsyncV2 != nil ||
		after.StoredBinding.V1.Version != bindingDocumentVersion ||
		after.StoredBinding.V1.Locator != legacyTarget {
		t.Fatalf("repository access binding mutated: before=%+v after=%+v stored=%+v", before.Binding, after.Binding, after.StoredBinding)
	}

	// 2. Task pause state & revision
	if after.Task.Enabled != before.Task.Enabled || after.Task.SkipNext != before.Task.SkipNext ||
		after.Task.RsyncTarget != legacyTarget ||
		after.Task.ExecutorConfig != "" ||
		after.Revision != before.Revision {
		t.Fatalf("task pause state or revision mutated: before=%+v (rev=%d) after=%+v (rev=%d)", before.Task, before.Revision, after.Task, after.Revision)
	}

	// 3. Recovery points & migration TaskRuns
	if after.PointCount != 1 || after.MutableHead.ID != before.MutableHead.ID ||
		after.MutableHead.State != string(backupasset.RecoveryPointObserved) ||
		after.RunCount != 0 {
		t.Fatalf("recovery points or migration runs mutated: points=%d mutableHead=%+v runs=%d", after.PointCount, after.MutableHead, after.RunCount)
	}
	var versionedPoints int64
	if err := db.Model(&model.RecoveryPoint{}).Where("repository_id = ? AND semantics IN ?", before.Repository.ID, []string{
		string(backupasset.PointXirangManifest),
		string(backupasset.PointImportedBaseline),
	}).Count(&versionedPoints).Error; err != nil {
		t.Fatal(err)
	}
	if versionedPoints != 0 {
		t.Fatalf("unexpected versioned recovery points created: %d", versionedPoints)
	}

	// 4. Summary projection remains legacy_mutable
	summary, err := service.RsyncVersioningSummary(context.Background(), before.Task.ID)
	if err != nil {
		t.Fatalf("RsyncVersioningSummary after rejected activation: %v", err)
	}
	if summary.Mode != backupasset.PublicationLegacyMutable ||
		summary.State != backupasset.RsyncVersioningLegacy ||
		summary.ReasonCode != backupasset.RsyncVersioningReasonLegacy ||
		summary.TaskRevision != strconv.FormatUint(before.Revision, 10) {
		t.Fatalf("summary after rejected activation=%+v", summary)
	}
}

func TestRsyncVersioningPreflightCreatesManagedRootThenMovedRootOrMissingControlDirActivationFailsClosedWithoutDiskOrDBSideEffects(t *testing.T) {
	db := newRepositoryTestDB(t)
	for _, choice := range []backupasset.RsyncVersioningMigrationChoice{
		backupasset.RsyncVersioningFirstNewPoint,
		backupasset.RsyncVersioningImportedBaseline,
	} {
		t.Run(string(choice), func(t *testing.T) {
			for _, scenario := range []string{"moved_managed_root", "missing_staging_dir", "missing_points_dir", "replaced_empty_root", "tampered_repository_marker"} {
				t.Run(scenario, func(t *testing.T) {
					root := t.TempDir()
					legacyTarget := filepath.Join(root, "legacy")
					source := filepath.Join(root, "source")
					managedRoot := legacyTarget + ".xirang-rsync-v1"
					movedRoot := filepath.Join(root, "moved-managed-root")
					for _, dir := range []string{legacyTarget, source} {
						if err := os.Mkdir(dir, 0o700); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.WriteFile(filepath.Join(legacyTarget, "baseline.txt"), []byte("legacy-data\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(source, "source.txt"), []byte("source-data\n"), 0o600); err != nil {
						t.Fatal(err)
					}

					taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
					if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
						t.Fatal(err)
					}
					nextRun := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
					if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
						"rsync_source": source,
						"enabled":      false,
						"skip_next":    true,
						"next_run_at":  nextRun,
					}).Error; err != nil {
						t.Fatal(err)
					}

					now := time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)
					foundation := backupasset.NewFoundationService(completeRepositoryFoundationSettings(true))
					keyring := backupasset.NewKeyring(db, func() time.Time { return now })
					registry := provider.NewRegistry()
					strategy := &rsyncPublicationStrategyStub{
						prepare: func(_ context.Context, _ provider.PublicationPrepareRequest) (provider.PreparedPublication, error) {
							t.Fatal("publication strategy prepare must not be invoked when managed root drifted")
							return provider.PreparedPublication{}, nil
						},
					}
					if err := registry.Register(backupasset.ProviderRsync, provider.Registration{
						Prober:              scopedObservationProber(backupasset.ProviderRsync),
						PublicationStrategy: strategy,
					}); err != nil {
						t.Fatal(err)
					}
					history, err := NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: db})
					if err != nil {
						t.Fatal(err)
					}
					admission := &rsyncVersioningManagedAdmission{publicationAdmission: &publicationAdmission{
						mode: publication.AdmissionPristineLegacy, generation: 1,
					}}
					lease, err := backupasset.NewLeaseService(db, func() time.Time { return now }, backupasset.LeaseConfig{
						Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: 168 * time.Hour,
					})
					if err != nil {
						t.Fatal(err)
					}
					publisher, err := NewPublicationService(PublicationDependencies{
						DB: db, Foundation: foundation, Registry: registry, Keyring: keyring, Lease: lease,
						Admission: admission, Metrics: publication.NoopMetrics{}, History: history, Now: func() time.Time { return now },
					})
					if err != nil {
						t.Fatal(err)
					}
					service, err := NewService(Dependencies{
						DB: db, Foundation: foundation, Registry: registry, Keyring: keyring, Now: func() time.Time { return now },
						Admission: admission, History: history, Metrics: publication.NoopMetrics{},
					})
					if err != nil {
						t.Fatal(err)
					}
					service.publication = publisher
					if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
						t.Fatal(err)
					}

					if _, err := os.Lstat(managedRoot); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("managedRoot existed before first preflight: %v", err)
					}

					before := captureRsyncVersioningInvariantSnapshot(t, db, taskEntity.ID)
					reqCtx := RequestContext{
						Actor:         backupasset.AuditActor{UserID: 7, Username: "operator", Role: "operator"},
						CorrelationID: "rsync-round-nine-" + scenario,
					}
					preflight, err := service.CreateRsyncVersioningPreflightForRequest(context.Background(), backupasset.RsyncVersioningPreflightRequest{
						TaskID:               before.Task.ID,
						ExpectedTaskRevision: before.Revision,
						RequestedMode:        backupasset.PublicationVersionedHardlink,
					}, reqCtx)
					if err != nil {
						t.Fatalf("first valid preflight failed: %v", err)
					}

					// Verify first valid preflight created dedicated managed root and control layout.
					firstRootStat, err := os.Lstat(managedRoot)
					if err != nil || !firstRootStat.IsDir() {
						t.Fatalf("first valid preflight did not create managedRoot %s: %v", managedRoot, err)
					}
					firstSys, ok := firstRootStat.Sys().(*syscall.Stat_t)
					if !ok {
						t.Fatal("missing syscall.Stat_t for managedRoot")
					}
					for _, child := range []string{"repository.json", "staging", "points"} {
						if _, err := os.Lstat(filepath.Join(managedRoot, child)); err != nil {
							t.Fatalf("first valid preflight did not create %s: %v", child, err)
						}
					}

					// Verify repeated valid preflight reuses the existing managed root inode.
					secondPreflight, err := service.CreateRsyncVersioningPreflightForRequest(context.Background(), backupasset.RsyncVersioningPreflightRequest{
						TaskID:               before.Task.ID,
						ExpectedTaskRevision: before.Revision,
						RequestedMode:        backupasset.PublicationVersionedHardlink,
					}, reqCtx)
					if err != nil {
						t.Fatalf("second valid preflight failed: %v", err)
					}
					secondRootStat, err := os.Lstat(managedRoot)
					if err != nil {
						t.Fatal(err)
					}
					if secondRootStat.Sys().(*syscall.Stat_t).Ino != firstSys.Ino {
						t.Fatalf("second preflight replaced managedRoot inode: first=%d second=%d", firstSys.Ino, secondRootStat.Sys().(*syscall.Stat_t).Ino)
					}

					switch scenario {
					case "moved_managed_root":
						if err := os.Rename(managedRoot, movedRoot); err != nil {
							t.Fatal(err)
						}
					case "missing_staging_dir":
						if err := os.Remove(filepath.Join(managedRoot, "staging")); err != nil {
							t.Fatal(err)
						}
					case "missing_points_dir":
						if err := os.Remove(filepath.Join(managedRoot, "points")); err != nil {
							t.Fatal(err)
						}
					case "replaced_empty_root":
						if err := os.Rename(managedRoot, movedRoot); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(managedRoot, 0o700); err != nil {
							t.Fatal(err)
						}
					case "tampered_repository_marker":
						if err := os.WriteFile(filepath.Join(managedRoot, "repository.json"), []byte(`{"layout_version":1,"tampered":true}`), 0o600); err != nil {
							t.Fatal(err)
						}
					}

					_, activateErr := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
						TaskID:               before.Task.ID,
						ExpectedTaskRevision: before.Revision,
						PreflightID:          secondPreflight.PreflightID,
						MigrationChoice:      choice,
					}, reqCtx)
					if !errors.Is(activateErr, backupasset.ErrConflict) {
						t.Fatalf("ActivateRsyncVersioningForRequest error=%v, want %v", activateErr, backupasset.ErrConflict)
					}
					for _, anotherTicket := range []string{preflight.PreflightID} {
						_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
							TaskID:               before.Task.ID,
							ExpectedTaskRevision: before.Revision,
							PreflightID:          anotherTicket,
							MigrationChoice:      choice,
						}, reqCtx)
						if !errors.Is(err, backupasset.ErrConflict) {
							t.Fatalf("ActivateRsyncVersioningForRequest with earlier ticket error=%v, want %v", err, backupasset.ErrConflict)
						}
					}

					// Verify disk state had zero recreation side effects.
					switch scenario {
					case "moved_managed_root":
						if _, err := os.Lstat(managedRoot); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("Activate recreated moved managedRoot at %s: err=%v", managedRoot, err)
						}
						movedStat, err := os.Lstat(movedRoot)
						if err != nil {
							t.Fatalf("movedRoot missing: %v", err)
						}
						if movedStat.Sys().(*syscall.Stat_t).Ino != firstSys.Ino {
							t.Fatalf("movedRoot inode changed: got %d want %d", movedStat.Sys().(*syscall.Stat_t).Ino, firstSys.Ino)
						}
					case "missing_staging_dir":
						if _, err := os.Lstat(filepath.Join(managedRoot, "staging")); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("Activate recreated missing staging dir: err=%v", err)
						}
					case "missing_points_dir":
						if _, err := os.Lstat(filepath.Join(managedRoot, "points")); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("Activate recreated missing points dir: err=%v", err)
						}
					case "replaced_empty_root":
						entries, err := os.ReadDir(managedRoot)
						if err != nil {
							t.Fatal(err)
						}
						if len(entries) != 0 {
							t.Fatalf("Activate created files inside replaced empty root: %+v", entries)
						}
					case "tampered_repository_marker":
						markerBytes, err := os.ReadFile(filepath.Join(managedRoot, "repository.json"))
						if err != nil || string(markerBytes) != `{"layout_version":1,"tampered":true}` {
							t.Fatalf("Activate overwrote tampered repository.json: err=%v bytes=%q", err, string(markerBytes))
						}
					}
					legacyBytes, err := os.ReadFile(filepath.Join(legacyTarget, "baseline.txt"))
					if err != nil || string(legacyBytes) != "legacy-data\n" {
						t.Fatalf("legacy target mutated: err=%v bytes=%q", err, string(legacyBytes))
					}

					assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
				})
			}
		})
	}
}

func TestRsyncVersioningActivationRequiresTaskRevisionPreflightAndFence(t *testing.T) {
	db := newRepositoryTestDB(t)
	root := t.TempDir()
	legacyTarget := filepath.Join(root, "legacy")
	source := filepath.Join(root, "source")
	managedRoot := legacyTarget + ".xirang-rsync-v1"
	for _, dir := range []string{legacyTarget, source} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(legacyTarget, "legacy.txt"), []byte("legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "source.txt"), []byte("source\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"rsync_source": source,
		"enabled":      false,
		"skip_next":    true,
	}).Error; err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 4, 7, 30, 0, 0, time.UTC)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.now = func() time.Time { return now }
	service.keyring = backupasset.NewKeyring(db, nil)
	transitioner := &rsyncVersioningTransitioner{}
	service.admission = transitioner
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}

	before := captureRsyncVersioningInvariantSnapshot(t, db, taskEntity.ID)
	reqCtx := RequestContext{
		Actor:         backupasset.AuditActor{UserID: 7, Username: "operator", Role: "operator"},
		CorrelationID: "rsync-activation-gates",
	}

	issuePreflight := func(t *testing.T) backupasset.RsyncVersioningPreflightResult {
		t.Helper()
		snap := captureRsyncVersioningInvariantSnapshot(t, db, taskEntity.ID)
		preflight, err := service.CreateRsyncVersioningPreflightForRequest(context.Background(), backupasset.RsyncVersioningPreflightRequest{
			TaskID:               snap.Task.ID,
			ExpectedTaskRevision: snap.Revision,
			RequestedMode:        backupasset.PublicationVersionedFullCopy,
		}, reqCtx)
		if err != nil {
			t.Fatalf("CreateRsyncVersioningPreflightForRequest: %v", err)
		}
		return preflight
	}

	t.Run("request_revision_mismatch", func(t *testing.T) {
		preflight := issuePreflight(t)
		_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID:               before.Task.ID,
			ExpectedTaskRevision: before.Revision + 1,
			PreflightID:          preflight.PreflightID,
			MigrationChoice:      backupasset.RsyncVersioningFirstNewPoint,
		}, reqCtx)
		if !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("request revision mismatch error=%v, want %v", err, backupasset.ErrConflict)
		}
		assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
	})

	t.Run("invalid_preflight_id", func(t *testing.T) {
		_ = issuePreflight(t)
		_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID:               before.Task.ID,
			ExpectedTaskRevision: before.Revision,
			PreflightID:          "not-an-opaque-id",
			MigrationChoice:      backupasset.RsyncVersioningFirstNewPoint,
		}, reqCtx)
		if !errors.Is(err, backupasset.ErrInvalidState) {
			t.Fatalf("invalid preflight id error=%v, want %v", err, backupasset.ErrInvalidState)
		}
		assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
	})

	t.Run("unknown_preflight_id", func(t *testing.T) {
		_ = issuePreflight(t)
		_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID:               before.Task.ID,
			ExpectedTaskRevision: before.Revision,
			PreflightID:          strings.Repeat("f", 32),
			MigrationChoice:      backupasset.RsyncVersioningFirstNewPoint,
		}, reqCtx)
		if !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("unknown preflight id error=%v, want %v", err, backupasset.ErrConflict)
		}
		assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
	})

	t.Run("expired_preflight_ticket", func(t *testing.T) {
		preflight := issuePreflight(t)
		savedNow := now
		now = now.Add(defaultRsyncVersioningPreflightTTL + time.Second)
		defer func() { now = savedNow }()
		_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID:               before.Task.ID,
			ExpectedTaskRevision: before.Revision,
			PreflightID:          preflight.PreflightID,
			MigrationChoice:      backupasset.RsyncVersioningFirstNewPoint,
		}, reqCtx)
		if !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("expired preflight error=%v, want %v", err, backupasset.ErrConflict)
		}
		assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
	})

	t.Run("preflight_fence_digest_drift", func(t *testing.T) {
		preflight := issuePreflight(t)
		transitioner.beforePersist = func() error {
			service.preflights.mu.Lock()
			record := service.preflights.records[preflight.PreflightID]
			record.evidence.Digest = "not-a-digest"
			service.preflights.records[preflight.PreflightID] = record
			service.preflights.mu.Unlock()
			return nil
		}
		defer func() { transitioner.beforePersist = nil }()
		_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID:               before.Task.ID,
			ExpectedTaskRevision: before.Revision,
			PreflightID:          preflight.PreflightID,
			MigrationChoice:      backupasset.RsyncVersioningFirstNewPoint,
		}, reqCtx)
		if !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("preflight fence digest drift error=%v, want %v", err, backupasset.ErrConflict)
		}
		assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
	})

	t.Run("preflight_marker_identity_drift_in_flight", func(t *testing.T) {
		preflight := issuePreflight(t)
		transitioner.beforePersist = func() error {
			service.preflights.mu.Lock()
			record := service.preflights.records[preflight.PreflightID]
			record.evidence.RepositoryMarkerDigest = strings.Repeat("e", 64)
			service.preflights.records[preflight.PreflightID] = record
			service.preflights.mu.Unlock()
			return nil
		}
		defer func() { transitioner.beforePersist = nil }()
		_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID:               before.Task.ID,
			ExpectedTaskRevision: before.Revision,
			PreflightID:          preflight.PreflightID,
			MigrationChoice:      backupasset.RsyncVersioningFirstNewPoint,
		}, reqCtx)
		if !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("preflight marker identity drift error=%v, want %v", err, backupasset.ErrConflict)
		}
		assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
	})

	t.Run("persisted_task_revision_advanced_after_preflight", func(t *testing.T) {
		preflight := issuePreflight(t)
		bumpedTime := before.Task.UpdatedAt.Add(2 * time.Second).UTC()
		if err := db.Model(&model.Task{}).Where("id = ?", before.Task.ID).UpdateColumn("updated_at", bumpedTime).Error; err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = db.Model(&model.Task{}).Where("id = ?", before.Task.ID).UpdateColumn("updated_at", before.Task.UpdatedAt).Error
		}()
		_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID:               before.Task.ID,
			ExpectedTaskRevision: before.Revision,
			PreflightID:          preflight.PreflightID,
			MigrationChoice:      backupasset.RsyncVersioningFirstNewPoint,
		}, reqCtx)
		if !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("persisted task revision drift error=%v, want %v", err, backupasset.ErrConflict)
		}
		if err := db.Model(&model.Task{}).Where("id = ?", before.Task.ID).UpdateColumn("updated_at", before.Task.UpdatedAt).Error; err != nil {
			t.Fatal(err)
		}
		assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
	})

	t.Run("active_task_run", func(t *testing.T) {
		preflight := issuePreflight(t)
		activeRun := model.TaskRun{
			TaskID:         before.Task.ID,
			NodeIDSnapshot: before.Task.NodeID,
			TriggerType:    "manual",
			Status:         model.TaskRunStatusRunning,
			StartedAt:      &now,
		}
		if err := db.Create(&activeRun).Error; err != nil {
			t.Fatal(err)
		}
		_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID:               before.Task.ID,
			ExpectedTaskRevision: before.Revision,
			PreflightID:          preflight.PreflightID,
			MigrationChoice:      backupasset.RsyncVersioningFirstNewPoint,
		}, reqCtx)
		if !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("active task run error=%v, want %v", err, backupasset.ErrConflict)
		}
		if err := db.Delete(&model.TaskRun{}, activeRun.ID).Error; err != nil {
			t.Fatal(err)
		}
		assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
	})

	t.Run("persisted_link_publication_mode_drift", func(t *testing.T) {
		preflight := issuePreflight(t)
		if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", before.Link.ID).UpdateColumn("publication_mode", string(backupasset.PublicationVersionedFullCopy)).Error; err != nil {
			t.Fatal(err)
		}
		_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID:               before.Task.ID,
			ExpectedTaskRevision: before.Revision,
			PreflightID:          preflight.PreflightID,
			MigrationChoice:      backupasset.RsyncVersioningFirstNewPoint,
		}, reqCtx)
		if !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("persisted link publication_mode drift error=%v, want %v", err, backupasset.ErrConflict)
		}
		if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", before.Link.ID).UpdateColumn("publication_mode", before.Link.PublicationMode).Error; err != nil {
			t.Fatal(err)
		}
		assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
	})

	t.Run("persisted_repository_version_mode_drift", func(t *testing.T) {
		preflight := issuePreflight(t)
		if err := db.Model(&model.BackupRepository{}).Where("id = ?", before.Repository.ID).UpdateColumn("version_mode", string(backupasset.VersionFullCopyTree)).Error; err != nil {
			t.Fatal(err)
		}
		_, err := service.ActivateRsyncVersioningForRequest(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID:               before.Task.ID,
			ExpectedTaskRevision: before.Revision,
			PreflightID:          preflight.PreflightID,
			MigrationChoice:      backupasset.RsyncVersioningFirstNewPoint,
		}, reqCtx)
		if !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("persisted repository version_mode drift error=%v, want %v", err, backupasset.ErrConflict)
		}
		if err := db.Model(&model.BackupRepository{}).Where("id = ?", before.Repository.ID).UpdateColumn("version_mode", before.Repository.VersionMode).Error; err != nil {
			t.Fatal(err)
		}
		assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
	})

	if _, err := os.Lstat(managedRoot); err != nil {
		t.Fatalf("managedRoot should remain valid for subsequent clean preflight: %v", err)
	}
}

func TestCreateRsyncVersioningPreflightValidatesPathSeparationBeforeBootstrapWithoutDiskOrDBSideEffects(t *testing.T) {
	modes := []backupasset.TaskPublicationMode{
		backupasset.PublicationVersionedFullCopy,
		backupasset.PublicationVersionedHardlink,
	}

	setupNormalConnectedRsyncTask := func(t *testing.T, legacyTarget, configuredSource string) (*gorm.DB, *Service, model.Task, rsyncVersioningInvariantSnapshot) {
		t.Helper()
		db := newRepositoryTestDB(t)
		now := time.Date(2026, 11, 4, 14, 0, 0, 0, time.UTC)

		nodeRepo := gormrepo.NewNodeRepository(db)
		localNode := model.Node{Name: "local-node-" + strconv.FormatInt(time.Now().UnixNano(), 10), Host: "", Port: 22, Username: "root"}
		if err := nodeRepo.Create(context.Background(), &localNode); err != nil {
			t.Fatalf("create local node: %v", err)
		}

		taskAPI := taskservice.NewTaskApiService(
			gormrepo.NewTaskRepository(db),
			nodeRepo,
			gormrepo.NewPolicyRepository(db),
			nil,
		)
		createdTask, err := taskAPI.CreateTask(context.Background(), taskservice.CreateTaskInput{
			Name:         "normal-rsync-task-" + strconv.FormatInt(time.Now().UnixNano(), 10),
			NodeID:       localNode.ID,
			ExecutorType: "rsync",
			RsyncSource:  configuredSource,
			RsyncTarget:  legacyTarget,
		})
		if err != nil {
			t.Fatalf("CreateTask via normal task entrypoint failed: %v", err)
		}

		service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
		service.now = func() time.Time { return now }
		service.keyring = backupasset.NewKeyring(db, func() time.Time { return now })
		service.admission = &rsyncVersioningTransitioner{}
		if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: createdTask.ID}, RequestContext{}); err != nil {
			t.Fatalf("Connect failed: %v", err)
		}
		if err := db.Model(&model.Task{}).Where("id = ?", createdTask.ID).Update("enabled", false).Error; err != nil {
			t.Fatal(err)
		}

		var persistedTask model.Task
		if err := db.First(&persistedTask, createdTask.ID).Error; err != nil {
			t.Fatal(err)
		}
		before := captureRsyncVersioningInvariantSnapshot(t, db, persistedTask.ID)
		return db, service, persistedTask, before
	}

	for _, mode := range modes {
		t.Run("moved_overlapping_source_"+string(mode), func(t *testing.T) {
			caseDir := filepath.Join(t.TempDir(), "case")
			legacyTarget := filepath.Join(caseDir, "legacy")
			configuredSource := legacyTarget + ".xirang-rsync-v1"
			movedSource := filepath.Join(caseDir, "moved-source")
			for _, dir := range []string{legacyTarget, configuredSource} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(legacyTarget, "legacy.txt"), []byte("legacy-bytes\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(configuredSource, "source.txt"), []byte("source-bytes\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			db, service, taskEntity, before := setupNormalConnectedRsyncTask(t, legacyTarget, configuredSource)
			sourceBeforeMoveStat, err := os.Lstat(configuredSource)
			if err != nil {
				t.Fatal(err)
			}
			sourceBeforeInode := sourceBeforeMoveStat.Sys().(*syscall.Stat_t).Ino

			if err := os.Rename(configuredSource, movedSource); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(configuredSource); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("configuredSource still exists after move: %v", err)
			}

			result, err := service.CreateRsyncVersioningPreflightForRequest(context.Background(), backupasset.RsyncVersioningPreflightRequest{
				TaskID:               taskEntity.ID,
				ExpectedTaskRevision: before.Revision,
				RequestedMode:        mode,
			}, RequestContext{
				Actor:         backupasset.AuditActor{UserID: 7, Username: "operator", Role: "operator"},
				CorrelationID: "rsync-first-preflight-moved-overlap-" + string(mode),
			})
			if !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("CreateRsyncVersioningPreflightForRequest error=%v, want %v (result=%+v)", err, backupasset.ErrConflict, result)
			}
			var reason *backupasset.RsyncVersioningPreflightError
			if !errors.As(err, &reason) || string(reason.Code) != "filesystem_preflight_failed" {
				t.Fatalf("moved source reason=%+v, err=%v", reason, err)
			}
			if result.PreflightID != "" {
				t.Fatalf("unexpected preflight ID issued on conflict: %q", result.PreflightID)
			}
			service.preflights.mu.Lock()
			ticketCount := len(service.preflights.records)
			service.preflights.mu.Unlock()
			if ticketCount != 0 {
				t.Fatalf("usable preflight tickets in store=%d, want 0", ticketCount)
			}

			if _, err := os.Lstat(configuredSource); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("first preflight recreated moved source path %s: err=%v", configuredSource, err)
			}
			for _, control := range []string{"repository.json", "staging", "points"} {
				if _, err := os.Lstat(filepath.Join(configuredSource, control)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("first preflight wrote control entry %s at original source path: err=%v", control, err)
				}
			}

			movedStat, err := os.Lstat(movedSource)
			if err != nil {
				t.Fatalf("movedSource missing after preflight: %v", err)
			}
			if movedStat.Sys().(*syscall.Stat_t).Ino != sourceBeforeInode {
				t.Fatalf("movedSource inode drifted: got %d want %d", movedStat.Sys().(*syscall.Stat_t).Ino, sourceBeforeInode)
			}
			legacyBytes, err := os.ReadFile(filepath.Join(legacyTarget, "legacy.txt"))
			if err != nil || string(legacyBytes) != "legacy-bytes\n" {
				t.Fatalf("legacy target mutated: err=%v bytes=%q", err, string(legacyBytes))
			}
			assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
		})

		t.Run("moved_descendant_source_"+string(mode), func(t *testing.T) {
			caseDir := filepath.Join(t.TempDir(), "case")
			legacyTarget := filepath.Join(caseDir, "legacy")
			managedRoot := legacyTarget + ".xirang-rsync-v1"
			configuredSource := filepath.Join(managedRoot, "sub")
			movedRoot := filepath.Join(caseDir, "moved-root")
			for _, dir := range []string{legacyTarget, configuredSource} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(legacyTarget, "legacy.txt"), []byte("legacy-bytes\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			db, service, taskEntity, before := setupNormalConnectedRsyncTask(t, legacyTarget, configuredSource)
			if err := os.Rename(managedRoot, movedRoot); err != nil {
				t.Fatal(err)
			}

			_, err := service.CreateRsyncVersioningPreflightForRequest(context.Background(), backupasset.RsyncVersioningPreflightRequest{
				TaskID:               taskEntity.ID,
				ExpectedTaskRevision: before.Revision,
				RequestedMode:        mode,
			}, RequestContext{
				Actor:         backupasset.AuditActor{UserID: 7, Username: "operator", Role: "operator"},
				CorrelationID: "rsync-first-preflight-descendant-" + string(mode),
			})
			if !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("CreateRsyncVersioningPreflightForRequest error=%v, want %v", err, backupasset.ErrConflict)
			}
			if _, err := os.Lstat(managedRoot); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("first preflight recreated managedRoot %s: err=%v", managedRoot, err)
			}
			assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
		})

		t.Run("missing_separate_source_"+string(mode), func(t *testing.T) {
			root := t.TempDir()
			legacyTarget := filepath.Join(root, "legacy")
			source := filepath.Join(root, "source")
			for _, dir := range []string{legacyTarget, source} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			_, service, task, _ := setupNormalConnectedRsyncTask(t, legacyTarget, source)
			if err := os.Remove(source); err != nil {
				t.Fatal(err)
			}
			revision, err := managedRsyncTaskRevision(task)
			if err != nil {
				t.Fatal(err)
			}
			_, err = service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{TaskID: task.ID, ExpectedTaskRevision: revision, RequestedMode: mode})
			var reason *backupasset.RsyncVersioningPreflightError
			if !errors.Is(err, backupasset.ErrConflict) || !errors.As(err, &reason) || string(reason.Code) != "filesystem_preflight_failed" {
				t.Fatalf("missing source error=%v, reason=%+v", err, reason)
			}
			if _, err := os.Lstat(legacyTarget + ".xirang-rsync-v1"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing source created managed root: %v", err)
			}
		})

		t.Run("missing_legacy_target_"+string(mode), func(t *testing.T) {
			root := t.TempDir()
			legacyTarget := filepath.Join(root, "legacy")
			source := filepath.Join(root, "source")
			for _, dir := range []string{legacyTarget, source} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			_, service, task, _ := setupNormalConnectedRsyncTask(t, legacyTarget, source)
			if err := os.Remove(legacyTarget); err != nil {
				t.Fatal(err)
			}
			revision, err := managedRsyncTaskRevision(task)
			if err != nil {
				t.Fatal(err)
			}
			_, err = service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{TaskID: task.ID, ExpectedTaskRevision: revision, RequestedMode: mode})
			var reason *backupasset.RsyncVersioningPreflightError
			if !errors.Is(err, backupasset.ErrConflict) || !errors.As(err, &reason) || string(reason.Code) != "filesystem_preflight_failed" {
				t.Fatalf("missing target error=%v, reason=%+v", err, reason)
			}
			if _, err := os.Lstat(legacyTarget + ".xirang-rsync-v1"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing target created managed root: %v", err)
			}
		})

		t.Run("positive_control_independent_source_"+string(mode), func(t *testing.T) {
			caseDir := filepath.Join(t.TempDir(), "case")
			legacyTarget := filepath.Join(caseDir, "legacy")
			configuredSource := filepath.Join(caseDir, "source")
			managedRoot := legacyTarget + ".xirang-rsync-v1"
			for _, dir := range []string{legacyTarget, configuredSource} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(legacyTarget, "legacy.txt"), []byte("legacy-bytes\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(configuredSource, "source.txt"), []byte("source-bytes\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			db, service, taskEntity, before := setupNormalConnectedRsyncTask(t, legacyTarget, configuredSource)
			result, err := service.CreateRsyncVersioningPreflightForRequest(context.Background(), backupasset.RsyncVersioningPreflightRequest{
				TaskID:               taskEntity.ID,
				ExpectedTaskRevision: before.Revision,
				RequestedMode:        mode,
			}, RequestContext{
				Actor:         backupasset.AuditActor{UserID: 7, Username: "operator", Role: "operator"},
				CorrelationID: "rsync-first-preflight-positive-" + string(mode),
			})
			if err != nil {
				t.Fatalf("positive control first preflight failed: %v", err)
			}
			if backupasset.ValidateOpaqueID(result.PreflightID) != nil || result.Mode != mode ||
				result.State != backupasset.RsyncVersioningReady || result.ReasonCode != backupasset.RsyncVersioningReasonReady {
				t.Fatalf("positive control preflight result=%+v", result)
			}
			service.preflights.mu.Lock()
			ticketCount := len(service.preflights.records)
			service.preflights.mu.Unlock()
			if ticketCount != 1 {
				t.Fatalf("usable preflight tickets in store=%d, want 1", ticketCount)
			}
			for _, control := range []string{"repository.json", "staging", "points"} {
				if _, err := os.Lstat(filepath.Join(managedRoot, control)); err != nil {
					t.Fatalf("positive control did not create %s in %s: %v", control, managedRoot, err)
				}
			}
			assertRsyncVersioningInvariantsUnchanged(t, db, service, before, legacyTarget)
		})
	}
}

func TestCreateRsyncVersioningPreflightRequiresPausedTaskAndNoActiveRun(t *testing.T) {
	db := newRepositoryTestDB(t)
	root := t.TempDir()
	legacyTarget := filepath.Join(root, "legacy")
	source := filepath.Join(root, "source")
	for _, dir := range []string{legacyTarget, source} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("rsync_source", source).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	managedRoot := legacyTarget + ".xirang-rsync-v1"

	// 1. Enabled task must be rejected before creating managed root.
	var current model.Task
	if err := db.First(&current, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	rev, err := managedRsyncTaskRevision(current)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: current.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedFullCopy,
	}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("enabled task preflight error=%v, want conflict", err)
	}
	if _, statErr := os.Lstat(managedRoot); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("enabled task preflight created managed root: %v", statErr)
	}

	// 2. Paused task with active run (pending/running/retrying) must be rejected.
	if err := db.Model(&model.Task{}).Where("id = ?", current.ID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&current, current.ID).Error; err != nil {
		t.Fatal(err)
	}
	rev, err = managedRsyncTaskRevision(current)
	if err != nil {
		t.Fatal(err)
	}
	for _, activeStatus := range []string{model.TaskRunStatusPending, model.TaskRunStatusRunning, model.TaskRunStatusRetrying} {
		run := model.TaskRun{
			TaskID: current.ID, NodeIDSnapshot: current.NodeID, TriggerType: "manual", Status: activeStatus,
		}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
			TaskID: current.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedFullCopy,
		}); !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("active run (%s) preflight error=%v, want conflict", activeStatus, err)
		}
		if _, statErr := os.Lstat(managedRoot); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("active run (%s) preflight created managed root: %v", activeStatus, statErr)
		}
		if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).Update("status", model.TaskRunStatusSuccess).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 3. Paused task with only terminal runs succeeds.
	preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: current.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedFullCopy,
	})
	if err != nil || backupasset.ValidateOpaqueID(preflight.PreflightID) != nil {
		t.Fatalf("paused task with terminal run preflight err=%v result=%+v", err, preflight)
	}
}

func TestRsyncVersioningSummaryRemoteLegacyAndPreviewReadiness(t *testing.T) {
	db := newRepositoryTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	legacyTarget := filepath.Join(root, "legacy")
	source := filepath.Join(root, "source")
	for _, dir := range []string{legacyTarget, source} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)

	// 1. Remote legacy task keeps legacy_mutable/legacy/legacy with local_versioning_supported=false.
	remoteTask := seedTask(t, db, "rsync", legacyTarget, "")
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: remoteTask.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Node{}).Where("id = ?", remoteTask.NodeID).Update("auth_type", "key").Error; err != nil {
		t.Fatal(err)
	}
	remoteSummary, err := service.RsyncVersioningSummary(context.Background(), remoteTask.ID)
	if err != nil {
		t.Fatalf("remote legacy summary err=%v", err)
	}
	if remoteSummary.Mode != backupasset.PublicationLegacyMutable ||
		remoteSummary.State != backupasset.RsyncVersioningLegacy ||
		remoteSummary.ReasonCode != backupasset.RsyncVersioningReasonLegacy ||
		remoteSummary.LocalVersioningSupported || !remoteSummary.RemoteVersioningSupported {
		t.Fatalf("remote legacy summary=%+v, want remote versioning eligibility", remoteSummary)
	}
	var mutablePoint model.RecoveryPoint
	if err := db.Where("producing_task_id = ? AND semantics = ?", remoteTask.ID, backupasset.PointMutableHead).First(&mutablePoint).Error; err != nil {
		t.Fatal(err)
	}
	if remoteSummary.PreviewRecoveryPointID != mutablePoint.ID || remoteSummary.PreviewBrowseState != "indexing" {
		t.Fatalf("remote legacy initial preview summary=%+v, want point=%s indexing", remoteSummary, mutablePoint.ID)
	}
	if err := db.Create(&model.CatalogGeneration{
		ID: strings.Repeat("a", 32), RecoveryPointID: mutablePoint.ID, Generation: 1,
		State: "complete", IsActive: true, StartedAt: now,
		SourceFingerprint: mutablePoint.SourceFingerprint,
	}).Error; err != nil {
		t.Fatal(err)
	}
	remoteSummary, err = service.RsyncVersioningSummary(context.Background(), remoteTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if remoteSummary.PreviewRecoveryPointID != mutablePoint.ID || remoteSummary.PreviewBrowseState != "browsable" {
		t.Fatalf("remote legacy browsable preview summary=%+v, want point=%s browsable", remoteSummary, mutablePoint.ID)
	}
	for _, tc := range []struct {
		column, value, restore string
	}{
		{"rsync_source", "reader@example.invalid:/source", "/source"},
		{"rsync_source", "relative/source", "/source"},
		{"rsync_target", "reader@example.invalid:/target", legacyTarget},
		{"rsync_target", "relative/target", legacyTarget},
	} {
		if err := db.Model(&model.Task{}).Where("id = ?", remoteTask.ID).UpdateColumn(tc.column, tc.value).Error; err != nil {
			t.Fatal(err)
		}
		summary, err := service.RsyncVersioningSummary(context.Background(), remoteTask.ID)
		if err != nil || summary.RemoteVersioningSupported {
			t.Fatalf("remote summary accepted %s=%q: summary=%+v err=%v", tc.column, tc.value, summary, err)
		}
		if err := db.Model(&model.Task{}).Where("id = ?", remoteTask.ID).UpdateColumn(tc.column, tc.restore).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.Node{}).Where("id = ?", remoteTask.NodeID).Update("auth_type", "password").Error; err != nil {
		t.Fatal(err)
	}
	passwordSummary, err := service.RsyncVersioningSummary(context.Background(), remoteTask.ID)
	if err != nil || passwordSummary.RemoteVersioningSupported {
		t.Fatalf("password remote summary=%+v err=%v", passwordSummary, err)
	}
	if err := db.Model(&model.Node{}).Where("id = ?", remoteTask.NodeID).Update("auth_type", "key").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", remoteTask.ID).Update("rsync_target", legacyTarget+"-changed").Error; err != nil {
		t.Fatal(err)
	}
	remoteSummary, err = service.RsyncVersioningSummary(context.Background(), remoteTask.ID)
	if err != nil || remoteSummary.PreviewRecoveryPointID != "" {
		t.Fatalf("drifted legacy binding preview=%+v err=%v", remoteSummary, err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", remoteTask.ID).Update("rsync_target", legacyTarget).Error; err != nil {
		t.Fatal(err)
	}

	// 2. Local unlinked task reports local_versioning_supported=true and no preview point.
	localTask := seedTask(t, db, "rsync", filepath.Join(root, "local-target"), "")
	if err := db.Model(&model.Node{}).Where("id = ?", localTask.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", localTask.ID).Update("rsync_source", source).Error; err != nil {
		t.Fatal(err)
	}
	localSummary, err := service.RsyncVersioningSummary(context.Background(), localTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !localSummary.LocalVersioningSupported || localSummary.RemoteVersioningSupported || localSummary.Mode != backupasset.PublicationLegacyMutable ||
		localSummary.State != backupasset.RsyncVersioningLegacy || localSummary.PreviewRecoveryPointID != "" || localSummary.PreviewBrowseState != "" {
		t.Fatalf("local unlinked summary=%+v", localSummary)
	}

	// 3. Missing Node row does not error or block legacy summary.
	if err := db.Connection(func(connDB *gorm.DB) error {
		if err := connDB.Exec("PRAGMA foreign_keys = OFF").Error; err != nil {
			return err
		}
		defer func() { _ = connDB.Exec("PRAGMA foreign_keys = ON").Error }()
		return connDB.Model(&model.Task{}).Where("id = ?", localTask.ID).Update("node_id", 999999).Error
	}); err != nil {
		t.Fatal(err)
	}
	missingNodeSummary, err := service.RsyncVersioningSummary(context.Background(), localTask.ID)
	if err != nil {
		t.Fatalf("missing node summary err=%v", err)
	}
	if missingNodeSummary.LocalVersioningSupported || missingNodeSummary.RemoteVersioningSupported || missingNodeSummary.Mode != backupasset.PublicationLegacyMutable ||
		missingNodeSummary.State != backupasset.RsyncVersioningLegacy {
		t.Fatalf("missing node summary=%+v", missingNodeSummary)
	}

	// The unlinked fixture has finished its summary checks; it cannot safely
	// remain eligible when the following task creates protected history.
	if err := db.Model(&model.Task{}).Where("id = ?", localTask.ID).Update("archived_at", now).Error; err != nil {
		t.Fatal(err)
	}

	// 4. Versioned task picks latest committed point (ignoring newer preparing point) and tracks catalog readiness.
	versionedTask := seedTask(t, db, "rsync", filepath.Join(root, "versioned-legacy"), "")
	if err := os.Mkdir(versionedTask.RsyncTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Node{}).Where("id = ?", versionedTask.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", versionedTask.ID).Updates(map[string]any{
		"rsync_source": source, "enabled": false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	service.admission = &rsyncVersioningTransitioner{}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: versionedTask.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var currentVersioned model.Task
	if err := db.First(&currentVersioned, versionedTask.ID).Error; err != nil {
		t.Fatal(err)
	}
	rev, err := managedRsyncTaskRevision(currentVersioned)
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: currentVersioned.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedFullCopy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
		TaskID: currentVersioned.ID, ExpectedTaskRevision: rev, PreflightID: preflight.PreflightID,
		MigrationChoice: backupasset.RsyncVersioningFirstNewPoint,
	}); err != nil {
		t.Fatal(err)
	}
	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", currentVersioned.ID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	var versionedRepository model.BackupRepository
	if err := db.First(&versionedRepository, "id = ?", link.RepositoryID).Error; err != nil {
		t.Fatal(err)
	}
	committedPoint := model.RecoveryPoint{
		ID: strings.Repeat("b", 32), RepositoryID: link.RepositoryID, ProducingTaskID: &currentVersioned.ID,
		ProducingNodeIDSnapshot: currentVersioned.NodeID, Semantics: string(backupasset.PointXirangManifest),
		State: string(backupasset.RecoveryPointCommitted), PhysicalAvailability: string(backupasset.PhysicalOnline),
		ImmutabilityLevel: string(backupasset.ImmutabilityXirangManaged), HoldState: string(backupasset.HoldNone),
		UpdatedAt: now, CapturedAt: &now, CommittedAt: &now, CapabilityRevision: versionedRepository.CapabilityRevision,
	}
	preparingPoint := model.RecoveryPoint{
		ID: strings.Repeat("c", 32), RepositoryID: link.RepositoryID, ProducingTaskID: &currentVersioned.ID,
		ProducingNodeIDSnapshot: currentVersioned.NodeID, Semantics: string(backupasset.PointXirangManifest),
		State: string(backupasset.RecoveryPointPreparing), PhysicalAvailability: string(backupasset.PhysicalUnknown),
		ImmutabilityLevel: string(backupasset.ImmutabilityXirangManaged), HoldState: string(backupasset.HoldNone),
		UpdatedAt: now.Add(time.Minute),
	}
	if err := db.Create(&committedPoint).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&preparingPoint).Error; err != nil {
		t.Fatal(err)
	}
	versionedSummary, err := service.RsyncVersioningSummary(context.Background(), currentVersioned.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !versionedSummary.LocalVersioningSupported || versionedSummary.State != backupasset.RsyncVersioningPreparing ||
		versionedSummary.PreviewRecoveryPointID != committedPoint.ID || versionedSummary.PreviewBrowseState != "indexing" {
		t.Fatalf("versioned preparing+committed summary=%+v, want preview=%s indexing", versionedSummary, committedPoint.ID)
	}
	if err := db.Create(&model.CatalogGeneration{
		ID: strings.Repeat("d", 32), RecoveryPointID: committedPoint.ID, Generation: 1,
		State: "complete", IsActive: true, StartedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	versionedSummary, err = service.RsyncVersioningSummary(context.Background(), currentVersioned.ID)
	if err != nil {
		t.Fatal(err)
	}
	if versionedSummary.PreviewRecoveryPointID != committedPoint.ID || versionedSummary.PreviewBrowseState != "browsable" {
		t.Fatalf("versioned browsable summary=%+v, want preview=%s browsable", versionedSummary, committedPoint.ID)
	}
}

func TestCreateRsyncVersioningPreflightConcurrentDriftFailsClosed(t *testing.T) {
	root := t.TempDir()
	db := newRepositoryTestDB(t)
	source := filepath.Join(root, "source")
	legacyTarget := filepath.Join(root, "legacy-target")
	for _, dir := range []string{source, legacyTarget} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"rsync_source": source,
		"enabled":      false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	service.admission = &rsyncVersioningTransitioner{}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var currentTask model.Task
	if err := db.First(&currentTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	rev, err := managedRsyncTaskRevision(currentTask)
	if err != nil {
		t.Fatal(err)
	}
	managedRoot, err := deriveRsyncManagedRoot(legacyTarget)
	if err != nil {
		t.Fatal(err)
	}

	service.beforePreflightCommit = func() {
		// Simulate concurrent Resume enabling the task right before preflight commits its ticket.
		_ = db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("enabled", true).Error
	}
	_, err = service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: taskEntity.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedHardlink,
	})
	if !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("concurrent enable drift error=%v, want ErrConflict", err)
	}
	if len(service.preflights.records) != 0 {
		t.Fatalf("expected no preflight ticket emitted on drift, got count=%d", len(service.preflights.records))
	}
	if _, statErr := os.Stat(filepath.Join(managedRoot, "repository.json")); statErr != nil {
		t.Fatalf("expected authenticated managed root on drift, statErr=%v", statErr)
	}

	// Pre-existing bootstrapped managedRoot must NOT be deleted when a subsequent preflight drifts.
	service.beforePreflightCommit = nil
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&currentTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	rev, err = managedRsyncTaskRevision(currentTask)
	if err != nil {
		t.Fatal(err)
	}
	firstResult, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: taskEntity.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedHardlink,
	})
	if err != nil {
		t.Fatalf("first preflight err=%v", err)
	}
	service.preflights.delete(firstResult.PreflightID)
	service.beforePreflightCommit = func() {
		_ = db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("enabled", true).Error
	}
	if _, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: taskEntity.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedHardlink,
	}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("second preflight drift error=%v, want ErrConflict", err)
	}
	if _, statErr := os.Stat(filepath.Join(managedRoot, "repository.json")); statErr != nil {
		t.Fatalf("expected pre-existing managedRoot marker to be preserved on drift, statErr=%v", statErr)
	}

	// Concurrent Disconnect, CapabilityRevision increment, and canceled ctx on fresh roots.
	for _, scenario := range []string{"disconnect", "capability_revision", "canceled_ctx"} {
		t.Run(scenario, func(t *testing.T) {
			subRoot := t.TempDir()
			subSource := filepath.Join(subRoot, "source")
			subTarget := filepath.Join(subRoot, "legacy-target")
			for _, dir := range []string{subSource, subTarget} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			subTask := seedTask(t, db, "rsync", subTarget, "")
			if err := db.Model(&model.Node{}).Where("id = ?", subTask.NodeID).Update("host", "").Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.Task{}).Where("id = ?", subTask.ID).Updates(map[string]any{
				"rsync_source": subSource,
				"enabled":      false,
			}).Error; err != nil {
				t.Fatal(err)
			}
			subService := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
			subService.keyring = service.keyring
			subService.admission = &rsyncVersioningTransitioner{}
			connectRes, err := subService.Connect(context.Background(), ConnectRequest{TaskID: subTask.ID}, RequestContext{})
			if err != nil {
				t.Fatal(err)
			}
			var loadedTask model.Task
			if err := db.First(&loadedTask, subTask.ID).Error; err != nil {
				t.Fatal(err)
			}
			subRev, err := managedRsyncTaskRevision(loadedTask)
			if err != nil {
				t.Fatal(err)
			}
			subManagedRoot, err := deriveRsyncManagedRoot(subTarget)
			if err != nil {
				t.Fatal(err)
			}

			reqCtx, cancelReq := context.WithCancel(context.Background())
			defer cancelReq()
			subService.beforePreflightCommit = func() {
				switch scenario {
				case "disconnect":
					_, _ = subService.Disconnect(context.Background(), connectRes.Repository.ID, RequestContext{})
				case "capability_revision":
					_ = db.Model(&model.BackupRepository{}).Where("id = ?", connectRes.Repository.ID).
						Update("capability_revision", gorm.Expr("capability_revision + 1")).Error
				case "canceled_ctx":
					cancelReq()
				}
			}

			_, err = subService.CreateRsyncVersioningPreflight(reqCtx, backupasset.RsyncVersioningPreflightRequest{
				TaskID: subTask.ID, ExpectedTaskRevision: subRev, RequestedMode: backupasset.PublicationVersionedHardlink,
			})
			wantErr := backupasset.ErrConflict
			if scenario == "canceled_ctx" {
				wantErr = context.Canceled
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("%s error=%v, want %v", scenario, err, wantErr)
			}
			if len(subService.preflights.records) != 0 {
				t.Fatalf("%s emitted unexpected preflight ticket count=%d", scenario, len(subService.preflights.records))
			}
			if _, statErr := os.Stat(filepath.Join(subManagedRoot, "repository.json")); statErr != nil {
				t.Fatalf("%s did not retain authenticated managed root: %v", scenario, statErr)
			}
		})
	}
}

func TestRsyncVersioningSummaryCatalogFreshnessAndFaultIsolation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	db := newRepositoryTestDB(t)
	source := filepath.Join(root, "source")
	legacyTarget := filepath.Join(root, "legacy-target")
	for _, dir := range []string{source, legacyTarget} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	service.admission = &rsyncVersioningTransitioner{}

	// 1. Mutable head with mismatched SourceFingerprint or nil ObservedAt must report "indexing".
	legacyTask := seedTask(t, db, "rsync", legacyTarget, "")
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: legacyTask.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var mutablePoint model.RecoveryPoint
	if err := db.Where("producing_task_id = ? AND semantics = ?", legacyTask.ID, backupasset.PointMutableHead).First(&mutablePoint).Error; err != nil {
		t.Fatal(err)
	}
	staleGen := model.CatalogGeneration{
		ID: strings.Repeat("e", 32), RecoveryPointID: mutablePoint.ID, Generation: 1,
		State: "complete", IsActive: true, StartedAt: now,
		SourceFingerprint: "stale-fingerprint",
	}
	if err := db.Create(&staleGen).Error; err != nil {
		t.Fatal(err)
	}
	summary, err := service.RsyncVersioningSummary(context.Background(), legacyTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if summary.PreviewRecoveryPointID != mutablePoint.ID || summary.PreviewBrowseState != "indexing" {
		t.Fatalf("stale mutable catalog summary=%+v, want indexing", summary)
	}
	// Matching fingerprint makes it browsable, unless ObservedAt is cleared.
	if err := db.Model(&model.CatalogGeneration{}).Where("id = ?", staleGen.ID).Update("source_fingerprint", mutablePoint.SourceFingerprint).Error; err != nil {
		t.Fatal(err)
	}
	summary, err = service.RsyncVersioningSummary(context.Background(), legacyTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if summary.PreviewBrowseState != "browsable" {
		t.Fatalf("fresh mutable catalog summary=%+v, want browsable", summary)
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", mutablePoint.ID).Update("observed_at", nil).Error; err != nil {
		t.Fatal(err)
	}
	summary, err = service.RsyncVersioningSummary(context.Background(), legacyTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if summary.PreviewBrowseState != "indexing" {
		t.Fatalf("nil ObservedAt mutable catalog summary=%+v, want indexing", summary)
	}

	// 2. Immutable committed point with mismatched ExpectedDigest/ExpectedEntryCount must report "indexing".
	versionedTarget := filepath.Join(root, "versioned-legacy")
	if err := os.MkdirAll(versionedTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	versionedTask := seedTask(t, db, "rsync", versionedTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", versionedTask.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", versionedTask.ID).Updates(map[string]any{
		"rsync_source": source, "enabled": false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: versionedTask.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var currentVersioned model.Task
	if err := db.First(&currentVersioned, versionedTask.ID).Error; err != nil {
		t.Fatal(err)
	}
	rev, err := managedRsyncTaskRevision(currentVersioned)
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: currentVersioned.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedFullCopy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
		TaskID: currentVersioned.ID, ExpectedTaskRevision: rev, PreflightID: preflight.PreflightID,
		MigrationChoice: backupasset.RsyncVersioningFirstNewPoint,
	}); err != nil {
		t.Fatal(err)
	}
	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", currentVersioned.ID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	var versionedRepository model.BackupRepository
	if err := db.First(&versionedRepository, "id = ?", link.RepositoryID).Error; err != nil {
		t.Fatal(err)
	}
	committedPoint := model.RecoveryPoint{
		ID: strings.Repeat("f", 32), RepositoryID: link.RepositoryID, ProducingTaskID: &currentVersioned.ID,
		ProducingNodeIDSnapshot: currentVersioned.NodeID, Semantics: string(backupasset.PointXirangManifest),
		State: string(backupasset.RecoveryPointCommitted), PhysicalAvailability: string(backupasset.PhysicalOnline),
		ImmutabilityLevel: string(backupasset.ImmutabilityXirangManaged), HoldState: string(backupasset.HoldNone),
		ManifestDigest: "digest-current", EntryCount: 12, UpdatedAt: now, CapturedAt: &now, CommittedAt: &now,
		CapabilityRevision: versionedRepository.CapabilityRevision,
	}
	if err := db.Create(&committedPoint).Error; err != nil {
		t.Fatal(err)
	}
	committedGen := model.CatalogGeneration{
		ID: strings.Repeat("1", 32), RecoveryPointID: committedPoint.ID, Generation: 1,
		State: "complete", IsActive: true, StartedAt: now,
		ExpectedDigest: "digest-stale", ExpectedEntryCount: 12,
	}
	if err := db.Create(&committedGen).Error; err != nil {
		t.Fatal(err)
	}
	vSummary, err := service.RsyncVersioningSummary(context.Background(), currentVersioned.ID)
	if err != nil {
		t.Fatal(err)
	}
	if vSummary.State != backupasset.RsyncVersioningCommitted || vSummary.PreviewBrowseState != "indexing" {
		t.Fatalf("stale immutable digest summary=%+v, want committed + indexing", vSummary)
	}
	if err := db.Model(&model.CatalogGeneration{}).Where("id = ?", committedGen.ID).Updates(map[string]any{
		"expected_digest": "digest-current", "expected_entry_count": 12,
	}).Error; err != nil {
		t.Fatal(err)
	}
	vSummary, err = service.RsyncVersioningSummary(context.Background(), currentVersioned.ID)
	if err != nil {
		t.Fatal(err)
	}
	if vSummary.PreviewBrowseState != "browsable" {
		t.Fatalf("fresh immutable catalog summary=%+v, want browsable", vSummary)
	}
	older := committedPoint
	older.ID = strings.Repeat("2", 32)
	olderTime := now.Add(-time.Hour)
	older.CapturedAt, older.CommittedAt, older.UpdatedAt = &olderTime, &olderTime, now.Add(time.Hour)
	if err := db.Create(&older).Error; err != nil {
		t.Fatal(err)
	}
	vSummary, err = service.RsyncVersioningSummary(context.Background(), currentVersioned.ID)
	if err != nil || vSummary.PreviewRecoveryPointID != committedPoint.ID {
		t.Fatalf("preview after old point update=%+v err=%v", vSummary, err)
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", committedPoint.ID).Update("capability_revision", versionedRepository.CapabilityRevision+1).Error; err != nil {
		t.Fatal(err)
	}
	vSummary, err = service.RsyncVersioningSummary(context.Background(), currentVersioned.ID)
	if err != nil || vSummary.PreviewRecoveryPointID != "" {
		t.Fatalf("stale capability preview=%+v err=%v", vSummary, err)
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", committedPoint.ID).Update("capability_revision", versionedRepository.CapabilityRevision).Error; err != nil {
		t.Fatal(err)
	}

	// 3. Fault isolation: catalog_generations query error degrades ONLY preview_* fields, keeping primary summary intact.
	if err := db.Exec("DROP TABLE catalog_generations").Error; err != nil {
		t.Fatal(err)
	}
	degradedLegacy, err := service.RsyncVersioningSummary(context.Background(), legacyTask.ID)
	if err != nil {
		t.Fatalf("legacy summary should degrade preview rather than error: %v", err)
	}
	if degradedLegacy.Mode != backupasset.PublicationLegacyMutable ||
		degradedLegacy.State != backupasset.RsyncVersioningLegacy ||
		degradedLegacy.ReasonCode != backupasset.RsyncVersioningReasonLegacy ||
		degradedLegacy.PreviewRecoveryPointID != "" || degradedLegacy.PreviewBrowseState != "" {
		t.Fatalf("degradedLegacy=%+v, want legacy/legacy with empty preview_*", degradedLegacy)
	}
	degradedVersioned, err := service.RsyncVersioningSummary(context.Background(), currentVersioned.ID)
	if err != nil {
		t.Fatalf("versioned summary should degrade preview rather than error: %v", err)
	}
	if degradedVersioned.Mode != backupasset.PublicationVersionedFullCopy ||
		degradedVersioned.State != backupasset.RsyncVersioningCommitted ||
		degradedVersioned.PreviewRecoveryPointID != "" || degradedVersioned.PreviewBrowseState != "" {
		t.Fatalf("degradedVersioned=%+v, want committed with empty preview_*", degradedVersioned)
	}

	// 4. Outer transaction survives preview query failure via SAVEPOINT isolation and commits subsequent work.
	if err := db.Transaction(func(tx *gorm.DB) error {
		txSummary, txErr := service.RsyncVersioningSummaryTx(context.Background(), tx, currentVersioned.ID)
		if txErr != nil {
			return fmt.Errorf("summary inside outer tx failed: %w", txErr)
		}
		if txSummary.State != backupasset.RsyncVersioningCommitted || txSummary.PreviewRecoveryPointID != "" {
			return fmt.Errorf("unexpected summary inside outer tx: %+v", txSummary)
		}
		var taskCount int64
		if countErr := tx.Model(&model.Task{}).Where("id = ?", currentVersioned.ID).Count(&taskCount).Error; countErr != nil {
			return fmt.Errorf("subsequent query in outer tx failed: %w", countErr)
		}
		if taskCount != 1 {
			return fmt.Errorf("unexpected task count=%d", taskCount)
		}
		return nil
	}); err != nil {
		t.Fatalf("outer transaction should remain healthy after preview savepoint rollback: %v", err)
	}

	// 5. database.WithReadonlySnapshot (*sql.Conn) also isolates preview query failure via SAVEPOINT and commits cleanly.
	if err := database.WithReadonlySnapshot(context.Background(), db, func(readDB *gorm.DB) error {
		snapSummary, snapErr := service.RsyncVersioningSummaryTx(context.Background(), readDB, currentVersioned.ID)
		if snapErr != nil {
			return fmt.Errorf("summary inside readonly snapshot failed: %w", snapErr)
		}
		if snapSummary.State != backupasset.RsyncVersioningCommitted || snapSummary.PreviewRecoveryPointID != "" {
			return fmt.Errorf("unexpected summary inside readonly snapshot: %+v", snapSummary)
		}
		var taskCount int64
		if countErr := readDB.Model(&model.Task{}).Where("id = ?", currentVersioned.ID).Count(&taskCount).Error; countErr != nil {
			return fmt.Errorf("subsequent query in readonly snapshot failed: %w", countErr)
		}
		if taskCount != 1 {
			return fmt.Errorf("unexpected readonly snapshot task count=%d", taskCount)
		}
		return nil
	}); err != nil {
		t.Fatalf("database.WithReadonlySnapshot should survive preview savepoint rollback: %v", err)
	}
}

func TestRsyncAuthorityOperationsLockBackupRepositoriesBeforeTasks(t *testing.T) {
	root := t.TempDir()
	db := newRepositoryTestDB(t)
	source := filepath.Join(root, "source")
	legacyTarget := filepath.Join(root, "legacy-target")
	for _, dir := range []string{source, legacyTarget} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
	if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
		"rsync_source": source,
		"enabled":      false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	service.admission = &rsyncVersioningTransitioner{}

	var lockedMu sync.Mutex
	var lockedTables []string
	const callbackName = "test:rsync_authority_lock_order"
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Clauses["FOR"]; !ok {
			return
		}
		table := tx.Statement.Table
		if table == "" && tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		lockedMu.Lock()
		lockedTables = append(lockedTables, table)
		lockedMu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Callback().Query().Remove(callbackName)
	})

	resetLocked := func() []string {
		lockedMu.Lock()
		defer lockedMu.Unlock()
		prev := append([]string(nil), lockedTables...)
		lockedTables = nil
		return prev
	}
	assertRepoBeforeTask := func(op string, tables []string) {
		t.Helper()
		repoIdx, taskIdx := -1, -1
		for i, table := range tables {
			if table == "backup_repositories" && repoIdx == -1 {
				repoIdx = i
			}
			if table == "tasks" && taskIdx == -1 {
				taskIdx = i
			}
		}
		if repoIdx == -1 || taskIdx == -1 || repoIdx >= taskIdx {
			t.Fatalf("%s did not lock backup_repositories before tasks: lockedTables=%v", op, tables)
		}
	}

	connectRes, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Connect (ReplaceAccess refresh)
	resetLocked()
	if _, err := service.Connect(context.Background(), ConnectRequest{
		TaskID: taskEntity.ID, RepositoryID: connectRes.Repository.ID, ReplaceAccess: true,
	}, RequestContext{}); err != nil {
		t.Fatalf("Connect ReplaceAccess: %v", err)
	}
	assertRepoBeforeTask("Connect(ReplaceAccess)", resetLocked())

	var currentTask model.Task
	if err := db.First(&currentTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	rev, err := managedRsyncTaskRevision(currentTask)
	if err != nil {
		t.Fatal(err)
	}

	// 2. CreateRsyncVersioningPreflight Phase 2
	resetLocked()
	preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
		TaskID: taskEntity.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedFullCopy,
	})
	if err != nil {
		t.Fatalf("CreateRsyncVersioningPreflight: %v", err)
	}
	assertRepoBeforeTask("CreateRsyncVersioningPreflight", resetLocked())

	// 3. ActivateRsyncVersioning
	resetLocked()
	if _, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
		TaskID: taskEntity.ID, ExpectedTaskRevision: rev, PreflightID: preflight.PreflightID,
		MigrationChoice: backupasset.RsyncVersioningFirstNewPoint,
	}); err != nil {
		t.Fatalf("ActivateRsyncVersioning: %v", err)
	}
	assertRepoBeforeTask("ActivateRsyncVersioning", resetLocked())

	// 4. PrepareRsyncVersioningRollback
	if err := db.First(&currentTask, taskEntity.ID).Error; err != nil {
		t.Fatal(err)
	}
	rev, err = managedRsyncTaskRevision(currentTask)
	if err != nil {
		t.Fatal(err)
	}
	resetLocked()
	if _, err := service.PrepareRsyncVersioningRollback(context.Background(), backupasset.RsyncVersioningRollbackPreparationRequest{
		TaskID: taskEntity.ID, ExpectedTaskRevision: rev,
	}); err != nil {
		t.Fatalf("PrepareRsyncVersioningRollback: %v", err)
	}
	assertRepoBeforeTask("PrepareRsyncVersioningRollback", resetLocked())
}

func TestRsyncVersioningRemoteAuthorityRejectsNodeAndCredentialDrift(t *testing.T) {
	for _, change := range []string{"node", "key", "source"} {
		t.Run(change, func(t *testing.T) {
			db := newRepositoryTestDB(t)
			task := seedTask(t, db, "rsync", filepath.Join(t.TempDir(), "legacy"), "")
			key := model.SSHKey{Name: "versioning-key", Username: "reader", KeyType: "auto", PrivateKey: "test-private-key", Fingerprint: "test-fingerprint", AllowedPurposes: "task_backup"}
			if err := db.Create(&key).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Updates(map[string]any{"auth_type": "key", "ssh_key_id": key.ID}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("enabled", false).Error; err != nil {
				t.Fatal(err)
			}
			service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
			if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: task.ID}, RequestContext{}); err != nil {
				t.Fatal(err)
			}
			var current model.Task
			if err := db.First(&current, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			revision, err := managedRsyncTaskRevision(current)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := service.loadRsyncVersioningPreflightPlan(context.Background(), backupasset.RsyncVersioningPreflightRequest{
				TaskID: task.ID, ExpectedTaskRevision: revision, RequestedMode: backupasset.PublicationVersionedFullCopy,
			}, true)
			if err != nil {
				t.Fatal(err)
			}
			verify := func() error {
				return db.Transaction(func(tx *gorm.DB) error {
					_, _, _, _, err := lockAndVerifyRsyncLegacyAuthorityTx(context.Background(), tx, task.ID, revision, plan, 0)
					return err
				})
			}
			if err := verify(); err != nil {
				t.Fatalf("unchanged authority rejected: %v", err)
			}
			switch change {
			case "node":
				err = db.Model(&model.Node{}).Where("id = ?", task.NodeID).Update("tags", "changed").Error
			case "key":
				err = db.Model(&model.SSHKey{}).Where("id = ?", key.ID).Update("disabled", true).Error
			case "source":
				err = db.Model(&model.Task{}).Where("id = ?", task.ID).UpdateColumn("rsync_source", "/other-source").Error
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := verify(); !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("changed %s accepted: %v", change, err)
			}
		})
	}
}

func TestRsyncVersioningActivationRejectsReplacedAccessBindingAndNodeHostDrift(t *testing.T) {
	t.Run("Connect ReplaceAccess between preflight and activation fails with ErrConflict", func(t *testing.T) {
		root := t.TempDir()
		db := newRepositoryTestDB(t)
		source := filepath.Join(root, "source")
		legacyTarget := filepath.Join(root, "legacy-target")
		for _, dir := range []string{source, legacyTarget} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
		if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
			"rsync_source": source, "enabled": false,
		}).Error; err != nil {
			t.Fatal(err)
		}
		service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
		service.keyring = backupasset.NewKeyring(db, nil)
		service.admission = &rsyncVersioningTransitioner{}

		connectRes, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
		if err != nil {
			t.Fatal(err)
		}
		var currentTask model.Task
		if err := db.First(&currentTask, taskEntity.ID).Error; err != nil {
			t.Fatal(err)
		}
		rev, err := managedRsyncTaskRevision(currentTask)
		if err != nil {
			t.Fatal(err)
		}
		preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
			TaskID: taskEntity.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedHardlink,
		})
		if err != nil {
			t.Fatalf("CreateRsyncVersioningPreflight: %v", err)
		}

		// ReplaceAccess creates a new active binding row with identical document/capabilities.
		if _, err := service.Connect(context.Background(), ConnectRequest{
			TaskID: taskEntity.ID, RepositoryID: connectRes.Repository.ID, ReplaceAccess: true,
		}, RequestContext{}); err != nil {
			t.Fatalf("Connect(ReplaceAccess): %v", err)
		}
		if _, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID: taskEntity.ID, ExpectedTaskRevision: rev, PreflightID: preflight.PreflightID,
			MigrationChoice: backupasset.RsyncVersioningFirstNewPoint,
		}); !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("expected ErrConflict after ReplaceAccess rotated binding row, got %v", err)
		}
	})

	t.Run("Node.Host drift without Task.UpdatedAt change is rejected in Phase-2 preflight and activation", func(t *testing.T) {
		root := t.TempDir()
		db := newRepositoryTestDB(t)
		source := filepath.Join(root, "source")
		legacyTarget := filepath.Join(root, "legacy-target")
		for _, dir := range []string{source, legacyTarget} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		taskEntity := seedTask(t, db, "rsync", legacyTarget, "")
		if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Updates(map[string]any{
			"rsync_source": source, "enabled": false,
		}).Error; err != nil {
			t.Fatal(err)
		}
		service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
		service.keyring = backupasset.NewKeyring(db, nil)
		service.admission = &rsyncVersioningTransitioner{}
		if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
			t.Fatal(err)
		}
		var currentTask model.Task
		if err := db.First(&currentTask, taskEntity.ID).Error; err != nil {
			t.Fatal(err)
		}
		rev, err := managedRsyncTaskRevision(currentTask)
		if err != nil {
			t.Fatal(err)
		}
		managedRoot, err := deriveRsyncManagedRoot(legacyTarget)
		if err != nil {
			t.Fatal(err)
		}

		// Phase-2 preflight commit rejects concurrent Node.Host updates.
		service.beforePreflightCommit = func() {
			_ = db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "10.0.0.9").Error
		}
		if _, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
			TaskID: taskEntity.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedHardlink,
		}); !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("Phase-2 Node.Host drift err=%v, want ErrConflict", err)
		}
		if len(service.preflights.records) != 0 {
			t.Fatalf("expected 0 tickets emitted on Node.Host drift, got %d", len(service.preflights.records))
		}
		if _, statErr := os.Stat(filepath.Join(managedRoot, "repository.json")); statErr != nil {
			t.Fatalf("expected authenticated root on Node.Host drift, statErr=%v", statErr)
		}

		// Activation rejects Node.Host drift after valid preflight without touching Task.UpdatedAt.
		service.beforePreflightCommit = nil
		if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "").Error; err != nil {
			t.Fatal(err)
		}
		preflight, err := service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{
			TaskID: taskEntity.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedHardlink,
		})
		if err != nil {
			t.Fatalf("CreateRsyncVersioningPreflight: %v", err)
		}
		planBeforeDrift, err := service.loadRsyncVersioningPreflightPlan(context.Background(), backupasset.RsyncVersioningPreflightRequest{
			TaskID: taskEntity.ID, ExpectedTaskRevision: rev, RequestedMode: backupasset.PublicationVersionedHardlink,
		}, false)
		if err != nil {
			t.Fatalf("loadRsyncVersioningPreflightPlan: %v", err)
		}
		if err := db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "10.0.0.9").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			_, _, _, _, lockErr := lockAndVerifyRsyncLegacyAuthorityTx(
				context.Background(), tx, taskEntity.ID, rev, planBeforeDrift, preflight.CapabilityRevision,
			)
			return lockErr
		}); !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("lockAndVerifyRsyncLegacyAuthorityTx Node.Host drift err=%v, want ErrConflict", err)
		}
		if _, err := service.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{
			TaskID: taskEntity.ID, ExpectedTaskRevision: rev, PreflightID: preflight.PreflightID,
			MigrationChoice: backupasset.RsyncVersioningFirstNewPoint,
		}); !errors.Is(err, backupasset.ErrConflict) && !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
			t.Fatalf("activation Node.Host drift err=%v, want ErrConflict or ErrCapabilityUnavailable", err)
		}
	})
}

func TestRsyncConnectAndVersioningPreflightConcurrentNoDeadlockPostgres(t *testing.T) {
	type holderContextKey struct{}
	for _, scenario := range []string{"connect_first", "preflight_first", "cancel_preflight", "cancel_connect"} {
		t.Run(scenario, func(t *testing.T) {
			db := openProducerRetentionIntegrationDB(t, "postgres")
			root := t.TempDir()
			source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
			for _, dir := range []string{source, target} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			task := seedTask(t, db, "rsync", target, "")
			if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Update("host", "").Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Updates(map[string]any{"rsync_source": source, "enabled": false}).Error; err != nil {
				t.Fatal(err)
			}
			service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
			service.keyring = backupasset.NewKeyring(db, nil)
			connected, err := service.Connect(context.Background(), ConnectRequest{TaskID: task.ID}, RequestContext{})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.First(&task, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			revision, err := managedRsyncTaskRevision(task)
			if err != nil {
				t.Fatal(err)
			}
			var original model.RepositoryAccessBinding
			if err := db.Where("repository_id = ? AND status = ?", connected.Repository.ID, bindingStatusActive).First(&original).Error; err != nil {
				t.Fatal(err)
			}
			type result struct {
				ticket backupasset.RsyncVersioningPreflightResult
				err    error
			}
			connect := func(ctx context.Context) result {
				_, err := service.Connect(ctx, ConnectRequest{TaskID: task.ID, RepositoryID: connected.Repository.ID, ReplaceAccess: true}, RequestContext{})
				return result{err: err}
			}
			preflight := func(ctx context.Context) result {
				ticket, err := service.CreateRsyncVersioningPreflight(ctx, backupasset.RsyncVersioningPreflightRequest{TaskID: task.ID, ExpectedTaskRevision: revision, RequestedMode: backupasset.PublicationVersionedFullCopy})
				return result{ticket: ticket, err: err}
			}
			first, second := connect, preflight
			if scenario == "preflight_first" || scenario == "cancel_connect" {
				first, second = preflight, connect
			}
			locked := make(chan int, 1)
			release := make(chan struct{})
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			const callback = "test:rsync_connect_preflight_row_lock"
			if err := db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
				if tx.Error != nil || tx.Statement.Context.Value(holderContextKey{}) == nil ||
					tx.Statement.Table != (model.BackupRepository{}).TableName() || !strings.Contains(tx.Statement.SQL.String(), "FOR UPDATE") {
					return
				}
				var pid int
				if err := tx.Statement.ConnPool.QueryRowContext(tx.Statement.Context, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
					_ = tx.AddError(err)
					return
				}
				locked <- pid
				select {
				case <-release:
				case <-tx.Statement.Context.Done():
					_ = tx.AddError(tx.Statement.Context.Err())
				}
			}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			firstDone, secondDone := make(chan result, 1), make(chan result, 1)
			finished := make(chan struct{})
			go func() { firstDone <- first(context.WithValue(ctx, holderContextKey{}, true)) }()
			var holderPID int
			select {
			case holderPID = <-locked:
			case got := <-firstDone:
				t.Fatalf("holder completed early: %v", got.err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			waiterCtx, cancelWaiter := context.WithCancel(ctx)
			defer cancelWaiter()
			go func() { secondDone <- second(waiterCtx); close(finished) }()
			waitRsyncConnectRepositoryRowLock(t, ctx, db, holderPID, finished)
			probe := db.WithContext(ctx).Begin()
			if probe.Error != nil {
				t.Fatal(probe.Error)
			}
			for _, row := range []struct {
				value any
				query string
				arg   any
			}{
				{&model.Task{}, "id = ?", task.ID},
				{&model.Node{}, "id = ?", task.NodeID},
				{&model.TaskRepositoryLink{}, "task_id = ? AND unlinked_at IS NULL", task.ID},
				{&model.RepositoryAccessBinding{}, "id = ?", original.ID},
			} {
				if err := probe.Clauses(clause.Locking{Strength: "UPDATE", Options: "NOWAIT"}).Where(row.query, row.arg).First(row.value).Error; err != nil {
					_ = probe.Rollback().Error
					t.Fatalf("non-repository row locked before repository row: %v", err)
				}
			}
			if err := probe.Rollback().Error; err != nil {
				t.Fatal(err)
			}
			if scenario == "cancel_preflight" || scenario == "cancel_connect" {
				cancelWaiter()
			}
			releaseOnce.Do(func() { close(release) })
			firstResult, secondResult := <-firstDone, <-secondDone
			if firstResult.err != nil {
				t.Fatalf("holder: %v", firstResult.err)
			}
			if scenario == "cancel_preflight" || scenario == "cancel_connect" {
				if !errors.Is(secondResult.err, context.Canceled) {
					t.Fatalf("waiter cancellation: %v", secondResult.err)
				}
			} else if scenario == "connect_first" {
				if !errors.Is(secondResult.err, backupasset.ErrConflict) {
					t.Fatalf("preflight did not recheck replaced binding: %v", secondResult.err)
				}
			} else if secondResult.err != nil {
				t.Fatalf("waiter: %v", secondResult.err)
			}
			var active model.RepositoryAccessBinding
			if err := db.Where("repository_id = ? AND status = ?", connected.Repository.ID, bindingStatusActive).First(&active).Error; err != nil {
				t.Fatal(err)
			}
			if scenario == "cancel_connect" && active.ID != original.ID {
				t.Fatal("canceled Connect replaced binding")
			}
			if scenario != "cancel_connect" && active.ID == original.ID {
				t.Fatal("Connect did not replace binding")
			}
			if scenario == "preflight_first" || scenario == "cancel_connect" {
				if _, ok := service.preflights.get(firstResult.ticket.PreflightID); !ok {
					t.Fatal("holder ticket lost")
				}
			}
			if _, err := os.Stat(filepath.Join(target+".xirang-rsync-v1", "repository.json")); err != nil {
				t.Fatalf("authenticated root missing: %v", err)
			}
		})
	}
}

// Connect and preflight both acquire the repository row first. Connect does
// not acquire the advisory gate, so observe the actual PostgreSQL row wait.
func waitRsyncConnectRepositoryRowLock(t *testing.T, ctx context.Context, db *gorm.DB, holderPID int, done <-chan struct{}) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiterPID int
		err := db.WithContext(ctx).Raw(`SELECT COALESCE((
			SELECT pid FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'
				AND ? = ANY(pg_blocking_pids(pid))
				AND query ILIKE '%backup_repositories%' AND query ILIKE '%FOR UPDATE%'
			LIMIT 1), 0)`, holderPID).Scan(&waiterPID).Error
		if err != nil {
			t.Fatalf("inspect repository row wait: %v", err)
		}
		if waiterPID != 0 {
			return
		}
		select {
		case <-done:
			t.Fatal("operation finished before waiting on repository row")
		case <-ctx.Done():
			t.Fatalf("waiting for repository row: %v", ctx.Err())
		case <-ticker.C:
		}
	}
}

func TestResticConnectLocksExistingImportedPlaceholderRepository(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "restic", "/restic/placeholder-repo", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	probedIdentity := provider.NativeResticIdentityPrefix + strings.Repeat("a", 64)
	prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
		return testObservation(backupasset.ProviderRestic, probedIdentity), nil
	}}
	repoID, err := backupasset.NewOpaqueID()
	if err != nil {
		t.Fatal(err)
	}
	placeholder := backupasset.FormatImportedRepositoryIdentity(backupasset.ImportedIdentityRef(probedIdentity))
	now := time.Now().UTC()
	placeholderRepo := model.BackupRepository{
		ID:                 repoID,
		DisplayName:        "imported-restic-placeholder",
		ProviderKind:       string(backupasset.ProviderRestic),
		VersionMode:        string(backupasset.VersionNativeSnapshot),
		ImmutabilityLevel:  string(backupasset.ImmutabilityBackendVersioned),
		Status:             string(backupasset.RepositoryOnline),
		CapabilityRevision: 1,
		RepositoryIdentity: &placeholder,
		CapabilitiesJSON:   "{}",
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := db.Create(&placeholderRepo).Error; err != nil {
		t.Fatal(err)
	}

	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	service.keyring = backupasset.NewKeyring(db, nil)

	res, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil {
		t.Fatalf("Connect with imported placeholder repository failed: %v", err)
	}
	if res.Repository.ID != repoID {
		t.Fatalf("Connect bound repository %q, want imported placeholder %q", res.Repository.ID, repoID)
	}
	var updated model.BackupRepository
	if err := db.First(&updated, "id = ?", repoID).Error; err != nil {
		t.Fatal(err)
	}
	if updated.RepositoryIdentity == nil || *updated.RepositoryIdentity != probedIdentity {
		t.Fatalf("expected placeholder identity promoted to %q, got %v", probedIdentity, updated.RepositoryIdentity)
	}
}
