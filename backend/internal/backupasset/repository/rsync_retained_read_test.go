package repository

import (
	"context"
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
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"

	"gorm.io/gorm"
)

func TestOrdinaryRsyncRetainedReadsAndExactPurge(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict managed Rsync access is Linux-only")
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	for _, tc := range []struct {
		name     string
		hardlink bool
		imported bool
	}{
		{name: "full-copy"},
		{name: "hardlink-seed-and-successor", hardlink: true},
		{name: "imported-full-copy", imported: true},
		{name: "imported-hardlink", hardlink: true, imported: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			publicationFixture := newRsyncPublicationFixture(t)
			if tc.hardlink {
				publicationFixture.binding.PublicationMode = backupasset.PublicationVersionedHardlink
				publicationFixture.binding.SeedFullCopyRequired = !tc.imported
				payload, err := encodeManagedRsyncBindingDocumentV2(publicationFixture.binding)
				if err != nil {
					t.Fatal(err)
				}
				if err := publicationFixture.db.Model(&model.RepositoryAccessBinding{}).Where("repository_id = ?", publicationFixture.repository.ID).Update("encrypted_config", payload).Error; err != nil {
					t.Fatal(err)
				}
				if err := publicationFixture.db.Model(&model.BackupRepository{}).Where("id = ?", publicationFixture.repository.ID).Update("version_mode", string(backupasset.VersionHardlinkTree)).Error; err != nil {
					t.Fatal(err)
				}
				if err := publicationFixture.db.Model(&model.TaskRepositoryLink{}).Where("id = ?", publicationFixture.link.ID).Update("publication_mode", string(backupasset.PublicationVersionedHardlink)).Error; err != nil {
					t.Fatal(err)
				}
				publicationFixture.repository.VersionMode = string(backupasset.VersionHardlinkTree)
				publicationFixture.link.PublicationMode = string(backupasset.PublicationVersionedHardlink)
			}
			fixture := managedRsyncCatalogFixtureFromRun(t, publicationFixture, nil, tc.imported)
			points := []model.RecoveryPoint{fixture.point}
			if tc.hardlink && !tc.imported {
				points = append(points, publishRetainedHardlinkSuccessor(t, publicationFixture))
				// The fixture clock is fixed, so distinguish the seed from the
				// successor for the production parent-selection ordering.
				if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", points[0].ID).Update("committed_at", fixture.now.Add(-time.Second)).Error; err != nil {
					t.Fatal(err)
				}
				points = append(points, publishRetainedHardlinkSuccessor(t, publicationFixture))
				locator, err := decodeManagedRsyncPointLocator(points[2].EncryptedProviderLocator)
				if err != nil {
					t.Fatal(err)
				}
				attempt, err := provider.DecodeRsyncTreeAttemptV1(locator.TaggedAttempt)
				if err != nil || attempt.ParentRecoveryPointID != points[1].ID {
					t.Fatalf("third point parent=%q, want %q: %v", attempt.ParentRecoveryPointID, points[1].ID, err)
				}
				seedFile, err := os.Stat(filepath.Join(publicationFixture.binding.ManagedRootLocator, "points", points[0].ID, "tree", "payload.txt"))
				if err != nil {
					t.Fatal(err)
				}
				successorFile, err := os.Stat(filepath.Join(publicationFixture.binding.ManagedRootLocator, "points", points[1].ID, "tree", "payload.txt"))
				if err != nil {
					t.Fatal(err)
				}
				if !os.SameFile(seedFile, successorFile) {
					t.Fatal("successor did not retain the seed file as a hardlink")
				}
			}
			if err := fixture.db.AutoMigrate(&model.BackupAssetRecoveryPlan{}, &model.BackupAssetRecoveryPlanItem{}, &model.RecoveryPointLifecycleTombstone{}); err != nil {
				t.Fatal(err)
			}
			user := model.User{Username: "retained-reader", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY", Role: "admin"}
			if err := fixture.db.Create(&user).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := task.NewArchiveService(task.ArchiveDependencies{DB: fixture.db}).Archive(ctx, publicationFixture.task.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.keyring.Ensure(ctx, backupasset.KeyDomainEntryIdentity); err != nil {
				t.Fatal(err)
			}
			indexer, err := catalog.NewIndexer(catalog.IndexerDependencies{
				DB: fixture.db, Factory: fixture.factory, Lease: fixture.lease, IdentityKeys: fixture.keyring,
				Now:    func() time.Time { return fixture.now },
				Config: catalog.IndexerConfig{BatchSize: 100, BuildTimeout: time.Minute, MaxEntries: 100, HeartbeatInterval: time.Second},
			})
			if err != nil {
				t.Fatal(err)
			}
			service := fixture.factory.(*Service)
			if err := service.withRepositorySourceSnapshot(ctx, func(tx *gorm.DB, mode repositorySourceReadMode) error {
				runtime, err := loadManagedRsyncPointRuntimeForSource(ctx, tx, points[0], mode)
				if err != nil {
					return err
				}
				request, _, err := service.managedRsyncCommittedPointReadRequest(ctx, tx, runtime, points[0])
				if err == nil && (request.HardlinkRepository != tc.hardlink || request.PurgedParent != nil) {
					t.Fatalf("binding mode=%v purge proof=%v, want hardlink=%v and no parent", request.HardlinkRepository, request.PurgedParent != nil, tc.hardlink)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			deletion := newLifecycleDeleteService(t, publicationFixture.service, fixture.now)
			for pointIndex, point := range points {
				generation, err := indexer.Build(ctx, catalog.BuildRequest{RepositoryID: point.RepositoryID, RecoveryPointID: point.ID})
				if err != nil {
					t.Fatalf("index archived point %s: %v", point.ID, err)
				}
				var entry model.CatalogEntry
				if err := fixture.db.Where("generation_id = ? AND entry_type = ?", generation.ID, string(backupasset.CatalogEntryFile)).First(&entry).Error; err != nil {
					t.Fatal(err)
				}
				session, err := service.OpenContentSource(ctx, content.SourceRequest{
					Ref: backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: entry.EntryID}, CatalogGenerationID: generation.ID,
					ExpectedSource: point.SourceFingerprint, ExpectedEntry: entry.Fingerprint, Mode: content.SourceModeSequential, MaxBytes: entry.Size,
				})
				if err != nil {
					t.Fatalf("open archived content: %v", err)
				}
				data, err := io.ReadAll(session.Reader())
				if err != nil || string(data) != "managed Catalog payload\n" {
					t.Fatalf("archived content=%q err=%v", data, err)
				}
				if err := session.Close(); err != nil {
					t.Fatalf("close archived content: %v", err)
				}
				ref, selected := composedHistoryRestorePlan(t, fixture.db, point, generation, entry, user.ID)
				source, err := service.ResolveRsyncRestoreSource(ctx, ref)
				if err != nil {
					t.Fatalf("resolve archived restore: %v", err)
				}
				entries, err := source.MaterializeDeclaredEntries(ctx, []provider.RestoreEntry{selected})
				if err != nil || len(entries) != 1 {
					t.Fatalf("materialize archived selection: %v", err)
				}
				stream, err := source.OpenDeclaredRegular(ctx, entries[0])
				if err != nil {
					t.Fatal(err)
				}
				data, err = io.ReadAll(stream)
				if err != nil || string(data) != "managed Catalog payload\n" {
					t.Fatalf("restore content=%q err=%v", data, err)
				}
				if err := stream.Close(); err != nil {
					t.Fatal(err)
				}
				if err := source.Close(); err != nil {
					t.Fatal(err)
				}
				if err := fixture.db.Model(&model.TaskRepositoryLink{}).Where("id = ?", publicationFixture.link.ID).Update("node_id_snapshot", publicationFixture.task.NodeID+1).Error; err != nil {
					t.Fatal(err)
				}
				if _, err := service.ResolveRsyncRestoreSource(ctx, ref); err == nil {
					t.Fatal("restore accepted changed historical node")
				}
				if err := fixture.db.Model(&model.TaskRepositoryLink{}).Where("id = ?", publicationFixture.link.ID).Update("node_id_snapshot", publicationFixture.task.NodeID).Error; err != nil {
					t.Fatal(err)
				}
				var binding model.RepositoryAccessBinding
				if err := fixture.db.Where("repository_id = ? AND status = ?", point.RepositoryID, bindingStatusActive).First(&binding).Error; err != nil {
					t.Fatal(err)
				}
				stored, err := decodeStoredBindingDocument(binding.EncryptedConfig)
				if err != nil || stored.ManagedRsyncV2 == nil {
					t.Fatalf("decode binding: %v", err)
				}
				blocked := *stored.ManagedRsyncV2
				blocked.RollbackPrepared = true
				payload, err := encodeManagedRsyncBindingDocumentV2(blocked)
				if err != nil {
					t.Fatal(err)
				}
				if err := fixture.db.Model(&model.RepositoryAccessBinding{}).Where("id = ?", binding.ID).Update("encrypted_config", payload).Error; err != nil {
					t.Fatal(err)
				}
				if _, err := service.ResolveRsyncRestoreSource(ctx, ref); err == nil {
					t.Fatal("restore accepted rollback-prepared binding")
				}
				if err := fixture.db.Model(&model.RepositoryAccessBinding{}).Where("id = ?", binding.ID).Update("encrypted_config", binding.EncryptedConfig).Error; err != nil {
					t.Fatal(err)
				}
				markerPath := filepath.Join(publicationFixture.binding.ManagedRootLocator, "points", point.ID, "commit.json")
				marker, err := os.ReadFile(markerPath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(markerPath, []byte("altered"), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := service.ResolveRsyncRestoreSource(ctx, ref); err == nil {
					t.Fatal("restore accepted changed commit marker")
				}
				if err := os.WriteFile(markerPath, marker, 0600); err != nil {
					t.Fatal(err)
				}
				request, err := deletion.ResolveLifecycleDeletePoint(ctx, point.ID, point, fixture.repository)
				if err != nil {
					t.Fatalf("resolve archived exact deletion: %v", err)
				}
				deleter, err := provider.NewRsyncPointDeleter(time.Now)
				if err != nil {
					t.Fatal(err)
				}
				result, err := provider.ExecuteDeletePoint(ctx, deleter, request)
				if err != nil || result.Outcome != provider.DeletePointDeleted {
					t.Fatalf("delete archived point: %+v %v", result, err)
				}
				if _, err := os.Stat(filepath.Join(publicationFixture.binding.ManagedRootLocator, "points", point.ID)); !os.IsNotExist(err) {
					t.Fatalf("point still exists: %v", err)
				}
				if pointIndex+1 < len(points) {
					next := points[pointIndex+1]
					assertRetainedPointReadRejected(t, service, publicationFixture.task.ID, next.ID, "missing parent without lifecycle proof")
					persistRetainedPurgeReceipt(t, fixture, point, request.OperationID, result)
					if err := fixture.db.Model(&model.RecoveryPointLifecycleTombstone{}).Where("recovery_point_id = ?", point.ID).Update("deletion_receipt_digest", strings.Repeat("a", 64)).Error; err != nil {
						t.Fatal(err)
					}
					assertRetainedPointReadRejected(t, service, publicationFixture.task.ID, next.ID, "mismatched parent deletion receipt")
					if err := fixture.db.Model(&model.RecoveryPointLifecycleTombstone{}).Where("recovery_point_id = ?", point.ID).Update("deletion_receipt_digest", result.ReceiptDigest).Error; err != nil {
						t.Fatal(err)
					}
					for _, invalid := range []struct {
						field string
						bad   string
						good  string
					}{
						{"repository_id", strings.Repeat("f", 32), point.RepositoryID},
						{"original_semantics", string(backupasset.PointNativeSnapshot), point.Semantics},
						{"terminal_state", string(backupasset.RecoveryPointCommitted), string(backupasset.RecoveryPointExpired)},
						{"terminal_operation", string(backupasset.LifecycleMutableRetire), string(backupasset.LifecycleExplicitPurge)},
						{"result_code", "provider_blocked", "provider_deleted"},
					} {
						query := fixture.db.Model(&model.RecoveryPointLifecycleTombstone{}).Where("recovery_point_id = ?", point.ID)
						if err := query.Update(invalid.field, invalid.bad).Error; err != nil {
							t.Fatal(err)
						}
						assertRetainedPointReadRejected(t, service, publicationFixture.task.ID, next.ID, "invalid parent tombstone "+invalid.field)
						if err := fixture.db.Model(&model.RecoveryPointLifecycleTombstone{}).Where("recovery_point_id = ?", point.ID).Update(invalid.field, invalid.good).Error; err != nil {
							t.Fatal(err)
						}
					}
					if err := fixture.db.Model(&model.RecoveryPointLifecycleAttempt{}).Where("id = ?", request.OperationID).Update("phase", string(backupasset.LifecyclePhaseProviderDelete)).Error; err != nil {
						t.Fatal(err)
					}
					assertRetainedPointReadRejected(t, service, publicationFixture.task.ID, next.ID, "incomplete parent lifecycle attempt")
					if err := fixture.db.Model(&model.RecoveryPointLifecycleAttempt{}).Where("id = ?", request.OperationID).Update("phase", string(backupasset.LifecyclePhaseComplete)).Error; err != nil {
						t.Fatal(err)
					}
					absent, err := provider.ExecuteDeletePoint(ctx, deleter, request)
					if err != nil || absent.Outcome != provider.DeletePointAlreadyAbsent {
						t.Fatalf("repeat exact deletion: %+v %v", absent, err)
					}
					if err := fixture.db.Model(&model.RecoveryPointLifecycleTombstone{}).Where("recovery_point_id = ?", point.ID).Updates(map[string]any{
						"result_code": "provider_already_absent", "deletion_receipt_digest": absent.ReceiptDigest,
					}).Error; err != nil {
						t.Fatal(err)
					}
					session, err := service.BeginManagedRsyncPointRead(ctx, publicationFixture.task.ID, next.ID)
					if err != nil {
						t.Fatalf("read after already-absent deletion receipt: %v", err)
					}
					if err := session.Close(); err != nil {
						t.Fatal(err)
					}
					if err := fixture.db.Model(&model.RecoveryPointLifecycleTombstone{}).Where("recovery_point_id = ?", point.ID).Updates(map[string]any{
						"result_code": "provider_deleted", "deletion_receipt_digest": result.ReceiptDigest,
					}).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func assertRetainedPointReadRejected(t *testing.T, service *Service, taskID uint, pointID, reason string) {
	t.Helper()
	session, err := service.BeginManagedRsyncPointRead(context.Background(), taskID, pointID)
	if err == nil {
		_ = session.Close()
		t.Fatalf("accepted %s", reason)
	}
}

func persistRetainedPurgeReceipt(t *testing.T, fixture managedRsyncCatalogFixture, point model.RecoveryPoint, operationID string, result provider.DeletePointResult) {
	t.Helper()
	now := fixture.now
	attempt := model.RecoveryPointLifecycleAttempt{
		ID: operationID, RecoveryPointID: point.ID, Operation: string(backupasset.LifecycleExplicitPurge),
		Phase: string(backupasset.LifecyclePhaseComplete), TransitionRevision: 1, CompletedAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.db.Create(&attempt).Error; err != nil {
		t.Fatal(err)
	}
	tombstone := model.RecoveryPointLifecycleTombstone{
		RecoveryPointID: point.ID, RepositoryID: point.RepositoryID, OriginalSemantics: point.Semantics,
		TerminalOperation: attempt.Operation, TerminalState: string(backupasset.RecoveryPointExpired), ManagedHistory: true,
		DeletionReceiptDigest: &result.ReceiptDigest, PurgedAt: &now, ResultCode: "provider_deleted", CreatedAt: now,
	}
	if err := fixture.db.Create(&tombstone).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Updates(map[string]any{
		"state": string(backupasset.RecoveryPointExpired), "physical_availability": string(backupasset.PhysicalMissing),
		"encrypted_provider_locator": "", "encrypted_rollback_locator": "",
	}).Error; err != nil {
		t.Fatal(err)
	}
}

func publishRetainedHardlinkSuccessor(t *testing.T, fixture *rsyncPublicationFixture) model.RecoveryPoint {
	t.Helper()
	ctx := context.Background()
	run := model.TaskRun{TaskID: fixture.task.ID, TriggerType: "manual", Status: "running", StartedAt: timePointer(fixture.now), CreatedAt: fixture.now, UpdatedAt: fixture.now}
	if err := fixture.db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	fixture.taskRun = run
	execution, err := fixture.service.Prepare(ctx, fixture.run())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = execution.Abandon(backupasset.ErrPublicationSessionAbandoned) }()
	state := execution.(*rsyncPublicationExecution)
	if state.attempt.PublicationMode != backupasset.PublicationVersionedHardlink || state.attempt.SeedFullCopy {
		t.Fatal("successor did not use hardlinks")
	}
	input, err := state.RsyncTreePublicationInput()
	if err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	sourceFile := filepath.Join(source, "payload.txt")
	if err := os.WriteFile(sourceFile, []byte("managed Catalog payload\n"), 0600); err != nil {
		t.Fatal(err)
	}
	parentFile, err := os.Stat(filepath.Join(fixture.binding.ManagedRootLocator, "points", state.attempt.ParentRecoveryPointID, "tree", "payload.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sourceFile, parentFile.ModTime(), parentFile.ModTime()); err != nil {
		t.Fatal(err)
	}
	input.Source = provider.RsyncTreeCommandSource{LocalPath: source}
	strategy, err := provider.NewLocalRsyncTreePublicationStrategy(func() time.Time { return fixture.now })
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := strategy.Prepare(ctx, provider.PublicationPrepareRequest{Attempt: provider.NewRsyncTreePublicationAttempt(state.attempt), RsyncTreeInput: &input})
	if err != nil {
		t.Fatal(err)
	}
	result, err := strategy.Execute(ctx, prepared, provider.PublicationProgress{})
	if err != nil {
		t.Fatal(err)
	}
	record, err := strategy.RecordCommit(ctx, prepared, result)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := record.RsyncTreeCommit()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execution.RecordProviderCommit(ctx, provider.NewRsyncTreeProviderCommit(commit)); err != nil {
		t.Fatal(err)
	}
	fixture.strategy.reconcile = strategy.Reconcile
	outcome, err := fixture.service.ProcessPoint(ctx, state.attempt.RecoveryPointID)
	if err != nil || outcome.State != backupasset.RecoveryPointCommitted {
		t.Fatalf("commit successor: %+v %v", outcome, err)
	}
	var point model.RecoveryPoint
	if err := fixture.db.First(&point, "id = ?", state.attempt.RecoveryPointID).Error; err != nil {
		t.Fatal(err)
	}
	return point
}

func TestOfflineRsyncUsesPersistedPlanAndNullableEvidence(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict pinned source capability is Linux-only")
	}
	fixture := newRsyncRestoreResolverFixture(t)
	ctx := context.Background()
	var point model.RecoveryPoint
	if err := fixture.db.First(&point, "id = ?", fixture.ref.RecoveryPointID).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", fixture.ref.PlanID).Update("target_node_id", point.ProducingNodeIDSnapshot+1).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("encrypted_rsync_namespace", nil).Error; err != nil {
		t.Fatal(err)
	}
	legacy, err := fixture.service.captureRecoveryRsyncAuthoritySnapshot(ctx, fixture.ref)
	if err != nil || legacy.offlineRsync {
		t.Fatalf("legacy namespace handoff=%v err=%v", legacy.offlineRsync, err)
	}
	if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("encrypted_rsync_namespace", "").Error; err != nil {
		t.Fatal(err)
	}
	snapshot, err := fixture.service.captureRecoveryRsyncAuthoritySnapshot(ctx, fixture.ref)
	if err != nil || !snapshot.offlineRsync {
		t.Fatalf("unavailable evidence sentinel handoff=%v err=%v", snapshot.offlineRsync, err)
	}
	var observed bool
	source, _, err := observeRecoveryRsyncSourceWithDependencies(ctx, provider.RecoverySourceAuthorityRequest{Provider: backupasset.ProviderRsync, RsyncRef: fixture.ref}, recoveryRsyncSourceAuthorityDependencies{
		resolve: fixture.service.ResolveRsyncRestoreSource,
		capture: fixture.service.captureRecoveryRsyncAuthoritySnapshot,
		observe: func(_ context.Context, request RecoverySourceNamespaceRequest, pinned provider.RsyncRestoreSource) (provider.RsyncRestoreSource, error) {
			observed = request.OfflineRsync
			return &recoveryAuthorityOwnedSource{pinned: pinned}, nil
		},
		revalidate: fixture.service.revalidateRecoveryRsyncAuthoritySnapshot,
	})
	if err != nil || !observed {
		t.Fatalf("namespace handoff=%v err=%v", observed, err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("encrypted_rsync_namespace", nil).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.revalidateRecoveryRsyncAuthoritySnapshot(ctx, fixture.ref, snapshot); err == nil {
		t.Fatal("nullable namespace evidence changed without invalidating authority")
	}
}

func TestOfflineRsyncForPlan(t *testing.T) {
	empty, proof := "", "sealed"
	for _, tc := range []struct {
		name             string
		mode             string
		target, producer uint
		composed         bool
		proof            *string
		want             bool
	}{
		{"legacy", "isolated", 2, 1, false, nil, false},
		{"missing proof sentinel", "isolated", 2, 1, false, &empty, true},
		{"evidence", "isolated", 2, 1, false, &proof, true},
		{"same node", "isolated", 1, 1, false, &proof, false},
		{"in place", "in_place", 2, 1, false, &proof, false},
		{"composed", "isolated", 2, 1, true, &proof, false},
		{"unknown target", "isolated", 0, 1, false, &proof, false},
		{"unknown producer", "isolated", 2, 0, false, &proof, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := model.BackupAssetRecoveryPlan{TargetMode: tc.mode, TargetNodeID: tc.target}
			point := model.RecoveryPoint{ComposedSource: tc.composed, ProducingNodeIDSnapshot: tc.producer, EncryptedRsyncNamespace: tc.proof}
			if got := offlineRsyncForPlan(plan, point); got != tc.want {
				t.Fatalf("offline=%v want %v", got, tc.want)
			}
		})
	}
}
