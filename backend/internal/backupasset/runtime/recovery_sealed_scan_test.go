package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

func TestSealedRecoveryRequiresFinalScan(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	for _, state := range []capabilityspec.ScanState{capabilityspec.ScanNoFinding, capabilityspec.ScanFinding} {
		t.Run(string(state), func(t *testing.T) {
			ctx := context.Background()
			db, adapter, resolver, selection, now := composedSecurityFixture(t, true)
			file := &resolver.entries[2]
			plain := []byte("SETTING=local-test\n")
			sealed, err := backupsource.SealConfig(file.RelativePath, plain)
			if err != nil {
				t.Fatal(err)
			}
			storedHash := sha256.Sum256(sealed)
			file.ContentDigest, file.Size = hex.EncodeToString(storedHash[:]), int64(len(sealed))
			file.SealedConfig = &backupsource.SealedConfig{Ciphertext: string(sealed)}
			if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", selection.CatalogGenerationID, file.AssetRef.EntryID).Updates(map[string]any{"size": file.Size, "fingerprint": file.ContentDigest}).Error; err != nil {
				t.Fatal(err)
			}
			asset := content.AuthorizedAsset{Ref: file.AssetRef, RepositoryID: selection.RepositoryID, CatalogGenerationID: selection.CatalogGenerationID,
				Provider: backupasset.ProviderRsync, ProviderCapabilityRevision: 7, SourceFingerprint: "current-source-v1", EntryFingerprint: file.ContentDigest, FingerprintStrength: "strong", Path: file.RelativePath, Size: file.Size}
			adapter.runtime.authorize = managedRecoveryEligibilitySecurityAuthorizerFake{assets: map[backupasset.AssetRef]content.AuthorizedAsset{asset.Ref: asset}}
			reader := &managedRecoveryEligibilitySecurityReaderFake{payloads: map[string][]byte{}}
			work := &processingRuntimeWorkRequesterFake{state: processing.ProcessingQueued}
			adapter.runtime.malwareEvidence, adapter.runtime.malwareWork = reader, work
			bundle := strings.Repeat("d", 64)
			if err := db.Create(&model.BackupAssetUpdaterMetadata{ID: strings.Repeat("e", 32), SourceKind: "admin_registered", SourceID: "sealed-test", Version: "1.0.0", ManifestDigest: strings.Repeat("1", 64), SigningKeyFingerprint: strings.Repeat("2", 64), BundleFingerprint: bundle, State: "active", ActivatedAt: &now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
				t.Fatal(err)
			}
			pipeline, _, err := adapter.runtime.currentMalwareIdentity(ctx)
			if err != nil {
				t.Fatal(err)
			}
			item := model.BackupAssetRecoveryPlanItem{Ordinal: 2, RecoveryPointID: asset.Ref.RecoveryPointID, CatalogGenerationID: asset.CatalogGenerationID, EntryID: asset.Ref.EntryID}
			oldPayload, oldRow := seedManagedRecoveryEligibilitySecurityEvidence(t, db, now, item, asset, pipeline, bundle, capabilityspec.ScanNoFinding, 0)
			reader.payloads[oldRow.ArtifactID] = oldPayload
			request := recovery.RecoveryPlanSecurityRequest{RequesterID: 41, Selection: selection, MaxItems: 3, MaxBytes: file.Size}
			observe := func() (recovery.RecoveryPlanSecurityEvidence, error) {
				return adapter.ObserveRecoveryPlanSecurity(ctx, request)
			}
			if _, err := observe(); err == nil {
				t.Fatal("stored clean report authorized unsealed content")
			}
			request.RequestMissingScans = true
			if _, err := observe(); err == nil || len(work.requests) != 1 {
				t.Fatalf("missing background rescan: %v", err)
			}
			request.GuidedScanOwnerKey = "guided:" + strings.Repeat("4", 64)
			if _, err := observe(); !errors.Is(err, recovery.ErrGuidedScanPending) || len(work.onceRequests) != 1 {
				t.Fatalf("missing guided rescan: %v", err)
			}
			d := work.onceRequests[0].Descriptor
			finalHash := sha256.Sum256(plain)
			if d != work.requests[0].Descriptor || d.EntryFingerprint != file.ContentDigest || d.FinalSHA256V1 != hex.EncodeToString(finalHash[:]) || d.FinalSizeV1 != int64(len(plain)) || d.SecurityPolicyRevision == processingSecurityPolicyRevision {
				t.Fatal("scan did not bind both representations")
			}
			key, err := processing.ComputeWorkKey(d)
			if err != nil {
				t.Fatal(err)
			}
			finalAsset := asset
			finalAsset.Size = int64(len(plain))
			payload, row := seedManagedRecoveryEligibilitySecurityEvidence(t, db, now, item, finalAsset, pipeline, bundle, state, 1)
			reader.payloads[row.ArtifactID] = payload
			canonical, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", row.JobID).Updates(map[string]any{"work_key": key, "descriptor_canonical": canonical, "security_policy_revision": d.SecurityPolicyRevision}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.BackupAssetDerivedArtifactSet{}).Where("id = ?", row.ArtifactSetID).Updates(map[string]any{"work_key": key, "security_policy_revision": d.SecurityPolicyRevision}).Error; err != nil {
				t.Fatal(err)
			}
			got, err := observe()
			want := recovery.SecurityDecisionAllowClean
			if state == capabilityspec.ScanFinding {
				want = recovery.SecurityDecisionBlock
			}
			if err != nil || got.Security.Decision.Kind != want || len(work.onceRequests) != 1 {
				t.Fatalf("final report decision=%s want=%s err=%v", got.Security.Decision.Kind, want, err)
			}
			request.RequestMissingScans = false
			if err := db.Model(&model.BackupAssetDerivedArtifactSet{}).Where("id = ?", row.ArtifactSetID).Update("work_key", strings.Repeat("0", 64)).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := observe(); err == nil {
				t.Fatal("mismatched artifact key accepted")
			}
			file.SealedConfig.Ciphertext += "x"
			request.RequestMissingScans = true
			if _, err := observe(); err == nil || len(work.onceRequests) != 1 {
				t.Fatal("changed ciphertext admitted")
			}
		})
	}
}
