package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/backupasset/search"
	"xirang/backend/internal/model"
)

func TestMultinodeVisibilitySearchPreviewAndSourceAdmission(t *testing.T) {
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	db := openRuntimeTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Task{}, &model.TaskRun{}, &model.TaskRepositoryLink{},
		&model.TaskBackupSourceNode{}, &model.TaskRunSourceNode{}, &model.BackupRepository{}, &model.RecoveryPoint{}, &model.CatalogGeneration{}, &model.CatalogEntry{},
		&model.BackupAssetSearchGeneration{}, &model.BackupAssetSearchDocument{}, &model.BackupAssetSearchPosting{}, &model.BackupAssetSearchDocumentField{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{ID: 101, Username: "multinode-operator", PasswordHash: "FAKE_PASSWORD_HASH", Role: "operator"}
	a := model.Node{ID: 201, Name: "A", Host: "a.invalid", Port: 22, Username: "a", AuthType: "key", Status: "online", BackupDir: "a"}
	b := model.Node{ID: 202, Name: "B", Host: "b.invalid", Port: 22, Username: "b", AuthType: "key", Status: "online", BackupDir: "b"}
	c := model.Node{ID: 203, Name: "C", Host: "c.invalid", Port: 22, Username: "c", AuthType: "key", Status: "online", BackupDir: "c"}
	task := model.Task{ID: 301, Name: "multinode", NodeID: a.ID, ExecutorType: "restic", Status: "idle", Enabled: true}
	run := model.TaskRun{ID: 401, TaskID: task.ID, TriggerType: "manual", Status: "success"}
	repoID, pointID, linkID, genID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32), strings.Repeat("d", 32)
	entryID, fingerprint := strings.Repeat("e", 64), strings.Repeat("f", 64)
	lineage, err := backupasset.EncodePublicationLineage(backupasset.PublicationLineageV1{Version: 1, TaskRepositoryLinkID: linkID, TaskID: task.ID, TaskRunID: run.ID, Trigger: "manual", PublicationMode: string(backupasset.PublicationNativeSnapshot), PointCodecVersion: 1, TagCodecVersion: 1, StartedAt: now.Add(-2 * time.Minute), PreparedAt: now.Add(-time.Minute), PointDeadlineAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	repo := model.BackupRepository{ID: repoID, ProviderKind: string(backupasset.ProviderRestic), DisplayName: "multinode", VersionMode: string(backupasset.VersionNativeSnapshot), Status: string(backupasset.RepositoryOnline), CapabilityRevision: 1, CapabilitiesJSON: `{"list":true,"open_sequential":true}`, ImmutabilityLevel: string(backupasset.ImmutabilityBackendVersioned)}
	link := model.TaskRepositoryLink{ID: linkID, TaskID: &task.ID, RepositoryID: repoID, TaskNameSnapshot: task.Name, NodeIDSnapshot: a.ID, NodeNameSnapshot: a.Name, PublicationMode: string(backupasset.PublicationNativeSnapshot), LinkedAt: now}
	point := model.RecoveryPoint{ID: pointID, RepositoryID: repoID, ProducingTaskID: &task.ID, ProducingTaskRunID: &run.ID, ProducingNodeIDSnapshot: a.ID, ProducingNodeNameSnapshot: a.Name, ProducingTaskNameSnapshot: task.Name, LineageJSON: lineage, Semantics: string(backupasset.PointNativeSnapshot), State: string(backupasset.RecoveryPointCommitted), SourceFingerprint: fingerprint, CapabilityRevision: 1, CapabilitiesJSON: `{}`, ConsistencyJSON: `{}`, FidelityJSON: `{}`, PhysicalAvailability: string(backupasset.PhysicalOnline), HoldState: string(backupasset.HoldNone), ImmutabilityLevel: string(backupasset.ImmutabilityBackendVersioned), ComposedSource: true, CreatedAt: now, UpdatedAt: now}
	generation := model.CatalogGeneration{ID: genID, RecoveryPointID: pointID, Generation: 1, State: string(catalog.GenerationComplete), IsActive: true, SourceFingerprint: fingerprint, ExpectedEntryCount: 1, WrittenEntryCount: 1, StartedAt: now, FinishedAt: &now, CreatedAt: now, UpdatedAt: now}
	entry := model.CatalogEntry{GenerationID: genID, RecoveryPointID: pointID, EntryID: entryID, NormalizedPath: "private.txt", Name: "private.txt", EntryType: "file", Size: 4, MimeType: "text/plain", Fingerprint: strings.Repeat("1", 64), FingerprintStrength: string(catalog.FingerprintStrong), SecurityState: "sealed", CreatedAt: now}
	searchID := strings.Repeat("9", 32)
	sg := model.BackupAssetSearchGeneration{ID: searchID, RecoveryPointID: pointID, CatalogGenerationID: genID, Generation: 1, State: string(search.SearchGenerationComplete), IsActive: true, SourceFingerprint: fingerprint, NormalizerVersion: search.NormalizerVersion, SearchKeyVersion: 1, ProjectionRevision: 1, LeaseID: strings.Repeat("1", 32), BuildAttemptID: strings.Repeat("2", 32), FenceTokenHash: strings.Repeat("3", 64), ExpectedDocumentCount: 1, WrittenDocumentCount: 1, StartedAt: now, FinishedAt: &now, CreatedAt: now, UpdatedAt: now}
	doc := model.BackupAssetSearchDocument{SearchGenerationID: searchID, DocumentID: entryID, RecoveryPointID: pointID, CatalogGenerationID: genID, EntryID: entryID, Sensitivity: string(search.SensitivityNonSecret), ClassificationRevision: 1, MetadataRevision: 1, EntryType: "file", LineageToken: strings.Repeat("7", 64), PathGroupToken: strings.Repeat("8", 64), PathSortKey: "private.txt", NameSortKey: "private.txt", CreatedAt: now, UpdatedAt: now}
	for _, row := range []any{&user, &a, &b, &c, &task, &run, &repo, &link, &point, &generation, &entry, &sg, &doc, &model.NodeOwner{NodeID: a.ID, UserID: user.ID}, &model.TaskBackupSourceNode{TaskID: task.ID, NodeID: b.ID}, &model.TaskRunSourceNode{RunID: run.ID, NodeID: a.ID}, &model.TaskRunSourceNode{RunID: run.ID, NodeID: b.ID}} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	ownership, err := catalog.NewOwnership(db)
	if err != nil {
		t.Fatal(err)
	}
	authorizer, err := newRuntimeContentAuthorizer(db, ownership)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := search.NewScopeResolver(db, ownership, search.ScopeResolverLimits{MaxCandidates: 100})
	if err != nil {
		t.Fatal(err)
	}
	keys := guidedCatalogTestKeys{}
	searchService, err := search.NewService(search.ServiceDependencies{DB: db, Scope: scope, Keys: keys, Cursor: search.NewCursorCodec(keys, func() time.Time { return now }, time.Minute), Now: func() time.Time { return now }, Limits: search.DefaultServiceLimits(), FeatureEnabled: func() (bool, error) { return true, nil }})
	if err != nil {
		t.Fatal(err)
	}
	catalogService, err := catalog.NewService(catalog.ServiceDependencies{DB: db, Ownership: ownership, Cursor: catalog.NewCursorCodec(keys, func() time.Time { return now }, time.Minute), IdentityKeys: keys, Now: func() time.Time { return now }, ReconcileInterval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	validator, err := newRuntimeContentSessionValidator(db, &runtimeSessionRevocationsFake{}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{catalogService: catalogService, repository: &repository.Service{}, contentSession: validator}
	ctx := context.Background()
	actor := content.DeliveryActor{UserID: user.ID, Role: "operator"}
	session := content.DeliverySession{JTI: strings.Repeat("4", 32), UserID: user.ID, Role: "operator", ExpiresAt: now.Add(time.Hour)}
	ref := backupasset.AssetRef{RecoveryPointID: pointID, EntryID: entryID}
	req := search.SearchRequest{SchemaVersion: search.QuerySchemaVersion, Root: search.QueryNode{Op: search.QueryOpType, Values: []string{"file"}}, Scope: search.SearchScope{Mode: search.SearchScopeAllRetained}, Sort: search.SearchSortRelevance, Limit: 10}
	var issued content.AuthorizedAsset
	check := func(stage string, visible bool) {
		t.Helper()
		response, err := searchService.Search(ctx, search.SearchActor{Authorization: catalog.AuthorizationScope{UserID: user.ID, Role: "operator"}}, req)
		if err != nil {
			t.Fatalf("%s search: %v", stage, err)
		}
		found := false
		for _, hit := range response.Items {
			if hit.Ref == ref {
				found = true
			}
		}
		if found != visible {
			t.Fatalf("%s search=%+v", stage, response)
		}
		asset, err := authorizer.Authorize(ctx, actor, ref, content.DeliveryPreview)
		if visible {
			if err != nil || asset.Ref != ref {
				t.Fatalf("%s preview=%+v err=%v", stage, asset, err)
			}
			issued = asset
		} else if !errors.Is(err, backupasset.ErrNotFound) {
			t.Fatalf("%s preview err=%v", stage, err)
		}
		if issued.Ref == ref {
			err := authorizer.Reauthorize(ctx, actor, issued, content.DeliveryPreview)
			if visible && err != nil || !visible && !errors.Is(err, backupasset.ErrNotFound) {
				t.Fatalf("%s preview reauthorization=%v", stage, err)
			}
		}
		_, err = runtime.ComposedSources(ctx, actor, session, pointID, genID)
		if visible && !errors.Is(err, backupasset.ErrInvalidState) {
			t.Fatalf("%s source admission err=%v", stage, err)
		}
		if !visible && !errors.Is(err, backupasset.ErrNotFound) {
			t.Fatalf("%s source admission err=%v", stage, err)
		}
	}
	own := func(id uint) {
		t.Helper()
		if err := db.Create(&model.NodeOwner{NodeID: id, UserID: user.ID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	revoke := func(id uint) {
		t.Helper()
		if err := db.Where("node_id = ? AND user_id = ?", id, user.ID).Delete(&model.NodeOwner{}).Error; err != nil {
			t.Fatal(err)
		}
	}
	check("A only", false)
	own(b.ID)
	check("A and B", true)
	revoke(b.ID)
	check("B revoked", false)
	own(b.ID)
	if err := db.Where("task_id = ? AND node_id = ?", task.ID, b.ID).Delete(&model.TaskBackupSourceNode{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskBackupSourceNode{TaskID: task.ID, NodeID: c.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check("source edited to C", false)
	own(c.ID)
	check("A B and C", true)
	revoke(b.ID)
	check("old run still requires B", false)
	own(b.ID)
	check("historical source restored", true)
}
