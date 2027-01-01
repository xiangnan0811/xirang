package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"
)

type guidedWholePointTestCatalog struct {
	point    catalog.RecoveryPointView
	pages    map[string]catalog.EntryPage
	err      error
	requests []catalog.EntryListRequest
	pointIDs []string
}

func (reader *guidedWholePointTestCatalog) GetRecoveryPoint(_ context.Context, pointID string, _ catalog.AuthorizationScope) (catalog.RecoveryPointView, error) {
	reader.pointIDs = append(reader.pointIDs, pointID)
	return reader.point, reader.err
}

func (reader *guidedWholePointTestCatalog) ListEntries(_ context.Context, pointID string, _ catalog.AuthorizationScope, request catalog.EntryListRequest) (catalog.EntryPage, error) {
	reader.pointIDs = append(reader.pointIDs, pointID)
	reader.requests = append(reader.requests, request)
	return reader.pages[request.Cursor], reader.err
}

func TestResolveGuidedWholePointEntryIDsUsesExactAuthorizedRootPages(t *testing.T) {
	repo, point, generation := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	first, second := strings.Repeat("1", 64), strings.Repeat("2", 64)
	reader := &guidedWholePointTestCatalog{
		point: catalog.RecoveryPointView{RecoveryPointDTO: backupasset.RecoveryPointDTO{ID: point, RepositoryID: repo}},
		pages: map[string]catalog.EntryPage{
			"":     {Items: []catalog.EntryDTO{{RecoveryPointID: point, EntryID: first}}, NextCursor: "next"},
			"next": {Items: []catalog.EntryDTO{{RecoveryPointID: point, EntryID: second}}},
		},
	}
	scope := catalog.AuthorizationScope{UserID: 7, Role: "operator"}
	ids, err := ResolveGuidedWholePointEntryIDs(context.Background(), reader, scope, repo, point, generation, 2)
	if err != nil || len(ids) != 2 || ids[0] != first || ids[1] != second {
		t.Fatalf("whole-point IDs=%v err=%v", ids, err)
	}
	for _, request := range reader.requests {
		if request.CatalogGenerationID != generation || request.ParentEntryID != "" {
			t.Fatalf("non-root or non-exact catalog request: %+v", request)
		}
	}
	for _, pointID := range reader.pointIDs {
		if pointID != point {
			t.Fatalf("read another point: %q", pointID)
		}
	}
	if _, err := ResolveGuidedWholePointEntryIDs(context.Background(), reader, scope, repo, point, generation, 1); !errors.Is(err, recovery.ErrExactSelectionLimit) {
		t.Fatalf("unbounded root selection error=%v", err)
	}
	reader.point.RepositoryID = strings.Repeat("f", 32)
	before := len(reader.requests)
	if _, err := ResolveGuidedWholePointEntryIDs(context.Background(), reader, scope, repo, point, generation, 2); !errors.Is(err, recovery.ErrRecoverySourceChanged) || len(reader.requests) != before {
		t.Fatalf("foreign repository was read: err=%v", err)
	}
	reader.point.RepositoryID = repo
	reader.err = backupasset.ErrNotFound
	if _, err := ResolveGuidedWholePointEntryIDs(context.Background(), reader, scope, repo, point, generation, 2); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("unauthorized point error=%v", err)
	}
	reader.err = nil
	reader.pages = map[string]catalog.EntryPage{"": {}}
	if ids, err := ResolveGuidedWholePointEntryIDs(context.Background(), reader, scope, repo, point, generation, 2); err != nil || len(ids) != 0 {
		t.Fatalf("empty point IDs=%v error=%v", ids, err)
	}
}

type guidedCatalogTestKeys struct{}

func (guidedCatalogTestKeys) Active(_ context.Context, domain backupasset.KeyDomain) (backupasset.DomainKeyMaterial, error) {
	return backupasset.DomainKeyMaterial{ID: strings.Repeat("f", 32), Domain: domain, Version: 1, State: backupasset.DomainKeyActive, Key: []byte(strings.Repeat("k", 32))}, nil
}

func (keys guidedCatalogTestKeys) ByVersion(ctx context.Context, domain backupasset.KeyDomain, version int) (backupasset.DomainKeyMaterial, error) {
	if version != 1 {
		return backupasset.DomainKeyMaterial{}, backupasset.ErrNotFound
	}
	return keys.Active(ctx, domain)
}

func TestResolveGuidedWholePointEntryIDsWithRealCatalog(t *testing.T) {
	fixture := newCatalogGCFixture(t)
	db, generationID := fixture.db, strings.Repeat("c", 32)
	fixture.seedGeneration(t, generationID, 1, catalog.GenerationComplete, true, fixture.now, 0)
	if err := db.Model(&model.CatalogGeneration{}).Where("id = ?", generationID).Updates(map[string]interface{}{
		"expected_digest": strings.Repeat("a", 64), "written_digest": strings.Repeat("a", 64),
		"expected_entry_count": 202, "written_entry_count": 202,
	}).Error; err != nil {
		t.Fatal(err)
	}
	rootID, childID := strings.Repeat("d", 64), strings.Repeat("e", 64)
	entries := []model.CatalogEntry{
		{GenerationID: generationID, RecoveryPointID: fixture.pointID, EntryID: rootID, NormalizedPath: "root", Name: "root", EntryType: string(backupasset.CatalogEntryDirectory), FingerprintStrength: string(catalog.FingerprintStrong), CreatedAt: fixture.now},
		{GenerationID: generationID, RecoveryPointID: fixture.pointID, EntryID: childID, ParentEntryID: &rootID, NormalizedPath: "root/child", Name: "child", EntryType: string(backupasset.CatalogEntryFile), FingerprintStrength: string(catalog.FingerprintStrong), CreatedAt: fixture.now},
	}
	for index := range 200 {
		name := fmt.Sprintf("root-%03d", index)
		entries = append(entries, model.CatalogEntry{
			GenerationID: generationID, RecoveryPointID: fixture.pointID,
			EntryID: fmt.Sprintf("%064x", index+1000), NormalizedPath: name, Name: name,
			EntryType: string(backupasset.CatalogEntryFile), FingerprintStrength: string(catalog.FingerprintStrong), CreatedAt: fixture.now,
		})
	}
	if err := db.CreateInBatches(entries, 50).Error; err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE IF NOT EXISTS tasks (id integer primary key, node_id integer, archived_at datetime)",
		"CREATE TABLE IF NOT EXISTS nodes (id integer primary key, archived boolean)",
		"CREATE TABLE IF NOT EXISTS node_owners (node_id integer, user_id integer)",
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AutoMigrate(&model.TaskBackupSourceNode{}, &model.TaskRunSourceNode{}); err != nil {
		t.Fatal(err)
	}
	ownership, err := catalog.NewOwnership(db)
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return fixture.now }
	reader, err := catalog.NewService(catalog.ServiceDependencies{
		DB: db, Ownership: ownership, Cursor: catalog.NewCursorCodec(guidedCatalogTestKeys{}, now, time.Minute),
		IdentityKeys: guidedCatalogTestKeys{}, Now: now, ReconcileInterval: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := catalog.AuthorizationScope{UserID: 1, Role: "admin"}
	ids, err := ResolveGuidedWholePointEntryIDs(context.Background(), reader, scope, fixture.repoID, fixture.pointID, generationID, 201)
	if err != nil || len(ids) != 201 {
		t.Fatalf("real catalog root IDs=%d err=%v", len(ids), err)
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		seen[id] = true
	}
	if !seen[rootID] || seen[childID] {
		t.Fatal("resolved children from outside the catalog root")
	}
	if _, err := ResolveGuidedWholePointEntryIDs(context.Background(), reader, scope, fixture.repoID, fixture.pointID, generationID, 200); !errors.Is(err, recovery.ErrExactSelectionLimit) {
		t.Fatalf("overflow error=%v", err)
	}
	if _, err := ResolveGuidedWholePointEntryIDs(context.Background(), reader, scope, fixture.repoID, fixture.pointID, strings.Repeat("6", 32), 201); !errors.Is(err, catalog.ErrCatalogSourceChanged) {
		t.Fatalf("stale generation error=%v", err)
	}
	if _, err := ResolveGuidedWholePointEntryIDs(context.Background(), reader, catalog.AuthorizationScope{UserID: 2, Role: "operator"}, fixture.repoID, fixture.pointID, generationID, 201); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("unowned point error=%v", err)
	}
}
