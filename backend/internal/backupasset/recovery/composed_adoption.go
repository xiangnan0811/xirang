package recovery

import (
	"context"

	"xirang/backend/internal/backupasset/provider"
)

// composedAdoptionExpectation reconstructs the exact link text from the
// authenticated source, then compares its identity with the durable operation.
func (coordinator *WorkerCoordinator) composedAdoptionExpectation(ctx context.Context, claim RecoveryWorkerClaim, handoff interruptedOperationHandoff) (TargetStructuralExpectation, error) {
	if !handoff.composed || handoff.item.PlanItemID == nil {
		return TargetStructuralExpectation{}, ErrRecoveryWorkerFenceLost
	}
	snapshot, err := coordinator.loadOrdinarySourceDeclarationSnapshot(ctx, claim)
	if err != nil || !snapshot.composed {
		return TargetStructuralExpectation{}, ErrRecoverySourceChanged
	}
	ref, err := NewRsyncRestoreSourceRef(handoff.plan)
	if err != nil {
		return TargetStructuralExpectation{}, err
	}
	source, err := coordinator.sourceResolver.ResolveRsyncRestoreSource(ctx, ref)
	if err != nil || source == nil {
		return TargetStructuralExpectation{}, ErrRecoverySourceChanged
	}
	requested := make([]provider.RestoreEntry, len(snapshot.declarations))
	for i := range snapshot.declarations {
		requested[i] = snapshot.declarations[i].entry
	}
	materialized, materializeErr := materializeComposedSourceDeclarations(ctx, source, snapshot, requested)
	revalidateErr := source.Revalidate(ctx)
	closeErr := source.Close()
	if materializeErr != nil || revalidateErr != nil || closeErr != nil {
		return TargetStructuralExpectation{}, ErrRecoverySourceChanged
	}
	entry, found := materialized.entriesByPlanItem[*handoff.item.PlanItemID]
	if !found || entry.declaration.jobItemID != handoff.item.ID || entry.structural.Kind == "" ||
		entry.entry.ExpectedDigest != handoff.item.ExpectedPostIdentityDigest || handoff.item.ExpectedPostBytes != 0 {
		return TargetStructuralExpectation{}, ErrRecoverySourceChanged
	}
	return entry.structural, nil
}
