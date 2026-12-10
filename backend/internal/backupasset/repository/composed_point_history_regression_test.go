package repository

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/task"

	"gorm.io/gorm"
)

// This exercises the actual publication, Catalog and reader paths. The two
// points are produced before archive, then read after their source disappears.
func TestComposedPointHistoryAfterArchive(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	db, service, configured, sourceDir := composedSetupFixture(t)
	prepareComposedPublicationTables(t, db)
	if err := db.AutoMigrate(&model.BackupAssetRecoveryPlan{}, &model.BackupAssetRecoveryPlanItem{}, &model.BackupAssetDeliveryGrant{}, &model.BackupAssetDeliveryRequest{}, &model.BackupAssetDeliveryUsage{}); err != nil {
		t.Fatal(err)
	}
	_, sqliteErr := exec.LookPath("sqlite3")
	withExtraSources := sqliteErr == nil
	sqliteSource := filepath.Join(sourceDir, "db.sqlite")
	sourceConfig := func(output string) string {
		sources := []backupsource.Source{{ID: "files", Kind: backupsource.KindFiles, Path: sourceDir, Output: "files"}}
		if withExtraSources {
			sources = append(sources, backupsource.Source{ID: "database", Kind: backupsource.KindSQLite, Path: sqliteSource, Output: output})
		}
		encoded, err := backupsource.Encode(backupsource.Config{Version: 1, Sources: sources})
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	if withExtraSources {
		if output, err := exec.Command("sqlite3", sqliteSource, "CREATE TABLE example (id INTEGER);").CombinedOutput(); err != nil {
			t.Fatalf("create SQLite source: %s %v", output, err)
		}
		if err := db.Model(&configured).Update("backup_sources_json", sourceConfig("files/db.sqlite")).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Preload("Node").First(&configured, configured.ID).Error; err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := service.ActivateComposedBackup(ctx, configured.ID, composedRevision(configured), RequestContext{}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(sourceDir, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("payload.txt", filepath.Join(sourceDir, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "sibling.bin"), []byte(strings.Repeat("unrelated content\n", 65536)), 0600); err != nil {
		t.Fatal(err)
	}
	manager, publisher := composedPublicationManager(t, db, service, nil)
	if err := manager.Resume(configured.ID); err != nil {
		t.Fatal(err)
	}
	publish := func(value string) model.RecoveryPoint {
		t.Helper()
		if err := os.WriteFile(filepath.Join(sourceDir, "payload.txt"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		runID, err := manager.TriggerManualBackup(ctx, configured.ID, 1, "admin")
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
					t.Fatalf("publication failed: %s %s", run.Status, run.LastError)
				}
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-ticker.C:
			}
		}
		// Join the worker before point processing and subsequent Catalog writes.
		if err := manager.Shutdown(ctx); err != nil {
			t.Fatalf("drain backup run %d: %v", runID, err)
		}
		var point model.RecoveryPoint
		if err := db.Where("producing_task_run_id = ?", runID).First(&point).Error; err != nil {
			t.Fatal(err)
		}
		if result, err := publisher.ProcessPoint(ctx, point.ID); err != nil || result.State != backupasset.RecoveryPointCommitted {
			t.Fatalf("commit composed point: %+v %v", result, err)
		}
		if err := db.First(&point, "id = ?", point.ID).Error; err != nil {
			t.Fatal(err)
		}
		if !secure.IsEncrypted(point.EncryptedSourceNamespace) {
			t.Fatal("composed point lacks encrypted capture-time namespace evidence")
		}
		plaintext, err := secure.DecryptString(point.EncryptedSourceNamespace)
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := backupsource.DecodeNamespaceEnvelope(plaintext)
		wantOperands := 1
		if withExtraSources {
			wantOperands = 5
		}
		if err != nil || envelope.RepositoryID != point.RepositoryID || envelope.RecoveryPointID != point.ID ||
			envelope.TaskID != configured.ID || envelope.TaskRunID != runID || len(envelope.Evidence.Operands) != wantOperands ||
			envelope.Evidence.Operands[0].Path != sourceDir {
			t.Fatalf("capture-time namespace binding invalid: %v", err)
		}
		return point
	}
	old := publish("older payload")
	if withExtraSources {
		renamed := filepath.Join(sourceDir, "db2.sqlite")
		if err := os.Rename(sqliteSource, renamed); err != nil {
			t.Fatal(err)
		}
		sqliteSource = renamed
		if err := db.Model(&model.Task{}).Where("id = ?", configured.ID).Update("backup_sources_json", sourceConfig("files/db2.sqlite")).Error; err != nil {
			t.Fatal(err)
		}
	}
	manager, publisher = composedPublicationManager(t, db, service, nil)
	newer := publish("newer payload")
	if old.ID == newer.ID {
		t.Fatal("two runs shared a point")
	}
	owner := model.User{Username: "composed-history-owner", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY", Role: "operator"}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: configured.NodeID, UserID: owner.ID}).Error; err != nil {
		t.Fatal(err)
	}
	ownership, err := catalog.NewOwnership(db)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := ownership.AuthorizedPointIDs(ctx, catalog.AuthorizationScope{Role: "operator", UserID: owner.ID}, []string{old.ID, newer.ID})
	if err != nil || len(ids) != 2 {
		t.Fatalf("active owner access: %v %v", ids, err)
	}
	if err := db.Where("node_id = ? AND user_id = ?", configured.NodeID, owner.ID).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	ids, err = ownership.AuthorizedPointIDs(ctx, catalog.AuthorizationScope{Role: "operator", UserID: owner.ID}, []string{old.ID})
	if err != nil || len(ids) != 0 {
		t.Fatalf("revoked owner retained access: %v %v", ids, err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: configured.NodeID, UserID: owner.ID}).Error; err != nil {
		t.Fatal(err)
	}
	archive := task.NewArchiveService(task.ArchiveDependencies{DB: db})
	if _, err := archive.Archive(ctx, configured.ID); err != nil {
		t.Fatal(err)
	}
	var link model.TaskRepositoryLink
	if err := db.Where("repository_id = ?", old.RepositoryID).First(&link).Error; err != nil || link.TaskID != nil || link.UnlinkedAt == nil {
		t.Fatalf("archive did not retain unlinked history: %+v %v", link, err)
	}
	ids, err = ownership.AuthorizedPointIDs(ctx, catalog.AuthorizationScope{Role: "operator", UserID: owner.ID}, []string{old.ID, newer.ID})
	if err != nil || len(ids) != 0 {
		t.Fatalf("archive retained operator access: %v %v", ids, err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", configured.ID).Updates(map[string]any{"backup_sources_json": "{}", "rsync_target": "/changed-source-configuration"}).Error; err != nil {
		t.Fatal(err)
	}
	replacement := seedTask(t, db, "rsync", filepath.Join(t.TempDir(), "other-target"), "")
	if err := db.Model(&model.Task{}).Where("id = ?", configured.ID).Update("node_id", replacement.NodeID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Node{}).Where("id = ?", configured.NodeID).Update("host", "disconnected.invalid").Error; err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(sourceDir); err != nil {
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
	indexer, err := catalog.NewIndexer(catalog.IndexerDependencies{
		DB: db, Factory: service, Lease: lease, IdentityKeys: service.keyring, Now: time.Now,
		Config: catalog.IndexerConfig{BatchSize: 100, BuildTimeout: time.Minute, MaxEntries: 100, HeartbeatInterval: time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	publicCatalog, err := catalog.NewService(catalog.ServiceDependencies{DB: db, Ownership: ownership, Cursor: catalog.NewCursorCodec(service.keyring, time.Now, time.Minute), IdentityKeys: service.keyring, Now: time.Now, ReconcileInterval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	var oldRef provider.RsyncRestoreSourceRef
	var oldAuthority recoveryRsyncAuthoritySnapshot
	for _, item := range []struct {
		point      model.RecoveryPoint
		want       string
		wantSingle string
	}{{old, "older payload", "files/db.sqlite"}, {newer, "newer payload", "files/db2.sqlite"}} {
		generation, err := indexer.Build(ctx, catalog.BuildRequest{RepositoryID: item.point.RepositoryID, RecoveryPointID: item.point.ID})
		if err != nil {
			t.Fatalf("index historical point: %v", err)
		}
		view, err := publicCatalog.GetRecoveryPoint(ctx, item.point.ID, catalog.AuthorizationScope{Role: "admin", UserID: owner.ID})
		if err != nil || !view.ComposedSource || view.Catalog.Generation == nil || view.Catalog.Generation.ID != generation.ID {
			t.Fatalf("admin historical point: %+v %v", view, err)
		}
		if _, err := publicCatalog.GetRecoveryPoint(ctx, item.point.ID, catalog.AuthorizationScope{Role: "operator", UserID: owner.ID}); err == nil {
			t.Fatal("archived point remained operator visible")
		}
		checks := 0
		sources, err := service.ReadComposedSources(ctx, item.point.ID, generation.ID, func(context.Context) error { checks++; return nil })
		wantSources := 1
		if withExtraSources {
			wantSources = 2
		}
		if err != nil || checks != 1 || len(sources) != wantSources || sources[0].ID != "files" || sources[0].Kind != "files" || sources[0].Output != "files" || sources[0].OutputType != backupasset.CatalogEntryDirectory || sources[0].ParentRef != nil || !sources[0].Verified || sources[0].OutputRef.RecoveryPointID != item.point.ID {
			t.Fatalf("historical sources: %+v checks=%d err=%v", sources, checks, err)
		}
		if withExtraSources {
			if sources[1].ID != "database" || sources[1].Kind != "sqlite" || sources[1].Output != item.wantSingle || sources[1].OutputType != backupasset.CatalogEntryFile || sources[1].ParentRef == nil || *sources[1].ParentRef != sources[0].OutputRef {
				t.Fatalf("historical nested SQLite source: %+v", sources[1])
			}
		}
		pointRoot := filepath.Join(configured.RsyncTarget, "points", item.point.ID)
		manifestPath := filepath.Join(pointRoot, "manifest.jsonl")
		manifestBytes, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		corrupt := append([]byte(nil), manifestBytes...)
		corrupt[0] ^= 1
		if err := os.WriteFile(manifestPath, corrupt, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ReadComposedSources(ctx, item.point.ID, generation.ID, func(context.Context) error { return nil }); err == nil {
			t.Fatal("accepted substituted manifest")
		}
		if err := os.WriteFile(manifestPath, manifestBytes, 0600); err != nil {
			t.Fatal(err)
		}
		inventoryPath := filepath.Join(pointRoot, "tree", backupsource.InventoryPath)
		inventoryStat, err := os.Stat(inventoryPath)
		if err != nil {
			t.Fatal(err)
		}
		inventoryBytes, err := os.ReadFile(inventoryPath)
		if err != nil {
			t.Fatal(err)
		}
		corruptInventory := append([]byte(nil), inventoryBytes...)
		corruptInventory[0] ^= 1
		if err := os.WriteFile(inventoryPath, corruptInventory, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ReadComposedSources(ctx, item.point.ID, generation.ID, func(context.Context) error { return nil }); err == nil {
			t.Fatal("accepted substituted inventory")
		}
		if err := os.WriteFile(inventoryPath, inventoryBytes, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(inventoryPath, inventoryStat.ModTime(), inventoryStat.ModTime()); err != nil {
			t.Fatal(err)
		}
		payloadPath := filepath.Join(pointRoot, "tree", "files", "payload.txt")
		stat, err := os.Stat(payloadPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(payloadPath, []byte(strings.Repeat("x", len(item.want))), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ReadComposedSources(ctx, item.point.ID, generation.ID, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("metadata browsing read payload content: %v", err)
		}
		if err := os.WriteFile(payloadPath, []byte(item.want), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(payloadPath, stat.ModTime(), stat.ModTime()); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ReadComposedSources(ctx, item.point.ID, strings.Repeat("f", 32), func(context.Context) error { t.Fatal("admitted stale generation"); return nil }); err == nil {
			t.Fatal("accepted stale generation")
		}
		if _, err := service.ReadComposedSources(ctx, item.point.ID, generation.ID, func(context.Context) error { return backupasset.ErrForbidden }); err == nil {
			t.Fatal("accepted revoked authorization")
		}
		if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", generation.ID, sources[0].OutputRef.EntryID).Update("name", "wrong").Error; err != nil {
			t.Fatal(err)
		}
		if _, err := service.ReadComposedSources(ctx, item.point.ID, generation.ID, func(context.Context) error { return nil }); err == nil {
			t.Fatal("accepted mismatched Catalog output")
		}
		if err := db.Model(&model.CatalogEntry{}).Where("generation_id = ? AND entry_id = ?", generation.ID, sources[0].OutputRef.EntryID).Update("name", "files").Error; err != nil {
			t.Fatal(err)
		}
		var entry model.CatalogEntry
		if err := db.Where("generation_id = ? AND normalized_path = ?", generation.ID, "files/payload.txt").First(&entry).Error; err != nil {
			t.Fatal(err)
		}
		checkComposedContentDelivery(t, ctx, db, service, lease, item.point, generation, entry, owner.ID, item.want, pointRoot)
		var directory, linkEntry model.CatalogEntry
		if err := db.Where("generation_id = ? AND normalized_path = ?", generation.ID, "files/empty").First(&directory).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Where("generation_id = ? AND normalized_path = ?", generation.ID, "files/alias").First(&linkEntry).Error; err != nil {
			t.Fatal(err)
		}
		refs := []backupasset.AssetRef{{RecoveryPointID: item.point.ID, EntryID: directory.EntryID}, {RecoveryPointID: item.point.ID, EntryID: linkEntry.EntryID}, {RecoveryPointID: item.point.ID, EntryID: entry.EntryID}}
		selection := provider.RsyncComposedSelectionRequest{
			RequesterID: owner.ID, RepositoryID: item.point.RepositoryID, RecoveryPointID: item.point.ID, CatalogGenerationID: generation.ID,
			SelectionDigest: strings.Repeat("c", 64), SourceRevisionDigest: strings.Repeat("7", 64), ManifestDigest: item.point.ManifestDigest, AssetRefs: refs,
		}
		shapes, err := service.ResolveRsyncComposedSelection(ctx, selection)
		if err != nil || len(shapes) != 3 || shapes[0].Type != backupasset.CatalogEntryDirectory || shapes[0].SourceRoot != "files" || shapes[0].Size != 0 ||
			shapes[1].Type != backupasset.CatalogEntrySymlink || shapes[1].LinkTarget != "payload.txt" || shapes[1].SourceRoot != "files" || shapes[1].Size != 0 ||
			shapes[2].Type != backupasset.CatalogEntryFile || shapes[2].ContentDigest != entry.Fingerprint || shapes[2].Size != entry.Size {
			t.Fatalf("historical typed selection: %+v %v", shapes, err)
		}
		siblingPath := filepath.Join(pointRoot, "tree", "files", "sibling.bin")
		sibling, err := os.ReadFile(siblingPath)
		if err != nil {
			t.Fatal(err)
		}
		siblingStat, err := os.Stat(siblingPath)
		if err != nil {
			t.Fatal(err)
		}
		sibling[0] ^= 1
		if err := os.WriteFile(siblingPath, sibling, siblingStat.Mode()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(siblingPath, siblingStat.ModTime(), siblingStat.ModTime()); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ResolveRsyncComposedSelection(ctx, selection); !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("accepted same-size unselected content mutation: %v", err)
		}
		sibling[0] ^= 1
		if err := os.WriteFile(siblingPath, sibling, siblingStat.Mode()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(siblingPath, siblingStat.ModTime(), siblingStat.ModTime()); err != nil {
			t.Fatal(err)
		}
		badSelection := provider.RsyncComposedSelectionRequest{
			RequesterID: owner.ID, RepositoryID: item.point.RepositoryID, RecoveryPointID: item.point.ID, CatalogGenerationID: generation.ID,
			SelectionDigest: strings.Repeat("c", 64), SourceRevisionDigest: strings.Repeat("7", 64), ManifestDigest: item.point.ManifestDigest,
			AssetRefs: []backupasset.AssetRef{refs[0], refs[0]},
		}
		if _, err := service.ResolveRsyncComposedSelection(ctx, badSelection); err == nil {
			t.Fatal("accepted duplicate selected assets")
		}
		dirRef, dirRequested := composedHistoryRestorePlan(t, db, item.point, generation, directory, owner.ID)
		dirSource, err := service.ResolveRsyncRestoreSource(ctx, dirRef)
		if err != nil {
			t.Fatalf("resolve structural-only restore: %v", err)
		}
		typed, ok := dirSource.(provider.RsyncComposedRestoreSource)
		if !ok {
			t.Fatal("missing composed restore source")
		}
		dirs, err := typed.MaterializeComposedEntries(ctx, []provider.RestoreEntry{dirRequested})
		if err != nil || len(dirs) != 1 || dirs[0].RelativePath != "files/empty" || dirs[0].Type != backupasset.CatalogEntryDirectory || dirs[0].Size != 0 {
			t.Fatalf("materialize structural-only restore: %+v %v", dirs, err)
		}
		if err := dirSource.Close(); err != nil {
			t.Fatal(err)
		}
		linkRef, linkRequested := composedHistoryRestorePlan(t, db, item.point, generation, linkEntry, owner.ID)
		for _, structural := range []struct {
			ref   provider.RsyncRestoreSourceRef
			entry provider.RestoreEntry
		}{{dirRef, dirRequested}, {linkRef, linkRequested}} {
			request := validRepositoryRsyncRestoreRequest(t)
			request.Rsync = &provider.RsyncRestoreRequest{ManifestDigest: structural.ref.ManifestDigest, SourceRef: structural.ref}
			request.Entries = []provider.RestoreEntry{structural.entry}
			runner := &recordingRepositoryRsyncRestoreRunner{}
			port := NewRsyncRestorePort(service, &recordingRepositoryRsyncTargetWriter{}, runner)
			now := time.Now().UTC()
			permits := newRepositoryRsyncTestPermits(t, request.Target, now, now.Add(time.Minute))
			for _, phase := range repositoryRsyncTestPhases() {
				if _, err := phase.invoke(port, request, permits); err != nil || phase.callCount(runner) != 1 {
					t.Fatalf("%s typed restore phase %s: %v", structural.entry.Type, phase.name, err)
				}
			}
			intents := []provider.RsyncRestoreIntent{runner.preflights[0].RsyncRestoreIntent, runner.executes[0].RsyncRestoreIntent,
				runner.verifies[0].RsyncRestoreIntent, runner.reconciles[0].RsyncRestoreIntent}
			for _, intent := range intents {
				if len(intent.Entries) != 1 || intent.Entries[0] != structural.entry || intent.Source == nil {
					t.Fatal("typed restore did not retain the exact source declaration")
				}
			}
			forged := request
			forged.Entries = append([]provider.RestoreEntry(nil), request.Entries...)
			forged.Entries[0].TargetObjectDigest = strings.Repeat("e", 64)
			before := len(runner.executes)
			if _, err := port.Execute(ctx, forged, provider.RestoreProgress{}); err == nil || len(runner.executes) != before {
				t.Fatal("typed restore accepted a substituted target binding")
			}
		}
		session, err := service.OpenContentSource(ctx, content.SourceRequest{
			Ref: backupasset.AssetRef{RecoveryPointID: item.point.ID, EntryID: entry.EntryID}, CatalogGenerationID: generation.ID,
			ExpectedSource: item.point.SourceFingerprint, ExpectedEntry: entry.Fingerprint, Mode: content.SourceModeSequential, MaxBytes: 1024,
		})
		if err != nil {
			t.Fatalf("open historical content: %v", err)
		}
		payload, readErr := io.ReadAll(session.Reader())
		validateErr := session.Revalidate(ctx)
		closeErr := session.Close()
		if readErr != nil || validateErr != nil || closeErr != nil || string(payload) != item.want {
			t.Fatalf("historical content %q: read=%v validate=%v close=%v", payload, readErr, validateErr, closeErr)
		}
		ref, requested := composedHistoryRestorePlan(t, db, item.point, generation, entry, owner.ID)
		resolved, err := service.ResolveRsyncRestoreSource(ctx, ref)
		if err != nil {
			t.Fatalf("resolve historical restore: %v", err)
		}
		strict, err := resolved.MaterializeDeclaredEntries(ctx, []provider.RestoreEntry{requested})
		if err != nil || len(strict) != 1 {
			t.Fatalf("materialize historical restore: %v", err)
		}
		stream, err := resolved.OpenDeclaredRegular(ctx, strict[0])
		if err != nil {
			t.Fatal(err)
		}
		payload, readErr = io.ReadAll(stream)
		closeErr = stream.Close()
		if readErr != nil || closeErr != nil || string(payload) != item.want {
			t.Fatalf("historical restore %q: read=%v close=%v", payload, readErr, closeErr)
		}
		if err := resolved.Revalidate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := resolved.Close(); err != nil {
			t.Fatal(err)
		}
		snapshot, err := service.captureRecoveryRsyncAuthoritySnapshot(ctx, ref)
		if err != nil {
			t.Fatalf("capture historical authority: %v", err)
		}
		if item.point.ID == old.ID {
			oldRef, oldAuthority = ref, snapshot
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			request := provider.RecoverySourceAuthorityRequest{Provider: backupasset.ProviderRsync, RsyncRef: ref}
			return service.RevalidateRecoverySourceAuthorityTx(ctx, tx, request, recoveryRsyncAuthorityObservation(ref, snapshot))
		}); err != nil {
			t.Fatal(err)
		}
	}

	// These failures must be rejected before opening a tree, even though the
	// historical link no longer has a TaskID.
	if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", link.ID).Update("unlinked_at", nil).Error; err != nil {
		t.Fatal(err)
	}
	if session, err := service.BeginManagedRsyncPointRead(ctx, configured.ID, old.ID); err == nil {
		_ = session.Close()
		t.Fatal("accepted a cleared TaskID on an active link")
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		request := provider.RecoverySourceAuthorityRequest{Provider: backupasset.ProviderRsync, RsyncRef: oldRef}
		if err := service.RevalidateRecoverySourceAuthorityTx(ctx, tx, request, recoveryRsyncAuthorityObservation(oldRef, oldAuthority)); err == nil {
			t.Fatal("transaction accepted a cleared active link")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", link.ID).Update("unlinked_at", link.UnlinkedAt).Error; err != nil {
		t.Fatal(err)
	}
	lineage, err := backupasset.DecodePublicationLineage(old.LineageJSON)
	if err != nil {
		t.Fatal(err)
	}
	lineage.TaskRepositoryLinkID = strings.Repeat("f", 32)
	wrongLineage, err := backupasset.EncodePublicationLineage(lineage)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", old.ID).Update("lineage_json", wrongLineage).Error; err != nil {
		t.Fatal(err)
	}
	if session, err := service.BeginManagedRsyncPointRead(ctx, configured.ID, old.ID); err == nil {
		_ = session.Close()
		t.Fatal("accepted a different lineage link")
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", old.ID).Update("lineage_json", old.LineageJSON).Error; err != nil {
		t.Fatal(err)
	}
	var binding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ?", old.RepositoryID).First(&binding).Error; err != nil {
		t.Fatal(err)
	}
	originalBinding := binding.EncryptedConfig
	stored, err := decodeStoredBindingDocument(originalBinding)
	if err != nil || stored.ManagedRsyncV2 == nil {
		t.Fatalf("decode binding: %v", err)
	}
	changed := *stored.ManagedRsyncV2
	changed.TaskRepositoryLinkID = strings.Repeat("e", 32)
	binding.EncryptedConfig, err = encodeManagedRsyncBindingDocumentV2(changed)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Save(&binding).Error; err != nil {
		t.Fatal(err)
	}
	if session, err := service.BeginManagedRsyncPointRead(ctx, configured.ID, old.ID); err == nil {
		_ = session.Close()
		t.Fatal("accepted a binding for another link")
	}
	binding.EncryptedConfig = originalBinding
	if err := db.Save(&binding).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RepositoryAccessBinding{}).Where("repository_id = ?", old.RepositoryID).Update("status", "revoked").Error; err != nil {
		t.Fatal(err)
	}
	if session, err := service.BeginManagedRsyncPointRead(ctx, configured.ID, old.ID); err == nil {
		_ = session.Close()
		t.Fatal("accepted a revoked binding")
	}
	if err := db.Model(&model.RepositoryAccessBinding{}).Where("repository_id = ?", old.RepositoryID).Update("status", bindingStatusActive).Error; err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(configured.RsyncTarget, "points", old.ID, "commit.json")
	if err := os.WriteFile(marker, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if session, err := service.BeginManagedRsyncPointRead(ctx, configured.ID, old.ID); err == nil {
		_ = session.Close()
		t.Fatal("accepted a changed commit marker")
	}
}

func composedHistoryRestorePlan(t *testing.T, db *gorm.DB, point model.RecoveryPoint, generation model.CatalogGeneration, entry model.CatalogEntry, requester uint) (provider.RsyncRestoreSourceRef, provider.RestoreEntry) {
	t.Helper()
	planID := entry.EntryID[:32]
	locatorDigest, err := publication.ImmutableLocatorDigest(point.RepositoryID, backupasset.ProviderRsync, point.ID, point.EncryptedProviderLocator)
	if err != nil {
		t.Fatal(err)
	}
	plan := model.BackupAssetRecoveryPlan{
		ID: planID, RequesterID: requester, Endpoint: "recovery_execute", IdempotencyKeyDigest: entry.EntryID,
		RepositoryID: point.RepositoryID, RecoveryPointID: point.ID, SourceRevisionDigest: strings.Repeat("7", 64),
		SourceRevisionKind: "immutable", ImmutableLocatorDigest: locatorDigest, ImmutableManifestDigest: point.ManifestDigest,
		CatalogGenerationID: generation.ID, EncryptedSourceLocator: point.EncryptedProviderLocator,
		SelectionDigest: strings.Repeat("c", 64), BindingDigest: strings.Repeat("d", 64),
		TargetMode: "isolated", TargetNodeID: point.ProducingNodeIDSnapshot, TargetRootID: strings.Repeat("9", 32),
		RootLocatorDigest: strings.Repeat("a", 64), PathDigest: strings.Repeat("b", 64), TargetBaseRevision: "node-revision",
		CredentialScopeRevision: "credential-revision", RootRevision: "root-revision", FilesystemRevision: "filesystem-revision",
		CapabilityRevision: "capability-revision", ConflictPolicy: "fail_on_conflict", OperationSetDigest: strings.Repeat("e", 64),
		DeleteSetDigest: strings.Repeat("3", 64), SecurityDecision: "allow_clean", SecurityDecisionDigest: strings.Repeat("1", 64),
		SecurityFindingSetDigest: strings.Repeat("2", 64), SecurityPolicyRevision: "security-revision", PreflightRevision: "preflight-revision",
		PreflightExpiresAt: time.Now().Add(time.Hour), State: "draft", TransitionRevision: 1,
	}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	pathDigest := publication.RecoveryPlanItemPathDigest(point.RepositoryID, point.ID, generation.ID, entry.EntryID, entry.NormalizedPath)
	item := model.BackupAssetRecoveryPlanItem{ID: planID, PlanID: plan.ID, Ordinal: 0,
		RecoveryPointID: point.ID, CatalogGenerationID: generation.ID, EntryID: entry.EntryID, EntryType: entry.EntryType, RelativePathDigest: pathDigest}
	if err := db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	size := entry.Size
	if entry.EntryType != string(backupasset.CatalogEntryFile) {
		size = 0
	}
	return provider.RsyncRestoreSourceRef{PlanID: plan.ID, PlanBindingDigest: plan.BindingDigest, RepositoryID: point.RepositoryID,
			RecoveryPointID: point.ID, CatalogGenerationID: generation.ID, SelectionDigest: plan.SelectionDigest,
			SourceRevisionDigest: plan.SourceRevisionDigest, ManifestDigest: point.ManifestDigest},
		provider.RestoreEntry{AssetRef: backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: entry.EntryID},
			Type: backupasset.CatalogEntryType(entry.EntryType), ExpectedSize: size, TargetObjectDigest: pathDigest}
}
