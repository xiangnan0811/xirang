package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

const guidedTestManifest = `services:
  uptime-kuma:
    image: louislam/uptime-kuma:1
    environment:
      SECRET_TOKEN: private-environment-value
    volumes:
      - ./data:/app/data
    ports:
      - "3001:3001"
    restart: unless-stopped
`

type guidedDiscoveryFixture struct {
	point      catalog.RecoveryPointView
	entries    []provider.RsyncComposedEntry
	payload    string
	actor      content.DeliveryActor
	session    content.DeliverySession
	openCount  int
	closeErr   error
	openErr    error
	denied     bool
	revoked    bool
	afterClose func()
	resolve    func([]provider.RsyncComposedEntry) []provider.RsyncComposedEntry
}

func newGuidedDiscoveryFixture() *guidedDiscoveryFixture {
	repositoryID, pointID, generationID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	manifestDigest := sha256.Sum256([]byte(guidedTestManifest))
	fileDigest := sha256.Sum256([]byte("captured data"))
	ref := func(n string) backupasset.AssetRef {
		return backupasset.AssetRef{RecoveryPointID: pointID, EntryID: strings.Repeat(n, 64)}
	}
	entries := []provider.RsyncComposedEntry{
		{AssetRef: ref("1"), RelativePath: "files", SourceRoot: "files", Type: backupasset.CatalogEntryDirectory},
		{AssetRef: ref("2"), RelativePath: "files/private-project", SourceRoot: "files", Type: backupasset.CatalogEntryDirectory},
		{AssetRef: ref("3"), RelativePath: "files/private-project/docker-compose.yml", SourceRoot: "files", Type: backupasset.CatalogEntryFile, Size: int64(len(guidedTestManifest)), ContentDigest: hex.EncodeToString(manifestDigest[:])},
		{AssetRef: ref("4"), RelativePath: "files/private-project/data", SourceRoot: "files", Type: backupasset.CatalogEntryDirectory},
		{AssetRef: ref("5"), RelativePath: "files/private-project/data/kuma.db", SourceRoot: "files", Type: backupasset.CatalogEntryFile, Size: int64(len("captured data")), ContentDigest: hex.EncodeToString(fileDigest[:])},
	}
	count := int64(len(entries))
	return &guidedDiscoveryFixture{
		point: catalog.RecoveryPointView{
			RecoveryPointDTO: backupasset.RecoveryPointDTO{ID: pointID, RepositoryID: repositoryID, State: backupasset.RecoveryPointCommitted, ManifestDigest: strings.Repeat("d", 64), EntryCount: count},
			ComposedSource:   true,
			Catalog: catalog.StatusDTO{Generation: &catalog.GenerationDTO{ID: generationID, State: catalog.GenerationComplete},
				Coverage:            catalog.CoverageDTO{Status: catalog.CoverageComplete, ExpectedEntries: &count, IndexedEntries: count, ManifestDigest: strings.Repeat("d", 64)},
				ContentAvailability: catalog.ContentAvailabilityDTO{Available: true}},
		},
		entries: entries, payload: guidedTestManifest,
		actor:   content.DeliveryActor{UserID: 7, Username: "private-actor-name", Role: "admin"},
		session: content.DeliverySession{UserID: 7, Role: "admin"},
	}
}

func (fixture *guidedDiscoveryFixture) dependencies() guidedLaunchDependencies {
	return guidedLaunchDependencies{catalog: fixture, selections: fixture, composed: fixture,
		authorize: fixture, source: fixture, session: fixture, maxItems: 100, maxBytes: 1 << 20}
}

func (fixture *guidedDiscoveryFixture) detect(ids ...string) (GuidedRecoveryLaunchDetection, error) {
	return detectGuidedRecoveryLaunch(context.Background(), fixture.dependencies(), fixture.actor, fixture.session,
		fixture.point.RepositoryID, fixture.point.ID, fixture.point.Catalog.Generation.ID, ids)
}

func (fixture *guidedDiscoveryFixture) Validate(context.Context, content.DeliverySession) error {
	if fixture.revoked {
		return backupasset.ErrForbidden
	}
	return nil
}

func (fixture *guidedDiscoveryFixture) GetRecoveryPoint(_ context.Context, id string, scope catalog.AuthorizationScope) (catalog.RecoveryPointView, error) {
	if fixture.denied || id != fixture.point.ID || scope.UserID != fixture.actor.UserID || scope.Role != "admin" {
		return catalog.RecoveryPointView{}, backupasset.ErrNotFound
	}
	return fixture.point, nil
}

func (fixture *guidedDiscoveryFixture) FreezeSelection(_ context.Context, request recovery.SourceSelectionRequest) (recovery.ExactSelection, error) {
	if request.RepositoryID != fixture.point.RepositoryID || request.RecoveryPointID != fixture.point.ID ||
		request.CatalogGenerationID != fixture.point.Catalog.Generation.ID || request.TargetMode != recovery.TargetModeIsolated {
		return recovery.ExactSelection{}, recovery.ErrRecoverySourceChanged
	}
	selected := make(map[backupasset.AssetRef]bool)
	for _, requested := range request.AssetRefs {
		found := false
		for _, entry := range fixture.entries {
			if entry.AssetRef != requested {
				continue
			}
			found = true
			for _, candidate := range fixture.entries {
				if candidate.AssetRef == requested || entry.Type == backupasset.CatalogEntryDirectory && strings.HasPrefix(candidate.RelativePath, entry.RelativePath+"/") {
					selected[candidate.AssetRef] = true
				}
			}
		}
		if !found {
			return recovery.ExactSelection{}, recovery.ErrRecoverySourceChanged
		}
	}
	refs := make([]backupasset.AssetRef, 0, len(selected))
	for ref := range selected {
		refs = append(refs, ref)
	}
	if len(refs) > request.MaxItems {
		return recovery.ExactSelection{}, recovery.ErrExactSelectionLimit
	}
	return recovery.NewExactSelection(recovery.ExactSelectionInput{
		RepositoryID: request.RepositoryID, RecoveryPointID: request.RecoveryPointID, CatalogGenerationID: request.CatalogGenerationID,
		AssetRefs: refs, SourceRevision: recovery.SourceRevision{Kind: recovery.SourceRevisionImmutable,
			Immutable: &recovery.ImmutableSourceRevision{LocatorDigest: strings.Repeat("e", 64), ManifestDigest: fixture.point.ManifestDigest}},
	})
}

func (fixture *guidedDiscoveryFixture) ResolveRsyncComposedSelection(_ context.Context, request provider.RsyncComposedSelectionRequest) ([]provider.RsyncComposedEntry, error) {
	byRef := make(map[backupasset.AssetRef]provider.RsyncComposedEntry, len(fixture.entries))
	for _, entry := range fixture.entries {
		byRef[entry.AssetRef] = entry
	}
	entries := make([]provider.RsyncComposedEntry, 0, len(request.AssetRefs))
	for _, ref := range request.AssetRefs {
		entry, ok := byRef[ref]
		if !ok {
			return nil, errors.New("private-provider-error")
		}
		entries = append(entries, entry)
	}
	if fixture.resolve != nil {
		entries = fixture.resolve(entries)
	}
	return entries, nil
}

func (fixture *guidedDiscoveryFixture) Authorize(_ context.Context, _ content.DeliveryActor, ref backupasset.AssetRef, _ content.DeliveryAction) (content.AuthorizedAsset, error) {
	for _, entry := range fixture.entries {
		if entry.AssetRef == ref {
			return content.AuthorizedAsset{Ref: ref, RepositoryID: fixture.point.RepositoryID, CatalogGenerationID: fixture.point.Catalog.Generation.ID,
				Provider: backupasset.ProviderRsync, ProviderCapabilityRevision: 1, SourceFingerprint: "bound-source",
				EntryFingerprint: entry.ContentDigest, FingerprintStrength: "strong", Size: entry.Size, Path: entry.RelativePath}, nil
		}
	}
	return content.AuthorizedAsset{}, backupasset.ErrNotFound
}

func (fixture *guidedDiscoveryFixture) Reauthorize(context.Context, content.DeliveryActor, content.AuthorizedAsset, content.DeliveryAction) error {
	if fixture.revoked {
		return backupasset.ErrForbidden
	}
	return nil
}

func (fixture *guidedDiscoveryFixture) OpenContentSource(_ context.Context, request content.SourceRequest) (content.SourceSession, error) {
	fixture.openCount++
	if fixture.openErr != nil {
		return nil, fixture.openErr
	}
	return &guidedDiscoverySource{fixture: fixture, request: request, reader: &guidedDiscoveryReader{Reader: strings.NewReader(fixture.payload)}}, nil
}

func (*guidedDiscoveryFixture) ValidateContentCacheRoot(context.Context, string) error { return nil }

type guidedDiscoverySource struct {
	fixture *guidedDiscoveryFixture
	request content.SourceRequest
	reader  *guidedDiscoveryReader
}

func (source *guidedDiscoverySource) Stat() content.SourceStat {
	return content.SourceStat{Size: source.request.MaxBytes, SourceFingerprint: source.request.ExpectedSource,
		EntryFingerprint: source.request.ExpectedEntry, FingerprintStrong: true}
}
func (*guidedDiscoverySource) Capabilities() content.SourceCapabilities {
	return content.SourceCapabilities{Provider: backupasset.ProviderRsync, Sequential: true}
}
func (source *guidedDiscoverySource) Reader() content.SourceReader { return source.reader }
func (*guidedDiscoverySource) Revalidate(context.Context) error    { return nil }
func (source *guidedDiscoverySource) Close() error {
	if source.fixture.afterClose != nil {
		source.fixture.afterClose()
	}
	return source.fixture.closeErr
}

type guidedDiscoveryReader struct{ *strings.Reader }

func (*guidedDiscoveryReader) Close() error { return nil }
func (reader *guidedDiscoveryReader) ProviderBytes() int64 {
	return reader.Size() - int64(reader.Len())
}

func TestGuidedLaunchDiscoveryRecognizesSelectedKumaWithoutDisclosure(t *testing.T) {
	fixture := newGuidedDiscoveryFixture()
	result, err := fixture.detect(fixture.entries[0].AssetRef.EntryID)
	if err != nil || result.Status != recoverylaunch.Supported || result.Method != recoverylaunch.DockerCompose || result.Reason != "" {
		t.Fatalf("recognition = %v, error = %v", result, err)
	}
	digest := sha256.Sum256([]byte(guidedTestManifest))
	if result.ManifestDigest != hex.EncodeToString(digest[:]) || result.ProjectRoot != "files/private-project" ||
		result.ManifestPath != "files/private-project/docker-compose.yml" || fixture.openCount != 1 {
		t.Fatal("manifest identity or nested project root was not bound")
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, exposed := range []string{string(encoded), fmt.Sprintf("%+v", result), fmt.Sprintf("%#v", result)} {
		for _, private := range []string{"private-environment-value", "SECRET_TOKEN", "private-actor-name", "private-project", result.ManifestDigest} {
			if strings.Contains(exposed, private) {
				t.Fatalf("private data exposed: %s", exposed)
			}
		}
	}
}

func TestGuidedLaunchDiscoveryRejectsSelectionAndAuthorityDrift(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*guidedDiscoveryFixture)
		ids  func(*guidedDiscoveryFixture) []string
		want error
	}{
		{"foreign catalog", func(f *guidedDiscoveryFixture) { f.denied = true }, nil, backupasset.ErrNotFound},
		{"session revoked", func(f *guidedDiscoveryFixture) { f.revoked = true }, nil, backupasset.ErrForbidden},
		{"foreign generation", nil, func(*guidedDiscoveryFixture) []string { return []string{strings.Repeat("f", 64)} }, backupasset.ErrConflict},
		{"incomplete catalog", func(f *guidedDiscoveryFixture) { f.point.Catalog.Coverage.IndexedEntries-- }, nil, backupasset.ErrConflict},
		{"provider inventory missing entry", func(f *guidedDiscoveryFixture) {
			f.resolve = func(e []provider.RsyncComposedEntry) []provider.RsyncComposedEntry { return e[:len(e)-1] }
		}, nil, backupasset.ErrConflict},
		{"changed bytes", func(f *guidedDiscoveryFixture) {
			f.payload = strings.Replace(f.payload, "uptime-kuma:1", "uptime-kuma:2", 1)
		}, nil, backupasset.ErrConflict},
		{"failed close", func(f *guidedDiscoveryFixture) { f.closeErr = errors.New("private-provider-error") }, nil, backupasset.ErrCapabilityUnavailable},
		{"session revoked during read", func(f *guidedDiscoveryFixture) { f.afterClose = func() { f.revoked = true } }, nil, backupasset.ErrForbidden},
		{"generation changed during read", func(f *guidedDiscoveryFixture) {
			f.afterClose = func() { f.point.Catalog.Generation.ID = strings.Repeat("f", 32) }
		}, nil, backupasset.ErrConflict},
		{"provider failure is redacted", func(f *guidedDiscoveryFixture) { f.openErr = errors.New("private-provider-error") }, nil, backupasset.ErrCapabilityUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newGuidedDiscoveryFixture()
			if test.edit != nil {
				test.edit(fixture)
			}
			ids := []string{fixture.entries[0].AssetRef.EntryID}
			if test.ids != nil {
				ids = test.ids(fixture)
			}
			result, err := fixture.detect(ids...)
			if !errors.Is(err, test.want) || result.Status != "" {
				t.Fatalf("recognition = %v, error = %v, want %v", result, err, test.want)
			}
			if err != nil && (strings.Contains(err.Error(), "private-provider-error") || strings.Contains(err.Error(), "private-project")) {
				t.Fatalf("private error: %v", err)
			}
		})
	}
}

func TestGuidedLaunchDiscoveryOnlyIncludesSelectedInventory(t *testing.T) {
	fixture := newGuidedDiscoveryFixture()
	// Selecting the manifest alone must not infer the unselected data directory.
	result, err := fixture.detect(fixture.entries[2].AssetRef.EntryID)
	if err != nil || result.Status != recoverylaunch.Unsupported || result.ManifestDigest != "" {
		t.Fatalf("incomplete selection = %v, error = %v", result, err)
	}
	fixture = newGuidedDiscoveryFixture()
	fixture.entries[2].RelativePath = "files/private-project/not-compose.yml"
	result, err = fixture.detect(fixture.entries[0].AssetRef.EntryID)
	if err != nil || result.Status != recoverylaunch.Unrecognized || fixture.openCount != 0 {
		t.Fatalf("absent manifest = %v, error = %v", result, err)
	}
	fixture = newGuidedDiscoveryFixture()
	duplicate := fixture.entries[2]
	duplicate.AssetRef.EntryID = strings.Repeat("6", 64)
	duplicate.RelativePath = "files/other/compose.yaml"
	fixture.entries = append(fixture.entries, duplicate)
	result, err = fixture.detect(fixture.entries[0].AssetRef.EntryID)
	if err != nil || result.Status != recoverylaunch.Unsupported || fixture.openCount != 0 {
		t.Fatalf("multiple manifests = %v, error = %v", result, err)
	}
	fixture = newGuidedDiscoveryFixture()
	fixture.payload = strings.Replace(fixture.payload, "    image: louislam/uptime-kuma:1", "    build: ./local", 1)
	digest := sha256.Sum256([]byte(fixture.payload))
	fixture.entries[2].ContentDigest = hex.EncodeToString(digest[:])
	fixture.entries[2].Size = int64(len(fixture.payload))
	result, err = fixture.detect(fixture.entries[0].AssetRef.EntryID)
	if err != nil || result.Status != recoverylaunch.Unsupported || result.Reason == "" {
		t.Fatalf("unsupported Compose = %v, error = %v", result, err)
	}
}

func TestGuidedLaunchDiscoveryRejectsForeignGenerationAndRole(t *testing.T) {
	fixture := newGuidedDiscoveryFixture()
	deps := fixture.dependencies()
	args := []string{fixture.entries[0].AssetRef.EntryID}
	result, err := detectGuidedRecoveryLaunch(context.Background(), deps, fixture.actor, fixture.session,
		fixture.point.RepositoryID, fixture.point.ID, strings.Repeat("f", 32), args)
	if !errors.Is(err, backupasset.ErrConflict) || result.Status != "" || fixture.openCount != 0 {
		t.Fatalf("foreign generation = %v, error = %v", result, err)
	}
	actor, session := fixture.actor, fixture.session
	actor.Role, session.Role = "operator", "operator"
	result, err = detectGuidedRecoveryLaunch(context.Background(), deps, actor, session,
		fixture.point.RepositoryID, fixture.point.ID, fixture.point.Catalog.Generation.ID, args)
	if !errors.Is(err, backupasset.ErrForbidden) || result.Status != "" || fixture.openCount != 0 {
		t.Fatalf("operator scope = %v, error = %v", result, err)
	}
}

var _ io.ReadCloser = (*guidedDiscoveryReader)(nil)

func TestGuidedLaunchDiscoveryUsesRealSelectionFreezer(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_GUIDED_DISCOVERY_SOURCE_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	db := openRuntimeTestDB(t)
	if err := db.AutoMigrate(&model.BackupRepository{}, &model.RecoveryPoint{}, &model.RecoveryPointManifest{},
		&model.CatalogGeneration{}, &model.CatalogEntry{}, &model.BackupAssetRecoveryPlan{}, &model.BackupAssetRecoveryPlanItem{}); err != nil {
		t.Fatal(err)
	}
	fixture := newGuidedDiscoveryFixture()
	manifestID := strings.Repeat("f", 32)
	rows := []any{
		&model.BackupRepository{ID: fixture.point.RepositoryID, ProviderKind: string(backupasset.ProviderRsync),
			VersionMode: string(backupasset.VersionNativeSnapshot), Status: string(backupasset.RepositoryOnline)},
		&model.RecoveryPoint{ID: fixture.point.ID, RepositoryID: fixture.point.RepositoryID,
			EncryptedProviderLocator: "FAKE_GUIDED_DISCOVERY_LOCATOR", ComposedSource: true,
			Semantics: string(backupasset.PointXirangManifest), State: string(backupasset.RecoveryPointCommitted),
			PhysicalAvailability: string(backupasset.PhysicalOnline), ManifestDigestAlgorithm: "sha256",
			ManifestDigest: fixture.point.ManifestDigest},
		&model.RecoveryPointManifest{ID: manifestID, RecoveryPointID: fixture.point.ID, Revision: 1,
			DigestAlgorithm: "sha256", Digest: fixture.point.ManifestDigest, Completeness: string(backupasset.ManifestComplete), IsActive: true},
		&model.CatalogGeneration{ID: fixture.point.Catalog.Generation.ID, RecoveryPointID: fixture.point.ID,
			ManifestID: &manifestID, State: string(catalog.GenerationComplete), IsActive: true},
	}
	for _, row := range rows {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	idsByPath := make(map[string]string, len(fixture.entries))
	for _, entry := range fixture.entries {
		idsByPath[entry.RelativePath] = entry.AssetRef.EntryID
	}
	for _, entry := range fixture.entries {
		row := model.CatalogEntry{GenerationID: fixture.point.Catalog.Generation.ID, RecoveryPointID: fixture.point.ID,
			EntryID: entry.AssetRef.EntryID, NormalizedPath: entry.RelativePath, Name: path.Base(entry.RelativePath),
			EntryType: string(entry.Type), Size: entry.Size}
		if id, found := idsByPath[path.Dir(entry.RelativePath)]; found {
			row.ParentEntryID = &id
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	freezer, err := recovery.NewSourceValidator(db)
	if err != nil {
		t.Fatal(err)
	}
	deps := fixture.dependencies()
	deps.selections = freezer
	detect := func() (GuidedRecoveryLaunchDetection, error) {
		return detectGuidedRecoveryLaunch(context.Background(), deps, fixture.actor, fixture.session,
			fixture.point.RepositoryID, fixture.point.ID, fixture.point.Catalog.Generation.ID,
			[]string{fixture.entries[0].AssetRef.EntryID})
	}
	result, err := detect()
	if err != nil || result.Status != recoverylaunch.Supported {
		t.Fatalf("real frozen selection = %v, error = %v", result, err)
	}
	// Persist the same expanded selection an approved guided plan freezes. The
	// data directory and kuma.db must not be submitted as separate roots.
	selection, err := freezer.FreezeSelection(context.Background(), recovery.SourceSelectionRequest{
		RepositoryID: fixture.point.RepositoryID, RecoveryPointID: fixture.point.ID,
		CatalogGenerationID: fixture.point.Catalog.Generation.ID, AssetRefs: []backupasset.AssetRef{fixture.entries[0].AssetRef},
		MaxItems: 100, TargetMode: recovery.TargetModeIsolated,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := model.BackupAssetRecoveryPlan{ID: strings.Repeat("9", 32), RequesterID: fixture.actor.UserID,
		Endpoint: recovery.GuidedPlanEndpoint, RepositoryID: selection.RepositoryID, RecoveryPointID: selection.RecoveryPointID,
		CatalogGenerationID: selection.CatalogGenerationID, SourceRevisionDigest: selection.SourceRevisionDigest,
		SourceRevisionKind: string(selection.SourceRevision.Kind), ImmutableLocatorDigest: selection.SourceRevision.Immutable.LocatorDigest,
		ImmutableManifestDigest: selection.SourceRevision.Immutable.ManifestDigest, EncryptedSourceLocator: "FAKE_GUIDED_DISCOVERY_LOCATOR",
		SelectionDigest: selection.SelectionDigest, BindingDigest: strings.Repeat("b", 64),
		TargetMode: string(recovery.TargetModeIsolated), ConflictPolicy: string(recovery.ConflictFailOnConflict)}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	entriesByID := make(map[string]provider.RsyncComposedEntry, len(fixture.entries))
	for _, entry := range fixture.entries {
		entriesByID[entry.AssetRef.EntryID] = entry
	}
	for i, ref := range selection.AssetRefs {
		entry := entriesByID[ref.EntryID]
		item := model.BackupAssetRecoveryPlanItem{ID: fmt.Sprintf("%032x", i+1), PlanID: plan.ID, Ordinal: i,
			RecoveryPointID: plan.RecoveryPointID, CatalogGenerationID: plan.CatalogGenerationID, EntryID: ref.EntryID,
			EntryType: string(entry.Type), RelativePathDigest: publication.RecoveryPlanItemPathDigest(plan.RepositoryID,
				plan.RecoveryPointID, plan.CatalogGenerationID, ref.EntryID, entry.RelativePath)}
		if err := db.Create(&item).Error; err != nil {
			t.Fatal(err)
		}
	}
	planDetect := func(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, repositoryID, pointID, generationID string, ids []string) (GuidedRecoveryLaunchDetection, error) {
		return detectGuidedRecoveryLaunch(ctx, deps, actor, session, repositoryID, pointID, generationID, ids)
	}
	digest := func() (string, error) {
		return planLaunchDigest(context.Background(), db, fixture.actor, fixture.session, plan.ID, 100, planDetect)
	}
	if got, err := digest(); err != nil || got != result.ManifestDigest {
		t.Fatalf("approved frozen launch digest = %q, error = %v", got, err)
	}
	// Entries from another generation must not affect the frozen roots.
	foreignGeneration := model.CatalogEntry{GenerationID: strings.Repeat("8", 32), RecoveryPointID: plan.RecoveryPointID,
		EntryID: fixture.entries[0].AssetRef.EntryID, ParentEntryID: &fixture.entries[3].AssetRef.EntryID,
		NormalizedPath: "foreign/private", Name: "private", EntryType: string(backupasset.CatalogEntryDirectory)}
	if err := db.Create(&foreignGeneration).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := digest(); err != nil || got != result.ManifestDigest {
		t.Fatalf("foreign generation changed digest = %q, error = %v", got, err)
	}
	// A frozen item's path is part of its approved security binding.
	fileID := fixture.entries[4].AssetRef.EntryID
	if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", plan.CatalogGenerationID, fileID).
		Update("normalized_path", "files/private-project/data/changed.db").Error; err != nil {
		t.Fatal(err)
	}
	if got, err := digest(); !errors.Is(err, recovery.ErrRecoverySourceChanged) || got != "" {
		t.Fatalf("changed frozen path digest = %q, error = %v", got, err)
	}
	if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", plan.CatalogGenerationID, fileID).
		Update("normalized_path", fixture.entries[4].RelativePath).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.CatalogGeneration{}).Where("id = ?", plan.CatalogGenerationID).Update("is_active", false).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := digest(); err == nil || got != "" {
		t.Fatalf("inactive generation digest = %q, error = %v", got, err)
	}
	if err := db.Model(&model.CatalogGeneration{}).Where("id = ?", plan.CatalogGenerationID).Update("is_active", true).Error; err != nil {
		t.Fatal(err)
	}
	// A new descendant would expand the reconstructed root beyond the plan.
	extraID := strings.Repeat("7", 64)
	parentID := fixture.entries[3].AssetRef.EntryID
	extra := model.CatalogEntry{GenerationID: plan.CatalogGenerationID, RecoveryPointID: plan.RecoveryPointID,
		EntryID: extraID, ParentEntryID: &parentID, NormalizedPath: "files/private-project/data/extra", Name: "extra", EntryType: string(backupasset.CatalogEntryFile)}
	if err := db.Create(&extra).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := digest(); !errors.Is(err, recovery.ErrRecoverySourceChanged) || got != "" {
		t.Fatalf("changed selection digest = %q, error = %v", got, err)
	}
	if err := db.Where("generation_id = ? AND entry_id = ?", extra.GenerationID, extraID).Delete(&model.CatalogEntry{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.BackupRepository{}).Where("id = ?", plan.RepositoryID).Update("status", string(backupasset.RepositoryOffline)).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := digest(); err == nil || got != "" {
		t.Fatalf("offline source digest = %q, error = %v", got, err)
	}
	if err := db.Model(&model.BackupRepository{}).Where("id = ?", plan.RepositoryID).Update("status", string(backupasset.RepositoryOnline)).Error; err != nil {
		t.Fatal(err)
	}
	// A genuine manifest entry linked to the wrong Catalog parent is not part
	// of the selected path even though the freezer would expand the bad link.
	foreign := fixture.entries[4]
	foreign.AssetRef.EntryID = strings.Repeat("6", 64)
	foreign.RelativePath, foreign.SourceRoot = "other/unrelated", "other"
	fixture.entries = append(fixture.entries, foreign)
	parentID = fixture.entries[1].AssetRef.EntryID
	if err := db.Create(&model.CatalogEntry{GenerationID: fixture.point.Catalog.Generation.ID,
		RecoveryPointID: fixture.point.ID, EntryID: foreign.AssetRef.EntryID, ParentEntryID: &parentID,
		NormalizedPath: foreign.RelativePath, Name: "unrelated", EntryType: string(foreign.Type), Size: foreign.Size}).Error; err != nil {
		t.Fatal(err)
	}
	if result, err := detect(); !errors.Is(err, backupasset.ErrConflict) || result.Status != "" {
		t.Fatalf("unrelated subtree was included: result=%v error=%v", result, err)
	}
}
