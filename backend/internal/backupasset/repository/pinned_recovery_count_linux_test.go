//go:build linux

package repository

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"
)

type pinnedCountNamespace struct {
	authority recovery.RecoverySourceNamespaceAuthority
}

func (n pinnedCountNamespace) ObserveRecoverySourceNamespace(ctx context.Context, request RecoverySourceNamespaceRequest, source provider.RsyncRestoreSource) (provider.RsyncRestoreSource, error) {
	return n.authority.ObserveRecoverySourceNamespace(ctx, recovery.RecoverySourceNamespaceRequest{
		SourceRef: request.SourceRef, ProducingTaskID: request.ProducingTaskID,
		ComposedSource: request.ComposedSource, OfflineRsync: request.OfflineRsync,
		RepositoryBindingRevision: request.RepositoryBindingRevision, ProvenanceRevision: request.ProvenanceRevision,
	}, source)
}

type pinnedCountFixture struct {
	db        *gorm.DB
	service   *Service
	ref       provider.RsyncRestoreSourceRef
	entry     provider.RestoreEntry
	selection provider.RsyncComposedSelectionRequest
	sibling   string
}

// This fixture publishes a real two-file composed point and builds its real Catalog.
func newPinnedCountFixture(t *testing.T) pinnedCountFixture {
	t.Helper()
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	db, service, task, sourceDir := composedSetupFixture(t)
	prepareComposedPublicationTables(t, db)
	if err := db.AutoMigrate(&model.BackupAssetRecoveryPlan{}, &model.BackupAssetRecoveryPlanItem{}); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"selected.txt": "selected payload", "sibling.txt": "unselected payload"} {
		if err := os.WriteFile(filepath.Join(sourceDir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := service.ActivateComposedBackup(ctx, task.ID, composedRevision(task), RequestContext{}); err != nil {
		t.Fatal(err)
	}
	manager, publisher := composedPublicationManager(t, db, service, nil)
	if err := manager.Resume(task.ID); err != nil {
		t.Fatal(err)
	}
	runID, err := manager.TriggerManualBackup(ctx, task.ID, 1, "admin")
	if err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		var run model.TaskRun
		if err := db.First(&run, runID).Error; err != nil {
			t.Fatal(err)
		}
		if run.FinishedAt != nil {
			if run.Status != model.TaskRunStatusSuccess {
				t.Fatalf("publication: %s %s", run.Status, run.LastError)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var point model.RecoveryPoint
	if err := db.Where("producing_task_run_id = ?", runID).First(&point).Error; err != nil {
		t.Fatal(err)
	}
	if result, err := publisher.ProcessPoint(ctx, point.ID); err != nil || result.State != backupasset.RecoveryPointCommitted {
		t.Fatalf("commit: %v", err)
	}
	if err := db.First(&point, "id = ?", point.ID).Error; err != nil {
		t.Fatal(err)
	}
	service.admission = &publicationAdmission{mode: publication.AdmissionManaged, generation: 1}
	if _, err := service.keyring.Ensure(ctx, backupasset.KeyDomainEntryIdentity); err != nil {
		t.Fatal(err)
	}
	lease, err := backupasset.NewLeaseService(db, time.Now, backupasset.LeaseConfig{Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	indexer, err := catalog.NewIndexer(catalog.IndexerDependencies{DB: db, Factory: service, Lease: lease, IdentityKeys: service.keyring, Now: time.Now, Config: catalog.IndexerConfig{BatchSize: 100, BuildTimeout: time.Minute, MaxEntries: 100, HeartbeatInterval: time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	generation, err := indexer.Build(ctx, catalog.BuildRequest{RepositoryID: point.RepositoryID, RecoveryPointID: point.ID})
	if err != nil {
		t.Fatal(err)
	}
	var entry model.CatalogEntry
	if err := db.Where("generation_id = ? AND normalized_path = ?", generation.ID, "files/selected.txt").First(&entry).Error; err != nil {
		t.Fatal(err)
	}
	ref, requested := composedHistoryRestorePlan(t, db, point, generation, entry, 1)
	if err := db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", ref.PlanID).Update("endpoint", "/api/v1/recovery-plans/guided").Error; err != nil {
		t.Fatal(err)
	}
	authority, err := recovery.NewRecoverySourceNamespaceAuthority(db, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	service.recoverySourceNamespace = pinnedCountNamespace{authority}
	return pinnedCountFixture{db: db, service: service, ref: ref, entry: requested, sibling: filepath.Join(task.RsyncTarget, "points", point.ID, "tree", "files", "sibling.txt"), selection: provider.RsyncComposedSelectionRequest{
		RequesterID: 1, RepositoryID: ref.RepositoryID, RecoveryPointID: ref.RecoveryPointID, CatalogGenerationID: ref.CatalogGenerationID,
		SelectionDigest: ref.SelectionDigest, SourceRevisionDigest: ref.SourceRevisionDigest, ManifestDigest: ref.ManifestDigest, AssetRefs: []backupasset.AssetRef{requested.AssetRef},
	}}
}

type pinnedCountScope interface {
	WithPinnedRecoveryObservation(context.Context) context.Context
}

func pinnedCountScoped(t *testing.T, source provider.RsyncRestoreSource, ctx context.Context) context.Context {
	t.Helper()
	scope, ok := source.(pinnedCountScope)
	if !ok {
		t.Fatalf("%T does not expose scoped observation", source)
	}
	return scope.WithPinnedRecoveryObservation(ctx)
}

type pinnedCountWatch struct{ fd int }

func newPinnedCountWatch(t *testing.T, path string) *pinnedCountWatch {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS|unix.IN_CLOSE_NOWRITE); err != nil {
		_ = unix.Close(fd)
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	return &pinnedCountWatch{fd}
}

func (watch *pinnedCountWatch) check(t *testing.T, phase string, wantAccess int) {
	t.Helper()
	var opens, accesses, closes int
	buffer := make([]byte, 4096)
	for {
		n, err := unix.Read(watch.fd, buffer)
		if errors.Is(err, unix.EAGAIN) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			mask := binary.NativeEndian.Uint32(buffer[off+4:])
			if mask&unix.IN_Q_OVERFLOW != 0 {
				t.Fatal("inotify queue overflow")
			}
			if mask&unix.IN_OPEN != 0 {
				opens++
			}
			if mask&unix.IN_ACCESS != 0 {
				accesses++
			}
			if mask&unix.IN_CLOSE_NOWRITE != 0 {
				closes++
			}
			off += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(buffer[off+12:]))
		}
	}
	t.Logf("%s: unselected opens=%d accesses=%d closes=%d", phase, opens, accesses, closes)
	if opens != closes || accesses != wantAccess {
		t.Fatalf("%s: unselected opens/accesses/closes %d/%d/%d, want paired opens/closes and %d accesses", phase, opens, accesses, closes, wantAccess)
	}
}

func closePinnedCountSource(t *testing.T, source provider.RsyncRestoreSource) {
	t.Helper()
	if err := source.Close(); err != nil {
		t.Errorf("close recovery source: %v", err)
	}
}

func TestPinnedRecoveryObservationCounts(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run(map[int]string{1: "one_worker", 4: "four_workers"}[workers], func(t *testing.T) {
			f := newPinnedCountFixture(t)
			ctx := context.Background()
			watch := newPinnedCountWatch(t, f.sibling)
			source, err := f.service.ResolveRsyncRestoreSource(ctx, f.ref)
			if err != nil {
				t.Fatal(err)
			}
			defer closePinnedCountSource(t, source)
			scoped := pinnedCountScoped(t, source, ctx)
			request := provider.RecoverySourceAuthorityRequest{Provider: backupasset.ProviderRsync, RsyncRef: f.ref}
			if pinnedObservation(scoped) == nil {
				// Unsupported filesystems retain real content verification on every call.
				control := newPinnedCountWatch(t, f.sibling)
				for range workers {
					if err := source.Revalidate(scoped); err != nil {
						t.Fatal(err)
					}
				}
				control.check(t, "fallback full verification", workers)
				return
			}
			observed, _, err := f.service.ObserveRecoverySource(scoped, request)
			if err != nil {
				t.Fatal(err)
			}
			defer closePinnedCountSource(t, observed)
			watch.check(t, "observe", 1)
			observedScope := pinnedCountScoped(t, observed, ctx)
			shapes, err := f.service.ResolveRsyncComposedSelection(observedScope, f.selection)
			if err != nil || len(shapes) != 1 || shapes[0].RelativePath != "files/selected.txt" {
				t.Fatalf("selection: %v", err)
			}
			for range workers {
				worker, _, err := f.service.ObserveRecoverySource(scoped, request)
				if err != nil {
					t.Fatal(err)
				}
				composed, ok := worker.(provider.RsyncComposedRestoreSource)
				if !ok {
					t.Fatal("missing composed source")
				}
				entries, err := composed.MaterializeComposedEntries(scoped, []provider.RestoreEntry{f.entry})
				if err != nil || len(entries) != 1 {
					t.Fatalf("materialize: %v", err)
				}
				declared, err := worker.MaterializeDeclaredEntries(scoped, []provider.RestoreEntry{f.entry})
				if err != nil || len(declared) != 1 {
					t.Fatalf("declared: %v", err)
				}
				stream, err := worker.OpenDeclaredRegular(scoped, declared[0])
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(stream)
				if err != nil || string(body) != "selected payload" {
					t.Fatalf("selected read: %q %v", body, err)
				}
				if err := stream.Close(); err != nil {
					t.Fatal(err)
				}
				if err := worker.Revalidate(scoped); err != nil {
					t.Fatal(err)
				}
				if err := worker.Close(); err != nil {
					t.Fatal(err)
				}
			}
			watch.check(t, "workers", 0)
			for range workers {
				if err := source.Revalidate(ctx); err != nil {
					t.Fatal(err)
				}
			}
			watch.check(t, "unscoped full checks", workers)
			independent, _, err := f.service.ObserveRecoverySource(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			if err := independent.Close(); err != nil {
				t.Fatal(err)
			}
			watch.check(t, "independent observation", 1)
			execution := &rsyncExecutionSource{RsyncRestoreSource: source}
			if err := execution.FinalizeRecoverySource(scoped); err != nil {
				t.Fatal(err)
			}
			watch.check(t, "final full verification", 1)
			if err := observed.Revalidate(observedScope); err == nil {
				t.Fatal("borrow survived finalization")
			}
		})
	}
}

func TestPinnedRecoveryObservationRejectsDrift(t *testing.T) {
	f := newPinnedCountFixture(t)
	ctx := context.Background()
	source, err := f.service.ResolveRsyncRestoreSource(ctx, f.ref)
	if err != nil {
		t.Fatal(err)
	}
	scoped := pinnedCountScoped(t, source, ctx)
	request := provider.RecoverySourceAuthorityRequest{Provider: backupasset.ProviderRsync, RsyncRef: f.ref}
	observed, _, err := f.service.ObserveRecoverySource(scoped, request)
	if err != nil {
		t.Fatal(err)
	}
	defer closePinnedCountSource(t, observed)
	observedScope := pinnedCountScoped(t, observed, ctx)

	selected, err := f.service.ResolveRsyncComposedSelection(observedScope, f.selection)
	if err != nil || len(selected) != 1 || selected[0].AssetRef != f.entry.AssetRef {
		t.Fatalf("authorized selection rejected: %v", err)
	}
	bad := f.selection
	bad.SourceRevisionDigest = "0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := f.service.ResolveRsyncComposedSelection(observedScope, bad); err == nil {
		t.Fatal("cross-ref selection accepted")
	}
	if err := observed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := observed.Revalidate(observedScope); err == nil {
		t.Fatal("closed observation accepted")
	}
	if _, err := f.service.ResolveRsyncComposedSelection(observedScope, f.selection); err == nil {
		t.Fatal("closed observation scope accepted")
	}

	if err := source.Revalidate(ctx); err != nil {
		t.Fatalf("baseline full verification: %v", err)
	}
	original, err := os.ReadFile(f.sibling)
	if err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(f.sibling)
	if err != nil {
		t.Fatal(err)
	}
	original[0] ^= 1
	if err := os.WriteFile(f.sibling, original, stat.Mode()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f.sibling, stat.ModTime(), stat.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := source.Revalidate(scoped); err == nil {
		t.Fatal("unselected content drift accepted by scoped check")
	}
	if err := source.Revalidate(ctx); err == nil {
		t.Fatal("unselected content drift accepted at full verification")
	}
	original[0] ^= 1
	if err := os.WriteFile(f.sibling, original, stat.Mode()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f.sibling, stat.ModTime(), stat.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := source.Revalidate(scoped); pinnedObservation(scoped) != nil && err == nil {
		t.Fatal("drifted scope was resurrected")
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	source, err = f.service.ResolveRsyncRestoreSource(ctx, f.ref)
	if err != nil {
		t.Fatal(err)
	}
	scoped = pinnedCountScoped(t, source, ctx)
	marker := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(f.sibling))), "commit.json")
	markerBytes, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	corrupt := append([]byte(nil), markerBytes...)
	corrupt[0] ^= 1
	if err := os.WriteFile(marker, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Revalidate(scoped); err == nil {
		t.Fatal("changed commit marker accepted")
	}
	if err := os.WriteFile(marker, markerBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	source, err = f.service.ResolveRsyncRestoreSource(ctx, f.ref)
	if err != nil {
		t.Fatal(err)
	}
	scoped = pinnedCountScoped(t, source, ctx)
	if err := source.Revalidate(scoped); err != nil {
		t.Fatalf("fresh proof: %v", err)
	}
	if err := f.db.Model(&model.RepositoryAccessBinding{}).Where("repository_id = ?", f.ref.RepositoryID).Update("status", "revoked").Error; err != nil {
		t.Fatal(err)
	}
	if err := source.Revalidate(scoped); err == nil {
		t.Fatal("revoked binding accepted")
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
}
