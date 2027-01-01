package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
)

func checkPublishedSourceOwnership(t *testing.T, db *gorm.DB, service *Service, taskID, primary, secondary uint) {
	t.Helper()
	ctx := context.Background()
	var point model.RecoveryPoint
	if err := db.Where("producing_task_id = ?", taskID).Order("created_at ASC").First(&point).Error; err != nil {
		t.Fatal(err)
	}
	service.admission = &publicationAdmission{mode: publication.AdmissionManaged, generation: 1}
	if _, err := service.keyring.Ensure(ctx, backupasset.KeyDomainEntryIdentity); err != nil {
		t.Fatal(err)
	}
	leases, err := backupasset.NewLeaseService(db, time.Now, backupasset.LeaseConfig{Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	indexer, err := catalog.NewIndexer(catalog.IndexerDependencies{DB: db, Factory: service, Lease: leases, IdentityKeys: service.keyring, Now: time.Now, Config: catalog.IndexerConfig{BatchSize: 100, BuildTimeout: time.Minute, MaxEntries: 100, HeartbeatInterval: time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	generation, err := indexer.Build(ctx, catalog.BuildRequest{RepositoryID: point.RepositoryID, RecoveryPointID: point.ID})
	if err != nil {
		t.Fatal(err)
	}
	owner := model.User{Username: "two-source-operator", Role: "operator", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY"}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	ownership, err := catalog.NewOwnership(db)
	if err != nil {
		t.Fatal(err)
	}
	check := func(allowed bool) {
		t.Helper()
		views, err := service.ReadComposedSources(ctx, point.ID, generation.ID, func(ctx context.Context) error {
			visible, err := ownership.AuthorizedPointIDs(ctx, catalog.AuthorizationScope{Role: owner.Role, UserID: owner.ID}, []string{point.ID})
			if err != nil {
				return err
			}
			if len(visible) != 1 {
				return backupasset.ErrForbidden
			}
			return nil
		})
		if allowed {
			if err != nil || len(views) != 2 || views[0].ID != "first" || views[1].ID != "second" {
				t.Fatalf("source inventory missing: %+v %v", views, err)
			}
		} else if !errors.Is(err, backupasset.ErrForbidden) || len(views) != 0 {
			t.Fatalf("unexpected source visibility: %v %v", views, err)
		}
	}
	if err := db.Create(&model.NodeOwner{NodeID: primary, UserID: owner.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := db.Create(&model.NodeOwner{NodeID: secondary, UserID: owner.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := db.Where("node_id = ? AND user_id = ?", secondary, owner.ID).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := db.Where("task_id = ? AND node_id = ?", taskID, secondary).Delete(&model.TaskBackupSourceNode{}).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
}
