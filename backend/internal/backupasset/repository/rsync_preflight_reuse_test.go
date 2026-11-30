package repository

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

func TestRsyncPreflightIndependentServicesPreservePublishedRoot(t *testing.T) {
	for _, activate := range []bool{false, true} {
		name := "ticket_survives_rejection"
		if activate {
			name = "activation_survives_rejection"
		}
		t.Run(name, func(t *testing.T) {
			db := newRepositoryTestDB(t)
			root := t.TempDir()
			source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
			for _, path := range []string{source, target} {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			task := seedTask(t, db, "rsync", target, "")
			if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Update("host", "").Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Updates(map[string]any{"rsync_source": source, "enabled": false}).Error; err != nil {
				t.Fatal(err)
			}
			a := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
			b := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
			a.keyring = backupasset.NewKeyring(db, nil)
			b.keyring = a.keyring
			b.admission = &rsyncVersioningTransitioner{}
			connected, err := a.Connect(context.Background(), ConnectRequest{TaskID: task.ID}, RequestContext{})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.First(&task, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			revision, err := managedRsyncTaskRevision(task)
			if err != nil {
				t.Fatal(err)
			}
			request := backupasset.RsyncVersioningPreflightRequest{TaskID: task.ID, ExpectedTaskRevision: revision, RequestedMode: backupasset.PublicationVersionedFullCopy}
			var ticket backupasset.RsyncVersioningPreflightResult
			a.beforePreflightCommit = func() {
				var err error
				ticket, err = b.CreateRsyncVersioningPreflight(context.Background(), request)
				if err != nil {
					t.Fatalf("second service preflight: %v", err)
				}
				if activate {
					_, err = b.ActivateRsyncVersioning(context.Background(), backupasset.RsyncVersioningActivationRequest{TaskID: task.ID, ExpectedTaskRevision: revision, PreflightID: ticket.PreflightID, MigrationChoice: backupasset.RsyncVersioningFirstNewPoint})
					if err != nil {
						t.Fatalf("second service activation: %v", err)
					}
				} else if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("enabled", true).Error; err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.CreateRsyncVersioningPreflight(context.Background(), request); !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("first service error=%v", err)
			}
			if !activate {
				if _, ok := b.preflights.get(ticket.PreflightID); !ok {
					t.Fatal("second service ticket lost")
				}
			}
			for _, path := range []string{"repository.json", "staging", "points"} {
				if _, err := os.Stat(filepath.Join(target+".xirang-rsync-v1", path)); err != nil {
					t.Fatalf("root %s: %v", path, err)
				}
			}
			var binding model.RepositoryAccessBinding
			if err := db.Where("repository_id = ? AND status = ?", connected.Repository.ID, bindingStatusActive).First(&binding).Error; err != nil {
				t.Fatal(err)
			}
			stored, err := decodeStoredBindingDocument(binding.EncryptedConfig)
			if err != nil {
				t.Fatal(err)
			}
			if activate && stored.ManagedRsyncV2 == nil {
				t.Fatal("activated binding lost")
			}
			if !activate && stored.V1 == nil {
				t.Fatal("legacy binding changed")
			}
		})
	}
}

func TestRsyncPreflightAdmissionReclaimsCanceledWaiters(t *testing.T) {
	service := &Service{}
	unlock, err := service.lockRsyncVersioningPreflightTask(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.lockRsyncVersioningPreflightTask(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter error=%v", err)
	}
	unlock()
	if len(service.rsyncPreflightLocks) != 0 {
		t.Fatalf("unreclaimed admission entries=%d", len(service.rsyncPreflightLocks))
	}
	for id := uint(1); id <= 100; id++ {
		unlock, err := service.lockRsyncVersioningPreflightTask(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		unlock()
	}
	if len(service.rsyncPreflightLocks) != 0 {
		t.Fatalf("unreclaimed task misses=%d", len(service.rsyncPreflightLocks))
	}
}

func TestRsyncPreflightRejectsEvidenceExpiredBeforeCommit(t *testing.T) {
	db := newRepositoryTestDB(t)
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	for _, path := range []string{source, target} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	task := seedTask(t, db, "rsync", target, "")
	if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Update("host", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Updates(map[string]any{"rsync_source": source, "enabled": false}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: task.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	revision, err := managedRsyncTaskRevision(task)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	service.now = clock
	service.preflights = newRsyncVersioningPreflightStore(clock)
	service.beforePreflightCommit = func() { now = now.Add(defaultRsyncVersioningPreflightTTL) }
	_, err = service.CreateRsyncVersioningPreflight(context.Background(), backupasset.RsyncVersioningPreflightRequest{TaskID: task.ID, ExpectedTaskRevision: revision, RequestedMode: backupasset.PublicationVersionedFullCopy})
	if !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("expired evidence error=%v", err)
	}
	if len(service.preflights.records) != 0 {
		t.Fatal("expired ticket stored")
	}
	if _, err := os.Stat(filepath.Join(target+".xirang-rsync-v1", "repository.json")); err != nil {
		t.Fatalf("authenticated root missing: %v", err)
	}
}
