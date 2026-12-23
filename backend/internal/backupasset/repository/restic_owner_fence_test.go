package repository

import (
	"context"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
)

func createSharedResticOwnerLink(t *testing.T, fixture *publicationFixture, owner model.Task) {
	t.Helper()
	link := model.TaskRepositoryLink{
		ID: strings.Repeat("4", 32), TaskID: &owner.ID, RepositoryID: fixture.repository.ID,
		TaskNameSnapshot: owner.Name, NodeIDSnapshot: owner.NodeID,
		PublicationMode: string(backupasset.PublicationNativeSnapshot),
		LinkedAt:        fixture.now, CreatedAt: fixture.now, UpdatedAt: fixture.now,
	}
	if err := fixture.db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
}

// The probe happens before the transaction. Losing an owner or changing the
// exact authority in that interval must not create a point from stale access.
func TestResticPreparePointRevalidatesSharedOwnerAfterProbe(t *testing.T) {
	for _, drift := range []string{"owner_removed", "owner_moved", "producer_changed", "binding_changed", "link_unlinked"} {
		t.Run(drift, func(t *testing.T) {
			fixture := newPublicationFixture(t, true, publication.AdmissionManaged)
			fixture.connectExactResticBinding(t)
			owner := seedTask(t, fixture.db, "restic", "sftp:owner@example.invalid:/repository", `{"repository_password":"owner-secret"}`)
			createSharedResticOwnerLink(t, fixture, owner)
			var binding model.RepositoryAccessBinding
			if err := fixture.db.Where("repository_id = ? AND status = ?", fixture.repository.ID, bindingStatusActive).First(&binding).Error; err != nil {
				t.Fatal(err)
			}
			document, err := decodeBindingDocument(binding.EncryptedConfig)
			if err != nil {
				t.Fatal(err)
			}
			document.TaskID, document.NodeID = owner.ID, owner.NodeID
			binding.EncryptedConfig, err = encodeBindingDocument(document)
			if err != nil {
				t.Fatal(err)
			}
			if err := fixture.db.Save(&binding).Error; err != nil {
				t.Fatal(err)
			}
			runtime, link, err := fixture.service.loadExactPublicationRuntime(context.Background(), fixture.task.ID, fixture.taskRun.ID, fixture.run().Audit)
			if err != nil {
				t.Fatal(err)
			}
			switch drift {
			case "owner_removed":
				err = fixture.db.Delete(&model.Task{}, owner.ID).Error
			case "owner_moved":
				err = fixture.db.Model(&model.Task{}).Where("id = ?", owner.ID).Update("node_id", fixture.task.NodeID).Error
			case "producer_changed":
				err = fixture.db.Model(&model.Task{}).Where("id = ?", fixture.task.ID).Update("rsync_target", "sftp:changed@example.invalid:/repository").Error
			case "binding_changed":
				document.Locator = "sftp:changed@example.invalid:/repository"
				binding.EncryptedConfig, err = encodeBindingDocument(document)
				if err == nil {
					err = fixture.db.Save(&binding).Error
				}
			case "link_unlinked":
				err = fixture.db.Model(&model.TaskRepositoryLink{}).Where("id = ?", link.ID).Update("unlinked_at", fixture.now).Error
			}
			if err != nil {
				t.Fatal(err)
			}
			leaseConfig, err := fixture.service.foundation.LeaseConfig()
			if err != nil {
				t.Fatal(err)
			}
			_, err = fixture.service.preparePoint(context.Background(), fixture.run(), runtime, link, provider.RepositoryObservation{
				RepositoryIdentity: *fixture.repository.RepositoryIdentity, AdapterRevision: document.AdapterRevision,
			}, leaseConfig, fixture.now)
			if err == nil {
				t.Fatal("publication accepted stale authority")
			}
			fixture.requirePublicationCounts(t, 0, 0)
		})
	}
}
