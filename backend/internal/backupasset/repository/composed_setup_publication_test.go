package repository

import (
	"context"
	"errors"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

func TestComposedManagedPublicationPinsPointAndTaskKind(t *testing.T) {
	fixture := newRsyncPublicationFixture(t)
	fixture.binding.SourceKind = backupsource.ExecutorType
	payload, err := encodeManagedRsyncBindingDocumentV2(fixture.binding)
	if err != nil {
		t.Fatal(err)
	}
	var access model.RepositoryAccessBinding
	if err := fixture.db.Where("repository_id = ? AND status = ?", fixture.repository.ID, bindingStatusActive).First(&access).Error; err != nil {
		t.Fatal(err)
	}
	access.EncryptedConfig = payload
	if err := fixture.db.Save(&access).Error; err != nil {
		t.Fatal(err)
	}
	fixture.link.EncryptedLegacyLocator = ""
	if err := fixture.db.Save(&fixture.link).Error; err != nil {
		t.Fatal(err)
	}
	fixture.task.ExecutorType = backupsource.ExecutorType
	fixture.task.BackupSourcesJSON = `{"version":1,"sources":[{"id":"files","kind":"files","path":"/srv/data","output":"files"}]}`
	fixture.task.RsyncTarget = fixture.binding.ManagedRootLocator
	if err := fixture.db.Omit("Node").Save(&fixture.task).Error; err != nil {
		t.Fatal(err)
	}
	execution, err := fixture.service.Prepare(context.Background(), fixture.run())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = execution.Abandon(backupasset.ErrPublicationSessionAbandoned) }()
	attempt, err := execution.Attempt().RsyncTreeAttempt()
	if err != nil {
		t.Fatal(err)
	}
	var point model.RecoveryPoint
	if err := fixture.db.First(&point, "id = ?", attempt.RecoveryPointID).Error; err != nil {
		t.Fatal(err)
	}
	if !point.ComposedSource || point.Semantics != string(backupasset.PointXirangManifest) {
		t.Fatalf("missing composed point provenance: %+v", point)
	}
	if err := fixture.db.Model(&model.Task{}).Where("id = ?", fixture.task.ID).Updates(map[string]any{"executor_type": "rsync", "rsync_target": "/different"}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := loadExactManagedRsyncPublicationRuntime(context.Background(), fixture.db, fixture.task.ID); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("task kind drift accepted: %v", err)
	}
}
