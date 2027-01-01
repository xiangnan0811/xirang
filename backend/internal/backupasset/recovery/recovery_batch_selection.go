package recovery

import (
	"context"
	"fmt"
	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

// Keep errors.Is(ErrInvalidExactSelection) for non-guided callers.
var ErrEmptyRecoveryTree = fmt.Errorf("%w: no recoverable files", ErrInvalidExactSelection)

func ordinaryTreeSelection(source validatedSource, request SourceSelectionRequest) bool {
	return request.TargetMode == TargetModeIsolated && source.repository.ProviderKind == string(backupasset.ProviderRsync) && !source.point.ComposedSource && source.point.Semantics == string(backupasset.PointXirangManifest)
}

// The original roots must be checked before their identities are lost in the
// leaf expansion. The caller holds the source and generation locks and already
// validated the unique original refs. A list of every file is not equivalent.
func selectedAllRoots(ctx context.Context, tx *gorm.DB, request SourceSelectionRequest) (bool, error) {
	var roots []string
	err := tx.WithContext(ctx).Table("catalog_entries").Clauses(recoverySourceRowLock()).Where("generation_id = ? AND recovery_point_id = ? AND parent_entry_id IS NULL", request.CatalogGenerationID, request.RecoveryPointID).Order("entry_id ASC").Limit(len(request.AssetRefs)+1).Pluck("entry_id", &roots).Error
	if err != nil || len(roots) != len(request.AssetRefs) {
		return false, err
	}
	selected := make(map[string]bool, len(roots))
	for _, ref := range request.AssetRefs {
		selected[ref.EntryID] = true
	}
	for _, id := range roots {
		if !selected[id] {
			return false, nil
		}
	}
	return len(roots) > 0, nil
}

// MatchesBatchRoots expands authorized top-level entries exactly as plan
// creation does. An ordinary tree and its explicit leaves can share a digest,
// while composed selections already include the directory entries themselves.
func (v *SourceValidator) MatchesBatchRoots(ctx context.Context, plan model.BackupAssetRecoveryPlan, ids []string, count int) bool {
	refs := make([]backupasset.AssetRef, len(ids))
	for i, id := range ids {
		refs[i] = backupasset.AssetRef{RecoveryPointID: plan.RecoveryPointID, EntryID: id}
	}
	whole, err := v.FreezeSelection(ctx, SourceSelectionRequest{RepositoryID: plan.RepositoryID, RecoveryPointID: plan.RecoveryPointID, CatalogGenerationID: plan.CatalogGenerationID, AssetRefs: refs, MaxItems: MaxRecoverySelectionItems, TargetMode: TargetModeIsolated})
	return err == nil && whole.wholeTree == plan.WholeTree &&
		whole.SelectionDigest == plan.SelectionDigest && whole.SourceRevisionDigest == plan.SourceRevisionDigest &&
		len(whole.AssetRefs) == count
}
