package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
	gormrepo "xirang/backend/internal/repository/gorm"

	"gorm.io/gorm"
)

type resticOwnerFenceContextKey struct{}

func TestResticSharedOwnerPublicationDeletionRacePostgres(t *testing.T) {
	for _, winner := range []string{"publication", "deletion"} {
		t.Run(winner, func(t *testing.T) {
			db := openProducerRetentionIntegrationDB(t, "postgres")
			fixture := newPublicationFixtureWithDB(t, db, true, publication.AdmissionManaged, time.Now().UTC())
			fixture.connectExactResticBinding(t)
			owner := seedTask(t, db, "restic", "sftp:owner@example.invalid:/repository", `{"repository_password":"owner-secret"}`)
			createSharedResticOwnerLink(t, fixture, owner)
			var binding model.RepositoryAccessBinding
			if err := db.Where("repository_id = ? AND status = ?", fixture.repository.ID, bindingStatusActive).First(&binding).Error; err != nil {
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
			if err := db.Save(&binding).Error; err != nil {
				t.Fatal(err)
			}
			runtime, link, err := fixture.service.loadExactPublicationRuntime(context.Background(), fixture.task.ID, fixture.taskRun.ID, fixture.run().Audit)
			if err != nil {
				t.Fatal(err)
			}
			config, err := fixture.service.foundation.LeaseConfig()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			locked, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			callback := "test:restic-owner-fence-" + winner
			if err := db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table != "tasks" || tx.Statement.Context.Value(resticOwnerFenceContextKey{}) != winner {
					return
				}
				once.Do(func() {
					close(locked)
					select {
					case <-release:
					case <-ctx.Done():
					}
				})
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Callback().Query().Remove(callback) })
			prepare := func(prepareCtx context.Context) error {
				_, err := fixture.service.preparePoint(prepareCtx, fixture.run(), runtime, link, provider.RepositoryObservation{
					RepositoryIdentity: *fixture.repository.RepositoryIdentity, AdapterRevision: document.AdapterRevision,
				}, config, fixture.now)
				return err
			}
			deleteNode := func(deleteCtx context.Context) error {
				return gormrepo.NewNodeRepository(db).DeleteWithAssociations(deleteCtx, owner.NodeID)
			}
			first := make(chan error, 1)
			if winner == "publication" {
				go func() { first <- prepare(context.WithValue(ctx, resticOwnerFenceContextKey{}, winner)) }()
			} else {
				go func() { first <- deleteNode(context.WithValue(ctx, resticOwnerFenceContextKey{}, winner)) }()
			}
			select {
			case <-locked:
			case err := <-first:
				t.Fatalf("%s returned before locking owner: %v", winner, err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			second := make(chan error, 1)
			if winner == "publication" {
				go func() { second <- deleteNode(ctx) }()
				select {
				case err := <-second:
					if err == nil {
						t.Error("deletion succeeded while publication held the owner Task")
					}
				case <-ctx.Done():
					t.Error("deletion waited for publication while holding the Node lock")
				}
				close(release)
				if err := <-first; err != nil {
					t.Fatalf("publication failed: %v", err)
				}
				if err := deleteNode(ctx); err == nil {
					t.Fatal("deletion succeeded after the shared point was prepared")
				}
			} else {
				go func() { second <- prepare(ctx) }()
				close(release)
				if err := <-first; err != nil {
					t.Fatalf("deletion failed: %v", err)
				}
				if err := <-second; err == nil {
					t.Fatal("publication used an owner deleted after its probe")
				}
			}
			var count int64
			if err := db.Model(&model.RecoveryPoint{}).Where("repository_id = ?", fixture.repository.ID).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			want := int64(0)
			if winner == "publication" {
				want = 1
			}
			if count != want {
				t.Fatalf("point count %d, want %d", count, want)
			}
		})
	}
}
