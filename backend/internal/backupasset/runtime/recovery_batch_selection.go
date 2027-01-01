package runtime

import (
	"context"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"
)

func currentBatchPoint(plan model.BackupAssetRecoveryPlan, p catalog.RecoveryPointView) bool {
	c := p.Catalog.Coverage
	return p.ID == plan.RecoveryPointID && p.RepositoryID == plan.RepositoryID && p.State == backupasset.RecoveryPointCommitted && p.Catalog.Generation != nil && p.Catalog.Generation.ID == plan.CatalogGenerationID && p.Catalog.Generation.State == catalog.GenerationComplete && c.Status == catalog.CoverageComplete && c.ExpectedEntries != nil && *c.ExpectedEntries == p.EntryCount && c.IndexedEntries == p.EntryCount && c.ManifestDigest == p.ManifestDigest && p.Catalog.ContentAvailability.Available
}

// Ordinary roots expand to leaves; composed points include structural entries.
// Compare the authoritative digest rather than comparing raw catalogue counts.
func (r *Runtime) wholeBatchSelection(ctx context.Context, actor content.DeliveryActor, plan model.BackupAssetRecoveryPlan, p catalog.RecoveryPointView, snapshot guidedPlanSnapshot) bool {
	if !currentBatchPoint(plan, p) || snapshot.plan.BindingDigest != plan.BindingDigest {
		return false
	}
	ids, err := r.ResolveGuidedWholePointEntryIDs(ctx, catalog.AuthorizationScope{Role: actor.Role, UserID: actor.UserID}, plan.RepositoryID, p.ID, plan.CatalogGenerationID)
	if err != nil || len(ids) == 0 {
		return false
	}
	validator, err := recovery.NewSourceValidator(r.guidedReadDB())
	return err == nil && validator.MatchesBatchRoots(ctx, plan, ids, len(snapshot.items))
}

func (r *Runtime) batchScopeAllowed(ctx context.Context, actor content.DeliveryActor, item RecoveryBatchItem, point catalog.RecoveryPointView, snapshot guidedPlanSnapshot) bool {
	if r.repository == nil || !point.ComposedSource {
		return false
	}
	plan := snapshot.plan
	refs := make([]backupasset.AssetRef, len(snapshot.items))
	for i, e := range snapshot.items {
		refs[i] = backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: e.EntryID}
	}
	entries, err := r.repository.ResolveRsyncComposedSelection(ctx, provider.RsyncComposedSelectionRequest{RequesterID: actor.UserID, RepositoryID: plan.RepositoryID, RecoveryPointID: point.ID, CatalogGenerationID: plan.CatalogGenerationID, SelectionDigest: plan.SelectionDigest, SourceRevisionDigest: plan.SourceRevisionDigest, ManifestDigest: point.ManifestDigest, AssetRefs: refs})
	if err != nil {
		return false
	}
	management := item.Management
	if management == "" {
		management = "compose"
	}
	return recovery.CheckGuidedBatchScope(management, item.DatabaseScope, entries) == nil
}

func appendBatchPorts(probe *recovery.GuidedPreviewInput, svc guidedPreviewService) {
	if svc.importedPG {
		return
	}
	for _, p := range svc.ports {
		probe.Ports = append(probe.Ports, recovery.GuidedPreviewPort{HostIP: p.HostIP, HostPort: p.HostPort, Protocol: p.Protocol})
	}
}
