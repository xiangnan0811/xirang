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
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

const (
	guidedLaunchMaxManifestBytes = 1 << 20
	guidedLaunchMaxItems         = 10000 // Recovery's exact selection ceiling.
)

// GuidedRecoveryLaunchDetection is source-only recognition, not authorization
// to launch. The private fields are for binding the later launch to this exact
// project; neither they nor manifest contents belong in an API response.
type GuidedRecoveryLaunchDetection struct {
	Status          recoverylaunch.Status `json:"status"`
	Method          string                `json:"method,omitempty"`
	Reason          string                `json:"reason,omitempty"`
	ManifestDigest  string                `json:"-"`
	ProjectRoot     string                `json:"-"` // Point-relative; empty is the point root.
	ManifestPath    string                `json:"-"` // Point-relative.
	previewServices []guidedPreviewService
}

type guidedPreviewService struct {
	name  string
	image string
	ports []recoverylaunch.PortBinding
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
		// The non-composed isolated Recovery freezer does not preserve a complete
		// directory inventory, so it cannot establish a Compose project.
		if _, err := checkPoint(); err != nil {
			return GuidedRecoveryLaunchDetection{}, err
		}
		return GuidedRecoveryLaunchDetection{Status: recoverylaunch.Unsupported, Reason: "Automatic start cannot be verified for this recovery point; restore files only."}, nil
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

	var manifest *provider.RsyncComposedEntry
	for i := range entries {
		if !guidedComposeName(path.Base(entries[i].RelativePath)) {
			continue
		}
		if manifest != nil {
			return finish(GuidedRecoveryLaunchDetection{Status: recoverylaunch.Unsupported, Reason: "More than one Compose manifest was selected; restore files without starting them."})
		}
		manifest = &entries[i]
	}
	if manifest == nil {
		return finish(GuidedRecoveryLaunchDetection{Status: recoverylaunch.Unrecognized, Reason: "No recognized Compose manifest was selected; restore files without starting them."})
	}
	if manifest.Type != backupasset.CatalogEntryFile {
		return finish(GuidedRecoveryLaunchDetection{Status: recoverylaunch.Unsupported, Reason: "The Compose manifest is not a regular file; restore files only."})
	}
	if manifest.Size <= 0 || manifest.Size > guidedLaunchMaxManifestBytes {
		return finish(GuidedRecoveryLaunchDetection{Status: recoverylaunch.Unsupported, Reason: "Provide a bounded Compose manifest; otherwise restore files only."})
	}
	root := path.Dir(manifest.RelativePath)
	if root == "." {
		root = ""
	}
	inventory := make([]recoverylaunch.Entry, 0, len(entries))
	for _, entry := range entries {
		relative := entry.RelativePath
		if root != "" {
			if !strings.HasPrefix(relative, root+"/") {
				continue
			}
			relative = strings.TrimPrefix(relative, root+"/")
		}
		var kind recoverylaunch.EntryType
		switch entry.Type {
		case backupasset.CatalogEntryFile:
			kind = recoverylaunch.RegularFile
		case backupasset.CatalogEntryDirectory:
			kind = recoverylaunch.Directory
		case backupasset.CatalogEntrySymlink:
			kind = recoverylaunch.Symlink
		}
		inventory = append(inventory, recoverylaunch.Entry{Path: relative, Type: kind})
	}
	asset, err := deps.authorize.Authorize(ctx, actor, manifest.AssetRef, content.DeliveryPreview)
	if err != nil {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchError(ctx, err)
	}
	if asset.Ref != manifest.AssetRef || asset.RepositoryID != repositoryID || asset.CatalogGenerationID != generationID ||
		asset.Provider != backupasset.ProviderRsync || asset.ProviderCapabilityRevision <= 0 || asset.SourceFingerprint == "" ||
		asset.EntryFingerprint != manifest.ContentDigest || asset.FingerprintStrength != "strong" || asset.Size != manifest.Size ||
		asset.Path != manifest.RelativePath {
		return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch manifest changed", backupasset.ErrConflict)
	}
	source, err := deps.source.OpenContentSource(ctx, content.SourceRequest{Ref: asset.Ref, CatalogGenerationID: generationID,
		ExpectedSource: asset.SourceFingerprint, ExpectedEntry: asset.EntryFingerprint, Mode: content.SourceModeSequential, MaxBytes: asset.Size})
	if err != nil || source == nil {
		if source != nil {
			_ = source.Close()
		}
		return GuidedRecoveryLaunchDetection{}, guidedLaunchError(ctx, err)
	}
	stat := source.Stat()
	reader := source.Reader()
	if reader == nil || !source.Capabilities().Sequential || source.Capabilities().Provider != backupasset.ProviderRsync ||
		stat.Size != asset.Size || stat.SourceFingerprint != asset.SourceFingerprint || stat.EntryFingerprint != asset.EntryFingerprint || !stat.FingerprintStrong {
		_ = source.Close()
		return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch manifest changed", backupasset.ErrConflict)
	}
	data, readErr := io.ReadAll(io.LimitReader(reader, asset.Size+1))
	closeErr := source.Close()
	defer clear(data)
	if readErr != nil || closeErr != nil || int64(len(data)) != asset.Size {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchError(ctx, errors.Join(readErr, closeErr))
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != manifest.ContentDigest {
		return GuidedRecoveryLaunchDetection{}, fmt.Errorf("%w: guided launch manifest changed", backupasset.ErrConflict)
	}
	if err := deps.authorize.Reauthorize(ctx, actor, asset, content.DeliveryPreview); err != nil {
		return GuidedRecoveryLaunchDetection{}, guidedLaunchError(ctx, err)
	}
	detected, spec := recoverylaunch.CompileCompose(path.Base(manifest.RelativePath), data, inventory)
	result := GuidedRecoveryLaunchDetection{Status: detected.Status, Method: detected.Method, Reason: detected.Reason}
	if detected.Status == recoverylaunch.Supported {
		if spec == nil {
			return GuidedRecoveryLaunchDetection{}, guidedLaunchUnavailable()
		}
		result.ManifestDigest = manifest.ContentDigest
		result.ProjectRoot = root
		result.ManifestPath = manifest.RelativePath
		result.previewServices = make([]guidedPreviewService, 0, len(spec.Services))
		for _, service := range spec.Services {
			result.previewServices = append(result.previewServices, guidedPreviewService{name: service.Name, image: service.Image, ports: service.Ports})
		}
	}
	return finish(result)
}

func guidedComposeName(name string) bool {
	switch name {
	case "compose.yml", "compose.yaml", "docker-compose.yml", "docker-compose.yaml":
		return true
	default:
		return false
	}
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
	case errors.Is(err, recovery.ErrInvalidExactSelection):
		return recovery.ErrInvalidExactSelection
	case errors.Is(err, backupasset.ErrConflict), errors.Is(err, catalog.ErrCatalogSourceChanged), errors.Is(err, recovery.ErrRecoverySourceChanged):
		return fmt.Errorf("%w: guided launch source changed", backupasset.ErrConflict)
	default:
		return guidedLaunchUnavailable()
	}
}
