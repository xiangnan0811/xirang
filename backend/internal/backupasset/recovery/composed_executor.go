package recovery

import (
	"context"
	"sort"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
)

func materializeComposedSourceDeclarations(ctx context.Context, source provider.RsyncRestoreSource, snapshot ordinarySourceDeclarationSnapshot, requested []provider.RestoreEntry) (ordinarySourceMaterialization, error) {
	typed, ok := source.(provider.RsyncComposedRestoreSource)
	if !ok {
		return ordinarySourceMaterialization{}, ErrRecoverySourceUnavailable
	}
	entries, err := typed.MaterializeComposedEntries(ctx, requested)
	if err != nil {
		return ordinarySourceMaterialization{}, err
	}
	refs := make([]backupasset.AssetRef, len(requested))
	for i := range requested {
		refs[i] = requested[i].AssetRef
	}
	facts, err := ValidateComposedRecoveryEntries(entries, refs)
	if err != nil {
		return ordinarySourceMaterialization{}, err
	}
	byRef := make(map[backupasset.AssetRef]*provider.RsyncComposedEntry, len(entries))
	for i := range entries {
		byRef[entries[i].AssetRef] = &entries[i]
	}
	materialized := ordinarySourceMaterialization{snapshot: snapshot, entriesByPlanItem: make(map[string]ordinarySourceMaterializedEntry, len(requested))}
	for i, declaration := range snapshot.declarations {
		entry := byRef[declaration.entry.AssetRef]
		fact := facts[i]
		targetLocator := fact.TargetRelativeLocator
		if snapshot.guided {
			targetLocator = guidedPayloadPrefix + targetLocator
		}
		if entry.Type != declaration.entry.Type || entry.Size != declaration.entry.ExpectedSize ||
			targetLocator != declaration.targetRelativeLocator ||
			fact.DisplayClass != declaration.displayClass || fact.Bytes != declaration.expectedPostBytes ||
			declaration.operationKind != RecoveryOperationCreate ||
			fact.ContentDigest != declaration.expectedPostIdentityDigest || fact.Bytes != declaration.estimatedBytes {
			return ordinarySourceMaterialization{}, ErrRecoverySourceChanged
		}
		strict := declaration.entry
		strict.ExpectedDigest, strict.ExpectedSize = fact.ContentDigest, fact.Bytes
		var expectation TargetStructuralExpectation
		switch entry.Type {
		case backupasset.CatalogEntryDirectory:
			expectation.Kind = TargetEntryDirectory
		case backupasset.CatalogEntrySymlink:
			expectation.Kind, expectation.LinkTarget = TargetEntrySymlink, entry.LinkTarget
		}
		if _, duplicate := materialized.entriesByPlanItem[declaration.planItemID]; duplicate {
			return ordinarySourceMaterialization{}, ErrRecoveryWorkerFenceLost
		}
		materialized.entriesByPlanItem[declaration.planItemID] = ordinarySourceMaterializedEntry{
			declaration: declaration, entry: strict, structural: expectation, composed: entry,
		}
	}
	return materialized, nil
}

// composedExecutionOrdinals preserves persisted canonical ordinals and derives
// a separate execution order: parents before children, then files, then links.
func composedExecutionOrdinals(rows []executeOperationRow) []int {
	ordinals := make([]int, len(rows))
	for i := range rows {
		ordinals[i] = i
	}
	priority := func(class RecoveryDisplayClass) int {
		switch class {
		case RecoveryDisplayClassDirectory:
			return 0
		case RecoveryDisplayClassRegular:
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(ordinals, func(i, j int) bool {
		a, b := rows[ordinals[i]].operation, rows[ordinals[j]].operation
		if left, right := priority(a.DisplayClass), priority(b.DisplayClass); left != right {
			return left < right
		}
		if a.DisplayClass == RecoveryDisplayClassDirectory {
			left, right := strings.Count(a.TargetRelativeLocator, "/"), strings.Count(b.TargetRelativeLocator, "/")
			if left != right {
				return left < right
			}
		}
		return ordinals[i] < ordinals[j]
	})
	return ordinals
}
