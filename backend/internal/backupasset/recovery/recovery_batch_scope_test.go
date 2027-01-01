package recovery

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

func TestRecoveryBatchFrozenRootMembership(t *testing.T) {
	f := seedRecoverySourceFixture(t, backupasset.PointNativeSnapshot)
	validator, err := NewSourceValidator(f.db)
	if err != nil {
		t.Fatal(err)
	}
	plan := model.BackupAssetRecoveryPlan{RepositoryID: f.repositoryID, RecoveryPointID: f.recoveryPointID, CatalogGenerationID: f.catalogGenerationID}
	ids := []string{f.directoryRef.EntryID}
	if len(f.fileRefs) < 2 {
		t.Fatal("partial fixture needs multiple files")
	}
	for _, tc := range []struct {
		refs     []backupasset.AssetRef
		expected bool
	}{{f.fileRefs[:1], false}, {f.fileRefs, true}} {
		frozen, err := validator.FreezeSelection(t.Context(), SourceSelectionRequest{RepositoryID: f.repositoryID, RecoveryPointID: f.recoveryPointID, CatalogGenerationID: f.catalogGenerationID, AssetRefs: tc.refs, TargetMode: TargetModeIsolated, MaxItems: MaxRecoverySelectionItems})
		if err != nil {
			t.Fatal(err)
		}
		plan.SelectionDigest = frozen.SelectionDigest
		plan.SourceRevisionDigest = frozen.SourceRevisionDigest
		if validator.MatchesBatchRoots(t.Context(), plan, ids, len(tc.refs)) != tc.expected {
			t.Fatalf("selection accepted incorrectly for %d leaves", len(tc.refs))
		}
	}
	plan.SourceRevisionDigest = strings.Repeat("0", 64)
	if validator.MatchesBatchRoots(t.Context(), plan, ids, len(f.fileRefs)) {
		t.Fatal("stale revision accepted")
	}
}

func TestRecoveryBatchGuidedOrdinaryMetadata(t *testing.T) {
	digest := strings.Repeat("b", 64)
	decl := ordinarySourceDeclaration{planItemID: "leaf", operationKind: RecoveryOperationCreate, targetRelativeLocator: guidedPayloadPrefix + "data/note", displayClass: RecoveryDisplayClassRegular, expectedPostIdentityDigest: digest}
	meta := &provider.RestoreFidelity{Path: "data/note", Mode: 0600, UID: 0, GID: 2, MtimeNS: 987, Parent: &provider.RestoreFidelity{Path: "data", Mode: 0710, UID: 1, GID: 2, MtimeNS: 321}}
	material := ordinarySourceMaterialization{snapshot: ordinarySourceDeclarationSnapshot{guided: true, declarations: []ordinarySourceDeclaration{decl}}, entriesByPlanItem: map[string]ordinarySourceMaterializedEntry{"leaf": {entry: provider.RestoreEntry{ExpectedDigest: digest, Fidelity: meta}}}}
	items, err := guidedManifest(material)
	if err != nil || len(items) != 3 || items[1].Mode == nil || *items[1].Mode != 0710 || items[2].Mode == nil || *items[2].Mode != 0600 || *items[2].UID != 0 || *items[2].MtimeNS != 987 {
		t.Fatal("verified metadata omitted", err)
	}
	meta.Path = "elsewhere"
	if _, err := guidedManifest(material); err == nil {
		t.Fatal("substituted path accepted")
	}
	material.entriesByPlanItem["leaf"] = ordinarySourceMaterializedEntry{entry: provider.RestoreEntry{ExpectedDigest: digest}}
	items, err = guidedManifest(material)
	if err != nil || items[1].Mode != nil || items[2].Mode != nil {
		t.Fatal("historical metadata invented", err)
	}
}
func TestRecoveryBatchScopeAuthorization(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	digest := strings.Repeat("1", 64)
	sealed, err := backupsource.SealConfig("app.dump", []byte(`{"digest":"`+digest+`","roles":{"database":"app","roots":["writer"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	inv := backupsource.Inventory{Version: 2}
	entries := []provider.RsyncComposedEntry{{Inventory: &inv, Type: backupasset.CatalogEntryFile, RelativePath: "app.dump", ContentDigest: digest, Size: 77}}
	check := func(management, scope string, want bool) {
		t.Helper()
		err := CheckGuidedBatchScope(management, scope, entries)
		if (err == nil) != want {
			t.Fatalf("%s/%s: %v", management, scope, err)
		}
	}
	check("engine", "", true)
	check("compose", "database", false)
	entries[0].RelativePath = ".xirang-postgres.sql"
	check("compose", "cluster", true)
	check("compose", "database", false)
	entries[0].RelativePath = "app.dump"
	inv.Sources = []backupsource.InventoryItem{{ID: "pg", Kind: "postgres", Output: "app.dump", Verified: true, PGRoleEvidence: string(sealed)}}
	check("compose", "database", true)
	check("compose", "cluster", false)
	check("compose", "", false)
	check("engine", "database", false)
	inv.Sources[0].PGRoleEvidence = "bad"
	check("compose", "database", false)
	inv.Sources[0].PGRoleEvidence = ""
	check("compose", "database", false)
	inv.Sources[0].PGRoleEvidence = string(sealed)
	inv.Sources = append(inv.Sources, backupsource.InventoryItem{ID: "omitted", Kind: "postgres", Output: "other.dump", Verified: true})
	check("compose", "database", false)
}

func TestRecoveryBatchFidelityEvidence(t *testing.T) {
	now := time.Now()
	row := model.BackupAssetRecoveryDelivery{PublishedAt: &now, PublicationEvidenceDigest: strings.Repeat("b", 64)}
	for _, tc := range []struct {
		value     *bool
		confirmed bool
	}{{nil, false}, {new(true), false}, {new(false), true}} {
		raw, err := json.Marshal(guidedReceipts{Version: 1, Publication: &GuidedPublicationReceipt{FidelityLimited: tc.value}})
		if err != nil {
			t.Fatal(err)
		}
		row.EncryptedExecutionReceipts = string(raw)
		decoded, err := readGuidedReceipts(row)
		if err != nil {
			t.Fatal(err)
		}
		if (decoded.Publication.FidelityLimited == nil) != (tc.value == nil) || GuidedFidelityConfirmed(row) != tc.confirmed {
			t.Fatal("missing or limited fidelity promoted to complete")
		}
		again, err := json.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		row.EncryptedExecutionReceipts = string(again)
		if GuidedFidelityConfirmed(row) != tc.confirmed {
			t.Fatal("receipt rewrite changed evidence")
		}
	}
}
