package runtime

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type composedSecurityResolverFake struct {
	entries []provider.RsyncComposedEntry
	calls   int
}

func (fake *composedSecurityResolverFake) ResolveRsyncComposedSelection(_ context.Context, _ provider.RsyncComposedSelectionRequest) ([]provider.RsyncComposedEntry, error) {
	fake.calls++
	return append([]provider.RsyncComposedEntry(nil), fake.entries...), nil
}

type composedPinnedSourceFake struct {
	managedRecoveryCloseFailureSourceFake
	ctx       context.Context
	requested []provider.RestoreEntry
	response  []provider.RsyncComposedEntry
	err       error
}

func (source *composedPinnedSourceFake) MaterializeComposedEntries(ctx context.Context, entries []provider.RestoreEntry) ([]provider.RsyncComposedEntry, error) {
	source.ctx, source.requested = ctx, entries
	return source.response, source.err
}

func TestManagedRecoveryPinnedSourceForwardsComposedEntries(t *testing.T) {
	sentinel := errors.New("source failure")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requested := []provider.RestoreEntry{{Type: backupasset.CatalogEntryDirectory}}
	underlying := &composedPinnedSourceFake{response: []provider.RsyncComposedEntry{{Type: backupasset.CatalogEntryDirectory}}}
	pinned := managedRecoveryPinnedSource{RsyncRestoreSource: underlying}
	got, err := pinned.MaterializeComposedEntries(ctx, requested)
	if err != nil || len(got) != 1 || got[0].Type != backupasset.CatalogEntryDirectory || underlying.ctx != ctx ||
		len(underlying.requested) != 1 || underlying.requested[0].Type != requested[0].Type {
		t.Fatalf("forwarding result=%v request=%v err=%v", got, underlying.requested, err)
	}
	underlying.err = sentinel
	if _, err := pinned.MaterializeComposedEntries(ctx, requested); !errors.Is(err, sentinel) {
		t.Fatalf("source error: %v", err)
	}
	if err := pinned.Close(); err != nil || underlying.closes != 0 {
		t.Fatalf("pinned close=%v underlying closes=%d", err, underlying.closes)
	}
	for _, source := range []provider.RsyncRestoreSource{nil, &managedRecoveryDeclaredSourceFake{}, (*composedPinnedSourceFake)(nil)} {
		if _, err := (managedRecoveryPinnedSource{RsyncRestoreSource: source}).MaterializeComposedEntries(ctx, requested); !errors.Is(err, provider.ErrRsyncRestoreUnavailable) {
			t.Fatalf("unavailable source: %v", err)
		}
	}
}

func composedSecurityFixture(t *testing.T, includeFile bool) (*gorm.DB, *managedRecoveryEligibilitySecurityAdapter, *composedSecurityResolverFake, recovery.ExactSelection, time.Time) {
	t.Helper()
	now := time.Date(2026, 8, 16, 6, 0, 0, 0, time.UTC)
	db := openProcessingRuntimeTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.CatalogGeneration{}, &model.CatalogEntry{}, &model.RecoveryPointManifest{}, &model.BackupAssetRecoveryPlan{}, &model.BackupAssetRecoveryPlanItem{}); err != nil {
		t.Fatal(err)
	}
	plan := managedRecoveryEligibilitySecurityPlan(now)
	manifestID := strings.Repeat("9", 32)
	point := model.RecoveryPoint{ID: plan.RecoveryPointID, RepositoryID: plan.RepositoryID, ComposedSource: true,
		SourceFingerprint: "current-source-v1", ManifestDigest: plan.ImmutableManifestDigest, EntryCount: 2,
		PointRevision: 1, CapabilityRevision: 7, Semantics: string(backupasset.PointXirangManifest)}
	entries := []provider.RsyncComposedEntry{
		{AssetRef: backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: strings.Repeat("1", 64)}, RelativePath: "root", SourceRoot: "root", Type: backupasset.CatalogEntryDirectory},
		{AssetRef: backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: strings.Repeat("2", 64)}, RelativePath: "root/link", SourceRoot: "root", Type: backupasset.CatalogEntrySymlink, LinkTarget: ".", Size: 1},
	}
	if includeFile {
		point.EntryCount++
		entries = append(entries, provider.RsyncComposedEntry{AssetRef: backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: strings.Repeat("3", 64)},
			RelativePath: "root/empty", SourceRoot: "root", Type: backupasset.CatalogEntryFile, ContentDigest: strings.Repeat("a", 64)})
	}
	generation := model.CatalogGeneration{ID: plan.CatalogGenerationID, RecoveryPointID: point.ID, ManifestID: &manifestID,
		Generation: 1, State: string(catalog.GenerationComplete), IsActive: true, SourceFingerprint: point.SourceFingerprint,
		ExpectedEntryCount: point.EntryCount, WrittenEntryCount: point.EntryCount, ExpectedDigest: point.ManifestDigest, WrittenDigest: strings.Repeat("b", 64)}
	manifest := model.RecoveryPointManifest{ID: manifestID, RecoveryPointID: point.ID, Revision: 1, DigestAlgorithm: "sha256", Digest: point.ManifestDigest,
		Completeness: string(backupasset.ManifestComplete), EntryCount: point.EntryCount, IsActive: true}
	for _, value := range []any{&point, &generation, &manifest, &model.User{ID: 41, Username: "owner", Role: "admin", PasswordHash: "unused"}} {
		if err := db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	refs := make([]backupasset.AssetRef, len(entries))
	for i, entry := range entries {
		refs[i] = entry.AssetRef
		strength := "none"
		if entry.Type == backupasset.CatalogEntryFile {
			strength = "strong"
		}
		row := model.CatalogEntry{GenerationID: generation.ID, RecoveryPointID: point.ID, EntryID: entry.AssetRef.EntryID,
			NormalizedPath: entry.RelativePath, Name: "entry", EntryType: string(entry.Type), Size: entry.Size,
			Fingerprint: entry.ContentDigest, FingerprintStrength: strength, SecurityState: "sealed"}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	selection, err := recovery.NewExactSelection(recovery.ExactSelectionInput{RepositoryID: point.RepositoryID, RecoveryPointID: point.ID,
		CatalogGenerationID: generation.ID, AssetRefs: refs, SourceRevision: recovery.SourceRevision{Kind: recovery.SourceRevisionImmutable,
			Immutable: &recovery.ImmutableSourceRevision{LocatorDigest: strings.Repeat("c", 64), ManifestDigest: point.ManifestDigest}}})
	if err != nil {
		t.Fatal(err)
	}
	fake := &composedSecurityResolverFake{entries: entries}
	ownership, err := catalog.NewOwnership(db)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := newManagedRecoveryEligibilitySecurityAdapter(&managedProcessingRuntime{db: db, now: func() time.Time { return now },
		authorize: managedRecoveryEligibilitySecurityAuthorizerFake{assets: map[backupasset.AssetRef]content.AuthorizedAsset{}}})
	if err != nil {
		t.Fatal(err)
	}
	adapter.composed, adapter.ownership = fake, ownership
	return db, adapter, fake, selection, now
}

func TestComposedSecurityAuthorizesBeforeResolvingManifest(t *testing.T) {
	db, adapter, fake, selection, _ := composedSecurityFixture(t, false)
	if err := db.AutoMigrate(&model.TaskBackupSourceNode{}, &model.TaskRunSourceNode{}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE tasks (id integer primary key, node_id integer, archived_at datetime)",
		"CREATE TABLE nodes (id integer primary key, archived boolean)",
		"CREATE TABLE node_owners (node_id integer, user_id integer)",
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.User{ID: 42, Username: "other", Role: "operator", PasswordHash: "unused"}).Error; err != nil {
		t.Fatal(err)
	}
	_, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), recovery.RecoveryPlanSecurityRequest{
		RequesterID: 42, Selection: selection, MaxItems: 2, MaxBytes: 0, RequireComposedNamespaceProof: true,
	})
	if err == nil || fake.calls != 0 {
		t.Fatalf("unauthorized resolver access: calls=%d error=%v", fake.calls, err)
	}
}

func TestOrdinaryPointDoesNotReportMissingComposedNamespace(t *testing.T) {
	db, adapter, _, selection, _ := composedSecurityFixture(t, false)
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", selection.RecoveryPointID).
		Updates(map[string]any{"composed_source": false, "state": "committed", "encrypted_source_namespace": ""}).Error; err != nil {
		t.Fatal(err)
	}
	_, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), recovery.RecoveryPlanSecurityRequest{
		RequesterID: 41, Selection: selection, MaxItems: 2, MaxBytes: 0, RequireComposedNamespaceProof: true,
	})
	if err == nil || errors.Is(err, recovery.ErrComposedSourceNamespaceMissing) {
		t.Fatalf("ordinary point changed behavior: %v", err)
	}
}

func TestComposedRecoveryPointProjectionPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	pointID, repositoryID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`CREATE TEMPORARY TABLE recovery_points (
			id text PRIMARY KEY, repository_id text NOT NULL, producing_task_id bigint,
			producing_task_run_id bigint, producing_node_id_snapshot bigint NOT NULL DEFAULT 0,
			semantics text NOT NULL, state text NOT NULL, lineage_json text NOT NULL,
			composed_source boolean NOT NULL, encrypted_source_namespace text NOT NULL, encrypted_rsync_namespace text
		) ON COMMIT DROP`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`INSERT INTO recovery_points
			(id, repository_id, semantics, state, lineage_json, composed_source, encrypted_source_namespace)
			VALUES (?, ?, 'snapshot', 'committed', '{}', TRUE, '')`, pointID, repositoryID).Error; err != nil {
			return err
		}
		ownership, err := catalog.NewOwnership(tx)
		if err != nil {
			return err
		}
		adapter := &managedRecoveryEligibilitySecurityAdapter{runtime: &managedProcessingRuntime{db: tx},
			composed: &composedSecurityResolverFake{}, ownership: ownership}
		actor := content.DeliveryActor{UserID: 1, Role: "admin"}
		for _, tc := range []struct {
			composed     bool
			state, proof string
			missing      bool
		}{
			{true, "committed", "", true},
			{true, "committed", "present", false},
			{true, "degraded", "", false},
			{false, "committed", "", false},
		} {
			if err := tx.Exec("UPDATE recovery_points SET composed_source = ?, state = ?, encrypted_source_namespace = ? WHERE id = ?", tc.composed, tc.state, tc.proof, pointID).Error; err != nil {
				return err
			}
			point, err := adapter.composedRecoveryPoint(context.Background(), actor, repositoryID, pointID)
			if err != nil {
				return err
			}
			if point.composed != tc.composed || point.namespaceMissing != tc.missing {
				t.Fatalf("projection for %+v: %+v", tc, point)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestComposedSecurityRejectsIncompleteOrUnsafeShape(t *testing.T) {
	_, adapter, fake, selection, _ := composedSecurityFixture(t, false)
	request := recovery.RecoveryPlanSecurityRequest{RequesterID: 41, Selection: selection, MaxItems: 2, MaxBytes: 0}
	original := append([]provider.RsyncComposedEntry(nil), fake.entries...)
	for _, entries := range [][]provider.RsyncComposedEntry{
		original[:1],
		{original[0], original[0]},
		{original[0], {AssetRef: original[1].AssetRef, RelativePath: "root/link", SourceRoot: "root", Type: backupasset.CatalogEntrySymlink, Size: 1, LinkTarget: "../outside"}},
	} {
		fake.entries = entries
		if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil {
			t.Fatal("accepted incomplete or unsafe shape")
		}
	}
}

func TestComposedSecurityStructuralShapeAndDurableRevalidation(t *testing.T) {
	db, adapter, fake, selection, now := composedSecurityFixture(t, false)
	// Repository authenticates raw Catalog sizes and returns zero logical size
	// for both directory and link evidence.
	fake.entries[1].Size = 0
	for i, size := range []int64{52, 15} {
		if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", selection.CatalogGenerationID, fake.entries[i].AssetRef.EntryID).Update("size", size).Error; err != nil {
			t.Fatal(err)
		}
	}
	request := recovery.RecoveryPlanSecurityRequest{RequesterID: 41, Selection: selection, MaxItems: 2, MaxBytes: 0}
	evidence, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request)
	if err != nil || len(evidence.Items) != 2 || evidence.Security.Decision.Kind != recovery.SecurityDecisionAllowClean {
		t.Fatalf("structural-only observation: items=%d decision=%v error=%v", len(evidence.Items), evidence.Security.Decision.Kind, err)
	}
	fake.entries[1].LinkTarget = "./"
	changed, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request)
	if err != nil || changed.Security.Decision.FindingSetDigest == evidence.Security.Decision.FindingSetDigest {
		t.Fatalf("link identity was not bound: %v", err)
	}
	fake.entries[1].LinkTarget = "."
	plan := managedRecoveryEligibilitySecurityPlan(now)
	plan.SourceRevisionDigest, plan.SelectionDigest = selection.SourceRevisionDigest, selection.SelectionDigest
	plan.SecurityFindingSetDigest = evidence.Security.Decision.FindingSetDigest
	plan.SecurityDecision, plan.SecurityDecisionDigest = string(evidence.Security.Decision.Kind), evidence.Security.Decision.DecisionDigest
	plan.EstimatedItems, plan.EstimatedBytes = 2, 0
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	for i, item := range evidence.Items {
		row := model.BackupAssetRecoveryPlanItem{ID: strings.Repeat(string(rune('4'+i)), 32), PlanID: plan.ID, Ordinal: i,
			RecoveryPointID: plan.RecoveryPointID, CatalogGenerationID: plan.CatalogGenerationID, EntryID: item.AssetRef.EntryID,
			EntryType: string(fake.entries[i].Type), RelativePathDigest: publication.RecoveryPlanItemPathDigest(plan.RepositoryID, plan.RecoveryPointID, plan.CatalogGenerationID, item.AssetRef.EntryID, item.TargetRelativeLocator)}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := managedRecoveryEligibilitySecurityBinding(plan)
	observed, err := adapter.ObserveRecoveryEligibilitySecurity(context.Background(), binding)
	if err != nil || !observed.Complete || observed.PrivateEvidence == nil {
		t.Fatalf("observe eligibility: %v", err)
	}
	validate := func() error {
		return db.Transaction(func(tx *gorm.DB) error {
			return adapter.RevalidateRecoveryEligibilitySecurityTx(context.Background(), tx, binding, observed)
		})
	}
	if err := validate(); err != nil {
		t.Fatalf("revalidate structural-only shape: %v", err)
	}
	if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", plan.CatalogGenerationID, fake.entries[0].AssetRef.EntryID).Update("size", 53).Error; err != nil {
		t.Fatal(err)
	}
	if err := validate(); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("structural size drift: %v", err)
	}
	if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", plan.CatalogGenerationID, fake.entries[0].AssetRef.EntryID).Update("size", 52).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", plan.CatalogGenerationID, fake.entries[1].AssetRef.EntryID).Update("normalized_path", "root/changed").Error; err != nil {
		t.Fatal(err)
	}
	if err := validate(); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("catalog drift: %v", err)
	}
}

func TestComposedSecurityEmptyFileRequiresActualScannerArtifact(t *testing.T) {
	db, adapter, fake, selection, now := composedSecurityFixture(t, true)
	file := fake.entries[2]
	asset := content.AuthorizedAsset{Ref: file.AssetRef, RepositoryID: selection.RepositoryID, CatalogGenerationID: selection.CatalogGenerationID,
		Provider: backupasset.ProviderRsync, ProviderCapabilityRevision: 7, SourceFingerprint: "current-source-v1",
		EntryFingerprint: file.ContentDigest, FingerprintStrength: "strong", Path: file.RelativePath, Size: 0}
	adapter.runtime.authorize = managedRecoveryEligibilitySecurityAuthorizerFake{assets: map[backupasset.AssetRef]content.AuthorizedAsset{file.AssetRef: asset}}
	reader := &managedRecoveryEligibilitySecurityReaderFake{payloads: map[string][]byte{}}
	adapter.runtime.malwareEvidence = reader
	request := recovery.RecoveryPlanSecurityRequest{RequesterID: 41, Selection: selection, MaxItems: 3, MaxBytes: 0}
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil {
		t.Fatal("empty regular file accepted without scan")
	}
	bundle := strings.Repeat("d", 64)
	if err := db.Create(&model.BackupAssetUpdaterMetadata{ID: strings.Repeat("e", 32), SourceKind: "admin_registered", SourceID: "compose-test", Version: "1.0.0",
		ManifestDigest: strings.Repeat("1", 64), SigningKeyFingerprint: strings.Repeat("2", 64), BundleFingerprint: bundle,
		State: "active", ActivatedAt: &now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	pipeline, err := adapter.runtime.activePipelineFingerprint(context.Background(), capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1)
	if err != nil {
		t.Fatal(err)
	}
	item := model.BackupAssetRecoveryPlanItem{Ordinal: 2, RecoveryPointID: selection.RecoveryPointID, CatalogGenerationID: selection.CatalogGenerationID, EntryID: file.AssetRef.EntryID}
	payload, row := seedManagedRecoveryEligibilitySecurityEvidence(t, db, now, item, asset, pipeline, bundle, capabilityspec.ScanNoFinding, 0)
	reader.payloads[row.ArtifactID] = payload
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err != nil {
		t.Fatalf("empty file with complete scan: %v", err)
	}
	if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", selection.CatalogGenerationID, file.AssetRef.EntryID).Update("size", 1).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil {
		t.Fatal("accepted regular file size drift")
	}
	if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", selection.CatalogGenerationID, file.AssetRef.EntryID).Update("size", 0).Error; err != nil {
		t.Fatal(err)
	}
	reader.payloads[row.ArtifactID] = append(append([]byte(nil), payload...), ' ')
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil {
		t.Fatal("mismatched scanner artifact accepted")
	}
}

func TestComposedPlanCreationQueuesOnlyAuthorizedMissingScans(t *testing.T) {
	db, adapter, resolver, oldSelection, now := composedSecurityFixture(t, true)
	for i, size := range []int64{1, 0} {
		entry := provider.RsyncComposedEntry{
			AssetRef:     backupasset.AssetRef{RecoveryPointID: oldSelection.RecoveryPointID, EntryID: strings.Repeat(string(rune('4'+i)), 64)},
			RelativePath: "root/file" + string(rune('1'+i)), SourceRoot: "root", Type: backupasset.CatalogEntryFile,
			Size: size, ContentDigest: strings.Repeat(string(rune('b'+i)), 64),
		}
		resolver.entries = append(resolver.entries, entry)
		row := model.CatalogEntry{GenerationID: oldSelection.CatalogGenerationID, RecoveryPointID: oldSelection.RecoveryPointID,
			EntryID: entry.AssetRef.EntryID, NormalizedPath: entry.RelativePath, Name: "entry", EntryType: string(entry.Type),
			Size: size, Fingerprint: entry.ContentDigest, FingerprintStrength: "strong", SecurityState: "sealed"}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", oldSelection.RecoveryPointID).Updates(map[string]any{"entry_count": 5, "logical_bytes": 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.CatalogGeneration{}).Where("id = ?", oldSelection.CatalogGenerationID).Updates(map[string]any{"expected_entry_count": 5, "written_entry_count": 5}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RecoveryPointManifest{}).Where("recovery_point_id = ?", oldSelection.RecoveryPointID).Updates(map[string]any{"entry_count": 5, "logical_bytes": 1}).Error; err != nil {
		t.Fatal(err)
	}
	refs := make([]backupasset.AssetRef, len(resolver.entries))
	assets := make(map[backupasset.AssetRef]content.AuthorizedAsset)
	for i, entry := range resolver.entries {
		refs[i] = entry.AssetRef
		if entry.Type == backupasset.CatalogEntryFile {
			assets[entry.AssetRef] = content.AuthorizedAsset{Ref: entry.AssetRef, RepositoryID: oldSelection.RepositoryID,
				CatalogGenerationID: oldSelection.CatalogGenerationID, Provider: backupasset.ProviderRsync,
				ProviderCapabilityRevision: 7, SourceFingerprint: "current-source-v1", EntryFingerprint: entry.ContentDigest,
				FingerprintStrength: "strong", Path: entry.RelativePath, Size: entry.Size}
		}
	}
	selection, err := recovery.NewExactSelection(recovery.ExactSelectionInput{RepositoryID: oldSelection.RepositoryID,
		RecoveryPointID: oldSelection.RecoveryPointID, CatalogGenerationID: oldSelection.CatalogGenerationID,
		AssetRefs: refs, SourceRevision: oldSelection.SourceRevision})
	if err != nil {
		t.Fatal(err)
	}
	bundle := strings.Repeat("d", 64)
	if err := db.Create(&model.BackupAssetUpdaterMetadata{ID: strings.Repeat("e", 32), SourceKind: "admin_registered", SourceID: "compose-queue-test",
		Version: "1.0.0", ManifestDigest: strings.Repeat("1", 64), SigningKeyFingerprint: strings.Repeat("2", 64), BundleFingerprint: bundle,
		State: "active", ActivatedAt: &now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	pipeline, err := adapter.runtime.activePipelineFingerprint(context.Background(), capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1)
	if err != nil {
		t.Fatal(err)
	}
	completed := resolver.entries[2]
	item := model.BackupAssetRecoveryPlanItem{Ordinal: 2, RecoveryPointID: selection.RecoveryPointID,
		CatalogGenerationID: selection.CatalogGenerationID, EntryID: completed.AssetRef.EntryID}
	payload, row := seedManagedRecoveryEligibilitySecurityEvidence(t, db, now, item, assets[completed.AssetRef], pipeline, bundle, capabilityspec.ScanNoFinding, 0)
	reader := &managedRecoveryEligibilitySecurityReaderFake{payloads: map[string][]byte{row.ArtifactID: payload}}
	adapter.runtime.malwareEvidence = reader
	work := &processingRuntimeWorkRequesterFake{}
	adapter.runtime.malwareWork = work
	request := recovery.RecoveryPlanSecurityRequest{RequesterID: 41, Selection: selection, MaxItems: 5, MaxBytes: 1, RequestMissingScans: true}
	last := resolver.entries[4].AssetRef
	lastAsset := assets[last]
	delete(assets, last)
	adapter.runtime.authorize = managedRecoveryEligibilitySecurityAuthorizerFake{assets: assets}
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil || len(work.requests) != 0 {
		t.Fatalf("unauthorized selection queued work: requests=%d err=%v", len(work.requests), err)
	}
	assets[last] = lastAsset
	request.MaxBytes = 0
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); !errors.Is(err, recovery.ErrExactSelectionLimit) || len(work.requests) != 0 {
		t.Fatalf("oversized selection queued work: requests=%d err=%v", len(work.requests), err)
	}
	request.MaxBytes = 1
	request.RequestMissingScans = false
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil || len(work.requests) != 0 {
		t.Fatalf("read-only observation queued work: requests=%d err=%v", len(work.requests), err)
	}
	request.RequestMissingScans = true
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil {
		t.Fatal("missing scans allowed recovery")
	}
	if len(work.requests) != 2 {
		t.Fatalf("work requests=%d, want two missing files", len(work.requests))
	}
	for i, requested := range work.requests {
		entry := resolver.entries[i+3]
		if requested.Descriptor.Source != entry.AssetRef || requested.Descriptor.CatalogGenerationID != selection.CatalogGenerationID ||
			requested.Descriptor.EntryFingerprint != entry.ContentDigest || requested.Descriptor.ProviderCapabilityRevision != 7 ||
			requested.Descriptor.Capability != capabilityspec.CapabilityMalwareScan {
			t.Fatalf("wrong scan request: %+v", requested.Descriptor)
		}
		if requested.Interest.OwnerKind != processing.InterestSystem || requested.Interest.PriorityClass != processing.PriorityBackground {
			t.Fatalf("legacy scan interest changed: %+v", requested.Interest)
		}
	}
	reader.payloads[row.ArtifactID] = []byte("invalid scanner result")
	work.requests = nil
	work.err = errors.New("continuation unavailable")
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil || len(work.requests) != 3 {
		t.Fatalf("stale and missing continuations: requests=%d err=%v", len(work.requests), err)
	}
	reader.payloads[row.ArtifactID] = payload
	work.err = nil
	work.requests = nil
	delete(assets, last)
	request.GuidedScanOwnerKey = "guided:" + strings.Repeat("f", 64)
	request.RequireComposedNamespaceProof = true
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", selection.RecoveryPointID).
		Updates(map[string]any{"state": "committed", "encrypted_source_namespace": ""}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil || errors.Is(err, recovery.ErrComposedSourceNamespaceMissing) || len(work.onceRequests) != 0 {
		t.Fatalf("unauthorized guided selection disclosed missing proof or queued work: requests=%d err=%v", len(work.onceRequests), err)
	}
	assets[last] = lastAsset
	request.MaxBytes = 0
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); !errors.Is(err, recovery.ErrExactSelectionLimit) || len(work.onceRequests) != 0 {
		t.Fatalf("limit did not precede missing proof: requests=%d err=%v", len(work.onceRequests), err)
	}
	request.MaxBytes = 1
	originalEntries := resolver.entries
	resolver.entries = resolver.entries[:len(resolver.entries)-1]
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil || errors.Is(err, recovery.ErrComposedSourceNamespaceMissing) || len(work.onceRequests) != 0 {
		t.Fatalf("invalid shape disclosed missing proof or queued work: requests=%d err=%v", len(work.onceRequests), err)
	}
	resolver.entries = originalEntries
	for _, scans := range []bool{true, false} {
		request.RequestMissingScans = scans
		if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); !errors.Is(err, recovery.ErrComposedSourceNamespaceMissing) || len(work.onceRequests) != 0 {
			t.Fatalf("missing proof scans=%v requests=%d err=%v", scans, len(work.onceRequests), err)
		}
	}
	request.RequestMissingScans = true
	request.RequireComposedNamespaceProof = false
	work.state = processing.ProcessingQueued
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); !errors.Is(err, recovery.ErrGuidedScanPending) {
		t.Fatalf("non-guided missing proof changed: %v", err)
	}
	work.onceRequests = nil
	request.RequireComposedNamespaceProof = true
	for _, values := range []map[string]any{
		{"state": "committed", "encrypted_source_namespace": "present"},
		{"state": "unknown", "encrypted_source_namespace": ""},
	} {
		if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", selection.RecoveryPointID).Updates(values).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); !errors.Is(err, recovery.ErrGuidedScanPending) {
			t.Fatalf("present or unknown proof changed existing branch: %v", err)
		}
		work.onceRequests = nil
	}
	for _, state := range []processing.ProcessingState{
		processing.ProcessingQueued, processing.ProcessingLeased, processing.ProcessingFetching,
		processing.ProcessingMaterializing, processing.ProcessingProcessing, processing.ProcessingUploading,
		processing.ProcessingValidating, processing.ProcessingRetryWait,
	} {
		work.onceRequests = nil
		work.state = state
		if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); !errors.Is(err, recovery.ErrGuidedScanPending) {
			t.Fatalf("state %s: expected pending, got %v", state, err)
		}
		if len(work.onceRequests) != 2 || len(work.requests) != 0 {
			t.Fatalf("state %s: guided requests=%d background=%d", state, len(work.onceRequests), len(work.requests))
		}
		for i, queued := range work.onceRequests {
			if queued.Descriptor.Source != resolver.entries[i+3].AssetRef || queued.Interest.OwnerKind != processing.InterestSystem ||
				queued.Interest.OwnerKey != request.GuidedScanOwnerKey || queued.Interest.PriorityClass != processing.PriorityInteractive || queued.Interest.Priority != 900 {
				t.Fatalf("wrong guided scan interest: %+v", queued)
			}
		}
	}
	work.state = processing.ProcessingFailed
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); !errors.Is(err, recovery.ErrGuidedScanFailed) {
		t.Fatalf("failed guided scan should return a terminal error: %v", err)
	}
	for _, state := range []processing.ProcessingState{processing.ProcessingSucceeded,
		processing.ProcessingCanceled, processing.ProcessingCancelRequested, processing.ProcessingExpired, processing.ProcessingSuperseded, ""} {
		work.state = state
		if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil || errors.Is(err, recovery.ErrGuidedScanPending) || errors.Is(err, recovery.ErrGuidedScanFailed) {
			t.Fatalf("state %s with no evidence should be unavailable: %v", state, err)
		}
	}
	work.state = processing.ProcessingQueued
	for _, failure := range []error{processing.ErrNotDeployed, processing.ErrQueueFull} {
		work.onceErr = failure
		if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil || errors.Is(err, recovery.ErrGuidedScanPending) || errors.Is(err, recovery.ErrGuidedScanFailed) {
			t.Fatalf("admission failure %v reported pending: %v", failure, err)
		}
	}
	work.onceErr = nil
	reader.payloads[row.ArtifactID] = []byte("invalid scanner result")
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil || errors.Is(err, recovery.ErrGuidedScanPending) {
		t.Fatalf("unreadable evidence reported pending: %v", err)
	}
	reader.payloads[row.ArtifactID] = payload
	work.onceRequests = nil
	work.once = func(scan processing.WorkRequest) (processing.WorkResult, error) {
		index := 1
		state := capabilityspec.ScanNoFinding
		if scan.Descriptor.Source == resolver.entries[4].AssetRef {
			index = 2
			state = capabilityspec.ScanFinding
		}
		asset := assets[scan.Descriptor.Source]
		item := model.BackupAssetRecoveryPlanItem{Ordinal: index + 2, RecoveryPointID: asset.Ref.RecoveryPointID,
			CatalogGenerationID: asset.CatalogGenerationID, EntryID: asset.Ref.EntryID}
		completedPayload, completedRow := seedManagedRecoveryEligibilitySecurityEvidence(t, db, now, item, asset, pipeline, bundle, state, index)
		reader.payloads[completedRow.ArtifactID] = completedPayload
		return processing.WorkResult{State: processing.ProcessingSucceeded}, nil
	}
	evidence, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request)
	if err != nil || evidence.Security.Decision.Kind != recovery.SecurityDecisionBlock || len(work.onceRequests) != 2 {
		t.Fatalf("concurrent completed scans did not supply blocked evidence: decision=%v requests=%d err=%v", evidence.Security.Decision.Kind, len(work.onceRequests), err)
	}
}

func TestGuidedMalwareAdmissionRespectsScannerInputLimit(t *testing.T) {
	db, adapter, resolver, selection, now := composedSecurityFixture(t, true)
	file := resolver.entries[2]
	asset := content.AuthorizedAsset{Ref: file.AssetRef, RepositoryID: selection.RepositoryID,
		CatalogGenerationID: selection.CatalogGenerationID, Provider: backupasset.ProviderRsync,
		ProviderCapabilityRevision: 7, SourceFingerprint: "current-source-v1", EntryFingerprint: file.ContentDigest,
		FingerprintStrength: "strong", Path: file.RelativePath}
	bundle := strings.Repeat("d", 64)
	if err := db.Create(&model.BackupAssetUpdaterMetadata{ID: strings.Repeat("e", 32), SourceKind: "admin_registered", SourceID: "guided-limit-test",
		Version: "1.0.0", ManifestDigest: strings.Repeat("1", 64), SigningKeyFingerprint: strings.Repeat("2", 64), BundleFingerprint: bundle,
		State: "active", ActivatedAt: &now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	profile, ok := capabilityspec.Lookup(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1, false)
	if !ok {
		t.Fatal("malware scan profile unavailable")
	}
	reader := &managedRecoveryEligibilitySecurityReaderFake{payloads: map[string][]byte{}}
	work := &processingRuntimeWorkRequesterFake{state: processing.ProcessingQueued}
	adapter.runtime.malwareEvidence, adapter.runtime.malwareWork = reader, work
	ownerKey := "guided:" + strings.Repeat("f", 64)
	for _, size := range []int64{0, profile.Limits.MaxInputBytes} {
		asset.Size = size
		work.onceRequests = nil
		pending, err := adapter.runtime.guidedMalwareAdmission(context.Background(), asset, ownerKey)
		if err != nil || !pending || len(work.onceRequests) != 1 {
			t.Fatalf("size %d: pending=%t requests=%d err=%v", size, pending, len(work.onceRequests), err)
		}
	}
	asset.Size = profile.Limits.MaxInputBytes + 1
	if _, err := adapter.runtime.recoverySecurityObservation(context.Background(), asset); !errors.Is(err, recovery.ErrGuidedScanLimit) {
		t.Fatalf("same-node oversized file with missing scan: %v", err)
	}
	work.onceRequests = nil
	pending, err := adapter.runtime.guidedMalwareAdmission(context.Background(), asset, ownerKey)
	if pending || !errors.Is(err, recovery.ErrGuidedScanLimit) || len(work.onceRequests) != 0 || len(work.requests) != 0 {
		t.Fatalf("oversized missing scan: pending=%t guided=%d background=%d err=%v", pending, len(work.onceRequests), len(work.requests), err)
	}
	pipeline, err := adapter.runtime.activePipelineFingerprint(context.Background(), profile.Capability, profile.OutputProfile)
	if err != nil {
		t.Fatal(err)
	}
	item := model.BackupAssetRecoveryPlanItem{RecoveryPointID: asset.Ref.RecoveryPointID, CatalogGenerationID: asset.CatalogGenerationID, EntryID: asset.Ref.EntryID}
	payload, row := seedManagedRecoveryEligibilitySecurityEvidence(t, db, now, item, asset, pipeline, bundle, capabilityspec.ScanNoFinding, 0)
	reader.payloads[row.ArtifactID] = payload
	pending, err = adapter.runtime.guidedMalwareAdmission(context.Background(), asset, ownerKey)
	if pending || err != nil || len(work.onceRequests) != 0 {
		t.Fatalf("oversized existing scan: pending=%t requests=%d err=%v", pending, len(work.onceRequests), err)
	}
	reader.payloads[row.ArtifactID] = []byte("invalid scanner result")
	pending, err = adapter.runtime.guidedMalwareAdmission(context.Background(), asset, ownerKey)
	if pending || err == nil || len(work.onceRequests) != 0 {
		t.Fatalf("oversized invalid scan: pending=%t requests=%d err=%v", pending, len(work.onceRequests), err)
	}
}
