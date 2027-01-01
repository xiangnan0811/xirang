package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"slices"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
)

const (
	guidedLaunchMaxManifestBytes = backupsource.MaxSealedConfigBytes
	guidedLaunchMaxItems         = 10000 // Recovery's exact selection ceiling.
)

// GuidedRecoveryLaunchDetection is source-only recognition, not authorization
// to launch. The private fields are for binding the later launch to this exact
// project; neither they nor manifest contents belong in an API response.
type GuidedRecoveryLaunchDetection struct {
	SplitPlan       *recoverylaunch.SplitPlan     `json:"-"`
	SplitEntries    []provider.RsyncComposedEntry `json:"-"`
	SplitClients    []recoverytarget.PGClient     `json:"-"`
	Status          recoverylaunch.Status         `json:"status"`
	Method          string                        `json:"method,omitempty"`
	Reason          string                        `json:"reason,omitempty"`
	ManifestDigest  string                        `json:"-"`
	ProjectRoot     string                        `json:"-"` // Point-relative; empty is the point root.
	ManifestPath    string                        `json:"-"` // Point-relative.
	previewServices []guidedPreviewService
}

type guidedPreviewService struct {
	imageID, platform           string
	importedPG                  bool
	containerName, databaseName string
	name                        string
	image                       string
	ports                       []recoverylaunch.PortBinding
}

func (result GuidedRecoveryLaunchDetection) String() string {
	return fmt.Sprintf("GuidedRecoveryLaunchDetection{status:%s method:%s}", result.Status, result.Method)
}

func (result GuidedRecoveryLaunchDetection) GoString() string { return result.String() }

type guidedLaunchCatalog interface {
	GetRecoveryPoint(context.Context, string, catalog.AuthorizationScope) (catalog.RecoveryPointView, error)
}

type guidedLaunchSelectionFreezer interface {
	FreezeSelection(context.Context, recovery.SourceSelectionRequest) (recovery.ExactSelection, error)
}

type guidedLaunchDependencies struct {
	catalog    guidedLaunchCatalog
	selections guidedLaunchSelectionFreezer
	composed   provider.RsyncComposedSelectionResolver
	authorize  content.AssetAuthorizer
	source     content.SourceResolver
	session    content.DeliverySessionValidator
	maxItems   int
	maxBytes   int64
}

// DetectGuidedRecoveryLaunch inspects only the exact selected source. EntryIDs
// are the same selection submitted to the guided plan; for a whole point the
// caller first resolves its root IDs with recovery.ResolveGuidedWholePointEntryIDs.
// No target, helper, grant, or job is touched by this operation.
func (runtime *Runtime) DetectGuidedRecoveryLaunch(
	ctx context.Context, actor content.DeliveryActor, session content.DeliverySession,
	repositoryID, pointID, generationID string, entryIDs []string,
) (GuidedRecoveryLaunchDetection, error) {
	if runtime == nil || runtime.foundation == nil || runtime.catalogService == nil || runtime.repository == nil ||
		runtime.contentAuthorizer == nil || runtime.contentAuthorizer.db == nil || runtime.contentSession == nil {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchUnavailable()
	}
	config, err := runtime.foundation.RecoveryConfig()
	if err != nil || !config.Enabled || config.MaxSelectionItems <= 0 || config.MaxLogicalBytes <= 0 {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchUnavailable()
	}
	selections, err := recovery.NewSourceValidator(runtime.contentAuthorizer.db)
	if err != nil {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchUnavailable()
	}
	return detectGuidedRecoveryLaunch(ctx, guidedLaunchDependencies{
		catalog: runtime.catalogService, selections: selections, composed: runtime.repository,
		authorize: runtime.contentAuthorizer, source: runtime.repository, session: runtime.contentSession,
		maxItems: min(config.MaxSelectionItems, guidedLaunchMaxItems), maxBytes: config.MaxLogicalBytes,
	}, actor, session, repositoryID, pointID, generationID, entryIDs)
}

func detectGuidedRecoveryLaunch(
	ctx context.Context, deps guidedLaunchDependencies, actor content.DeliveryActor, session content.DeliverySession,
	repositoryID, pointID, generationID string, entryIDs []string,
) (GuidedRecoveryLaunchDetection, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return GuidedRecoveryLaunchDetection{}, err
	}
	if deps.catalog == nil || deps.selections == nil || deps.composed == nil || deps.authorize == nil ||
		deps.source == nil || deps.session == nil || deps.maxItems <= 0 || deps.maxItems > guidedLaunchMaxItems || deps.maxBytes <= 0 {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchUnavailable()
	}
	if actor.UserID == 0 || actor.Role != "admin" || session.UserID != actor.UserID || session.Role != actor.Role {
		return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch session", backupasset.ErrForbidden)
	}
	if backupasset.ValidateOpaqueID(repositoryID) != nil || backupasset.ValidateOpaqueID(pointID) != nil ||
		backupasset.ValidateOpaqueID(generationID) != nil || len(entryIDs) == 0 || len(entryIDs) > deps.maxItems {
		return GuidedRecoveryLaunchDetection{}, recovery.ErrInvalidExactSelection
	}
	refs := make([]backupasset.AssetRef, len(entryIDs))
	for i, id := range entryIDs {
		refs[i] = backupasset.AssetRef{RecoveryPointID: pointID, EntryID: id}
		if backupasset.ValidateAssetRef(refs[i]) != nil {
			return GuidedRecoveryLaunchDetection{}, recovery.ErrInvalidExactSelection
		}
	}
	scope := catalog.AuthorizationScope{UserID: actor.UserID, Role: actor.Role}
	checkPoint := func() (catalog.RecoveryPointView, error) {
		if err := deps.session.Validate(ctx, session); err != nil {
			if ctx.Err() != nil {
				return catalog.RecoveryPointView{}, ctx.Err()
			}
			return catalog.RecoveryPointView{}, fmt.Errorf("%w: guided launch session", backupasset.ErrForbidden)
		}
		point, err := deps.catalog.GetRecoveryPoint(ctx, pointID, scope)
		if err != nil {
			return catalog.RecoveryPointView{}, guidedLaunchError(ctx, err)
		}
		if point.ID != pointID || point.RepositoryID != repositoryID || point.State != backupasset.RecoveryPointCommitted ||
			point.Catalog.Generation == nil || point.Catalog.Generation.ID != generationID ||
			point.Catalog.Generation.State != catalog.GenerationComplete || point.Catalog.Coverage.Status != catalog.CoverageComplete ||
			point.Catalog.Coverage.ExpectedEntries == nil || *point.Catalog.Coverage.ExpectedEntries != point.EntryCount ||
			point.Catalog.Coverage.IndexedEntries != point.EntryCount || point.Catalog.Coverage.ManifestDigest != point.ManifestDigest ||
			!point.Catalog.ContentAvailability.Available {
			return catalog.RecoveryPointView{}, fmt.Errorf("%w: guided launch source changed", backupasset.ErrConflict)
		}
		return point, nil
	}
	point, err := checkPoint()
	if err != nil {
		return GuidedRecoveryLaunchDetection{}, err
	}
	if !point.ComposedSource {
		// Ordinary points can establish a standalone legacy cluster export only.
		result := GuidedRecoveryLaunchDetection{Status: recoverylaunch.Unsupported, Reason: "Automatic start cannot be verified for this recovery point; restore files only."}
		if point.SourceProofStored && point.Semantics == backupasset.PointXirangManifest && point.ProducingNodeID > 0 {
			result, err = detectGuidedLegacyCluster(ctx, deps, actor, session, repositoryID, pointID, generationID, entryIDs, point.ManifestDigest)
			if err != nil {
				return GuidedRecoveryLaunchDetection{}, err
			}
		}
		current, err := checkPoint()
		if err != nil {
			return GuidedRecoveryLaunchDetection{}, err
		}
		if current.ComposedSource || current.ManifestDigest != point.ManifestDigest || current.EntryCount != point.EntryCount || current.SourceProofStored != point.SourceProofStored || current.Semantics != point.Semantics || current.ProducingNodeID != point.ProducingNodeID {
			return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch source changed", backupasset.ErrConflict)
		}
		return result, nil
	}
	request := recovery.SourceSelectionRequest{RepositoryID: repositoryID, RecoveryPointID: pointID,
		CatalogGenerationID: generationID, AssetRefs: refs, MaxItems: deps.maxItems, TargetMode: recovery.TargetModeIsolated}
	selection, err := deps.selections.FreezeSelection(ctx, request)
	if err != nil {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchError(ctx, err)
	}
	if selection.Validate() != nil || selection.RepositoryID != repositoryID || selection.RecoveryPointID != pointID ||
		selection.CatalogGenerationID != generationID || selection.SourceRevision.Kind != recovery.SourceRevisionImmutable ||
		selection.SourceRevision.Immutable == nil || selection.SourceRevision.Immutable.ManifestDigest != point.ManifestDigest {
		return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch selection changed", backupasset.ErrConflict)
	}
	composedRequest := provider.RsyncComposedSelectionRequest{
		RequesterID: actor.UserID, RepositoryID: repositoryID, RecoveryPointID: pointID, CatalogGenerationID: generationID,
		SelectionDigest: selection.SelectionDigest, SourceRevisionDigest: selection.SourceRevisionDigest,
		ManifestDigest: point.ManifestDigest, AssetRefs: selection.AssetRefs,
	}
	entries, err := deps.composed.ResolveRsyncComposedSelection(ctx, composedRequest)
	if err != nil {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchError(ctx, err)
	}
	if _, err := recovery.ValidateComposedRecoveryEntries(entries, selection.AssetRefs); err != nil {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchError(ctx, err)
	}
	// An authenticated entry must also be under an explicitly selected root;
	// a corrupt Catalog parent link must not pull in another source subtree.
	byRef := make(map[backupasset.AssetRef]provider.RsyncComposedEntry, len(entries))
	for _, entry := range entries {
		byRef[entry.AssetRef] = entry
	}
	directories := make(map[string]bool, len(refs))
	explicit := make(map[backupasset.AssetRef]bool, len(refs))
	for _, ref := range refs {
		root, found := byRef[ref]
		if !found {
			return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch selection changed", backupasset.ErrConflict)
		}
		explicit[ref] = true
		if root.Type == backupasset.CatalogEntryDirectory {
			directories[root.RelativePath] = true
		}
	}
	for _, entry := range entries {
		included := explicit[entry.AssetRef]
		for parent := path.Dir(entry.RelativePath); !included && parent != "."; parent = path.Dir(parent) {
			included = directories[parent]
		}
		if !included {
			return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch selection changed", backupasset.ErrConflict)
		}
	}
	var total int64
	for _, entry := range entries {
		if entry.Size > deps.maxBytes-total {
			return GuidedRecoveryLaunchDetection{}, recovery.ErrExactSelectionLimit
		}
		total += entry.Size
	}
	// Repeat the selection and manifest proof after I/O. This catches an active
	// generation, source binding, selected subtree, or session changing while
	// recognition was in progress, including the no-manifest path.
	finish := func(result GuidedRecoveryLaunchDetection) (GuidedRecoveryLaunchDetection, error) {
		currentPoint, err := checkPoint()
		if err != nil {
			return GuidedRecoveryLaunchDetection{}, err
		}
		if !currentPoint.ComposedSource || currentPoint.ManifestDigest != point.ManifestDigest || currentPoint.EntryCount != point.EntryCount {
			return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch source changed", backupasset.ErrConflict)
		}
		current, err := deps.selections.FreezeSelection(ctx, request)
		if err != nil {
			return GuidedRecoveryLaunchDetection{}, guidedLaunchError(ctx, err)
		}
		if current.Validate() != nil || current.SelectionDigest != selection.SelectionDigest ||
			current.SourceRevisionDigest != selection.SourceRevisionDigest {
			return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch selection changed", backupasset.ErrConflict)
		}
		currentEntries, err := deps.composed.ResolveRsyncComposedSelection(ctx, composedRequest)
		if err != nil {
			return GuidedRecoveryLaunchDetection{}, guidedLaunchError(ctx, err)
		}
		if !reflect.DeepEqual(entries, currentEntries) {
			return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch inventory changed", backupasset.ErrConflict)
		}
		if _, err := checkPoint(); err != nil {
			return GuidedRecoveryLaunchDetection{}, err
		}
		return result, nil
	}

	inventory := make([]recoverylaunch.Entry, 0, len(entries))
	byPath := make(map[string]*provider.RsyncComposedEntry, len(entries))
	for i := range entries {
		entry := &entries[i]
		if entry.ManagedInputsMissing {
			return finish(GuidedRecoveryLaunchDetection{Status: recoverylaunch.Unsupported, Reason: "Select the complete project image bundle to start the application."})
		}
		byPath[entry.RelativePath] = entry
		var kind recoverylaunch.EntryType
		switch entry.Type {
		case backupasset.CatalogEntryFile:
			kind = recoverylaunch.RegularFile
		case backupasset.CatalogEntryDirectory:
			kind = recoverylaunch.Directory
		case backupasset.CatalogEntrySymlink:
			kind = recoverylaunch.Symlink
		}
		inventory = append(inventory, recoverylaunch.Entry{Path: entry.RelativePath, Type: kind})
	}
	read := func(name string) ([]byte, error) {
		manifest := byPath[name]
		if manifest == nil || manifest.Type != backupasset.CatalogEntryFile || manifest.Size > guidedLaunchMaxManifestBytes {
			return nil, guidedLaunchUnavailable()
		}
		asset, err := deps.authorize.Authorize(ctx, actor, manifest.AssetRef, content.DeliveryPreview)
		if err != nil {
			return nil, guidedLaunchError(ctx, err)
		}
		if asset.Ref != manifest.AssetRef || asset.RepositoryID != repositoryID || asset.CatalogGenerationID != generationID ||
			asset.Provider != backupasset.ProviderRsync || asset.ProviderCapabilityRevision <= 0 || asset.SourceFingerprint == "" ||
			asset.EntryFingerprint != manifest.ContentDigest || asset.FingerprintStrength != "strong" || asset.Size != manifest.Size ||
			asset.Path != manifest.RelativePath {
			return nil, fmt.Errorf("%w: guided launch manifest changed", backupasset.ErrConflict)
		}
		source, err := deps.source.OpenContentSource(ctx, content.SourceRequest{Ref: asset.Ref, CatalogGenerationID: generationID,
			ExpectedSource: asset.SourceFingerprint, ExpectedEntry: asset.EntryFingerprint, Mode: content.SourceModeSequential, MaxBytes: asset.Size})
		if err != nil || source == nil {
			if source != nil {
				_ = source.Close()
			}
			return nil, guidedLaunchError(ctx, err)
		}
		stat := source.Stat()
		reader := source.Reader()
		if reader == nil || !source.Capabilities().Sequential || source.Capabilities().Provider != backupasset.ProviderRsync ||
			stat.Size != asset.Size || stat.SourceFingerprint != asset.SourceFingerprint || stat.EntryFingerprint != asset.EntryFingerprint || !stat.FingerprintStrong {
			_ = source.Close()
			return nil, fmt.Errorf("%w: guided launch manifest changed", backupasset.ErrConflict)
		}
		data, readErr := io.ReadAll(io.LimitReader(reader, asset.Size+1))
		closeErr := source.Close()
		if readErr != nil || closeErr != nil || int64(len(data)) != asset.Size {
			return nil, guidedLaunchError(ctx, errors.Join(readErr, closeErr))
		}
		digest := sha256.Sum256(data)
		if hex.EncodeToString(digest[:]) != manifest.ContentDigest {
			return nil, fmt.Errorf("%w: guided launch manifest changed", backupasset.ErrConflict)
		}
		if err := deps.authorize.Reauthorize(ctx, actor, asset, content.DeliveryPreview); err != nil {
			return nil, guidedLaunchError(ctx, err)
		}
		plain, err := backupsource.OpenConfig(name, data)
		if err != nil {
			return nil, guidedLaunchUnavailable()
		}
		return plain, nil
	}
	detected, spec, err := recoverylaunch.CompileProjects(inventory, read)
	if err != nil {
		return GuidedRecoveryLaunchDetection{}, err
	}
	result := GuidedRecoveryLaunchDetection{Status: detected.Status, Method: detected.Method, Reason: detected.Reason}
	if detected.Status == recoverylaunch.Supported {
		if spec == nil {
			return GuidedRecoveryLaunchDetection{}, guidedLaunchUnavailable()
		}
		result.ManifestDigest = detected.ManifestSHA256
		result.ProjectRoot = spec.Root
		result.ManifestPath = spec.Manifests[0]
		if plan, ok := recoverylaunch.PlanSplit(spec); ok && registeredSplitBridges(spec, byPath) {
			if clients, err := recoverytarget.SplitPGClients(spec); err == nil && len(clients) > 0 {
				result.SplitPlan, result.SplitEntries, result.SplitClients = plan, entries, clients
			}
		}
		result.previewServices = make([]guidedPreviewService, 0, len(spec.Services))
		logicalPG := selectedPostgresExport(entries, byPath)
		for _, service := range spec.Services {
			preview := guidedPreviewService{name: service.Name, image: service.Image, platform: service.Platform, ports: service.Ports, containerName: service.ContainerName, databaseName: service.Environment["POSTGRES_DB"], importedPG: service.RequiresPGImport || logicalPG && recoverylaunch.IsPostgres(service.Image)}
			if service.Copy != nil {
				preview.imageID = service.Copy.ID
			}
			result.previewServices = append(result.previewServices, preview)
		}
	}
	return finish(result)
}

// Only authenticated capture metadata may introduce egress eligibility. In
// particular an ordinary user file in an older point is never a bridge grant.
func registeredSplitBridges(spec *recoverylaunch.ComposeSpec, entries map[string]*provider.RsyncComposedEntry) bool {
	for _, s := range spec.Services {
		if !s.DefaultBridge {
			continue
		}
		name := path.Join(s.ProjectDir, ".xirang-images/bridge.json")
		entry := entries[name]
		if entry == nil || entry.Inventory == nil || entry.Inventory.Version != 2 || entry.Type != backupasset.CatalogEntryFile {
			return false
		}
		found := false
		for _, source := range entry.Inventory.Sources {
			if source.Verified && source.Kind == backupsource.KindFiles && strings.HasPrefix(name, source.Output+"/") && slices.Contains(source.Generated, name) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Historical points can contain a verified logical export without a per-project
// marker. The import helper requires every PostgreSQL service to be bound.
func selectedPostgresExport(entries []provider.RsyncComposedEntry, selected map[string]*provider.RsyncComposedEntry) bool {
	if len(entries) == 0 || entries[0].Inventory == nil {
		return false
	}
	for _, source := range entries[0].Inventory.Sources {
		if source.Kind == backupsource.KindPostgres && source.Verified {
			if file := selected[source.Output]; file != nil && file.Type == backupasset.CatalogEntryFile && file.Size > 0 {
				return true
			}
		}
	}
	return false
}

func guidedLaunchUnavailable() error {
	return fmt.Errorf("%w: guided launch source unavailable", backupasset.ErrCapabilityUnavailable)
}

// Dependencies can contain source paths, credentials, or command output in
// their errors. Only closed categories are allowed to cross this boundary.
func guidedLaunchError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, backupasset.ErrForbidden):
		return fmt.Errorf("%w: guided launch source", backupasset.ErrForbidden)
	case errors.Is(err, backupasset.ErrNotFound):
		return fmt.Errorf("%w: guided launch source", backupasset.ErrNotFound)
	case errors.Is(err, recovery.ErrExactSelectionLimit):
		return recovery.ErrExactSelectionLimit
	case errors.Is(err, recovery.ErrEmptyRecoveryTree):
		return recovery.ErrEmptyRecoveryTree
	case errors.Is(err, recovery.ErrInvalidExactSelection):
		return recovery.ErrInvalidExactSelection
	case errors.Is(err, backupasset.ErrConflict), errors.Is(err, catalog.ErrCatalogSourceChanged), errors.Is(err, recovery.ErrRecoverySourceChanged):
		return fmt.Errorf("%w: guided launch source changed", backupasset.ErrConflict)
	default:
		return guidedLaunchUnavailable()
	}
}
