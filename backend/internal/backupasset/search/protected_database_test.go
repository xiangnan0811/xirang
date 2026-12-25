package search

import (
	"context"
	"errors"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/model"
)

func TestProtectedDatabaseIsExcludedFromSearchAndBackfill(t *testing.T) {
	indexer, harness := newIndexerTestHarness(t)
	if err := harness.db.AutoMigrate(&model.DatabaseBackupArtifact{}); err != nil {
		t.Fatal(err)
	}
	first, _ := harness.seedMutableCatalog(t, nil)
	second, _ := harness.seedMutableCatalog(t, nil)
	protected, ordinary := first, second
	if ordinary < protected {
		protected, ordinary = ordinary, protected
	}
	artifact := model.DatabaseBackupArtifact{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", TaskID: 11, RunID: 1, NodeID: 1, RepositoryID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", PointID: protected, CreatedAt: harness.now}
	if err := harness.db.Create(&artifact).Error; err != nil {
		t.Fatal(err)
	}
	candidates, err := indexer.ListCandidates(context.Background(), 1)
	if err != nil || len(candidates) != 1 || candidates[0].RecoveryPointID != ordinary {
		t.Fatalf("backfill candidates=%+v err=%v", candidates, err)
	}
	if _, err := indexer.Build(context.Background(), BuildRequest{RecoveryPointID: protected}); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("protected search build error=%v", err)
	}
	authorizer := &scopeTestAuthorizer{allowed: map[string]bool{ordinary: true, protected: true}}
	resolver, err := NewScopeResolver(harness.db, authorizer, ScopeResolverLimits{MaxCandidates: 1})
	if err != nil {
		t.Fatal(err)
	}
	actor := catalog.AuthorizationScope{Role: "admin", UserID: 1}
	selection, err := resolver.Resolve(context.Background(), actor, SearchScope{Mode: SearchScopeAllRetained})
	if err != nil || len(selection.Points) != 1 || selection.Points[0].ID != ordinary {
		t.Fatalf("search scope=%+v err=%v", selection, err)
	}
	if _, err := resolver.Resolve(context.Background(), actor, SearchScope{Mode: SearchScopeExactPoints, RecoveryPointIDs: []string{protected}}); !errors.Is(err, ErrScopeStale) {
		t.Fatalf("exact protected search error=%v", err)
	}
}
