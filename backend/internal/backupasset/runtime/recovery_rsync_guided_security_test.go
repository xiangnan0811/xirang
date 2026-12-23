package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func TestOrdinaryGuidedRecoveryAuthorizesBeforeProofAndScan(t *testing.T) {
	db, adapter, resolver, old, now := composedSecurityFixture(t, true)
	file := resolver.entries[2]
	otherRef := backupasset.AssetRef{RecoveryPointID: old.RecoveryPointID, EntryID: strings.Repeat("4", 64)}
	selection, err := recovery.NewExactSelection(recovery.ExactSelectionInput{
		RepositoryID: old.RepositoryID, RecoveryPointID: old.RecoveryPointID,
		CatalogGenerationID: old.CatalogGenerationID, AssetRefs: []backupasset.AssetRef{file.AssetRef, otherRef},
		SourceRevision: old.SourceRevision,
	})
	if err != nil {
		t.Fatal(err)
	}
	assets := map[backupasset.AssetRef]content.AuthorizedAsset{}
	for i, ref := range selection.AssetRefs {
		assets[ref] = content.AuthorizedAsset{Ref: ref, RepositoryID: selection.RepositoryID,
			CatalogGenerationID: selection.CatalogGenerationID, Provider: backupasset.ProviderRsync,
			ProviderCapabilityRevision: 7, SourceFingerprint: "current-source-v1", EntryFingerprint: strings.Repeat(string(rune('a'+i)), 64),
			FingerprintStrength: "strong", Path: "root/file" + string(rune('1'+i))}
	}
	adapter.runtime.authorize = managedRecoveryEligibilitySecurityAuthorizerFake{assets: assets}
	work := &processingRuntimeWorkRequesterFake{state: processing.ProcessingQueued}
	reader := &managedRecoveryEligibilitySecurityReaderFake{payloads: map[string][]byte{}}
	adapter.runtime.malwareWork, adapter.runtime.malwareEvidence = work, reader
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", selection.RecoveryPointID).
		Updates(map[string]any{"composed_source": false, "producing_node_id_snapshot": 11, "encrypted_rsync_namespace": nil}).Error; err != nil {
		t.Fatal(err)
	}
	request := recovery.RecoveryPlanSecurityRequest{RequesterID: 41, Selection: selection, MaxItems: 2, MaxBytes: 0,
		RequireComposedNamespaceProof: true, TargetMode: recovery.TargetModeIsolated, TargetNodeID: 12,
		RequestMissingScans: true, GuidedScanOwnerKey: "guided:" + strings.Repeat("f", 64)}
	last := selection.AssetRefs[1]
	saved := assets[last]
	delete(assets, last)
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); err == nil || errors.Is(err, recovery.ErrRsyncSourceNamespaceMissing) || len(work.onceRequests) != 0 {
		t.Fatalf("unauthorized selection disclosed proof or queued scan: %v", err)
	}
	assets[last] = saved
	for _, proof := range []any{nil, ""} {
		if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", selection.RecoveryPointID).Update("encrypted_rsync_namespace", proof).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); !errors.Is(err, recovery.ErrRsyncSourceNamespaceMissing) || len(work.onceRequests) != 0 {
			t.Fatalf("missing proof %v: %v", proof, err)
		}
	}
	for _, change := range []func(*recovery.RecoveryPlanSecurityRequest){
		func(r *recovery.RecoveryPlanSecurityRequest) { r.TargetNodeID = 11 },
		func(r *recovery.RecoveryPlanSecurityRequest) { r.TargetMode = recovery.TargetModeInPlace },
		func(r *recovery.RecoveryPlanSecurityRequest) { r.RequireComposedNamespaceProof = false },
	} {
		legacy := request
		change(&legacy)
		if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), legacy); errors.Is(err, recovery.ErrRsyncSourceNamespaceMissing) || len(work.onceRequests) != 0 {
			t.Fatalf("legacy path was restricted: %v", err)
		}
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", selection.RecoveryPointID).Update("encrypted_rsync_namespace", "sealed-proof").Error; err != nil {
		t.Fatal(err)
	}
	bundle := strings.Repeat("d", 64)
	if err := db.Create(&model.BackupAssetUpdaterMetadata{ID: strings.Repeat("e", 32), SourceKind: "admin_registered", SourceID: "ordinary-guided-test",
		Version: "1.0.0", ManifestDigest: strings.Repeat("1", 64), SigningKeyFingerprint: strings.Repeat("2", 64), BundleFingerprint: bundle,
		State: "active", ActivatedAt: &now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); !errors.Is(err, recovery.ErrGuidedScanPending) || len(work.onceRequests) != 2 {
		t.Fatalf("missing scans: requests=%d err=%v", len(work.onceRequests), err)
	}
	for _, queued := range work.onceRequests {
		if queued.Interest.OwnerKey != request.GuidedScanOwnerKey || queued.Interest.PriorityClass != processing.PriorityInteractive {
			t.Fatalf("wrong guided interest: %+v", queued.Interest)
		}
	}
	work.onceRequests = nil
	work.state = processing.ProcessingFailed
	if _, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request); !errors.Is(err, recovery.ErrGuidedScanFailed) {
		t.Fatalf("failed scan: %v", err)
	}
	pipeline, err := adapter.runtime.activePipelineFingerprint(context.Background(), capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1)
	if err != nil {
		t.Fatal(err)
	}
	plan := managedRecoveryEligibilitySecurityPlan(now)
	plan.SelectionDigest, plan.SourceRevisionDigest = selection.SelectionDigest, selection.SourceRevisionDigest
	plan.SecurityDecision = string(recovery.SecurityDecisionAllowClean)
	plan.EstimatedBytes = 0
	items := managedRecoveryEligibilitySecurityItems(now, plan)
	for i, ref := range selection.AssetRefs {
		items[i].EntryID = ref.EntryID
		payload, row := seedManagedRecoveryEligibilitySecurityEvidence(t, db, now, items[i], assets[ref], pipeline, bundle, capabilityspec.ScanNoFinding, i)
		reader.payloads[row.ArtifactID] = payload
	}
	evidence, err := adapter.ObserveRecoveryPlanSecurity(context.Background(), request)
	if err != nil || evidence.Security.Decision.Kind != recovery.SecurityDecisionAllowClean {
		t.Fatalf("complete scans: %v", err)
	}
	plan.SecurityFindingSetDigest = evidence.Security.Decision.FindingSetDigest
	plan.SecurityDecisionDigest = evidence.Security.Decision.DecisionDigest
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&items).Error; err != nil {
		t.Fatal(err)
	}
	binding := managedRecoveryEligibilitySecurityBinding(plan)
	observed, err := adapter.ObserveRecoveryEligibilitySecurity(context.Background(), binding)
	if err != nil {
		t.Fatalf("reobserve completed security evidence: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return adapter.RevalidateRecoveryEligibilitySecurityTx(context.Background(), tx, binding, observed)
	}); err != nil {
		t.Fatalf("revalidate completed security evidence: %v", err)
	}
}
