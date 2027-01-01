package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type managedRecoveryEligibilityAuthorities struct {
	preflight      recovery.RecoveryPreflightExternalEvidenceAuthority
	live           recovery.RecoveryAuthorityRevalidator
	reconciliation recovery.RecoveryReconciliationRevisionSource
}

func newManagedRecoveryEligibilityAuthorities(
	dependencies recovery.RecoveryEligibilityAuthorityDependencies,
) (managedRecoveryEligibilityAuthorities, error) {
	authority, err := recovery.NewRecoveryEligibilityAuthority(dependencies)
	if err != nil {
		return managedRecoveryEligibilityAuthorities{}, err
	}
	return managedRecoveryEligibilityAuthorities{
		preflight: authority, live: authority, reconciliation: authority,
	}, nil
}

// managedRecoveryEligibilityRepositoryObserver is the external-I/O half of
// Repository's current managed-Rsync authority. A successful call transfers
// ownership of the returned capability to Recovery.
type managedRecoveryEligibilityRepositoryObserver interface {
	ObserveRecoverySource(
		context.Context,
		provider.RecoverySourceAuthorityRequest,
	) (provider.RsyncRestoreSource, repository.RecoveryRsyncSourceAuthorityObservation, error)
}

// managedRecoveryEligibilitySourceDurable is deliberately a caller-owned-tx
// seam. Repository implements it by reusing its private exact durable snapshot
// loader; it must never open a transaction or perform provider/network I/O.
type managedRecoveryEligibilitySourceDurable interface {
	RevalidateRecoverySourceAuthorityTx(
		context.Context,
		*gorm.DB,
		provider.RecoverySourceAuthorityRequest,
		repository.RecoveryRsyncSourceAuthorityObservation,
	) error
}

type managedRecoveryEligibilitySourceAdapter struct {
	observer managedRecoveryEligibilityRepositoryObserver
	durable  managedRecoveryEligibilitySourceDurable
}

func newManagedRecoveryEligibilitySourceAdapter(
	observer managedRecoveryEligibilityRepositoryObserver,
	durable managedRecoveryEligibilitySourceDurable,
) (*managedRecoveryEligibilitySourceAdapter, error) {
	if observer == nil || durable == nil {
		return nil, fmt.Errorf("%w: Recovery source authority unavailable", backupasset.ErrCapabilityUnavailable)
	}
	return &managedRecoveryEligibilitySourceAdapter{observer: observer, durable: durable}, nil
}

func (adapter *managedRecoveryEligibilitySourceAdapter) ObserveRecoveryEligibilitySource(
	ctx context.Context,
	request provider.RecoverySourceAuthorityRequest,
) (provider.RsyncRestoreSource, recovery.RecoveryEligibilitySourceObservation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, recovery.RecoveryEligibilitySourceObservation{}, err
	}
	if adapter == nil || adapter.observer == nil || request.Provider != backupasset.ProviderRsync {
		return nil, recovery.RecoveryEligibilitySourceObservation{}, managedRecoveryEligibilityUnavailable()
	}
	source, observed, err := adapter.observer.ObserveRecoverySource(ctx, request)
	if err != nil || source == nil || !validManagedRecoveryEligibilityRepositoryObservation(request, observed) {
		if source != nil {
			_ = source.Close()
		}
		return nil, recovery.RecoveryEligibilitySourceObservation{}, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	return source, recovery.RecoveryEligibilitySourceObservation{
		RepositoryCapabilityRevision: observed.RepositoryCapabilityRevision,
		CapabilityRevision:           observed.CapabilityRevision,
		SourceAccessIdentity:         observed.SourceAccessIdentity,
		SourceFingerprint:            observed.SourceFingerprint,
		ManagedRootIdentity:          observed.ManagedRootIdentity,
		RepositoryBindingRevision:    observed.RepositoryBindingRevision,
		ProvenanceRevision:           observed.ProvenanceRevision,
	}, nil
}

func (adapter *managedRecoveryEligibilitySourceAdapter) RevalidateRecoveryEligibilitySourceTx(
	ctx context.Context,
	tx *gorm.DB,
	binding recovery.RecoveryAuthorityBinding,
	observation recovery.RecoveryEligibilitySourceObservation,
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	request := provider.RecoverySourceAuthorityRequest{Provider: binding.Provider, RsyncRef: binding.SourceRef}
	expected := repository.RecoveryRsyncSourceAuthorityObservation{
		Provider: binding.Provider, RepositoryID: binding.RepositoryID,
		RecoveryPointID: binding.RecoveryPointID, CatalogGenerationID: binding.CatalogGenerationID,
		SourceRevisionDigest: binding.SourceRevisionDigest, ManifestDigest: binding.ManifestDigest,
		RepositoryCapabilityRevision: observation.RepositoryCapabilityRevision,
		CapabilityRevision:           observation.CapabilityRevision,
		SourceAccessIdentity:         observation.SourceAccessIdentity,
		SourceFingerprint:            observation.SourceFingerprint,
		ManagedRootIdentity:          observation.ManagedRootIdentity,
		RepositoryBindingRevision:    observation.RepositoryBindingRevision,
		ProvenanceRevision:           observation.ProvenanceRevision,
	}
	if adapter == nil || adapter.durable == nil || tx == nil || binding.Provider != backupasset.ProviderRsync ||
		!validManagedRecoveryEligibilityRepositoryObservation(request, expected) {
		return managedRecoveryEligibilityUnavailable()
	}
	if err := adapter.durable.RevalidateRecoverySourceAuthorityTx(ctx, tx, request, expected); err != nil {
		return managedRecoveryEligibilityDependencyError(ctx, err)
	}
	return nil
}

func validManagedRecoveryEligibilityRepositoryObservation(
	request provider.RecoverySourceAuthorityRequest,
	observation repository.RecoveryRsyncSourceAuthorityObservation,
) bool {
	ref := request.RsyncRef
	return request.Provider == backupasset.ProviderRsync && observation.Provider == request.Provider &&
		observation.RepositoryID == ref.RepositoryID && observation.RecoveryPointID == ref.RecoveryPointID &&
		observation.CatalogGenerationID == ref.CatalogGenerationID &&
		observation.SourceRevisionDigest == ref.SourceRevisionDigest && observation.ManifestDigest == ref.ManifestDigest &&
		observation.RepositoryCapabilityRevision > 0 && observation.CapabilityRevision > 0 &&
		observation.SourceAccessIdentity != "" && observation.SourceFingerprint != "" &&
		observation.ManagedRootIdentity != "" && observation.RepositoryBindingRevision != "" &&
		observation.ProvenanceRevision != ""
}

func managedRecoveryEligibilityUnavailable() error {
	return fmt.Errorf("%w: Recovery eligibility authority unavailable", backupasset.ErrCapabilityUnavailable)
}

func managedRecoveryEligibilityDependencyError(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	if errors.Is(err, backupasset.ErrConflict) {
		return fmt.Errorf("%w: Recovery eligibility authority changed", backupasset.ErrConflict)
	}
	return managedRecoveryEligibilityUnavailable()
}

type managedRecoveryEligibilitySecurityAdapter struct {
	runtime   *managedProcessingRuntime
	composed  provider.RsyncComposedSelectionResolver
	ownership *catalog.Ownership
}

func newManagedRecoveryEligibilitySecurityAdapter(
	runtime *managedProcessingRuntime,
) (*managedRecoveryEligibilitySecurityAdapter, error) {
	// The Processing lifecycle installs the derived-artifact reader during its
	// startup, before Recovery startup. Keep the stable runtime owner here and
	// validate that late-bound reader at observation time.
	if runtime == nil || runtime.db == nil || runtime.authorize == nil || runtime.now == nil {
		return nil, fmt.Errorf("%w: Recovery security authority unavailable", backupasset.ErrCapabilityUnavailable)
	}
	return &managedRecoveryEligibilitySecurityAdapter{runtime: runtime}, nil
}

type managedRecoveryEligibilitySecurityPlanSnapshot struct {
	plan  model.BackupAssetRecoveryPlan
	items []model.BackupAssetRecoveryPlanItem
	actor content.DeliveryActor
}

type managedRecoveryEligibilitySecurityEvidenceRow struct {
	PlanItemID                 string
	Ordinal                    int
	RecoveryPointID            string
	CatalogGenerationID        string
	EntryID                    string
	PlanSourceFingerprint      string
	RelativePathDigest         string
	JobID                      string
	JobTransitionRevision      int64
	SourceFingerprint          string
	EntryFingerprint           string
	ProviderCapabilityRevision int64
	PipelineFingerprint        string
	ArtifactSetID              string
	ArtifactSetManifestDigest  string
	ArtifactID                 string
	ArtifactPlaintextSize      int64
	ArtifactPlaintextDigest    string
}

// ObserveRecoveryPlanSecurity is the pre-create Processing authority. It
// authorizes every selected asset, verifies current complete malware evidence,
// and returns only the private sealed product consumed by Recovery.
func (adapter *managedRecoveryEligibilitySecurityAdapter) ObserveRecoveryPlanSecurity(
	ctx context.Context,
	request recovery.RecoveryPlanSecurityRequest,
) (recovery.RecoveryPlanSecurityEvidence, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return recovery.RecoveryPlanSecurityEvidence{}, err
	}
	if adapter == nil || adapter.runtime == nil || adapter.runtime.db == nil ||
		adapter.runtime.authorize == nil || adapter.runtime.now == nil ||
		request.RequesterID == 0 || request.Selection.Validate() != nil || request.MaxItems <= 0 ||
		request.MaxBytes < 0 || len(request.Selection.AssetRefs) == 0 || len(request.Selection.AssetRefs) > request.MaxItems {
		return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityUnavailable()
	}
	var actor content.DeliveryActor
	var user model.User
	loaded := adapter.runtime.db.WithContext(ctx).Where("id = ?", request.RequesterID).Limit(1).Find(&user)
	if loaded.Error != nil || loaded.RowsAffected != 1 || user.ID != request.RequesterID ||
		strings.TrimSpace(user.Username) == "" || (user.Role != "admin" && user.Role != "operator") {
		return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityUnavailable()
	}
	actor = content.DeliveryActor{UserID: user.ID, Username: user.Username, Role: user.Role}
	point, err := adapter.composedRecoveryPoint(ctx, actor, request.Selection.RepositoryID, request.Selection.RecoveryPointID)
	if err != nil {
		return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	if point.composed {
		if !adapter.runtime.bundledScannerAvailable() {
			return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityUnavailable()
		}
		if request.Selection.SourceRevision.Immutable == nil {
			return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityUnavailable()
		}
		return adapter.observeComposedPlanSecurity(ctx, actor, provider.RsyncComposedSelectionRequest{
			RequesterID: request.RequesterID, RepositoryID: request.Selection.RepositoryID,
			RecoveryPointID: request.Selection.RecoveryPointID, CatalogGenerationID: request.Selection.CatalogGenerationID,
			SelectionDigest: request.Selection.SelectionDigest, SourceRevisionDigest: request.Selection.SourceRevisionDigest,
			ManifestDigest: request.Selection.SourceRevision.Immutable.ManifestDigest, AssetRefs: request.Selection.AssetRefs,
		}, nil, request.MaxBytes, request.RequestMissingScans, request.GuidedScanOwnerKey, request.RequireComposedNamespaceProof && point.namespaceMissing)
	}
	assets := make([]content.AuthorizedAsset, len(request.Selection.AssetRefs))
	items := make([]model.BackupAssetRecoveryPlanItem, len(request.Selection.AssetRefs))
	states := make([]capabilityspec.ScanState, len(request.Selection.AssetRefs))
	guidedDifferentNode := request.RequireComposedNamespaceProof && request.TargetMode == recovery.TargetModeIsolated &&
		request.TargetNodeID != 0 && request.TargetNodeID != point.producingNodeID
	var totalBytes int64
	for index, ref := range request.Selection.AssetRefs {
		asset, err := adapter.runtime.authorize.Authorize(ctx, actor, ref, content.DeliveryPreview)
		if err != nil || !validManagedRecoveryPlanSecurityAsset(request.Selection, ref, asset) {
			return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityDependencyError(ctx, err)
		}
		if asset.Size > request.MaxBytes-totalBytes {
			return recovery.RecoveryPlanSecurityEvidence{}, recovery.ErrExactSelectionLimit
		}
		totalBytes += asset.Size
		assets[index] = asset
		items[index] = model.BackupAssetRecoveryPlanItem{
			Ordinal: index, RecoveryPointID: ref.RecoveryPointID,
			CatalogGenerationID: request.Selection.CatalogGenerationID, EntryID: ref.EntryID,
			EntryType: string(backupasset.CatalogEntryFile), SourceFingerprint: asset.SourceFingerprint,
		}
	}
	if guidedDifferentNode && point.rsyncNamespaceMissing {
		return recovery.RecoveryPlanSecurityEvidence{}, recovery.ErrRsyncSourceNamespaceMissing
	}
	if !adapter.runtime.bundledScannerAvailable() || adapter.runtime.malwareEvidence == nil {
		return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityUnavailable()
	}
	observedPipeline, observedBundle, err := adapter.runtime.currentMalwareIdentity(ctx)
	if err != nil || observedPipeline == "" || observedBundle == "" {
		return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	// Authorize the whole selection before admitting any scan work.
	if guidedDifferentNode && request.RequestMissingScans && request.GuidedScanOwnerKey != "" {
		var pending bool
		var admissionErr error
		for _, asset := range assets {
			waiting, err := adapter.runtime.guidedMalwareAdmission(ctx, asset, request.GuidedScanOwnerKey)
			if err != nil && admissionErr == nil {
				admissionErr = err
			}
			pending = pending || waiting
		}
		if admissionErr != nil {
			if errors.Is(admissionErr, recovery.ErrGuidedScanLimit) && ctx.Err() == nil {
				return recovery.RecoveryPlanSecurityEvidence{}, recovery.ErrGuidedScanLimit
			}
			if errors.Is(admissionErr, recovery.ErrGuidedScanFailed) && ctx.Err() == nil {
				return recovery.RecoveryPlanSecurityEvidence{}, recovery.ErrGuidedScanFailed
			}
			return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityDependencyError(ctx, admissionErr)
		}
		if pending {
			return recovery.RecoveryPlanSecurityEvidence{}, recovery.ErrGuidedScanPending
		}
	}
	for index, asset := range assets {
		observation, err := adapter.runtime.recoverySecurityObservation(ctx, asset)
		if request.GuidedScanOwnerKey != "" && ctx.Err() == nil && errors.Is(err, recovery.ErrGuidedScanLimit) {
			return recovery.RecoveryPlanSecurityEvidence{}, recovery.ErrGuidedScanLimit
		}
		if err != nil || !observation.Complete || observation.PolicyRevision != processingSecurityPolicyRevision ||
			(observation.ScanState != capabilityspec.ScanNoFinding && observation.ScanState != capabilityspec.ScanFinding) {
			return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityDependencyError(ctx, err)
		}
		states[index] = observation.ScanState
	}

	var rows []managedRecoveryEligibilitySecurityEvidenceRow
	var bundleFingerprint string
	err = adapter.runtime.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var loadErr error
		rows, bundleFingerprint, loadErr = adapter.loadManagedRecoveryEligibilitySecurityEvidenceTx(ctx, tx, items, nil, false)
		return loadErr
	})
	if err != nil || len(rows) != len(assets) || bundleFingerprint != observedBundle {
		return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	for index := range rows {
		if rows[index].PipelineFingerprint != observedPipeline || rows[index].SourceFingerprint != assets[index].SourceFingerprint ||
			rows[index].EntryFingerprint != assets[index].EntryFingerprint ||
			rows[index].ProviderCapabilityRevision != assets[index].ProviderCapabilityRevision ||
			rows[index].ArtifactPlaintextSize <= 0 || rows[index].ArtifactPlaintextDigest == "" {
			return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityUnavailable()
		}
	}
	findingSetDigest := managedRecoveryEligibilitySecurityDigest(recovery.RecoveryAuthorityBinding{}, bundleFingerprint, rows)
	capabilityRevision := managedRecoveryPlanCapabilityRevision(bundleFingerprint, rows)
	if findingSetDigest == "" || capabilityRevision == "" {
		return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityUnavailable()
	}
	findings := make([]recovery.SecurityFinding, 0, 1)
	for _, state := range states {
		if state == capabilityspec.ScanFinding {
			findings = append(findings, recovery.SecurityFinding{Category: recovery.SecurityFindingMalware})
			break
		}
	}
	decision, err := recovery.NewPreflightSecurityDecision(recovery.PreflightSecurityDecisionInput{
		FindingSetDigest: findingSetDigest, PolicyRevision: processingSecurityPolicyRevision, Findings: findings,
	})
	if err != nil {
		return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityUnavailable()
	}
	privateItems := make([]recovery.RecoveryPlanSourceItemEvidence, len(assets))
	for index, asset := range assets {
		privateItems[index] = recovery.RecoveryPlanSourceItemEvidence{
			AssetRef: asset.Ref, TargetRelativeLocator: asset.Path, ContentDigest: asset.EntryFingerprint,
			Bytes: asset.Size, DisplayClass: recovery.RecoveryDisplayClassRegular,
		}
	}
	observedAt := adapter.runtime.now().UTC()
	if observedAt.IsZero() {
		return recovery.RecoveryPlanSecurityEvidence{}, managedRecoveryEligibilityUnavailable()
	}
	return recovery.RecoveryPlanSecurityEvidence{
		SelectionDigest: request.Selection.SelectionDigest, Provider: backupasset.ProviderRsync,
		CapabilityRevision: capabilityRevision, Security: decision, Items: privateItems, ObservedAt: observedAt,
	}, nil
}

func validManagedRecoveryPlanSecurityAsset(
	selection recovery.ExactSelection,
	ref backupasset.AssetRef,
	asset content.AuthorizedAsset,
) bool {
	if asset.Ref != ref || asset.RepositoryID != selection.RepositoryID ||
		asset.CatalogGenerationID != selection.CatalogGenerationID || asset.Provider != backupasset.ProviderRsync ||
		asset.ProviderCapabilityRevision <= 0 || asset.SourceFingerprint == "" ||
		len(asset.EntryFingerprint) != 64 || asset.FingerprintStrength != "strong" ||
		asset.Size < 0 || !validManagedRecoveryRelativePath(asset.Path) {
		return false
	}
	for _, character := range asset.EntryFingerprint {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func validManagedRecoveryRelativePath(value string) bool {
	if value == "" || len(value) > 4096 || strings.HasPrefix(value, "/") || strings.HasSuffix(value, "/") ||
		strings.Contains(value, `\`) || strings.ContainsRune(value, '\x00') {
		return false
	}
	for _, component := range strings.Split(value, "/") {
		if component == "" || component == "." || component == ".." {
			return false
		}
	}
	return true
}

func managedRecoveryPlanCapabilityRevision(
	bundleFingerprint string,
	rows []managedRecoveryEligibilitySecurityEvidenceRow,
) string {
	if bundleFingerprint == "" || len(rows) == 0 {
		return ""
	}
	canonical := backupasset.NewCanonicalSHA256()
	canonical.String("xirang/recovery/plan-capability/v1")
	canonical.String(processingSecurityPolicyRevision)
	canonical.String(bundleFingerprint)
	canonical.Uint64(uint64(len(rows)))
	for _, row := range rows {
		canonical.Int64(row.ProviderCapabilityRevision)
		canonical.String(row.PipelineFingerprint)
		canonical.String(row.ArtifactSetManifestDigest)
	}
	revision, err := canonical.HexDigest()
	if err != nil {
		return ""
	}
	return revision
}

func (adapter *managedRecoveryEligibilitySecurityAdapter) ObserveRecoveryEligibilitySecurity(
	ctx context.Context,
	binding recovery.RecoveryAuthorityBinding,
) (recovery.RecoveryEligibilitySecurityObservation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return recovery.RecoveryEligibilitySecurityObservation{}, err
	}
	if adapter == nil || adapter.runtime == nil || !adapter.runtime.bundledScannerAvailable() || adapter.runtime.db == nil ||
		adapter.runtime.authorize == nil || adapter.runtime.now == nil {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityUnavailable()
	}
	var snapshot managedRecoveryEligibilitySecurityPlanSnapshot
	err := adapter.runtime.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var captureErr error
		snapshot, captureErr = loadManagedRecoveryEligibilitySecurityPlanTx(ctx, tx, binding, false, true)
		return captureErr
	})
	if err != nil {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	point, err := adapter.composedRecoveryPoint(ctx, snapshot.actor, binding.RepositoryID, binding.RecoveryPointID)
	if err != nil {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	if point.composed {
		return adapter.observeComposedEligibilitySecurity(ctx, binding, snapshot)
	}
	if adapter.runtime.malwareEvidence == nil {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityUnavailable()
	}
	observedPipeline, observedBundle, err := adapter.runtime.currentMalwareIdentity(ctx)
	if err != nil || observedPipeline == "" || observedBundle == "" {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityDependencyError(ctx, err)
	}

	states := make([]capabilityspec.ScanState, len(snapshot.items))
	assets := make([]content.AuthorizedAsset, len(snapshot.items))
	for index, item := range snapshot.items {
		asset, authorizeErr := adapter.runtime.authorize.Authorize(
			ctx, snapshot.actor,
			backupasset.AssetRef{RecoveryPointID: item.RecoveryPointID, EntryID: item.EntryID},
			content.DeliveryPreview,
		)
		if authorizeErr != nil || !validManagedRecoveryEligibilitySecurityAsset(binding, item, asset) {
			return recovery.RecoveryEligibilitySecurityObservation{},
				managedRecoveryEligibilityDependencyError(ctx, authorizeErr)
		}
		observed, observeErr := adapter.runtime.recoverySecurityObservation(ctx, asset)
		if observeErr != nil || !observed.Complete || observed.PolicyRevision != binding.SecurityPolicyRevision ||
			(observed.ScanState != capabilityspec.ScanNoFinding && observed.ScanState != capabilityspec.ScanFinding) {
			return recovery.RecoveryEligibilitySecurityObservation{},
				managedRecoveryEligibilityDependencyError(ctx, observeErr)
		}
		assets[index] = asset
		states[index] = observed.ScanState
	}

	var rows []managedRecoveryEligibilitySecurityEvidenceRow
	var bundleFingerprint string
	err = adapter.runtime.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var captureErr error
		rows, bundleFingerprint, captureErr = adapter.loadManagedRecoveryEligibilitySecurityEvidenceTx(
			ctx, tx, snapshot.items, nil, false,
		)
		return captureErr
	})
	if err != nil || len(rows) != len(assets) || bundleFingerprint != observedBundle {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	for index := range rows {
		if rows[index].PipelineFingerprint != observedPipeline || rows[index].SourceFingerprint != assets[index].SourceFingerprint ||
			rows[index].EntryFingerprint != assets[index].EntryFingerprint ||
			rows[index].ProviderCapabilityRevision != assets[index].ProviderCapabilityRevision ||
			rows[index].ArtifactPlaintextSize <= 0 || rows[index].ArtifactPlaintextDigest == "" {
			return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityUnavailable()
		}
	}
	digest := managedRecoveryEligibilitySecurityDigest(binding, bundleFingerprint, rows)
	if digest == "" || digest != binding.SecurityFindingSetDigest {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityUnavailable()
	}
	disposition := recovery.SecurityFindingDispositionClean
	for _, state := range states {
		if state == capabilityspec.ScanFinding {
			disposition = recovery.SecurityFindingDispositionBlocked
			break
		}
	}
	if !managedRecoveryEligibilitySecurityDecisionMatches(binding.SecurityDecision, disposition) {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityUnavailable()
	}
	observedAt := adapter.runtime.now().UTC()
	if observedAt.IsZero() {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityUnavailable()
	}
	return recovery.RecoveryEligibilitySecurityObservation{
		PolicyRevision: binding.SecurityPolicyRevision, FindingSetDigest: digest,
		Disposition: disposition, Complete: true, ObservedAt: observedAt,
	}, nil
}

func (adapter *managedRecoveryEligibilitySecurityAdapter) RevalidateRecoveryEligibilitySecurityTx(
	ctx context.Context,
	tx *gorm.DB,
	binding recovery.RecoveryAuthorityBinding,
	observation recovery.RecoveryEligibilitySecurityObservation,
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if adapter == nil || adapter.runtime == nil || !adapter.runtime.bundledScannerAvailable() || tx == nil || !observation.Complete ||
		observation.PolicyRevision != binding.SecurityPolicyRevision ||
		observation.FindingSetDigest != binding.SecurityFindingSetDigest || observation.ObservedAt.IsZero() ||
		!managedRecoveryEligibilitySecurityDecisionMatches(binding.SecurityDecision, observation.Disposition) {
		return fmt.Errorf("%w: Recovery security authority changed", backupasset.ErrConflict)
	}
	snapshot, err := loadManagedRecoveryEligibilitySecurityPlanTx(ctx, tx, binding, true, false)
	if err != nil {
		return managedRecoveryEligibilityRevalidationError(ctx, err)
	}
	if private, ok := observation.PrivateEvidence.(*managedComposedSecurityEvidence); ok {
		return adapter.revalidateComposedSecurityTx(ctx, tx, binding, snapshot, observation, private)
	}
	rows, bundleFingerprint, err := adapter.loadManagedRecoveryEligibilitySecurityEvidenceTx(
		ctx, tx, snapshot.items, nil, true,
	)
	if err != nil || len(rows) != len(snapshot.items) ||
		managedRecoveryEligibilitySecurityDigest(binding, bundleFingerprint, rows) != observation.FindingSetDigest {
		return managedRecoveryEligibilityRevalidationError(ctx, err)
	}
	return nil
}

func loadManagedRecoveryEligibilitySecurityPlanTx(
	ctx context.Context,
	tx *gorm.DB,
	binding recovery.RecoveryAuthorityBinding,
	lock bool,
	loadActor bool,
) (managedRecoveryEligibilitySecurityPlanSnapshot, error) {
	if tx == nil || binding.Provider != backupasset.ProviderRsync || binding.PlanID == "" ||
		binding.PlanBindingDigest == "" || binding.PlanTransitionRevision == 0 || binding.RepositoryID == "" ||
		binding.RecoveryPointID == "" || binding.CatalogGenerationID == "" || binding.SelectionDigest == "" ||
		binding.SourceRevisionDigest == "" || binding.ManifestDigest == "" || binding.SecurityFindingSetDigest == "" ||
		binding.SecurityPolicyRevision == "" {
		return managedRecoveryEligibilitySecurityPlanSnapshot{}, managedRecoveryEligibilityUnavailable()
	}
	query := tx.WithContext(ctx)
	if lock {
		query = query.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
	}
	var plan model.BackupAssetRecoveryPlan
	loaded := query.Where("id = ?", binding.PlanID).Limit(1).Find(&plan)
	if loaded.Error != nil || loaded.RowsAffected != 1 || plan.ID != binding.PlanID ||
		plan.BindingDigest != binding.PlanBindingDigest || plan.TransitionRevision != binding.PlanTransitionRevision ||
		plan.RepositoryID != binding.RepositoryID || plan.RecoveryPointID != binding.RecoveryPointID ||
		plan.CatalogGenerationID != binding.CatalogGenerationID || plan.SelectionDigest != binding.SelectionDigest ||
		plan.SourceRevisionDigest != binding.SourceRevisionDigest || plan.ImmutableManifestDigest != binding.ManifestDigest ||
		plan.SecurityDecision != string(binding.SecurityDecision) ||
		plan.SecurityDecisionDigest != binding.SecurityDecisionDigest ||
		plan.SecurityFindingSetDigest != binding.SecurityFindingSetDigest ||
		plan.SecurityPolicyRevision != binding.SecurityPolicyRevision || plan.RequesterID == 0 {
		return managedRecoveryEligibilitySecurityPlanSnapshot{}, fmt.Errorf("%w: Recovery security plan changed", backupasset.ErrConflict)
	}
	itemQuery := tx.WithContext(ctx)
	if lock {
		itemQuery = itemQuery.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
	}
	var items []model.BackupAssetRecoveryPlanItem
	if err := itemQuery.Where("plan_id = ?", plan.ID).Order("ordinal ASC").Find(&items).Error; err != nil {
		return managedRecoveryEligibilitySecurityPlanSnapshot{}, err
	}
	expectedSourceItems := int64(len(items))
	exactMirror := recovery.TargetMode(plan.TargetMode) == recovery.TargetModeInPlace &&
		recovery.ConflictPolicy(plan.ConflictPolicy) == recovery.ConflictExactMirror
	if len(items) == 0 || (!exactMirror && plan.EstimatedItems != expectedSourceItems) ||
		(exactMirror && plan.EstimatedItems < expectedSourceItems) {
		return managedRecoveryEligibilitySecurityPlanSnapshot{}, fmt.Errorf("%w: incomplete Recovery security plan", backupasset.ErrConflict)
	}
	for ordinal, item := range items {
		if item.PlanID != plan.ID || item.Ordinal != ordinal || item.RecoveryPointID != plan.RecoveryPointID ||
			item.CatalogGenerationID != plan.CatalogGenerationID || item.EntryID == "" || item.ID == "" ||
			(item.EntryType != string(backupasset.CatalogEntryFile) && item.EntryType != string(backupasset.CatalogEntryDirectory) && item.EntryType != string(backupasset.CatalogEntrySymlink)) || item.RelativePathDigest == "" {
			return managedRecoveryEligibilitySecurityPlanSnapshot{}, fmt.Errorf("%w: invalid Recovery security plan item", backupasset.ErrConflict)
		}
	}
	snapshot := managedRecoveryEligibilitySecurityPlanSnapshot{plan: plan, items: items}
	if loadActor {
		var user model.User
		loaded = tx.WithContext(ctx).Where("id = ?", plan.RequesterID).Limit(1).Find(&user)
		if loaded.Error != nil || loaded.RowsAffected != 1 || user.ID != plan.RequesterID ||
			strings.TrimSpace(user.Username) == "" || (user.Role != "admin" && user.Role != "operator") {
			return managedRecoveryEligibilitySecurityPlanSnapshot{}, managedRecoveryEligibilityUnavailable()
		}
		snapshot.actor = content.DeliveryActor{UserID: user.ID, Username: user.Username, Role: user.Role}
	}
	return snapshot, nil
}

func validManagedRecoveryEligibilitySecurityAsset(
	binding recovery.RecoveryAuthorityBinding,
	item model.BackupAssetRecoveryPlanItem,
	asset content.AuthorizedAsset,
) bool {
	return asset.Ref == (backupasset.AssetRef{RecoveryPointID: item.RecoveryPointID, EntryID: item.EntryID}) &&
		asset.CatalogGenerationID == item.CatalogGenerationID && asset.RepositoryID == binding.RepositoryID &&
		asset.Provider == binding.Provider && asset.ProviderCapabilityRevision > 0 &&
		asset.SourceFingerprint != "" && asset.EntryFingerprint != "" && asset.Size >= 0
}

func (adapter *managedRecoveryEligibilitySecurityAdapter) loadManagedRecoveryEligibilitySecurityEvidenceTx(
	ctx context.Context,
	tx *gorm.DB,
	items []model.BackupAssetRecoveryPlanItem,
	boundScans map[string]*recoveryScanBinding,
	lock bool,
) ([]managedRecoveryEligibilitySecurityEvidenceRow, string, error) {
	if adapter == nil || adapter.runtime == nil || tx == nil || len(items) == 0 {
		return nil, "", managedRecoveryEligibilityUnavailable()
	}
	profile, ok := capabilityspec.Lookup(
		capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1, false,
	)
	if !ok {
		return nil, "", managedRecoveryEligibilityUnavailable()
	}
	pipeline, bundleFingerprint, err := adapter.runtime.malwarePublicationIdentityTx(ctx, tx)
	if err != nil || pipeline == "" || bundleFingerprint == "" {
		return nil, "", managedRecoveryEligibilityDependencyError(ctx, err)
	}
	rows := make([]managedRecoveryEligibilitySecurityEvidenceRow, 0, len(items))
	for _, item := range items {
		var current []managedRecoveryEligibilitySecurityEvidenceRow
		base, policy := boundScans[item.EntryID].restrictEvidence(tx.WithContext(ctx).Table("backup_asset_processing_jobs AS jobs"))
		query := base.Select(`jobs.id AS job_id, jobs.transition_revision AS job_transition_revision,
				jobs.source_fingerprint AS source_fingerprint, jobs.entry_fingerprint AS entry_fingerprint,
				jobs.provider_capability_revision AS provider_capability_revision,
				jobs.pipeline_fingerprint AS pipeline_fingerprint,
				artifact_sets.id AS artifact_set_id, artifact_sets.manifest_digest AS artifact_set_manifest_digest,
				artifacts.id AS artifact_id, artifacts.plaintext_size AS artifact_plaintext_size,
				artifacts.plaintext_digest AS artifact_plaintext_digest`).
			Joins(`JOIN backup_asset_derived_artifact_sets AS artifact_sets
				ON artifact_sets.id = jobs.current_artifact_set_id AND artifact_sets.job_id = jobs.id`).
			Joins(`JOIN backup_asset_derived_artifacts AS artifacts
				ON artifacts.artifact_set_id = artifact_sets.id`).
			Joins(`JOIN backup_asset_processing_attempts AS attempts
				ON attempts.id = artifact_sets.attempt_id AND attempts.job_id = jobs.id`).
			Joins(`JOIN backup_asset_derived_blobs AS blobs ON blobs.id = artifacts.blob_id`).
			Joins(`JOIN backup_asset_derived_blob_references AS refs
				ON refs.artifact_id = artifacts.id AND refs.blob_id = blobs.id`).
			Where(`jobs.recovery_point_id = ? AND jobs.catalog_generation_id = ? AND jobs.entry_id = ?
				AND jobs.capability = ? AND jobs.capability_schema = ? AND jobs.pipeline_fingerprint = ?
				AND jobs.output_profile = ? AND jobs.security_policy_revision = ?
				AND jobs.state = ? AND jobs.is_current = ? AND jobs.finished_at IS NOT NULL
				AND jobs.current_attempt_id = artifact_sets.attempt_id
				AND attempts.state = ? AND attempts.is_current = ? AND attempts.finished_at IS NOT NULL`,
				item.RecoveryPointID, item.CatalogGenerationID, item.EntryID,
				profile.Capability, profile.CapabilitySchema, pipeline,
				profile.OutputProfile, policy,
				processing.ProcessingSucceeded, false, "succeeded", false).
			Where(`artifact_sets.recovery_point_id = ? AND artifact_sets.catalog_generation_id = ?
				AND artifact_sets.entry_id = ? AND artifact_sets.source_fingerprint = jobs.source_fingerprint
				AND artifact_sets.security_policy_revision = ? AND artifact_sets.state = ?
				AND artifact_sets.completeness = ? AND artifact_sets.artifact_count = ?
				AND artifact_sets.projection_required = ?
				AND artifacts.ordinal = ? AND artifacts.role = ? AND artifacts.media_type = ?
				AND artifacts.completeness = ? AND artifacts.plaintext_size > 0 AND artifacts.plaintext_size <= ?
				AND blobs.state = ? AND blobs.plaintext_digest = artifacts.plaintext_digest
				AND blobs.plaintext_size = artifacts.plaintext_size
				AND refs.recovery_point_id = ? AND refs.catalog_generation_id = ? AND refs.entry_id = ?
				AND refs.source_fingerprint = jobs.source_fingerprint AND refs.state = ? AND refs.revoked_at IS NULL`,
				item.RecoveryPointID, item.CatalogGenerationID, item.EntryID,
				policy, "active", processing.ArtifactComplete, 1, false,
				0, processing.ArtifactRoleMetadata, "application/json", processing.ArtifactComplete,
				malwareResultMaxBytes, "active", item.RecoveryPointID, item.CatalogGenerationID, item.EntryID, "active").
			Order("jobs.updated_at DESC, jobs.id ASC").Limit(2)
		if lock {
			query = query.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
		}
		if err := query.Find(&current).Error; err != nil {
			return nil, "", err
		}
		if len(current) != 1 || current[0].PipelineFingerprint != pipeline ||
			current[0].ArtifactPlaintextSize <= 0 || current[0].ArtifactPlaintextDigest == "" {
			return nil, "", managedRecoveryEligibilityUnavailable()
		}
		row := current[0]
		row.PlanItemID = item.ID
		row.Ordinal = item.Ordinal
		row.RecoveryPointID = item.RecoveryPointID
		row.CatalogGenerationID = item.CatalogGenerationID
		row.EntryID = item.EntryID
		row.PlanSourceFingerprint = item.SourceFingerprint
		row.RelativePathDigest = item.RelativePathDigest
		rows = append(rows, row)
	}
	currentPipeline, currentBundle, err := adapter.runtime.malwarePublicationIdentityTx(ctx, tx)
	if err != nil || currentPipeline != pipeline || currentBundle != bundleFingerprint {
		return nil, "", managedRecoveryEligibilityDependencyError(ctx, err)
	}
	return rows, bundleFingerprint, nil
}

func managedRecoveryEligibilitySecurityDigest(
	binding recovery.RecoveryAuthorityBinding,
	bundleFingerprint string,
	rows []managedRecoveryEligibilitySecurityEvidenceRow,
) string {
	if bundleFingerprint == "" || len(rows) == 0 {
		return ""
	}
	canonical := backupasset.NewCanonicalSHA256()
	canonical.String("xirang/recovery/security-finding-set/plan/v1")
	canonical.String(processingSecurityPolicyRevision)
	canonical.String(bundleFingerprint)
	canonical.Uint64(uint64(len(rows)))
	for _, row := range rows {
		canonical.Uint64(uint64(row.Ordinal))
		canonical.String(row.RecoveryPointID)
		canonical.String(row.CatalogGenerationID)
		canonical.String(row.EntryID)
		canonical.String(row.SourceFingerprint)
		canonical.String(row.EntryFingerprint)
		canonical.Int64(row.ProviderCapabilityRevision)
		canonical.String(row.PipelineFingerprint)
		canonical.Int64(row.ArtifactPlaintextSize)
		canonical.String(row.ArtifactPlaintextDigest)
	}
	digest, err := canonical.HexDigest()
	if err != nil {
		return ""
	}
	return digest
}

func managedRecoveryEligibilitySecurityDecisionMatches(
	decision recovery.SecurityDecisionKind,
	disposition recovery.SecurityFindingDisposition,
) bool {
	switch disposition {
	case recovery.SecurityFindingDispositionClean:
		return decision == recovery.SecurityDecisionAllowClean
	case recovery.SecurityFindingDispositionBlocked:
		return decision == recovery.SecurityDecisionBlock || decision == recovery.SecurityDecisionAdminOverride
	default:
		return false
	}
}

func managedRecoveryEligibilityRevalidationError(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return fmt.Errorf("%w: Recovery security authority changed", backupasset.ErrConflict)
}

var _ recovery.RecoveryEligibilitySourcePort = (*managedRecoveryEligibilitySourceAdapter)(nil)
var _ recovery.RecoveryEligibilitySecurityPort = (*managedRecoveryEligibilitySecurityAdapter)(nil)
var _ managedRecoveryEligibilityRepositoryObserver = (*repository.Service)(nil)
var _ managedRecoveryEligibilitySourceDurable = (*repository.Service)(nil)

// managedComposedSecurityEvidence carries only authenticated shape between
// external observation and caller-owned transaction revalidation.
type managedComposedSecurityEvidence struct {
	boundScans map[string]*recoveryScanBinding
	request    provider.RsyncComposedSelectionRequest
	entries    []provider.RsyncComposedEntry
	items      []recovery.RecoveryPlanSourceItemEvidence
}

type managedComposedSecurityArtifactWriter struct{ bytes.Buffer }

func (writer *managedComposedSecurityArtifactWriter) Write(p []byte) (int, error) {
	if len(p) > malwareResultMaxBytes-writer.Len() {
		return 0, managedRecoveryEligibilityUnavailable()
	}
	return writer.Buffer.Write(p)
}

type managedRecoveryPointProjection struct {
	composed              bool
	namespaceMissing      bool
	rsyncNamespaceMissing bool
	producingNodeID       uint
}

func (adapter *managedRecoveryEligibilitySecurityAdapter) composedRecoveryPoint(
	ctx context.Context, actor content.DeliveryActor, repositoryID, pointID string,
) (managedRecoveryPointProjection, error) {
	// A nil resolver is used by legacy unit authorities; production installs both.
	if adapter.composed == nil && adapter.ownership == nil {
		return managedRecoveryPointProjection{}, nil
	}
	if adapter.composed == nil || adapter.ownership == nil {
		return managedRecoveryPointProjection{}, managedRecoveryEligibilityUnavailable()
	}
	ids, err := adapter.ownership.AuthorizedPointIDs(ctx, catalog.AuthorizationScope{Role: actor.Role, UserID: actor.UserID}, []string{pointID})
	if err != nil || len(ids) != 1 || ids[0] != pointID {
		return managedRecoveryPointProjection{}, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	var point struct {
		ID                      string
		RepositoryID            string
		ComposedSource          bool
		NamespaceMissing        bool
		EncryptedRsyncNamespace *string
		ProducingNodeIDSnapshot uint
	}
	result := adapter.runtime.db.WithContext(ctx).Table("recovery_points").
		Select("id, repository_id, composed_source, encrypted_rsync_namespace, producing_node_id_snapshot, CASE WHEN composed_source = ? AND state = ? AND encrypted_source_namespace = '' THEN TRUE ELSE FALSE END AS namespace_missing", true, "committed").
		Where("id = ? AND repository_id = ?", pointID, repositoryID).Limit(1).Scan(&point)
	if result.Error != nil || result.RowsAffected != 1 || point.ID != pointID || point.RepositoryID != repositoryID {
		return managedRecoveryPointProjection{}, managedRecoveryEligibilityUnavailable()
	}
	return managedRecoveryPointProjection{composed: point.ComposedSource, namespaceMissing: point.NamespaceMissing,
		rsyncNamespaceMissing: point.EncryptedRsyncNamespace == nil || *point.EncryptedRsyncNamespace == "",
		producingNodeID:       point.ProducingNodeIDSnapshot}, nil
}

func (adapter *managedRecoveryEligibilitySecurityAdapter) observeComposedPlanSecurity(
	ctx context.Context, actor content.DeliveryActor, request provider.RsyncComposedSelectionRequest,
	planItems []model.BackupAssetRecoveryPlanItem, maxBytes int64, requestMissingScans bool, guidedScanOwnerKey string, namespaceMissing bool,
) (recovery.RecoveryPlanSecurityEvidence, error) {
	evidence, _, err := adapter.observeComposedSecurity(ctx, actor, request, planItems, maxBytes, requestMissingScans, guidedScanOwnerKey, namespaceMissing)
	return evidence, err
}

func (adapter *managedRecoveryEligibilitySecurityAdapter) observeComposedEligibilitySecurity(
	ctx context.Context, binding recovery.RecoveryAuthorityBinding, snapshot managedRecoveryEligibilitySecurityPlanSnapshot,
) (recovery.RecoveryEligibilitySecurityObservation, error) {
	refs := make([]backupasset.AssetRef, len(snapshot.items))
	for i, item := range snapshot.items {
		refs[i] = backupasset.AssetRef{RecoveryPointID: item.RecoveryPointID, EntryID: item.EntryID}
	}
	request := provider.RsyncComposedSelectionRequest{
		RequesterID: snapshot.plan.RequesterID, RepositoryID: binding.RepositoryID, RecoveryPointID: binding.RecoveryPointID,
		CatalogGenerationID: binding.CatalogGenerationID, SelectionDigest: binding.SelectionDigest,
		SourceRevisionDigest: binding.SourceRevisionDigest, ManifestDigest: binding.ManifestDigest, AssetRefs: refs,
	}
	evidence, private, err := adapter.observeComposedSecurity(ctx, snapshot.actor, request, snapshot.items, snapshot.plan.EstimatedBytes, false, "", false)
	if err != nil || evidence.Security.Decision.FindingSetDigest != binding.SecurityFindingSetDigest ||
		binding.SecurityPolicyRevision != processingSecurityPolicyRevision {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	disposition := recovery.SecurityFindingDispositionClean
	if evidence.Security.Decision.Kind == recovery.SecurityDecisionBlock {
		disposition = recovery.SecurityFindingDispositionBlocked
	}
	if !managedRecoveryEligibilitySecurityDecisionMatches(binding.SecurityDecision, disposition) {
		return recovery.RecoveryEligibilitySecurityObservation{}, managedRecoveryEligibilityUnavailable()
	}
	return recovery.RecoveryEligibilitySecurityObservation{
		PolicyRevision: binding.SecurityPolicyRevision, FindingSetDigest: binding.SecurityFindingSetDigest,
		Disposition: disposition, Complete: true, ObservedAt: evidence.ObservedAt, PrivateEvidence: private,
	}, nil
}

func (adapter *managedRecoveryEligibilitySecurityAdapter) observeComposedSecurity(
	ctx context.Context, actor content.DeliveryActor, request provider.RsyncComposedSelectionRequest,
	planItems []model.BackupAssetRecoveryPlanItem, maxBytes int64, requestMissingScans bool, guidedScanOwnerKey string, namespaceMissing bool,
) (recovery.RecoveryPlanSecurityEvidence, *managedComposedSecurityEvidence, error) {
	entries, err := adapter.composed.ResolveRsyncComposedSelection(ctx, request)
	if err != nil {
		return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	items, err := recovery.ValidateComposedRecoveryEntries(entries, request.AssetRefs)
	if err != nil {
		return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	byRef := make(map[backupasset.AssetRef]provider.RsyncComposedEntry, len(entries))
	for _, entry := range entries {
		byRef[entry.AssetRef] = entry
	}
	ordered := make([]provider.RsyncComposedEntry, len(items))
	scanItems := make([]model.BackupAssetRecoveryPlanItem, 0, len(items))
	assets := make([]content.AuthorizedAsset, 0, len(items))
	states := make([]capabilityspec.ScanState, 0, len(items))
	var total int64
	if planItems != nil && len(planItems) != len(items) {
		return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityUnavailable()
	}
	for i, item := range items {
		entry := byRef[item.AssetRef]
		ordered[i] = entry
		if item.Bytes > maxBytes-total {
			return recovery.RecoveryPlanSecurityEvidence{}, nil, recovery.ErrExactSelectionLimit
		}
		total += item.Bytes
		pathDigest := publication.RecoveryPlanItemPathDigest(request.RepositoryID, request.RecoveryPointID, request.CatalogGenerationID, item.AssetRef.EntryID, item.TargetRelativeLocator)
		planItem := model.BackupAssetRecoveryPlanItem{Ordinal: i, RecoveryPointID: item.AssetRef.RecoveryPointID,
			CatalogGenerationID: request.CatalogGenerationID, EntryID: item.AssetRef.EntryID,
			EntryType: string(entry.Type), RelativePathDigest: pathDigest}
		if planItems != nil {
			planItem = planItems[i]
			if planItem.Ordinal != i || planItem.RecoveryPointID != item.AssetRef.RecoveryPointID ||
				planItem.CatalogGenerationID != request.CatalogGenerationID || planItem.EntryID != item.AssetRef.EntryID ||
				planItem.EntryType != string(entry.Type) || planItem.RelativePathDigest != pathDigest {
				return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityUnavailable()
			}
		}
		if entry.Type != backupasset.CatalogEntryFile {
			continue
		}
		asset, err := adapter.runtime.authorize.Authorize(ctx, actor, item.AssetRef, content.DeliveryPreview)
		if err != nil || asset.Ref != item.AssetRef || asset.RepositoryID != request.RepositoryID ||
			asset.CatalogGenerationID != request.CatalogGenerationID || asset.Provider != backupasset.ProviderRsync ||
			asset.ProviderCapabilityRevision <= 0 || asset.SourceFingerprint == "" || asset.FingerprintStrength != "strong" ||
			asset.Path != item.TargetRelativeLocator || asset.EntryFingerprint != item.ContentDigest || asset.Size != item.Bytes {
			return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityDependencyError(ctx, err)
		}
		scanItems = append(scanItems, planItem)
		assets = append(assets, asset)
	}
	if namespaceMissing {
		return recovery.RecoveryPlanSecurityEvidence{}, nil, recovery.ErrComposedSourceNamespaceMissing
	}
	// Resolve and authorize the entire bounded set before requesting any work.
	boundScans, err := adapter.runtime.recoveryScanBindings(ctx, assets, byRef)
	if err != nil {
		return recovery.RecoveryPlanSecurityEvidence{}, nil, err
	}
	var pending bool
	if requestMissingScans && planItems == nil && guidedScanOwnerKey != "" {
		verifiedItems := make([]model.BackupAssetRecoveryPlanItem, 0, len(scanItems))
		verifiedAssets := make([]content.AuthorizedAsset, 0, len(assets))
		var admissionErr error
		for i, asset := range assets {
			var waiting bool
			var err error
			if scan := boundScans[asset.Ref.EntryID]; scan != nil {
				waiting, err = adapter.runtime.admitBoundRecoveryScan(ctx, asset, scan, guidedScanOwnerKey)
			} else {
				waiting, err = adapter.runtime.guidedMalwareAdmission(ctx, asset, guidedScanOwnerKey)
			}
			if err != nil {
				if admissionErr == nil {
					admissionErr = err
				}
				continue
			}
			if waiting {
				pending = true
				continue
			}
			verifiedItems = append(verifiedItems, scanItems[i])
			verifiedAssets = append(verifiedAssets, asset)
		}
		if admissionErr != nil {
			if errors.Is(admissionErr, recovery.ErrGuidedScanLimit) && ctx.Err() == nil {
				return recovery.RecoveryPlanSecurityEvidence{}, nil, recovery.ErrGuidedScanLimit
			}
			if errors.Is(admissionErr, recovery.ErrGuidedScanFailed) && ctx.Err() == nil {
				return recovery.RecoveryPlanSecurityEvidence{}, nil, recovery.ErrGuidedScanFailed
			}
			return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityDependencyError(ctx, admissionErr)
		}
		scanItems, assets = verifiedItems, verifiedAssets
	} else if requestMissingScans && planItems == nil {
		var continuationErr error
		for _, asset := range assets {
			var err error
			if scan := boundScans[asset.Ref.EntryID]; scan != nil {
				_, err = adapter.runtime.admitBoundRecoveryScan(ctx, asset, scan, "")
			} else {
				_, err = adapter.runtime.malwareSafetyForAsset(ctx, asset)
			}
			if err != nil && continuationErr == nil {
				continuationErr = err
			}
		}
		if continuationErr != nil {
			return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityDependencyError(ctx, continuationErr)
		}
	}
	if len(assets) != 0 && adapter.runtime.malwareEvidence == nil {
		return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityUnavailable()
	}
	private := &managedComposedSecurityEvidence{request: request, entries: ordered, items: items, boundScans: boundScans}
	var beforeRows []managedRecoveryEligibilitySecurityEvidenceRow
	var beforeBundle string
	if len(scanItems) != 0 {
		err = adapter.runtime.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var loadErr error
			beforeRows, beforeBundle, loadErr = adapter.loadManagedRecoveryEligibilitySecurityEvidenceTx(ctx, tx, scanItems, boundScans, false)
			return loadErr
		})
		if err != nil || len(beforeRows) != len(assets) {
			return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityDependencyError(ctx, err)
		}
		for i, row := range beforeRows {
			asset := assets[i]
			if row.SourceFingerprint != asset.SourceFingerprint || row.EntryFingerprint != asset.EntryFingerprint ||
				row.ProviderCapabilityRevision != asset.ProviderCapabilityRevision {
				return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityUnavailable()
			}
			var payload managedComposedSecurityArtifactWriter
			if err := adapter.runtime.malwareEvidence.ReadAuthorized(ctx, processing.DerivedArtifactAuthorization{
				ArtifactID: row.ArtifactID, RecoveryPointID: asset.Ref.RecoveryPointID,
				CatalogGenerationID: asset.CatalogGenerationID, EntryID: asset.Ref.EntryID, SourceFingerprint: asset.SourceFingerprint,
			}, &payload); err != nil {
				return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityDependencyError(ctx, err)
			}
			scannedSize := asset.Size
			if scan := boundScans[asset.Ref.EntryID]; scan != nil && scan.descriptor.FinalSHA256V1 != "" {
				scannedSize = scan.descriptor.FinalSizeV1
			}
			sum := sha256.Sum256(payload.Bytes())
			result, err := processing.DecodeCanonicalMalwareResult(payload.Bytes())
			if err != nil || int64(payload.Len()) != row.ArtifactPlaintextSize || hex.EncodeToString(sum[:]) != row.ArtifactPlaintextDigest ||
				result.Completeness != capabilityspec.CoverageComplete || result.ScannedBytes != scannedSize ||
				result.SignatureBundleFingerprint != beforeBundle ||
				(result.Result != capabilityspec.ScanNoFinding && result.Result != capabilityspec.ScanFinding) {
				return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityUnavailable()
			}
			states = append(states, result.Result)
		}
	}
	if pending {
		return recovery.RecoveryPlanSecurityEvidence{}, nil, recovery.ErrGuidedScanPending
	}
	var digest, capability string
	err = adapter.runtime.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []managedRecoveryEligibilitySecurityEvidenceRow
		var bundle string
		if len(scanItems) != 0 {
			var err error
			rows, bundle, err = adapter.loadManagedRecoveryEligibilitySecurityEvidenceTx(ctx, tx, scanItems, boundScans, false)
			if err != nil || len(rows) != len(beforeRows) || bundle != beforeBundle {
				return managedRecoveryEligibilityUnavailable()
			}
			for i := range rows {
				if rows[i] != beforeRows[i] {
					return managedRecoveryEligibilityUnavailable()
				}
			}
		}
		var err error
		digest, capability, err = managedComposedSecurityDigestTx(ctx, tx, private, rows, bundle, false)
		return err
	})
	if err != nil {
		return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityDependencyError(ctx, err)
	}
	findings := make([]recovery.SecurityFinding, 0, 1)
	for _, state := range states {
		if state == capabilityspec.ScanFinding {
			findings = append(findings, recovery.SecurityFinding{Category: recovery.SecurityFindingMalware})
			break
		}
	}
	decision, err := recovery.NewPreflightSecurityDecision(recovery.PreflightSecurityDecisionInput{
		FindingSetDigest: digest, PolicyRevision: processingSecurityPolicyRevision, Findings: findings,
	})
	observedAt := adapter.runtime.now().UTC()
	if err != nil || observedAt.IsZero() {
		return recovery.RecoveryPlanSecurityEvidence{}, nil, managedRecoveryEligibilityUnavailable()
	}
	return recovery.RecoveryPlanSecurityEvidence{SelectionDigest: request.SelectionDigest, Provider: backupasset.ProviderRsync,
		CapabilityRevision: capability, Security: decision, Items: items, ObservedAt: observedAt}, private, nil
}

func (adapter *managedRecoveryEligibilitySecurityAdapter) revalidateComposedSecurityTx(
	ctx context.Context, tx *gorm.DB, binding recovery.RecoveryAuthorityBinding, snapshot managedRecoveryEligibilitySecurityPlanSnapshot,
	observation recovery.RecoveryEligibilitySecurityObservation, private *managedComposedSecurityEvidence,
) error {
	if private == nil || private.request.RequesterID != snapshot.plan.RequesterID || private.request.RepositoryID != binding.RepositoryID ||
		private.request.RecoveryPointID != binding.RecoveryPointID || private.request.CatalogGenerationID != binding.CatalogGenerationID ||
		private.request.SelectionDigest != binding.SelectionDigest || private.request.SourceRevisionDigest != binding.SourceRevisionDigest ||
		private.request.ManifestDigest != binding.ManifestDigest || len(private.items) != len(snapshot.items) || len(private.entries) != len(snapshot.items) {
		return managedRecoveryEligibilityRevalidationError(ctx, nil)
	}
	var scanItems []model.BackupAssetRecoveryPlanItem
	for i, item := range snapshot.items {
		shape := private.items[i]
		if item.Ordinal != i || item.EntryID != shape.AssetRef.EntryID || item.RecoveryPointID != shape.AssetRef.RecoveryPointID ||
			item.EntryType != string(private.entries[i].Type) || item.RelativePathDigest != publication.RecoveryPlanItemPathDigest(
			binding.RepositoryID, binding.RecoveryPointID, binding.CatalogGenerationID, item.EntryID, shape.TargetRelativeLocator) {
			return managedRecoveryEligibilityRevalidationError(ctx, nil)
		}
		if item.EntryType == string(backupasset.CatalogEntryFile) {
			scanItems = append(scanItems, item)
		}
	}
	var rows []managedRecoveryEligibilitySecurityEvidenceRow
	var bundle string
	var err error
	if len(scanItems) != 0 {
		rows, bundle, err = adapter.loadManagedRecoveryEligibilitySecurityEvidenceTx(ctx, tx, scanItems, private.boundScans, true)
		if err != nil || len(rows) != len(scanItems) {
			return managedRecoveryEligibilityRevalidationError(ctx, err)
		}
	}
	digest, _, err := managedComposedSecurityDigestTx(ctx, tx, private, rows, bundle, true)
	if err != nil || digest != observation.FindingSetDigest {
		return managedRecoveryEligibilityRevalidationError(ctx, err)
	}
	return nil
}

func managedComposedSecurityDigestTx(ctx context.Context, tx *gorm.DB, private *managedComposedSecurityEvidence,
	rows []managedRecoveryEligibilitySecurityEvidenceRow, bundle string, lock bool,
) (string, string, error) {
	if tx == nil || private == nil || len(private.items) == 0 || len(private.entries) != len(private.items) {
		return "", "", managedRecoveryEligibilityUnavailable()
	}
	items, err := recovery.ValidateComposedRecoveryEntries(private.entries, private.request.AssetRefs)
	if err != nil || len(items) != len(private.items) {
		return "", "", managedRecoveryEligibilityUnavailable()
	}
	query := func() *gorm.DB {
		q := tx.WithContext(ctx)
		if lock {
			q = q.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
		}
		return q
	}
	var point struct {
		ID, RepositoryID, SourceFingerprint, ManifestDigest string
		ComposedSource                                      bool
		PointRevision                                       int64
		CapabilityRevision                                  int
		EntryCount, LogicalBytes                            int64
	}
	r := query().Table("recovery_points").Select("id, repository_id, source_fingerprint, manifest_digest, composed_source, point_revision, capability_revision, entry_count, logical_bytes").
		Where("id = ? AND repository_id = ?", private.request.RecoveryPointID, private.request.RepositoryID).Limit(1).Scan(&point)
	if r.Error != nil || r.RowsAffected != 1 || !point.ComposedSource || point.ManifestDigest != private.request.ManifestDigest || point.SourceFingerprint == "" {
		return "", "", managedRecoveryEligibilityUnavailable()
	}
	var generation model.CatalogGeneration
	r = query().Where("id = ? AND recovery_point_id = ? AND state = ? AND is_active = ?", private.request.CatalogGenerationID, point.ID, catalog.GenerationComplete, true).Limit(1).Find(&generation)
	if r.Error != nil || r.RowsAffected != 1 || generation.ManifestID == nil || generation.SourceFingerprint != point.SourceFingerprint ||
		generation.ExpectedDigest != point.ManifestDigest || generation.WrittenDigest == "" ||
		generation.ExpectedEntryCount != point.EntryCount || generation.WrittenEntryCount != point.EntryCount {
		return "", "", managedRecoveryEligibilityUnavailable()
	}
	var manifest struct {
		ID, RecoveryPointID, DigestAlgorithm, Digest, Completeness string
		Revision                                                   int
		EntryCount, LogicalBytes                                   int64
		IsActive                                                   bool
	}
	r = query().Table("recovery_point_manifests").Select("id, recovery_point_id, digest_algorithm, digest, completeness, revision, entry_count, logical_bytes, is_active").
		Where("id = ? AND recovery_point_id = ? AND is_active = ?", *generation.ManifestID, point.ID, true).Limit(1).Scan(&manifest)
	if r.Error != nil || r.RowsAffected != 1 || manifest.Revision <= 0 || manifest.DigestAlgorithm != "sha256" ||
		manifest.Digest != point.ManifestDigest || manifest.Completeness != string(backupasset.ManifestComplete) ||
		manifest.EntryCount != point.EntryCount || manifest.LogicalBytes != point.LogicalBytes {
		return "", "", managedRecoveryEligibilityUnavailable()
	}
	c := backupasset.NewCanonicalSHA256()
	c.String("xirang/recovery/composed-security/v1")
	c.String(processingSecurityPolicyRevision)
	c.String(private.request.RepositoryID)
	c.String(point.ID)
	c.String(private.request.CatalogGenerationID)
	c.String(private.request.SelectionDigest)
	c.String(private.request.SourceRevisionDigest)
	c.String(point.ManifestDigest)
	c.String(point.SourceFingerprint)
	c.Int64(point.PointRevision)
	c.Int64(int64(point.CapabilityRevision))
	c.String(generation.ID)
	c.Int64(int64(generation.Generation))
	c.String(generation.WrittenDigest)
	c.String(manifest.ID)
	c.Int64(int64(manifest.Revision))
	c.Int64(point.EntryCount)
	c.Int64(point.LogicalBytes)
	c.String(bundle)
	c.Uint64(uint64(len(items)))
	for i, item := range items {
		if item != private.items[i] || private.entries[i].AssetRef != item.AssetRef {
			return "", "", managedRecoveryEligibilityUnavailable()
		}
		entry := private.entries[i]
		var catalogEntry struct {
			EntryID, RecoveryPointID, GenerationID, NormalizedPath, EntryType, Fingerprint, FingerprintStrength, SecurityState string
			Size                                                                                                               int64
		}
		r = query().Table("catalog_entries").Select("entry_id, recovery_point_id, generation_id, normalized_path, entry_type, fingerprint, fingerprint_strength, security_state, size").
			Where("generation_id = ? AND recovery_point_id = ? AND entry_id = ?", generation.ID, point.ID, item.AssetRef.EntryID).Limit(1).Scan(&catalogEntry)
		if r.Error != nil || r.RowsAffected != 1 || catalogEntry.NormalizedPath != entry.RelativePath || catalogEntry.EntryType != string(entry.Type) ||
			catalogEntry.Size < 0 || catalogEntry.SecurityState != "sealed" ||
			(entry.Type == backupasset.CatalogEntryFile && (catalogEntry.Size != entry.Size || catalogEntry.Fingerprint != entry.ContentDigest || catalogEntry.FingerprintStrength != "strong")) {
			return "", "", managedRecoveryEligibilityUnavailable()
		}
		c.Uint64(uint64(i))
		c.String(item.AssetRef.EntryID)
		c.String(string(entry.Type))
		c.String(entry.RelativePath)
		c.String(entry.SourceRoot)
		c.String(item.ContentDigest)
		c.Int64(entry.Size)
		c.Int64(catalogEntry.Size)
		c.String(catalogEntry.Fingerprint)
		c.String(catalogEntry.FingerprintStrength)
		scan := private.boundScans[item.AssetRef.EntryID]
		if (entry.SealedConfig != nil || recovery.IsManagedImageArchive(entry)) != (scan != nil) {
			return "", "", managedRecoveryEligibilityUnavailable()
		}
		if scan != nil {
			c.String(scan.descriptor.SecurityPolicyRevision)
			c.String(scan.workKey)
		}
	}
	fileCount := 0
	for _, entry := range private.entries {
		if entry.Type == backupasset.CatalogEntryFile {
			fileCount++
		}
	}
	if len(rows) != fileCount || (fileCount == 0 && bundle != "") || (fileCount != 0 && bundle == "") {
		return "", "", managedRecoveryEligibilityUnavailable()
	}
	previousOrdinal := -1
	c.Uint64(uint64(len(rows)))
	for _, row := range rows {
		if row.Ordinal <= previousOrdinal {
			return "", "", managedRecoveryEligibilityUnavailable()
		}
		previousOrdinal = row.Ordinal
		if row.Ordinal < 0 || row.Ordinal >= len(items) || private.entries[row.Ordinal].Type != backupasset.CatalogEntryFile ||
			row.EntryID != items[row.Ordinal].AssetRef.EntryID || row.SourceFingerprint != point.SourceFingerprint ||
			row.EntryFingerprint != items[row.Ordinal].ContentDigest || row.ProviderCapabilityRevision != int64(point.CapabilityRevision) {
			return "", "", managedRecoveryEligibilityUnavailable()
		}
		c.Uint64(uint64(row.Ordinal))
		c.String(row.RecoveryPointID)
		c.String(row.CatalogGenerationID)
		c.String(row.EntryID)
		c.String(row.SourceFingerprint)
		c.String(row.EntryFingerprint)
		c.Int64(row.ProviderCapabilityRevision)
		c.String(row.JobID)
		c.Int64(row.JobTransitionRevision)
		c.String(row.ArtifactSetID)
		c.String(row.ArtifactSetManifestDigest)
		c.String(row.ArtifactID)
		c.String(row.PipelineFingerprint)
		c.Int64(row.ArtifactPlaintextSize)
		c.String(row.ArtifactPlaintextDigest)
	}
	digest, err := c.HexDigest()
	if err != nil || digest == "" {
		return "", "", managedRecoveryEligibilityUnavailable()
	}
	capability := backupasset.NewCanonicalSHA256()
	capability.String("xirang/recovery/composed-capability/v1")
	capability.String(digest)
	capability.String(bundle)
	revision, err := capability.HexDigest()
	if err != nil || revision == "" {
		return "", "", managedRecoveryEligibilityUnavailable()
	}
	return digest, revision, nil
}
