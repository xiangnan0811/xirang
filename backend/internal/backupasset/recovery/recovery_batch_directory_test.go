package recovery

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
)

func TestRecoveryBatchExplicitTreeIntent(t *testing.T) {
	f := seedRecoverySourceFixture(t, backupasset.PointXirangManifest)
	if err := f.db.Model(&model.BackupRepository{}).Where("id = ?", f.repositoryID).Update("provider_kind", string(backupasset.ProviderRsync)).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&model.CatalogEntry{
		GenerationID: f.catalogGenerationID, RecoveryPointID: f.recoveryPointID,
		EntryID: strings.Repeat("7", 64), ParentEntryID: &f.directoryRef.EntryID,
		NormalizedPath: "/uploads", Name: "uploads", EntryType: string(backupasset.CatalogEntryDirectory),
	}).Error; err != nil {
		t.Fatal(err)
	}
	validator, err := NewSourceValidator(f.db)
	if err != nil {
		t.Fatal(err)
	}
	req := SourceSelectionRequest{RepositoryID: f.repositoryID, RecoveryPointID: f.recoveryPointID, CatalogGenerationID: f.catalogGenerationID, MaxItems: 10, TargetMode: TargetModeIsolated, AssetRefs: []backupasset.AssetRef{f.directoryRef}}
	whole, err := validator.FreezeSelection(t.Context(), req)
	if err != nil || !whole.wholeTree {
		t.Fatalf("complete roots not retained: %v", err)
	}
	req.AssetRefs = f.fileRefs
	leaves, err := validator.FreezeSelection(t.Context(), req)
	if err != nil || leaves.wholeTree || leaves.SelectionDigest != whole.SelectionDigest ||
		leaves.SourceRevisionDigest != whole.SourceRevisionDigest || len(leaves.AssetRefs) != len(whole.AssetRefs) {
		t.Fatal("explicit leaves must share the frozen file evidence without tree authority", err)
	}
	roots := []string{f.directoryRef.EntryID}
	plan := model.BackupAssetRecoveryPlan{
		RepositoryID: f.repositoryID, RecoveryPointID: f.recoveryPointID, CatalogGenerationID: f.catalogGenerationID,
		SelectionDigest: whole.SelectionDigest, SourceRevisionDigest: whole.SourceRevisionDigest,
	}
	t.Run("legacy plan without tree evidence", func(t *testing.T) {
		if validator.MatchesBatchRoots(t.Context(), plan, roots, len(whole.AssetRefs)) {
			t.Fatal("old plan promoted to whole tree by matching digest")
		}
	})
	t.Run("explicit leaves omit uploads", func(t *testing.T) {
		explicit := plan
		explicit.WholeTree = leaves.wholeTree
		if validator.MatchesBatchRoots(t.Context(), explicit, roots, len(leaves.AssetRefs)) {
			t.Fatal("explicit leaves accepted as whole tree")
		}
	})
	t.Run("authorized whole tree", func(t *testing.T) {
		complete := plan
		complete.WholeTree = whole.wholeTree
		if !validator.MatchesBatchRoots(t.Context(), complete, roots, len(whole.AssetRefs)) {
			t.Fatal("authorized whole tree refused")
		}
	})
	request := newPlanServiceTestFixture(t, false).request
	request.Endpoint = GuidedPlanEndpoint
	request.Selection = whole
	digest := planIntentDigest(request)
	request.Selection = leaves
	if digest == planIntentDigest(request) {
		t.Fatal("whole tree and leaf-only replay keys collide")
	}
	if err := f.db.Where("entry_type = ?", string(backupasset.CatalogEntryFile)).Delete(&model.CatalogEntry{}).Error; err != nil {
		t.Fatal(err)
	}
	req.AssetRefs = []backupasset.AssetRef{f.directoryRef}
	if _, err := validator.FreezeSelection(t.Context(), req); !errors.Is(err, ErrEmptyRecoveryTree) {
		t.Fatal("empty tree must not reach migration", err)
	}
}

func TestRecoveryBatchComposedRootsRetainStructure(t *testing.T) {
	f := seedRecoverySourceFixture(t, backupasset.PointXirangManifest)
	if err := f.db.Model(&model.BackupRepository{}).Where("id = ?", f.repositoryID).Update("provider_kind", string(backupasset.ProviderRsync)).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&model.RecoveryPoint{}).Where("id = ?", f.recoveryPointID).Update("composed_source", true).Error; err != nil {
		t.Fatal(err)
	}
	validator, err := NewSourceValidator(f.db)
	if err != nil {
		t.Fatal(err)
	}
	req := SourceSelectionRequest{RepositoryID: f.repositoryID, RecoveryPointID: f.recoveryPointID, CatalogGenerationID: f.catalogGenerationID,
		MaxItems: 10, TargetMode: TargetModeIsolated, AssetRefs: []backupasset.AssetRef{f.directoryRef}}
	roots := []string{f.directoryRef.EntryID}
	for _, complete := range []bool{true, false} {
		if !complete {
			req.AssetRefs = f.fileRefs
		}
		selection, err := validator.FreezeSelection(t.Context(), req)
		if err != nil || selection.wholeTree {
			t.Fatal("composed selections must retain their own structural evidence", err)
		}
		plan := model.BackupAssetRecoveryPlan{RepositoryID: f.repositoryID, RecoveryPointID: f.recoveryPointID,
			CatalogGenerationID: f.catalogGenerationID, SelectionDigest: selection.SelectionDigest, SourceRevisionDigest: selection.SourceRevisionDigest}
		if validator.MatchesBatchRoots(t.Context(), plan, roots, len(selection.AssetRefs)) != complete {
			t.Fatalf("wrong composed selection decision for complete=%t", complete)
		}
	}
}

func TestRecoveryBatchDirectoryPublicationProof(t *testing.T) {
	now := time.Now()
	row := model.BackupAssetRecoveryDelivery{PublishedAt: &now, PublicationEvidenceDigest: strings.Repeat("b", 64)}
	for _, whole := range []bool{false, true} {
		raw, err := json.Marshal(guidedReceipts{Version: 1, Publication: &GuidedPublicationReceipt{FidelityLimited: new(false), WholeTree: whole, ItemCount: 6}})
		if err != nil {
			t.Fatal(err)
		}
		row.EncryptedExecutionReceipts = string(raw)
		for _, authorized := range []bool{false, true} {
			if GuidedWholeTreeConfirmed(model.BackupAssetRecoveryPlan{WholeTree: authorized}, row) != (authorized && whole) {
				t.Fatal("historical or unbound publication counted as complete")
			}
		}
	}
}

func TestRecoveryBatchWholeManifestIncludesEmptyBranches(t *testing.T) {
	digest := strings.Repeat("b", 64)
	decl := ordinarySourceDeclaration{planItemID: "leaf", operationKind: RecoveryOperationCreate, targetRelativeLocator: guidedPayloadPrefix + "data/note", displayClass: RecoveryDisplayClassRegular, expectedPostIdentityDigest: digest}
	parent := &provider.RestoreFidelity{Path: "data", Mode: 0710, UID: 1, GID: 2, MtimeNS: 321}
	meta := &provider.RestoreFidelity{Path: "data/note", Mode: 0600, UID: 0, GID: 2, MtimeNS: 987, Parent: parent}
	material := ordinarySourceMaterialization{snapshot: ordinarySourceDeclarationSnapshot{guided: true, declarations: []ordinarySourceDeclaration{decl}}, entriesByPlanItem: map[string]ordinarySourceMaterializedEntry{"leaf": {entry: provider.RestoreEntry{ExpectedDigest: digest, Fidelity: meta}}}}
	items, err := guidedManifest(material)
	if err != nil || len(items) != 3 {
		t.Fatal("partial selection widened", err)
	}
	meta.WholeDirectories = []*provider.RestoreFidelity{parent, {Path: "uploads", Mode: 0750}, {Path: "uploads/sub", Mode: 0700}, {Path: "data/empty", Mode: 0710}}
	items, err = guidedManifest(material)
	if err != nil || len(items) != 6 {
		t.Fatal("empty branches lost", err, len(items))
	}
	for _, item := range items {
		if item.CreateDirectory != (item.Path == "uploads" || item.Path == "uploads/sub" || item.Path == "data/empty") {
			t.Fatalf("wrong creation authority for %s", item.Path)
		}
	}
	meta.WholeDirectories[1].Path = "data/note"
	if _, err := guidedManifest(material); err == nil {
		t.Fatal("file/dir collision allowed")
	}
}
