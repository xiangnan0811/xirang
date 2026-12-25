package overlay

import (
	"context"
	"errors"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

func TestProtectedDatabaseCannotBecomeFavorite(t *testing.T) {
	service, harness := newOverlayTestHarness(t)
	if err := harness.db.AutoMigrate(&model.DatabaseBackupArtifact{}); err != nil {
		t.Fatal(err)
	}
	ref := backupasset.AssetRef{RecoveryPointID: strings.Repeat("9", 32), EntryID: strings.Repeat("9", 64)}
	artifact := model.DatabaseBackupArtifact{ID: strings.Repeat("a", 32), TaskID: 1, RunID: 1, NodeID: 1, RepositoryID: strings.Repeat("b", 32), PointID: ref.RecoveryPointID, CreatedAt: harness.clock.Now()}
	if err := harness.db.Create(&artifact).Error; err != nil {
		t.Fatal(err)
	}
	harness.assets[ref] = true
	_, err := service.AddFavorite(context.Background(), Actor{UserID: 801, Role: "admin"}, AddFavoriteRequest{Ref: ref, Label: "private", IdempotencyKey: "protected-favorite-01"})
	if !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("protected favorite error=%v", err)
	}
}
