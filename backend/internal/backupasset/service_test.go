package backupasset

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestSanitizedDTOExcludesSecretsAndLocators(t *testing.T) {
	now := time.Date(2026, 7, 13, 2, 3, 4, 0, time.UTC)
	repositoryIdentity := "FAKE_REPOSITORY_IDENTITY_FOR_TEST_ONLY"
	retirementReason := string(RetirementCutover)
	repository := model.BackupRepository{
		ID:                 strings.Repeat("a", 32),
		ProviderKind:       string(ProviderRsync),
		RepositoryIdentity: &repositoryIdentity,
		DisplayName:        "backup-a",
		Description:        "safe description",
		VersionMode:        string(VersionHardlinkTree),
		Status:             string(RepositoryOnline),
		CapabilityRevision: 1,
		CapabilitiesJSON:   `{"list":true,"download":true}`,
		ImmutabilityLevel:  string(ImmutabilityXirangManaged),
		LastSeenAt:         &now,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	recoveryPoint := model.RecoveryPoint{
		ID:                       strings.Repeat("b", 32),
		RepositoryID:             repository.ID,
		LineageJSON:              `{"source_recovery_point_id":"` + strings.Repeat("d", 32) + `"}`,
		Semantics:                string(PointMutableHead),
		State:                    string(RecoveryPointRetired),
		PhysicalAvailability:     string(PhysicalOnline),
		HoldState:                string(HoldNone),
		ImmutabilityLevel:        string(ImmutabilityMutable),
		ObservedAt:               &now,
		RetirementReason:         &retirementReason,
		RetiredAt:                &now,
		EntryCount:               3,
		LogicalBytes:             42,
		CapabilityRevision:       1,
		CapabilitiesJSON:         `{"list":true,"download":true}`,
		EncryptedProviderLocator: "FAKE_ENCRYPTED_PROVIDER_LOCATOR_FOR_TEST_ONLY",
		EncryptedRollbackLocator: "FAKE_ENCRYPTED_ROLLBACK_LOCATOR_FOR_TEST_ONLY",
		CreatedAt:                now,
		UpdatedAt:                now,
	}

	repositoryDTO, err := ToRepositoryDTO(repository)
	if err != nil {
		t.Fatalf("convert repository DTO: %v", err)
	}
	recoveryPointDTO, err := ToRecoveryPointDTO(recoveryPoint, VersionMutableHead)
	if err != nil {
		t.Fatalf("convert recovery point DTO: %v", err)
	}
	if repositoryDTO.ID != repository.ID || recoveryPointDTO.ID != recoveryPoint.ID {
		t.Fatalf("safe identity missing from DTOs: %+v %+v", repositoryDTO, recoveryPointDTO)
	}

	payload, err := json.Marshal(struct {
		Repository    RepositoryDTO    `json:"repository"`
		RecoveryPoint RecoveryPointDTO `json:"recovery_point"`
	}{repositoryDTO, recoveryPointDTO})
	if err != nil {
		t.Fatalf("marshal DTOs: %v", err)
	}
	text := string(payload)
	for _, forbidden := range []string{
		repositoryIdentity,
		recoveryPoint.EncryptedProviderLocator,
		recoveryPoint.EncryptedRollbackLocator,
		"repository_identity",
		"provider_locator",
		"rollback_locator",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("sanitized DTO JSON contains forbidden value/key %q: %s", forbidden, text)
		}
	}
}

func TestToRecoveryPointDTOUsesOwningRepositoryVersionMode(t *testing.T) {
	now := time.Date(2026, 7, 13, 3, 4, 5, 0, time.UTC)
	record := model.RecoveryPoint{
		ID:                   strings.Repeat("a", 32),
		RepositoryID:         strings.Repeat("b", 32),
		Semantics:            string(PointXirangManifest),
		State:                string(RecoveryPointCommitted),
		PhysicalAvailability: string(PhysicalOnline),
		HoldState:            string(HoldNone),
		ImmutabilityLevel:    string(ImmutabilityXirangManaged),
		CapabilityRevision:   1,
		CapabilitiesJSON:     `{}`,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if _, err := ToRecoveryPointDTO(record, VersionVersionedPrefix); err != nil {
		t.Fatalf("versioned-prefix recovery point rejected: %v", err)
	}
	if _, err := ToRecoveryPointDTO(record, VersionNativeSnapshot); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("mismatched repository version got %v", err)
	}
}

func TestBackupAssetModelHooksEncryptLocators(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_DATA_ENCRYPTION_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)

	type hookCase struct {
		name       string
		beforeSave func() error
		afterFind  func() error
		values     func() []string
	}

	binding := model.RepositoryAccessBinding{EncryptedConfig: "FAKE_ACCESS_CONFIG_FOR_TEST_ONLY"}
	link := model.TaskRepositoryLink{EncryptedLegacyLocator: "FAKE_LEGACY_LOCATOR_FOR_TEST_ONLY"}
	point := model.RecoveryPoint{
		EncryptedProviderLocator: "FAKE_PROVIDER_LOCATOR_FOR_TEST_ONLY",
		EncryptedRollbackLocator: "FAKE_ROLLBACK_LOCATOR_FOR_TEST_ONLY",
	}
	manifest := model.RecoveryPointManifest{EncryptedCommitEvidence: "FAKE_COMMIT_EVIDENCE_FOR_TEST_ONLY"}
	entry := model.CatalogEntry{EncryptedProviderLocator: "FAKE_ENTRY_LOCATOR_FOR_TEST_ONLY"}
	values := []hookCase{
		{"access config", func() error { return binding.BeforeSave(nil) }, func() error { return binding.AfterFind(nil) }, func() []string { return []string{binding.EncryptedConfig} }},
		{"legacy locator", func() error { return link.BeforeSave(nil) }, func() error { return link.AfterFind(nil) }, func() []string { return []string{link.EncryptedLegacyLocator} }},
		{"recovery point locators", func() error { return point.BeforeSave(nil) }, func() error { return point.AfterFind(nil) }, func() []string { return []string{point.EncryptedProviderLocator, point.EncryptedRollbackLocator} }},
		{"commit evidence", func() error { return manifest.BeforeSave(nil) }, func() error { return manifest.AfterFind(nil) }, func() []string { return []string{manifest.EncryptedCommitEvidence} }},
		{"entry locator", func() error { return entry.BeforeSave(nil) }, func() error { return entry.AfterFind(nil) }, func() []string { return []string{entry.EncryptedProviderLocator} }},
	}

	for _, tt := range values {
		t.Run(tt.name, func(t *testing.T) {
			plain := append([]string(nil), tt.values()...)
			if err := tt.beforeSave(); err != nil {
				t.Fatalf("BeforeSave: %v", err)
			}
			for index, encrypted := range tt.values() {
				if !strings.HasPrefix(encrypted, "enc:v2:") || strings.Contains(encrypted, plain[index]) {
					t.Fatalf("value was not encrypted at rest: %q", encrypted)
				}
			}
			if err := tt.afterFind(); err != nil {
				t.Fatalf("AfterFind: %v", err)
			}
			for index, decrypted := range tt.values() {
				if decrypted != plain[index] {
					t.Fatalf("decrypt mismatch: got %q want %q", decrypted, plain[index])
				}
			}
		})
	}
}

func TestBackupAssetSettingsFoundationServiceHonorsExplicitDisable(t *testing.T) {
	reader := staticSettingsReader{
		"backup_assets.enabled":                 "false",
		"backup_assets.lease_duration":          "5m",
		"backup_assets.lease_heartbeat":         "60s",
		"backup_assets.lease_absolute_deadline": "168h",
	}
	service := NewFoundationService(reader)
	if service.Enabled() {
		t.Fatal("foundation service unexpectedly enabled")
	}
	leaseConfig, err := service.LeaseConfig()
	if err != nil {
		t.Fatalf("LeaseConfig: %v", err)
	}
	if leaseConfig.Duration != 5*time.Minute || leaseConfig.Heartbeat != time.Minute || leaseConfig.AbsoluteDeadline != 168*time.Hour {
		t.Fatalf("lease settings mapping mismatch: %+v", leaseConfig)
	}
	reader["backup_assets.enabled"] = "true"
	if !service.Enabled() {
		t.Fatal("explicit true feature setting was not honored")
	}
	reader["backup_assets.enabled"] = "invalid"
	if service.Enabled() {
		t.Fatal("malformed feature setting must fail closed")
	}
}

func TestFoundationServiceProviderConfig(t *testing.T) {
	service := NewFoundationService(staticSettingsReader{
		"backup_assets.provider_operation_timeout":    "3m",
		"backup_assets.provider_max_concurrency":      "6",
		"backup_assets.provider_metadata_limit_bytes": "8388608",
	})
	config, err := service.ProviderConfig()
	if err != nil || config.OperationTimeout != 3*time.Minute || config.MaxConcurrency != 6 || config.MetadataLimitBytes != 8<<20 {
		t.Fatalf("ProviderConfig=%+v err=%v", config, err)
	}
}

func TestFoundationServiceAuditConfigUsesEffectiveSettings(t *testing.T) {
	service := NewFoundationService(staticSettingsReader{
		"backup_assets.audit_segment_max_events": "4321",
		"backup_assets.audit_segment_max_age":    "36h",
	})
	config, err := service.AuditConfig()
	if err != nil || config.SegmentMaxEvents != 4321 || config.SegmentMaxAge != 36*time.Hour {
		t.Fatalf("AuditConfig=%+v err=%v", config, err)
	}
}

func TestFoundationConfigGettersUseFullEffectiveLeaseAndPublicationValues(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:foundation-publication-config?mode=memory&cache=shared&_loc=UTC"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	reader := settings.NewService(db)
	if err := reader.Update("backup_assets.lease_duration", "71s"); err != nil {
		t.Fatalf("seed lease duration DB value: %v", err)
	}
	if err := reader.Update("backup_assets.lease_heartbeat", "60s"); err != nil {
		t.Fatalf("seed lease heartbeat DB value: %v", err)
	}
	if err := reader.Update("backup_assets.lease_absolute_deadline", "2h"); err != nil {
		t.Fatalf("seed absolute deadline DB value: %v", err)
	}
	t.Setenv("BACKUP_ASSETS_PUBLICATION_MISSING_GRACE", "71s")
	t.Setenv("BACKUP_ASSETS_PUBLICATION_WORKER_CONCURRENCY", "3")
	t.Setenv("BACKUP_ASSETS_MANIFEST_TIMEOUT", "1h")
	service := NewFoundationService(reader)

	leaseConfig, err := service.LeaseConfig()
	if err != nil || leaseConfig.Duration != 71*time.Second || leaseConfig.Heartbeat != 60*time.Second || leaseConfig.AbsoluteDeadline != 2*time.Hour {
		t.Fatalf("LeaseConfig=%+v err=%v", leaseConfig, err)
	}
	providerConfig, err := service.ProviderConfig()
	if err != nil || providerConfig.OperationTimeout != 2*time.Minute || providerConfig.MaxConcurrency != 4 || providerConfig.MetadataLimitBytes != 16777216 {
		t.Fatalf("ProviderConfig=%+v err=%v", providerConfig, err)
	}
	auditConfig, err := service.AuditConfig()
	if err != nil || auditConfig.SegmentMaxEvents != 10000 || auditConfig.SegmentMaxAge != 24*time.Hour {
		t.Fatalf("AuditConfig=%+v err=%v", auditConfig, err)
	}
	publicationConfig, err := service.PublicationConfig()
	if err != nil {
		t.Fatalf("PublicationConfig: %v", err)
	}
	if publicationConfig.ReconcileInterval != 5*time.Minute || publicationConfig.WorkerConcurrency != 3 || publicationConfig.MissingGrace != 71*time.Second ||
		publicationConfig.BackupStreamMaxBytes != 268435456 || publicationConfig.ManifestTimeout != time.Hour || publicationConfig.ManifestMaxBytes != 4294967296 ||
		publicationConfig.ManifestMaxEntries != 10000000 || publicationConfig.ManifestMaxRecordBytes != 1048576 || publicationConfig.ManifestMaxDepth != 4096 ||
		publicationConfig.Rclone.PreflightTTL != 30*time.Minute || publicationConfig.Rclone.PortableDeadline != 24*time.Hour ||
		publicationConfig.Rclone.NativeDeadline != 45*time.Minute || publicationConfig.Rclone.BoundConfigMaxBytes != 65536 ||
		publicationConfig.Rclone.ControlPayloadMaxBytes != 8388608 || publicationConfig.Rclone.FullVerifyMaxBytes != 1099511627776 ||
		publicationConfig.Rclone.ManifestChunkMaxBytes != 8388608 || publicationConfig.Rclone.LowLevelRetries != 3 ||
		publicationConfig.Rclone.StagingOrphanAge != 24*time.Hour || publicationConfig.Rclone.StagingScanLimit != 256 ||
		publicationConfig.Rclone.KMSReadKeyMaxCount != 8 || publicationConfig.Rclone.HealthInterval != 15*time.Minute ||
		publicationConfig.Rclone.HealthBatchSize != 100 || publicationConfig.Rclone.AWSSDKMaxAttempts != 3 {
		t.Fatalf("PublicationConfig=%+v", publicationConfig)
	}
}

func openFoundationEffectiveSettingsTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	name := strings.ReplaceAll(t.Name(), "/", "_")
	db, err := gorm.Open(sqlite.Open("file:"+name+"?mode=memory&cache=shared&_loc=UTC"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func clearFoundationSettingEnvironment(t *testing.T) {
	t.Helper()
	for _, definition := range settings.NewService(nil).Registry() {
		t.Setenv(definition.EnvVar, "")
	}
}

func shortFoundationDeadlineOverrides() map[string]string {
	return map[string]string{
		"backup_assets.enabled":                    "true",
		"backup_assets.lease_duration":             "71s",
		"backup_assets.lease_heartbeat":            "10s",
		"backup_assets.lease_absolute_deadline":    "20m",
		"backup_assets.publication_missing_grace":  "10m",
		"backup_assets.manifest_timeout":           "5m",
		"backup_assets.search_build_timeout":       "5m",
		"backup_assets.processing_attempt_timeout": "5m",
	}
}

func TestFoundationConfigGettersAcceptCompleteShortDeadlineSettings(t *testing.T) {
	clearFoundationSettingEnvironment(t)
	tests := []struct {
		name                   string
		overrides              map[string]string
		wantEnabled            bool
		wantLeaseDuration      time.Duration
		wantLeaseHeartbeat     time.Duration
		wantLeaseDeadline      time.Duration
		wantMissingGrace       time.Duration
		wantManifestTimeout    time.Duration
		wantSearchBuildTimeout time.Duration
		wantProcessingAttempt  time.Duration
	}{
		{
			name:                   "defaults",
			wantEnabled:            true,
			wantLeaseDuration:      5 * time.Minute,
			wantLeaseHeartbeat:     time.Minute,
			wantLeaseDeadline:      168 * time.Hour,
			wantMissingGrace:       30 * time.Minute,
			wantManifestTimeout:    2 * time.Hour,
			wantSearchBuildTimeout: 30 * time.Minute,
			wantProcessingAttempt:  2 * time.Hour,
		},
		{
			name:                   "short deadlines",
			overrides:              shortFoundationDeadlineOverrides(),
			wantEnabled:            true,
			wantLeaseDuration:      71 * time.Second,
			wantLeaseHeartbeat:     10 * time.Second,
			wantLeaseDeadline:      20 * time.Minute,
			wantMissingGrace:       10 * time.Minute,
			wantManifestTimeout:    5 * time.Minute,
			wantSearchBuildTimeout: 5 * time.Minute,
			wantProcessingAttempt:  5 * time.Minute,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			db := openFoundationEffectiveSettingsTestDB(t)
			reader := settings.NewService(db)
			initial, err := reader.BackupAssetSettingsSnapshot()
			if err != nil {
				t.Fatalf("initial Foundation snapshot: %v", err)
			}
			if err := settings.ValidateBackupAssetFoundationConfig(initial); err != nil {
				t.Fatalf("initial Foundation snapshot validation: %v", err)
			}
			if len(testCase.overrides) > 0 {
				if err := reader.UpdateManyContext(context.Background(), testCase.overrides); err != nil {
					t.Fatalf("short-deadline Foundation update: %v", err)
				}
			}
			values, err := reader.BackupAssetSettingsSnapshot()
			if err != nil {
				t.Fatalf("effective Foundation snapshot: %v", err)
			}
			if err := settings.ValidateBackupAssetFoundationConfig(values); err != nil {
				t.Fatalf("effective Foundation snapshot validation: %v", err)
			}

			foundation := NewFoundationService(reader)
			enabled, err := foundation.FeatureEnabled()
			if err != nil {
				t.Fatalf("FeatureEnabled: %v", err)
			}
			retention, err := foundation.RetentionConfig()
			if err != nil {
				t.Fatalf("RetentionConfig: %v", err)
			}
			lease, err := foundation.LeaseConfig()
			if err != nil {
				t.Fatalf("LeaseConfig: %v", err)
			}
			provider, err := foundation.ProviderConfig()
			if err != nil {
				t.Fatalf("ProviderConfig: %v", err)
			}
			catalog, err := foundation.CatalogConfig()
			if err != nil {
				t.Fatalf("CatalogConfig: %v", err)
			}
			detailDays, checkpointDays, err := foundation.AuditRetentionConfig()
			if err != nil {
				t.Fatalf("AuditRetentionConfig: %v", err)
			}
			audit, err := foundation.AuditConfig()
			if err != nil {
				t.Fatalf("AuditConfig: %v", err)
			}
			publication, err := foundation.PublicationConfig()
			if err != nil {
				t.Fatalf("PublicationConfig: %v", err)
			}
			search, overlay, err := foundation.SearchOverlayConfig()
			if err != nil {
				t.Fatalf("SearchOverlayConfig: %v", err)
			}
			processing, err := foundation.ProcessingConfig()
			if err != nil {
				t.Fatalf("ProcessingConfig: %v", err)
			}

			if enabled != testCase.wantEnabled {
				t.Fatalf("FeatureEnabled=%v, want %v", enabled, testCase.wantEnabled)
			}
			if retention.ReconcileInterval != 5*time.Minute || retention.BatchSize != 100 ||
				retention.DrainTimeout != 30*time.Second || provider.OperationTimeout != 2*time.Minute ||
				provider.MaxConcurrency != 4 || provider.MetadataLimitBytes != 16777216 ||
				catalog.BuildTimeout != 30*time.Minute || detailDays != 180 || checkpointDays != 2555 ||
				audit.SegmentMaxEvents != 10000 || audit.SegmentMaxAge != 24*time.Hour ||
				search.Enabled != enabled || overlay.Enabled != enabled {
				t.Fatalf("legacy Foundation getter values retention=%+v provider=%+v catalog=%+v detail=%d checkpoint=%d audit=%+v search=%+v overlay=%+v",
					retention, provider, catalog, detailDays, checkpointDays, audit, search, overlay)
			}
			if lease.Duration != testCase.wantLeaseDuration || lease.Heartbeat != testCase.wantLeaseHeartbeat ||
				lease.AbsoluteDeadline != testCase.wantLeaseDeadline ||
				publication.MissingGrace != testCase.wantMissingGrace ||
				publication.ManifestTimeout != testCase.wantManifestTimeout ||
				search.BuildTimeout != testCase.wantSearchBuildTimeout ||
				processing.AttemptTimeout != testCase.wantProcessingAttempt {
				t.Fatalf("parsed deadline values lease=%+v publication=%+v search=%+v processing=%+v",
					lease, publication, search, processing)
			}
			if catalog.Lease != lease || search.Lease != lease {
				t.Fatalf("coupled lease values diverged: lease=%+v catalog=%+v search=%+v", lease, catalog.Lease, search.Lease)
			}
		})
	}
}

func TestFoundationConfigGettersRejectInvalidSearchTimeout(t *testing.T) {
	invalidCrossField := staticSettingsReader{
		"backup_assets.lease_absolute_deadline":   "20m",
		"backup_assets.publication_missing_grace": "10m",
		"backup_assets.manifest_timeout":          "5m",
		"backup_assets.search_build_timeout":      "30m",
	}
	if _, err := NewFoundationService(invalidCrossField).FeatureEnabled(); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("search build timeout beyond deadline got %v, want ErrInvalidState", err)
	}

	emptySearchDuration := staticSettingsReader{
		"backup_assets.search_query_timeout": "",
	}
	if _, err := NewFoundationService(emptySearchDuration).FeatureEnabled(); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("empty search query timeout got %v, want ErrInvalidState", err)
	}
}

func TestFoundationConfigGettersObserveCommittedUpdates(t *testing.T) {
	clearFoundationSettingEnvironment(t)
	reader := settings.NewService(openFoundationEffectiveSettingsTestDB(t))
	initial, err := reader.BackupAssetSettingsSnapshot()
	if err != nil {
		t.Fatalf("initial Foundation snapshot: %v", err)
	}
	if err := settings.ValidateBackupAssetFoundationConfig(initial); err != nil {
		t.Fatalf("initial Foundation snapshot validation: %v", err)
	}
	foundation := NewFoundationService(reader)
	initialLease, err := foundation.LeaseConfig()
	if err != nil {
		t.Fatalf("initial LeaseConfig: %v", err)
	}
	initialPublication, err := foundation.PublicationConfig()
	if err != nil {
		t.Fatalf("initial PublicationConfig: %v", err)
	}
	initialSearch, _, err := foundation.SearchOverlayConfig()
	if err != nil {
		t.Fatalf("initial SearchOverlayConfig: %v", err)
	}
	initialProcessing, err := foundation.ProcessingConfig()
	if err != nil {
		t.Fatalf("initial ProcessingConfig: %v", err)
	}

	short := shortFoundationDeadlineOverrides()
	if err := reader.UpdateManyContext(context.Background(), short); err != nil {
		t.Fatalf("commit short Foundation settings: %v", err)
	}
	updatedLease, err := foundation.LeaseConfig()
	if err != nil {
		t.Fatalf("updated LeaseConfig: %v", err)
	}
	updatedPublication, err := foundation.PublicationConfig()
	if err != nil {
		t.Fatalf("updated PublicationConfig: %v", err)
	}
	updatedSearch, _, err := foundation.SearchOverlayConfig()
	if err != nil {
		t.Fatalf("updated SearchOverlayConfig: %v", err)
	}
	updatedProcessing, err := foundation.ProcessingConfig()
	if err != nil {
		t.Fatalf("updated ProcessingConfig: %v", err)
	}
	if updatedLease.AbsoluteDeadline != 20*time.Minute || updatedPublication.MissingGrace != 10*time.Minute ||
		updatedPublication.ManifestTimeout != 5*time.Minute || updatedSearch.BuildTimeout != 5*time.Minute ||
		updatedProcessing.AttemptTimeout != 5*time.Minute {
		t.Fatalf("Foundation getter did not observe committed short settings: lease=%+v publication=%+v search=%+v processing=%+v",
			updatedLease, updatedPublication, updatedSearch, updatedProcessing)
	}

	restore := make(map[string]string, len(short))
	for key := range short {
		restore[key] = initial[key]
	}
	if err := reader.UpdateManyContext(context.Background(), restore); err != nil {
		t.Fatalf("restore Foundation settings: %v", err)
	}
	restoredLease, err := foundation.LeaseConfig()
	if err != nil {
		t.Fatalf("restored LeaseConfig: %v", err)
	}
	restoredPublication, err := foundation.PublicationConfig()
	if err != nil {
		t.Fatalf("restored PublicationConfig: %v", err)
	}
	restoredSearch, _, err := foundation.SearchOverlayConfig()
	if err != nil {
		t.Fatalf("restored SearchOverlayConfig: %v", err)
	}
	restoredProcessing, err := foundation.ProcessingConfig()
	if err != nil {
		t.Fatalf("restored ProcessingConfig: %v", err)
	}
	if restoredLease != initialLease || restoredPublication != initialPublication ||
		restoredSearch != initialSearch ||
		restoredProcessing.AttemptTimeout != initialProcessing.AttemptTimeout ||
		restoredProcessing.PullLease != initialProcessing.PullLease ||
		restoredProcessing.PullHeartbeat != initialProcessing.PullHeartbeat ||
		restoredProcessing.RetryMax != initialProcessing.RetryMax ||
		restoredProcessing.Updater.Enabled != initialProcessing.Updater.Enabled {
		t.Fatalf("Foundation getter did not observe restored settings: lease=%+v/%+v publication=%+v/%+v search=%+v/%+v processing=%+v/%+v",
			restoredLease, initialLease, restoredPublication, initialPublication,
			restoredSearch, initialSearch, restoredProcessing, initialProcessing)
	}
}

const foundationLegacyCallbacksHelperEnv = "XIRANG_TEST_FOUNDATION_LEGACY_CALLBACKS_HELPER"

func TestFoundationLegacyCallbacksCompleteWhileMutationHeld(t *testing.T) {
	if os.Getenv(foundationLegacyCallbacksHelperEnv) == "1" {
		runFoundationLegacyCallbacksHelper(t)
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	cmd := exec.Command(executable, "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), foundationLegacyCallbacksHelperEnv+"=1")
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start Foundation callback helper: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Foundation callback helper failed: %v\n%s", err, output.String())
		}
	case <-timer.C:
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("Foundation legacy callback blocked while mutation gate was held\n%s", output.String())
	}
}

func runFoundationLegacyCallbacksHelper(t *testing.T) {
	t.Helper()
	clearFoundationSettingEnvironment(t)
	db := openFoundationEffectiveSettingsTestDB(t)
	reader := settings.NewService(db)
	foundation := NewFoundationService(reader)
	err := reader.WithBackupAssetMutation(context.Background(), func(current map[string]string) error {
		if len(current) == 0 {
			return errors.New("Foundation mutation callback received no current settings")
		}
		lease, err := foundation.LeaseConfig()
		if err != nil {
			return err
		}
		provider, err := foundation.ProviderConfig()
		if err != nil {
			return err
		}
		publication, err := foundation.PublicationConfig()
		if err != nil {
			return err
		}
		audit, err := foundation.AuditConfig()
		if err != nil {
			return err
		}
		if lease.Duration != 5*time.Minute || provider.OperationTimeout != 2*time.Minute ||
			publication.ManifestTimeout != 2*time.Hour || audit.SegmentMaxEvents != 10000 {
			return errors.New("Foundation legacy callback parsed unexpected settings")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("complete Foundation legacy callbacks: %v", err)
	}
	_, _ = os.Stdout.WriteString("foundation-legacy-callbacks-done\n")
}

func TestFoundationCatalogConfigUsesRegisteredSettingsAndBounds(t *testing.T) {
	reader := staticSettingsReader{
		"backup_assets.enabled":                       "true",
		"backup_assets.catalog_batch_size":            "4096",
		"backup_assets.catalog_build_timeout":         "45m",
		"backup_assets.repository_reconcile_interval": "11m",
		"backup_assets.provider_max_concurrency":      "7",
		"backup_assets.manifest_max_entries":          "9000000",
		"backup_assets.lease_duration":                "4m",
		"backup_assets.lease_heartbeat":               "30s",
		"backup_assets.lease_absolute_deadline":       "3h",
	}
	config, err := NewFoundationService(reader).CatalogConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !config.Enabled || config.BatchSize != 4096 || config.BuildTimeout != 45*time.Minute ||
		config.ReconcileInterval != 11*time.Minute || config.MaxConcurrency != 7 || config.MaxEntries != 9000000 ||
		config.Lease.Duration != 4*time.Minute || config.Lease.Heartbeat != 30*time.Second || config.Lease.AbsoluteDeadline != 3*time.Hour {
		t.Fatalf("CatalogConfig=%+v", config)
	}

	reader["backup_assets.catalog_batch_size"] = "0"
	if _, err := NewFoundationService(reader).CatalogConfig(); err == nil {
		t.Fatal("invalid Catalog batch size was accepted")
	}
	reader["backup_assets.catalog_batch_size"] = "4096"
	reader["backup_assets.lease_heartbeat"] = "5m"
	if _, err := NewFoundationService(reader).CatalogConfig(); err == nil {
		t.Fatal("Catalog heartbeat outside lease duration was accepted")
	}
}

func TestFoundationRetentionConfigUsesRegisteredSettingsAndBounds(t *testing.T) {
	reader := staticSettingsReader{
		"backup_assets.enabled":                      "true",
		"backup_assets.retention_reconcile_interval": "7m",
		"backup_assets.retention_batch_size":         "73",
		"backup_assets.retention_drain_timeout":      "45s",
	}
	config, err := NewFoundationService(reader).RetentionConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !config.Enabled || config.ReconcileInterval != 7*time.Minute || config.BatchSize != 73 || config.DrainTimeout != 45*time.Second {
		t.Fatalf("RetentionConfig=%+v", config)
	}

	reader["backup_assets.retention_batch_size"] = "0"
	if _, err := NewFoundationService(reader).RetentionConfig(); err == nil {
		t.Fatal("invalid retention batch size was accepted")
	}
}

func TestFoundationSearchConfigAndOverlayConfigUseOneSnapshot(t *testing.T) {
	values := cloneFoundationTestValues(staticFoundationDefaults)
	for key, value := range map[string]string{
		"backup_assets.enabled":                   "true",
		"backup_assets.search_reconcile_interval": "45s",
		"backup_assets.search_build_timeout":      "25m",
		"backup_assets.search_batch_size":         "750",
		"backup_assets.search_max_concurrency":    "3",
		"backup_assets.search_ast_max_depth":      "7",
		"backup_assets.search_ast_max_nodes":      "70",
		"backup_assets.search_values_per_node":    "24",
		"backup_assets.search_body_max_bytes":     "32768",
		"backup_assets.search_value_max_bytes":    "2048",
		"backup_assets.search_candidate_limit":    "15000",
		"backup_assets.search_query_timeout":      "4s",
		"backup_assets.search_page_size_max":      "250",
		"backup_assets.search_suggestion_limit":   "15",
		"backup_assets.saved_search_quota":        "120",
		"backup_assets.favorite_quota":            "6000",
		"backup_assets.tag_definition_quota":      "150",
		"backup_assets.tag_assignment_quota":      "12000",
		"backup_assets.overlay_bulk_max_items":    "300",
		"backup_assets.overlay_label_max_bytes":   "512",
		"backup_assets.recent_quota":              "12000",
		"backup_assets.recent_retention":          "1440h",
		"backup_assets.recent_writes_per_minute":  "240",
		"backup_assets.idempotency_ttl":           "48h",
		"backup_assets.idempotency_key_max_bytes": "192",
		"backup_assets.lease_duration":            "4m",
		"backup_assets.lease_heartbeat":           "30s",
		"backup_assets.lease_absolute_deadline":   "3h",
		"backup_assets.manifest_max_entries":      "9000000",
	} {
		values[key] = value
	}
	reader := &snapshotSettingsReader{values: values}
	searchConfig, overlayConfig, err := NewFoundationService(reader).SearchOverlayConfig()
	if err != nil {
		t.Fatalf("SearchOverlayConfig: %v", err)
	}
	if !searchConfig.Enabled || searchConfig.ReconcileInterval != 45*time.Second || searchConfig.BuildTimeout != 25*time.Minute ||
		searchConfig.BatchSize != 750 || searchConfig.MaxConcurrency != 3 || searchConfig.ASTMaxDepth != 7 ||
		searchConfig.ASTMaxNodes != 70 || searchConfig.ValuesPerNode != 24 || searchConfig.BodyMaxBytes != 32768 ||
		searchConfig.ValueMaxBytes != 2048 || searchConfig.CandidateLimit != 15000 || searchConfig.QueryTimeout != 4*time.Second ||
		searchConfig.PageSizeMax != 250 || searchConfig.SuggestionLimit != 15 || searchConfig.MaxDocuments != 9000000 ||
		searchConfig.Lease.Duration != 4*time.Minute || searchConfig.Lease.Heartbeat != 30*time.Second || searchConfig.Lease.AbsoluteDeadline != 3*time.Hour {
		t.Fatalf("SearchConfig=%+v", searchConfig)
	}
	if !overlayConfig.Enabled || overlayConfig.SavedSearchQuota != 120 || overlayConfig.FavoriteQuota != 6000 ||
		overlayConfig.TagDefinitionQuota != 150 || overlayConfig.TagAssignmentQuota != 12000 || overlayConfig.BulkMaxItems != 300 ||
		overlayConfig.LabelMaxBytes != 512 || overlayConfig.RecentQuota != 12000 || overlayConfig.RecentRetention != 1440*time.Hour ||
		overlayConfig.RecentWritesPerMinute != 240 || overlayConfig.IdempotencyTTL != 48*time.Hour || overlayConfig.IdempotencyKeyMaxBytes != 192 {
		t.Fatalf("OverlayConfig=%+v", overlayConfig)
	}
	if reader.effectiveReads != 0 || reader.snapshotReads != 1 {
		t.Fatalf("combined config mixed per-key reads: effective=%d snapshot=%d", reader.effectiveReads, reader.snapshotReads)
	}

	reader.set("backup_assets.search_page_size_max", "275")
	nextSearch, _, err := NewFoundationService(reader).SearchOverlayConfig()
	if err != nil || nextSearch.PageSizeMax != 275 {
		t.Fatalf("dynamic snapshot was not re-read: config=%+v err=%v", nextSearch, err)
	}
}

func TestFoundationSearchConfigAndOverlayConfigRequireCompleteSnapshotPort(t *testing.T) {
	service := NewFoundationService(staticSettingsReader{})
	if _, _, err := service.SearchOverlayConfig(); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("reader without snapshot port got %v, want ErrInvalidState", err)
	}

	reader := &snapshotSettingsReader{values: cloneFoundationTestValues(staticFoundationDefaults)}
	delete(reader.values, "backup_assets.search_candidate_limit")
	if _, _, err := NewFoundationService(reader).SearchOverlayConfig(); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("incomplete snapshot got %v, want ErrInvalidState", err)
	}
}

func TestFoundationContentConfigUsesOneAtomicSnapshot(t *testing.T) {
	values := cloneFoundationTestValues(staticFoundationDefaults)
	for key, value := range map[string]string{
		"backup_assets.enabled":                                "true",
		"backup_assets.content_preview_ttl":                    "3m",
		"backup_assets.content_media_ttl":                      "20m",
		"backup_assets.content_idle_ttl":                       "45s",
		"backup_assets.content_write_idle_timeout":             "25s",
		"backup_assets.content_ticket_timeout":                 "15s",
		"backup_assets.content_request_max_bytes":              "33554432",
		"backup_assets.content_cumulative_max_bytes":           "268435456",
		"backup_assets.content_max_requests":                   "128",
		"backup_assets.content_grant_max_in_flight":            "2",
		"backup_assets.content_user_max_concurrency":           "3",
		"backup_assets.content_provider_max_concurrency":       "3",
		"backup_assets.content_global_max_concurrency":         "12",
		"backup_assets.content_rate_window":                    "2m",
		"backup_assets.content_user_window_bytes":              "536870912",
		"backup_assets.content_provider_window_bytes":          "2147483648",
		"backup_assets.content_global_window_bytes":            "4294967296",
		"backup_assets.content_user_window_requests":           "512",
		"backup_assets.content_provider_window_requests":       "2048",
		"backup_assets.content_global_window_requests":         "4096",
		"backup_assets.content_classification_scan_bytes":      "131072",
		"backup_assets.content_text_preview_bytes":             "524288",
		"backup_assets.content_hex_preview_bytes":              "32768",
		"backup_assets.content_raster_max_pixels":              "50000000",
		"backup_assets.content_memory_object_bytes":            "2097152",
		"backup_assets.content_memory_user_bytes":              "8388608",
		"backup_assets.content_memory_provider_bytes":          "16777216",
		"backup_assets.content_memory_global_bytes":            "33554432",
		"backup_assets.content_cache_enabled":                  "false",
		"backup_assets.content_cache_root":                     "/var/cache/xirang/content-test",
		"backup_assets.content_cache_chunk_bytes":              "524288",
		"backup_assets.content_cache_object_bytes":             "268435456",
		"backup_assets.content_cache_user_bytes":               "1073741824",
		"backup_assets.content_cache_provider_bytes":           "2147483648",
		"backup_assets.content_cache_global_bytes":             "4294967296",
		"backup_assets.content_cache_object_files":             "1024",
		"backup_assets.content_cache_user_files":               "2048",
		"backup_assets.content_cache_provider_files":           "4096",
		"backup_assets.content_cache_global_files":             "8192",
		"backup_assets.content_cache_idle_ttl":                 "10m",
		"backup_assets.content_cache_absolute_ttl":             "90m",
		"backup_assets.content_reconcile_interval":             "45s",
		"backup_assets.content_reconcile_batch_size":           "80",
		"backup_assets.content_audit_backlog_max":              "5000",
		"backup_assets.content_allow_insecure_loopback":        "true",
		"backup_assets.content_allow_insecure_private_network": "true",
		"backup_assets.provider_max_concurrency":               "4",
	} {
		values[key] = value
	}
	reader := &snapshotSettingsReader{values: values}
	config, err := NewFoundationService(reader).ContentConfig()
	if err != nil {
		t.Fatalf("ContentConfig: %v", err)
	}
	if !config.Enabled || config.PreviewTTL != 3*time.Minute || config.MediaTTL != 20*time.Minute ||
		config.IdleTTL != 45*time.Second || config.WriteIdleTimeout != 25*time.Second || config.TicketTimeout != 15*time.Second ||
		config.RequestMaxBytes != 33554432 || config.CumulativeMaxBytes != 268435456 || config.MaxRequests != 128 ||
		config.GrantMaxInFlight != 2 || config.RateWindow != 2*time.Minute {
		t.Fatalf("ContentConfig core=%+v", config)
	}
	if config.User.MaxConcurrency != 3 || config.User.WindowBytes != 536870912 || config.User.WindowRequests != 512 ||
		config.Provider.MaxConcurrency != 3 || config.Provider.WindowBytes != 2147483648 || config.Provider.WindowRequests != 2048 ||
		config.Global.MaxConcurrency != 12 || config.Global.WindowBytes != 4294967296 || config.Global.WindowRequests != 4096 {
		t.Fatalf("ContentConfig scopes=%+v %+v %+v", config.User, config.Provider, config.Global)
	}
	if config.ClassificationScanBytes != 131072 || config.TextPreviewBytes != 524288 || config.HexPreviewBytes != 32768 ||
		config.RasterMaxPixels != 50000000 || config.Memory.ObjectBytes != 2097152 || config.Memory.UserBytes != 8388608 ||
		config.Memory.ProviderBytes != 16777216 || config.Memory.GlobalBytes != 33554432 {
		t.Fatalf("ContentConfig renderer/memory=%+v", config)
	}
	if config.Cache.Enabled || config.Cache.Root != "/var/cache/xirang/content-test" || config.Cache.ChunkBytes != 524288 ||
		config.Cache.ObjectBytes != 268435456 || config.Cache.UserBytes != 1073741824 ||
		config.Cache.ProviderBytes != 2147483648 || config.Cache.GlobalBytes != 4294967296 ||
		config.Cache.ObjectFiles != 1024 || config.Cache.UserFiles != 2048 || config.Cache.ProviderFiles != 4096 ||
		config.Cache.GlobalFiles != 8192 || config.Cache.IdleTTL != 10*time.Minute || config.Cache.AbsoluteTTL != 90*time.Minute {
		t.Fatalf("ContentConfig cache=%+v", config.Cache)
	}
	if config.ReconcileInterval != 45*time.Second || config.ReconcileBatchSize != 80 || config.AuditBacklogMax != 5000 ||
		!config.AllowInsecureLoopback || !config.AllowInsecurePrivateNetwork {
		t.Fatalf("ContentConfig lifecycle=%+v", config)
	}
	if reader.effectiveReads != 0 || reader.snapshotReads != 1 {
		t.Fatalf("ContentConfig mixed per-key reads: effective=%d snapshot=%d", reader.effectiveReads, reader.snapshotReads)
	}
}

func TestFoundationContentConfigRequiresCompleteAtomicSnapshot(t *testing.T) {
	if _, err := NewFoundationService(staticSettingsReader{}).ContentConfig(); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("reader without snapshot port got %v, want ErrInvalidState", err)
	}
	reader := &snapshotSettingsReader{values: cloneFoundationTestValues(staticFoundationDefaults)}
	delete(reader.values, "backup_assets.content_ticket_timeout")
	if _, err := NewFoundationService(reader).ContentConfig(); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("incomplete content snapshot got %v, want ErrInvalidState", err)
	}
}

func TestFoundationProcessingConfigUsesOneAtomicSnapshot(t *testing.T) {
	values := cloneFoundationTestValues(staticFoundationDefaults)
	for key, value := range map[string]string{
		"backup_assets.enabled":                                    "true",
		"backup_assets.processing_queue_max":                       "8000",
		"backup_assets.processing_interactive_slots":               "3",
		"backup_assets.processing_background_slots":                "4",
		"backup_assets.processing_pull_lease":                      "120s",
		"backup_assets.processing_pull_heartbeat":                  "30s",
		"backup_assets.processing_attempt_timeout":                 "3h",
		"backup_assets.processing_retry_max":                       "7",
		"backup_assets.processing_retry_base":                      "10s",
		"backup_assets.processing_retry_max_delay":                 "20m",
		"backup_assets.processing_input_request_max_bytes":         "33554432",
		"backup_assets.processing_input_cumulative_max_bytes":      "1073741824",
		"backup_assets.processing_input_max_requests":              "400",
		"backup_assets.processing_input_max_in_flight":             "3",
		"backup_assets.processing_sink_max_artifacts":              "16",
		"backup_assets.processing_sink_artifact_max_bytes":         "268435456",
		"backup_assets.processing_sink_total_max_bytes":            "805306368",
		"backup_assets.processing_protocol_json_max_bytes":         "32768",
		"backup_assets.processing_secret_classify":                 "true",
		"backup_assets.processing_backfill_paused":                 "false",
		"backup_assets.processing_backfill_batch_size":             "250",
		"backup_assets.processing_backfill_jobs_per_hour":          "2400",
		"backup_assets.processing_backfill_bytes_per_hour":         "21474836480",
		"backup_assets.processing_backfill_provider_concurrency":   "3",
		"backup_assets.processing_backfill_capability_concurrency": "2",
		"backup_assets.processing_backfill_recent_window":          "336h",
		"backup_assets.processing_backfill_history_aging_step":     "12h",
		"backup_assets.worker_local_enabled":                       "true",
		"backup_assets.worker_local_socket":                        "/run/xirang/asset-worker-test.sock",
		"backup_assets.worker_remote_enabled":                      "false",
		"backup_assets.worker_updater_enabled":                     "true",
		"backup_assets.worker_updater_online_enabled":              "true",
		"backup_assets.worker_updater_online_origins":              "https://bundles.example.internal:443,https://signatures.example.internal:443",
		"backup_assets.derived_store_root":                         "/var/lib/xirang-asset-runtime/test-derived",
		"backup_assets.derived_store_chunk_bytes":                  "524288",
		"backup_assets.derived_store_blob_max_bytes":               "2147483648",
		"backup_assets.derived_store_global_max_bytes":             "68719476736",
		"backup_assets.derived_store_reconcile_interval":           "10m",
		"backup_assets.derived_store_reconcile_batch_size":         "128",
	} {
		values[key] = value
	}
	reader := &snapshotSettingsReader{values: values}
	config, err := NewFoundationService(reader).ProcessingConfig()
	if err != nil {
		t.Fatalf("ProcessingConfig: %v", err)
	}
	if !config.Enabled || config.QueueMax != 8000 || config.InteractiveSlots != 3 || config.BackgroundSlots != 4 ||
		config.PullLease != 120*time.Second || config.PullHeartbeat != 30*time.Second || config.AttemptTimeout != 3*time.Hour ||
		config.RetryMax != 7 || config.RetryBase != 10*time.Second || config.RetryMaxDelay != 20*time.Minute {
		t.Fatalf("ProcessingConfig coordinator/retry=%+v", config)
	}
	if config.Input.RequestMaxBytes != 33554432 || config.Input.CumulativeMaxBytes != 1073741824 ||
		config.Input.MaxRequests != 400 || config.Input.MaxInFlight != 3 {
		t.Fatalf("ProcessingConfig input=%+v", config.Input)
	}
	if config.Sink.MaxArtifacts != 16 || config.Sink.ArtifactMaxBytes != 268435456 || config.Sink.TotalMaxBytes != 805306368 ||
		config.ProtocolJSONMaxBytes != 32768 {
		t.Fatalf("ProcessingConfig sink/protocol=%+v", config)
	}
	if !config.SecretClassify || config.Backfill.Paused || config.Backfill.BatchSize != 250 || config.Backfill.JobsPerHour != 2400 ||
		config.Backfill.BytesPerHour != 21474836480 || config.Backfill.ProviderConcurrency != 3 ||
		config.Backfill.CapabilityConcurrency != 2 || config.Backfill.RecentWindow != 336*time.Hour ||
		config.Backfill.HistoryAgingStep != 12*time.Hour {
		t.Fatalf("ProcessingConfig policy=%+v secret=%v", config.Backfill, config.SecretClassify)
	}
	if !config.Updater.Enabled || !config.Updater.OnlineEnabled || !reflect.DeepEqual(config.Updater.OnlineOrigins, []string{
		"https://bundles.example.internal:443", "https://signatures.example.internal:443",
	}) {
		t.Fatalf("ProcessingConfig updater=%+v", config.Updater)
	}
	if !config.LocalWorker.Enabled || config.LocalWorker.Socket != "/run/xirang/asset-worker-test.sock" || config.RemoteWorker.Enabled ||
		config.RemoteWorker.ListenAddress != "" || config.RemoteWorker.ServerCertFile != "" || config.RemoteWorker.ServerKeyFile != "" ||
		config.RemoteWorker.ClientCAFile != "" || config.RemoteWorker.TrustDomain != "" {
		t.Fatalf("ProcessingConfig transports=%+v %+v", config.LocalWorker, config.RemoteWorker)
	}
	if config.DerivedStore.Root != "/var/lib/xirang-asset-runtime/test-derived" || config.DerivedStore.ChunkBytes != 524288 ||
		config.DerivedStore.BlobMaxBytes != 2147483648 || config.DerivedStore.GlobalMaxBytes != 68719476736 ||
		config.DerivedStore.ReconcileInterval != 10*time.Minute || config.DerivedStore.ReconcileBatchSize != 128 {
		t.Fatalf("ProcessingConfig derived=%+v", config.DerivedStore)
	}
	if reader.effectiveReads != 0 || reader.snapshotReads != 1 {
		t.Fatalf("ProcessingConfig mixed per-key reads: effective=%d snapshot=%d", reader.effectiveReads, reader.snapshotReads)
	}
}

func TestFoundationProcessingConfigRequiresCompleteAtomicSnapshot(t *testing.T) {
	if _, err := NewFoundationService(staticSettingsReader{}).ProcessingConfig(); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("reader without snapshot port got %v, want ErrInvalidState", err)
	}
	reader := &snapshotSettingsReader{values: cloneFoundationTestValues(staticFoundationDefaults)}
	delete(reader.values, "backup_assets.processing_pull_lease")
	if _, err := NewFoundationService(reader).ProcessingConfig(); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("incomplete processing snapshot got %v, want ErrInvalidState", err)
	}
}

func TestFoundationExportConfigUsesOneAtomicSnapshot(t *testing.T) {
	values := cloneFoundationTestValues(staticFoundationDefaults)
	for key, value := range map[string]string{
		"backup_assets.export.enabled":                     "true",
		"backup_assets.export.root":                        "/var/lib/xirang-asset-runtime/test-export",
		"backup_assets.export.default_profile":             "tar_gzip_v1",
		"backup_assets.export.chunk_bytes":                 "524288",
		"backup_assets.export.max_items":                   "5000",
		"backup_assets.export.max_source_points":           "64",
		"backup_assets.export.max_item_bytes":              "1073741824",
		"backup_assets.export.max_logical_bytes":           "8589934592",
		"backup_assets.export.max_provider_bytes":          "17179869184",
		"backup_assets.export.max_ciphertext_bytes":        "10737418240",
		"backup_assets.export.user_active_jobs":            "2",
		"backup_assets.export.global_active_jobs":          "6",
		"backup_assets.export.worker_concurrency":          "3",
		"backup_assets.export.max_open_readers":            "2",
		"backup_assets.export.max_duration":                "90m",
		"backup_assets.export.max_attempts":                "4",
		"backup_assets.export.retry_base":                  "10s",
		"backup_assets.export.retry_max_delay":             "4m",
		"backup_assets.export.lease_ttl":                   "120s",
		"backup_assets.export.lease_renew_margin":          "30s",
		"backup_assets.export.ready_ttl":                   "12h",
		"backup_assets.export.summary_ttl":                 "1000h",
		"backup_assets.export.ticket_ttl":                  "3m",
		"backup_assets.export.ticket_max_requests":         "128",
		"backup_assets.export.ticket_max_in_flight":        "2",
		"backup_assets.export.ticket_max_cumulative_bytes": "21474836480",
		"backup_assets.export.user_store_quota":            "21474836480",
		"backup_assets.export.store_quota":                 "68719476736",
		"backup_assets.export.gc_cadence":                  "2m",
		"backup_assets.export.reconcile_batch_size":        "80",
		"backup_assets.archive.member_ttl":                 "30m",
		"backup_assets.archive.max_expanded_bytes":         "4294967296",
		"backup_assets.archive.member_max_bytes":           "134217728",
		"backup_assets.archive.max_entries":                "50000",
		"backup_assets.archive.max_depth":                  "10",
		"backup_assets.archive.max_compression_ratio":      "50",
		"backup_assets.archive.max_duration":               "5m",
	} {
		values[key] = value
	}
	reader := &snapshotSettingsReader{values: values}
	config, err := NewFoundationService(reader).ExportConfig()
	if err != nil {
		t.Fatalf("ExportConfig: %v", err)
	}
	if !config.Enabled || config.Root != "/var/lib/xirang-asset-runtime/test-export" || config.DefaultProfile != "tar_gzip_v1" ||
		config.ChunkBytes != 524288 || config.MaxItems != 5000 || config.MaxSourcePoints != 64 ||
		config.MaxItemBytes != 1073741824 || config.MaxLogicalBytes != 8589934592 ||
		config.MaxProviderBytes != 17179869184 || config.MaxCiphertextBytes != 10737418240 ||
		config.UserActiveJobs != 2 || config.GlobalActiveJobs != 6 || config.WorkerConcurrency != 3 || config.MaxOpenReaders != 2 {
		t.Fatalf("ExportConfig limits=%+v", config)
	}
	if config.MaxDuration != 90*time.Minute || config.MaxAttempts != 4 || config.RetryBase != 10*time.Second ||
		config.RetryMaxDelay != 4*time.Minute || config.LeaseTTL != 2*time.Minute || config.LeaseRenewMargin != 30*time.Second ||
		config.ReadyTTL != 12*time.Hour || config.SummaryTTL != 1000*time.Hour || config.GCCadence != 2*time.Minute ||
		config.ReconcileBatchSize != 80 || config.IdempotencyTTL != 24*time.Hour || config.IdempotencyKeyMaxBytes != 128 {
		t.Fatalf("ExportConfig lifecycle=%+v", config)
	}
	if config.Ticket.TTL != 3*time.Minute || config.Ticket.MaxRequests != 128 || config.Ticket.MaxInFlight != 2 ||
		config.Ticket.MaxCumulativeBytes != 21474836480 || config.Quota.UserStoreBytes != 21474836480 ||
		config.Quota.GlobalStoreBytes != 68719476736 {
		t.Fatalf("ExportConfig delivery/quota=%+v", config)
	}
	if config.Archive.MemberTTL != 30*time.Minute || config.Archive.MaxExpandedBytes != 4294967296 ||
		config.Archive.MemberMaxBytes != 134217728 || config.Archive.MaxEntries != 50000 || config.Archive.MaxDepth != 10 ||
		config.Archive.MaxCompressionRatio != 50 || config.Archive.MaxDuration != 5*time.Minute {
		t.Fatalf("ExportConfig archive=%+v", config.Archive)
	}
	if reader.effectiveReads != 0 || reader.snapshotReads != 1 {
		t.Fatalf("ExportConfig mixed per-key reads: effective=%d snapshot=%d", reader.effectiveReads, reader.snapshotReads)
	}
}

func TestFoundationExportConfigRequiresCompleteAtomicSnapshot(t *testing.T) {
	if _, err := NewFoundationService(staticSettingsReader{}).ExportConfig(); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("reader without snapshot port got %v, want ErrInvalidState", err)
	}
	reader := &snapshotSettingsReader{values: cloneFoundationTestValues(staticFoundationDefaults)}
	delete(reader.values, "backup_assets.export.ticket_ttl")
	if _, err := NewFoundationService(reader).ExportConfig(); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("incomplete Export snapshot got %v, want ErrInvalidState", err)
	}
}

func TestRecoveryAuthorizationReceiptSettingsDeadlineOrdering(t *testing.T) {
	values := cloneFoundationTestValues(staticFoundationDefaults)
	for key, value := range map[string]string{
		"backup_assets.recovery.receipt_replay_ttl":        "30m",
		"backup_assets.recovery.write_grant_ttl":           "25m",
		"backup_assets.recovery.delete_grant_ttl":          "20m",
		"backup_assets.recovery.receipt_reaper_cadence":    "45s",
		"backup_assets.recovery.receipt_reaper_batch_size": "73",
	} {
		values[key] = value
	}
	reader := &snapshotSettingsReader{values: values}
	config, err := callRecoveryAuthorizationConfig(t, NewFoundationService(reader))
	if err != nil {
		t.Fatalf("RecoveryAuthorizationConfig: %v", err)
	}
	for field, want := range map[string]any{
		"ReceiptReplayTTL":       30 * time.Minute,
		"WriteGrantTTL":          25 * time.Minute,
		"DeleteGrantTTL":         20 * time.Minute,
		"ReceiptReaperCadence":   45 * time.Second,
		"ReceiptReaperBatchSize": 73,
	} {
		got := config.FieldByName(field)
		if !got.IsValid() || !reflect.DeepEqual(got.Interface(), want) {
			t.Errorf("RecoveryAuthorizationConfig.%s=%v, want %v", field, valueOfReflectField(got), want)
		}
	}
	if reader.effectiveReads != 0 || reader.snapshotReads != 1 {
		t.Fatalf("RecoveryAuthorizationConfig mixed per-key reads: effective=%d snapshot=%d", reader.effectiveReads, reader.snapshotReads)
	}

	invalid := map[string]string{
		"backup_assets.recovery.write_grant_ttl":           "31m",
		"backup_assets.recovery.delete_grant_ttl":          "31m",
		"backup_assets.recovery.receipt_reaper_cadence":    "0s",
		"backup_assets.recovery.receipt_reaper_batch_size": "0",
	}
	for key, value := range invalid {
		t.Run(key, func(t *testing.T) {
			candidate := cloneFoundationTestValues(values)
			candidate[key] = value
			if _, err := callRecoveryAuthorizationConfig(t, NewFoundationService(&snapshotSettingsReader{values: candidate})); err == nil {
				t.Fatalf("unsafe Recovery authorization setting %s=%q was accepted", key, value)
			}
		})
	}
}

func TestFoundationRecoveryConfigParsesManagedRuntimeSnapshot(t *testing.T) {
	values := cloneFoundationTestValues(staticFoundationDefaults)
	for key, value := range map[string]string{
		"backup_assets.recovery.enabled":                      "true",
		"backup_assets.recovery.preflight_ttl":                "8m",
		"backup_assets.recovery.max_selection_items":          "4000",
		"backup_assets.recovery.max_logical_bytes":            "8589934592",
		"backup_assets.recovery.worker_concurrency":           "3",
		"backup_assets.recovery.lease_ttl":                    "2m",
		"backup_assets.recovery.lease_renew_margin":           "30s",
		"backup_assets.recovery.takeover_cadence":             "20s",
		"backup_assets.recovery.retry_base":                   "4s",
		"backup_assets.recovery.retry_max_delay":              "2m",
		"backup_assets.recovery.scan_limit":                   "80",
		"backup_assets.recovery.execution_timeout":            "3h",
		"backup_assets.recovery.result_default_ttl":           "2h",
		"backup_assets.recovery.result_retain_hard_cap":       "12h",
		"backup_assets.recovery.result_read_permit_ttl":       "90s",
		"backup_assets.recovery.result_drain_timeout":         "20s",
		"backup_assets.recovery.cleanup_cadence":              "3m",
		"backup_assets.recovery.cleanup_batch_size":           "60",
		"backup_assets.recovery.cleanup_lease_ttl":            "3m",
		"backup_assets.recovery.cleanup_retry_base":           "10s",
		"backup_assets.recovery.cleanup_retry_max_delay":      "5m",
		"backup_assets.recovery.reconciliation_finding_limit": "70",
	} {
		values[key] = value
	}
	config, err := NewFoundationService(&snapshotSettingsReader{values: values}).RecoveryConfig()
	if err != nil {
		t.Fatalf("RecoveryConfig: %v", err)
	}
	if !config.Enabled || config.PreflightTTL != 8*time.Minute ||
		config.MaxSelectionItems != 4000 || config.MaxLogicalBytes != 8589934592 ||
		config.WorkerConcurrency != 3 || config.LeaseTTL != 2*time.Minute ||
		config.LeaseRenewMargin != 30*time.Second || config.TakeoverCadence != 20*time.Second ||
		config.RetryBase != 4*time.Second || config.RetryMaxDelay != 2*time.Minute || config.ScanLimit != 80 ||
		config.ExecutionTimeout != 3*time.Hour ||
		config.ResultDefaultTTL != 2*time.Hour || config.ResultRetainHardCap != 12*time.Hour ||
		config.ResultReadPermitTTL != 90*time.Second || config.ResultDrainTimeout != 20*time.Second ||
		config.CleanupCadence != 3*time.Minute || config.CleanupBatchSize != 60 ||
		config.CleanupLeaseTTL != 3*time.Minute || config.CleanupRetryBase != 10*time.Second ||
		config.CleanupRetryMaxDelay != 5*time.Minute || config.ReconciliationFindingLimit != 70 {
		t.Fatalf("RecoveryConfig=%+v", config)
	}
}

func TestRecoveryPolicyConfigOwnsEveryParsedValue(t *testing.T) {
	values := cloneFoundationTestValues(staticFoundationDefaults)
	values["backup_assets.recovery.preflight_ttl"] = "7m"
	values["backup_assets.recovery.max_selection_items"] = "321"
	values["backup_assets.recovery.max_logical_bytes"] = "987654321"
	values["backup_assets.recovery.lease_renew_margin"] = "17s"
	values["backup_assets.recovery.execution_timeout"] = "75m"
	values["backup_assets.recovery.reconciliation_finding_limit"] = "43"

	config, err := NewFoundationService(&snapshotSettingsReader{values: values}).RecoveryConfig()
	if err != nil {
		t.Fatalf("RecoveryConfig: %v", err)
	}
	if config.PreflightTTL != 7*time.Minute || config.MaxSelectionItems != 321 ||
		config.MaxLogicalBytes != 987654321 || config.LeaseRenewMargin != 17*time.Second ||
		config.ExecutionTimeout != 75*time.Minute || config.ReconciliationFindingLimit != 43 {
		t.Fatalf("Recovery policy config=%+v", config)
	}
}

func TestRecoveryLegacySelectionCeiling(t *testing.T) {
	values := cloneFoundationTestValues(staticFoundationDefaults)
	for _, limit := range []string{"10000", "10001", "100000"} {
		values["backup_assets.recovery.max_selection_items"] = limit
		config, err := RecoveryConfigFromValues(values)
		if err != nil || config.MaxSelectionItems != 10000 {
			t.Fatalf("limit %s: effective %d, error %v", limit, config.MaxSelectionItems, err)
		}
	}
}

func TestRecoveryConfigFromValuesRequiresCompleteProspectiveSnapshot(t *testing.T) {
	values := cloneFoundationTestValues(staticFoundationDefaults)
	values["backup_assets.recovery.enabled"] = "true"
	values["backup_assets.recovery.worker_concurrency"] = "4"
	config, err := RecoveryConfigFromValues(values)
	if err != nil {
		t.Fatal(err)
	}
	if !config.Enabled || config.WorkerConcurrency != 4 {
		t.Fatalf("prospective Recovery config=%+v", config)
	}
	delete(values, "backup_assets.recovery.scan_limit")
	if _, err := RecoveryConfigFromValues(values); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("incomplete prospective snapshot error=%v, want invalid state", err)
	}
}

func callRecoveryAuthorizationConfig(t *testing.T, service *FoundationService) (reflect.Value, error) {
	t.Helper()
	method := reflect.ValueOf(service).MethodByName("RecoveryAuthorizationConfig")
	if !method.IsValid() {
		t.Fatal("FoundationService.RecoveryAuthorizationConfig is unavailable")
	}
	results := method.Call(nil)
	if len(results) != 2 {
		t.Fatalf("RecoveryAuthorizationConfig returned %d values, want 2", len(results))
	}
	if !results[1].IsNil() {
		err, ok := results[1].Interface().(error)
		if !ok {
			t.Fatalf("RecoveryAuthorizationConfig second result is %T, want error", results[1].Interface())
		}
		return results[0], err
	}
	return results[0], nil
}

func valueOfReflectField(value reflect.Value) any {
	if !value.IsValid() {
		return nil
	}
	return value.Interface()
}

type snapshotSettingsReader struct {
	mu             sync.Mutex
	values         map[string]string
	effectiveReads int
	snapshotReads  int
}

func (reader *snapshotSettingsReader) GetEffective(key string) string {
	reader.mu.Lock()
	defer reader.mu.Unlock()
	reader.effectiveReads++
	return reader.values[key]
}

func (reader *snapshotSettingsReader) BackupAssetSettingsSnapshot() (map[string]string, error) {
	reader.mu.Lock()
	defer reader.mu.Unlock()
	reader.snapshotReads++
	return cloneFoundationTestValues(reader.values), nil
}

func (reader *snapshotSettingsReader) set(key, value string) {
	reader.mu.Lock()
	defer reader.mu.Unlock()
	reader.values[key] = value
}

func cloneFoundationTestValues(values map[string]string) map[string]string {
	copy := make(map[string]string, len(values))
	for key, value := range values {
		copy[key] = value
	}
	return copy
}

type staticSettingsReader map[string]string

func (reader staticSettingsReader) GetEffective(key string) string {
	if value, ok := reader[key]; ok {
		return value
	}
	return staticFoundationDefaults[key]
}

var staticFoundationDefaults = map[string]string{
	"backup_assets.enabled":                                    "false",
	"backup_assets.retention_reconcile_interval":               "5m",
	"backup_assets.retention_batch_size":                       "100",
	"backup_assets.retention_drain_timeout":                    "30s",
	"backup_assets.content_preview_ttl":                        "2m",
	"backup_assets.content_media_ttl":                          "15m",
	"backup_assets.content_idle_ttl":                           "60s",
	"backup_assets.content_write_idle_timeout":                 "30s",
	"backup_assets.content_ticket_timeout":                     "20s",
	"backup_assets.content_request_max_bytes":                  "67108864",
	"backup_assets.content_cumulative_max_bytes":               "536870912",
	"backup_assets.content_max_requests":                       "256",
	"backup_assets.content_grant_max_in_flight":                "2",
	"backup_assets.content_user_max_concurrency":               "4",
	"backup_assets.content_provider_max_concurrency":           "4",
	"backup_assets.content_global_max_concurrency":             "16",
	"backup_assets.content_rate_window":                        "1m",
	"backup_assets.content_user_window_bytes":                  "1073741824",
	"backup_assets.content_provider_window_bytes":              "4294967296",
	"backup_assets.content_global_window_bytes":                "8589934592",
	"backup_assets.content_user_window_requests":               "1024",
	"backup_assets.content_provider_window_requests":           "4096",
	"backup_assets.content_global_window_requests":             "8192",
	"backup_assets.content_classification_scan_bytes":          "262144",
	"backup_assets.content_text_preview_bytes":                 "1048576",
	"backup_assets.content_hex_preview_bytes":                  "65536",
	"backup_assets.content_raster_max_pixels":                  "100000000",
	"backup_assets.content_memory_global_bytes":                "67108864",
	"backup_assets.content_memory_object_bytes":                "4194304",
	"backup_assets.content_memory_user_bytes":                  "16777216",
	"backup_assets.content_memory_provider_bytes":              "33554432",
	"backup_assets.content_cache_enabled":                      "true",
	"backup_assets.content_cache_root":                         "/var/cache/xirang/asset-content",
	"backup_assets.content_cache_chunk_bytes":                  "1048576",
	"backup_assets.content_cache_object_bytes":                 "536870912",
	"backup_assets.content_cache_user_bytes":                   "2147483648",
	"backup_assets.content_cache_provider_bytes":               "4294967296",
	"backup_assets.content_cache_global_bytes":                 "8589934592",
	"backup_assets.content_cache_object_files":                 "1024",
	"backup_assets.content_cache_user_files":                   "4096",
	"backup_assets.content_cache_provider_files":               "8192",
	"backup_assets.content_cache_global_files":                 "16384",
	"backup_assets.content_cache_idle_ttl":                     "15m",
	"backup_assets.content_cache_absolute_ttl":                 "2h",
	"backup_assets.content_reconcile_interval":                 "1m",
	"backup_assets.content_reconcile_batch_size":               "100",
	"backup_assets.content_audit_backlog_max":                  "10000",
	"backup_assets.content_allow_insecure_loopback":            "false",
	"backup_assets.content_allow_insecure_private_network":     "false",
	"backup_assets.catalog_batch_size":                         "2000",
	"backup_assets.catalog_build_timeout":                      "30m",
	"backup_assets.repository_reconcile_interval":              "15m",
	"backup_assets.audit_segment_max_events":                   "10000",
	"backup_assets.audit_segment_max_age":                      "24h",
	"backup_assets.audit_detail_retention_days":                "180",
	"backup_assets.audit_checkpoint_retention_days":            "2555",
	"backup_assets.lease_duration":                             "5m",
	"backup_assets.lease_heartbeat":                            "60s",
	"backup_assets.lease_absolute_deadline":                    "168h",
	"backup_assets.provider_operation_timeout":                 "2m",
	"backup_assets.provider_max_concurrency":                   "4",
	"backup_assets.provider_metadata_limit_bytes":              "16777216",
	"backup_assets.publication_reconcile_interval":             "5m",
	"backup_assets.publication_reconcile_batch_size":           "100",
	"backup_assets.publication_worker_concurrency":             "2",
	"backup_assets.publication_missing_grace":                  "30m",
	"backup_assets.publication_stream_max_bytes":               "268435456",
	"backup_assets.manifest_timeout":                           "2h",
	"backup_assets.manifest_max_bytes":                         "4294967296",
	"backup_assets.manifest_max_entries":                       "10000000",
	"backup_assets.manifest_max_record_bytes":                  "1048576",
	"backup_assets.manifest_max_depth":                         "4096",
	"backup_assets.rclone_preflight_ttl":                       "30m",
	"backup_assets.rclone_portable_deadline":                   "24h",
	"backup_assets.rclone_native_deadline":                     "45m",
	"backup_assets.rclone_bound_config_max_bytes":              "65536",
	"backup_assets.rclone_control_payload_max_bytes":           "8388608",
	"backup_assets.rclone_full_verify_max_bytes":               "1099511627776",
	"backup_assets.rclone_manifest_chunk_max_bytes":            "8388608",
	"backup_assets.rclone_low_level_retries":                   "3",
	"backup_assets.rclone_staging_orphan_age":                  "24h",
	"backup_assets.rclone_staging_scan_limit":                  "256",
	"backup_assets.rclone_kms_read_key_max_count":              "8",
	"backup_assets.rclone_health_interval":                     "15m",
	"backup_assets.rclone_health_batch_size":                   "100",
	"backup_assets.rclone_aws_sdk_max_attempts":                "3",
	"backup_assets.search_reconcile_interval":                  "1m",
	"backup_assets.search_build_timeout":                       "30m",
	"backup_assets.search_batch_size":                          "500",
	"backup_assets.search_max_concurrency":                     "2",
	"backup_assets.search_ast_max_depth":                       "8",
	"backup_assets.search_ast_max_nodes":                       "64",
	"backup_assets.search_values_per_node":                     "32",
	"backup_assets.search_body_max_bytes":                      "65536",
	"backup_assets.search_value_max_bytes":                     "1024",
	"backup_assets.search_candidate_limit":                     "10000",
	"backup_assets.search_query_timeout":                       "5s",
	"backup_assets.search_page_size_max":                       "200",
	"backup_assets.search_suggestion_limit":                    "20",
	"backup_assets.saved_search_quota":                         "100",
	"backup_assets.favorite_quota":                             "5000",
	"backup_assets.tag_definition_quota":                       "100",
	"backup_assets.tag_assignment_quota":                       "10000",
	"backup_assets.overlay_bulk_max_items":                     "200",
	"backup_assets.overlay_label_max_bytes":                    "256",
	"backup_assets.recent_quota":                               "10000",
	"backup_assets.recent_retention":                           "720h",
	"backup_assets.recent_writes_per_minute":                   "120",
	"backup_assets.idempotency_ttl":                            "24h",
	"backup_assets.idempotency_key_max_bytes":                  "128",
	"backup_assets.processing_queue_max":                       "10000",
	"backup_assets.processing_interactive_slots":               "2",
	"backup_assets.processing_background_slots":                "2",
	"backup_assets.processing_pull_lease":                      "90s",
	"backup_assets.processing_pull_heartbeat":                  "20s",
	"backup_assets.processing_attempt_timeout":                 "2h",
	"backup_assets.processing_retry_max":                       "5",
	"backup_assets.processing_retry_base":                      "5s",
	"backup_assets.processing_retry_max_delay":                 "15m",
	"backup_assets.processing_input_request_max_bytes":         "67108864",
	"backup_assets.processing_input_cumulative_max_bytes":      "2147483648",
	"backup_assets.processing_input_max_requests":              "512",
	"backup_assets.processing_input_max_in_flight":             "4",
	"backup_assets.processing_sink_max_artifacts":              "32",
	"backup_assets.processing_sink_artifact_max_bytes":         "536870912",
	"backup_assets.processing_sink_total_max_bytes":            "1073741824",
	"backup_assets.processing_protocol_json_max_bytes":         "65536",
	"backup_assets.processing_secret_classify":                 "false",
	"backup_assets.processing_backfill_paused":                 "true",
	"backup_assets.processing_backfill_batch_size":             "100",
	"backup_assets.processing_backfill_jobs_per_hour":          "1000",
	"backup_assets.processing_backfill_bytes_per_hour":         "10737418240",
	"backup_assets.processing_backfill_provider_concurrency":   "1",
	"backup_assets.processing_backfill_capability_concurrency": "1",
	"backup_assets.processing_backfill_recent_window":          "720h",
	"backup_assets.processing_backfill_history_aging_step":     "24h",
	"backup_assets.worker_local_enabled":                       "false",
	"backup_assets.worker_local_socket":                        "/run/xirang/asset-worker.sock",
	"backup_assets.worker_remote_enabled":                      "false",
	"backup_assets.worker_remote_listen_addr":                  "",
	"backup_assets.worker_remote_server_cert_file":             "",
	"backup_assets.worker_remote_server_key_file":              "",
	"backup_assets.worker_remote_client_ca_file":               "",
	"backup_assets.worker_remote_trust_domain":                 "",
	"backup_assets.worker_updater_enabled":                     "false",
	"backup_assets.worker_updater_online_enabled":              "false",
	"backup_assets.worker_updater_online_origins":              "",
	"backup_assets.derived_store_root":                         "/var/lib/xirang-asset-runtime/derived",
	"backup_assets.derived_store_chunk_bytes":                  "1048576",
	"backup_assets.derived_store_blob_max_bytes":               "4294967296",
	"backup_assets.derived_store_global_max_bytes":             "107374182400",
	"backup_assets.derived_store_reconcile_interval":           "15m",
	"backup_assets.derived_store_reconcile_batch_size":         "256",
	"backup_assets.export.enabled":                             "false",
	"backup_assets.export.root":                                "/var/lib/xirang-asset-runtime/export",
	"backup_assets.export.default_profile":                     "zip_deflate_v1",
	"backup_assets.export.chunk_bytes":                         "1048576",
	"backup_assets.export.max_items":                           "10000",
	"backup_assets.export.max_source_points":                   "128",
	"backup_assets.export.max_item_bytes":                      "2147483648",
	"backup_assets.export.max_logical_bytes":                   "10737418240",
	"backup_assets.export.max_provider_bytes":                  "21474836480",
	"backup_assets.export.max_ciphertext_bytes":                "12884901888",
	"backup_assets.export.user_active_jobs":                    "2",
	"backup_assets.export.global_active_jobs":                  "8",
	"backup_assets.export.worker_concurrency":                  "2",
	"backup_assets.export.max_open_readers":                    "2",
	"backup_assets.export.max_duration":                        "2h",
	"backup_assets.export.max_attempts":                        "3",
	"backup_assets.export.retry_base":                          "5s",
	"backup_assets.export.retry_max_delay":                     "5m",
	"backup_assets.export.lease_ttl":                           "90s",
	"backup_assets.export.lease_renew_margin":                  "20s",
	"backup_assets.export.ready_ttl":                           "24h",
	"backup_assets.export.summary_ttl":                         "2160h",
	"backup_assets.export.ticket_ttl":                          "5m",
	"backup_assets.export.ticket_max_requests":                 "256",
	"backup_assets.export.ticket_max_in_flight":                "2",
	"backup_assets.export.ticket_max_cumulative_bytes":         "25769803776",
	"backup_assets.export.user_store_quota":                    "26843545600",
	"backup_assets.export.store_quota":                         "107374182400",
	"backup_assets.export.gc_cadence":                          "5m",
	"backup_assets.export.reconcile_batch_size":                "100",
	"backup_assets.archive.member_ttl":                         "1h",
	"backup_assets.archive.max_expanded_bytes":                 "8589934592",
	"backup_assets.archive.member_max_bytes":                   "268435456",
	"backup_assets.archive.max_entries":                        "100000",
	"backup_assets.archive.max_depth":                          "16",
	"backup_assets.archive.max_compression_ratio":              "100",
	"backup_assets.archive.max_duration":                       "10m",
	"backup_assets.recovery.receipt_replay_ttl":                "20m",
	"backup_assets.recovery.write_grant_ttl":                   "15m",
	"backup_assets.recovery.delete_grant_ttl":                  "10m",
	"backup_assets.recovery.receipt_reaper_cadence":            "1m",
	"backup_assets.recovery.receipt_reaper_batch_size":         "100",
	"backup_assets.recovery.enabled":                           "false",
	"backup_assets.recovery.preflight_ttl":                     "10m",
	"backup_assets.recovery.max_selection_items":               "10000",
	"backup_assets.recovery.max_logical_bytes":                 "10737418240",
	"backup_assets.recovery.worker_concurrency":                "2",
	"backup_assets.recovery.lease_ttl":                         "90s",
	"backup_assets.recovery.lease_renew_margin":                "20s",
	"backup_assets.recovery.takeover_cadence":                  "15s",
	"backup_assets.recovery.retry_base":                        "5s",
	"backup_assets.recovery.retry_max_delay":                   "5m",
	"backup_assets.recovery.scan_limit":                        "100",
	"backup_assets.recovery.execution_timeout":                 "2h",
	"backup_assets.recovery.result_default_ttl":                "1h",
	"backup_assets.recovery.result_retain_hard_cap":            "24h",
	"backup_assets.recovery.result_read_permit_ttl":            "2m",
	"backup_assets.recovery.result_drain_timeout":              "30s",
	"backup_assets.recovery.cleanup_cadence":                   "1m",
	"backup_assets.recovery.cleanup_batch_size":                "100",
	"backup_assets.recovery.cleanup_lease_ttl":                 "2m",
	"backup_assets.recovery.cleanup_retry_base":                "10s",
	"backup_assets.recovery.cleanup_retry_max_delay":           "10m",
	"backup_assets.recovery.reconciliation_finding_limit":      "100",
}
