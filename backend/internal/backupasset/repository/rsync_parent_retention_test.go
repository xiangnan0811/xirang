package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/internal/rsyncparent"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/retention"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestRsyncParentRetentionSQLite(t *testing.T)   { runRsyncParentRetention(t, "sqlite") }
func TestRsyncParentRetentionPostgres(t *testing.T) { runRsyncParentRetention(t, "postgres") }

func rsyncParentFixture(t *testing.T, engine string) (*rsyncPublicationFixture, model.RecoveryPoint, *retention.Coordinator, retention.Selection) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("strict managed Rsync access is Linux-only")
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	db := openProducerRetentionIntegrationDB(t, engine)
	fixture := newRsyncPublicationFixtureWithDB(t, db)
	fixture.binding.PublicationMode = backupasset.PublicationVersionedHardlink
	fixture.binding.SeedFullCopyRequired = true
	fixture.link.PublicationMode = string(backupasset.PublicationVersionedHardlink)
	fixture.repository.VersionMode = string(backupasset.VersionHardlinkTree)
	if err := db.Model(&model.BackupRepository{}).Where("id = ?", fixture.repository.ID).Update("version_mode", fixture.repository.VersionMode).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Where("id = ?", fixture.link.ID).Update("publication_mode", fixture.link.PublicationMode).Error; err != nil {
		t.Fatal(err)
	}
	seed := managedRsyncCatalogFixtureFromRun(t, fixture, nil, false)
	admin := model.User{Username: "parent-retention-admin", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY", Role: "admin"}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	policies, err := retention.NewPolicyService(retention.PolicyServiceDependencies{DB: db, Now: func() time.Time { return fixture.now }})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := policies.Create(context.Background(), retention.CreatePolicyRequest{Actor: backupasset.AuditActor{UserID: admin.ID, Username: admin.Username, Role: admin.Role}, ScopeKind: backupasset.RetentionPolicyScopeRepository, ScopeID: seed.point.RepositoryID, Rules: retention.PolicyRules{Version: retention.PolicyRulesVersion1, Count: &retention.CountRule{KeepLatest: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	selection := retention.Selection{PolicyID: policy.ID, PolicyRevision: policy.Revision, ScopeKind: policy.ScopeKind, ScopeID: policy.ScopeID, RulesJSON: policy.RulesJSON, RuleDigest: policy.RuleDigest, EvaluatedAt: fixture.now, Points: []retention.SelectedPoint{{RecoveryPointID: seed.point.ID, PointRevision: seed.point.PointRevision, CapabilityRevision: seed.point.CapabilityRevision}}}
	holds, err := retention.NewHoldService(retention.HoldServiceDependencies{DB: db, Now: func() time.Time { return fixture.now }})
	if err != nil {
		t.Fatal(err)
	}
	deleter, err := provider.NewRsyncPointDeleter(func() time.Time { return fixture.now })
	if err != nil {
		t.Fatal(err)
	}
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRsync, provider.Registration{Prober: &scriptedProber{}, PointDeleter: deleter}); err != nil {
		t.Fatal(err)
	}
	adapter, err := retention.NewRegistryPointDeletion(db, registry, rsyncLifecycleAuthorityResolver{service: newLifecycleDeleteService(t, fixture.service, fixture.now)})
	if err != nil {
		t.Fatal(err)
	}
	owners := rsyncLifecycleAuthorityOwners{}
	coordinator, err := retention.NewCoordinator(retention.CoordinatorDependencies{DB: db, Leases: fixture.service.lease, Holds: holds, Now: func() time.Time { return fixture.now }, LeaseOwnerID: "parent-retention-test", Admissions: owners, Cleanup: owners, Deleter: adapter})
	if err != nil {
		t.Fatal(err)
	}
	return fixture, seed.point, coordinator, selection
}

func prepareRsyncParentChild(t *testing.T, fixture *rsyncPublicationFixture, parent model.RecoveryPoint) *rsyncPublicationExecution {
	t.Helper()
	run := model.TaskRun{TaskID: fixture.task.ID, TriggerType: "manual", Status: "running", StartedAt: timePointer(fixture.now), CreatedAt: fixture.now, UpdatedAt: fixture.now}
	if err := fixture.db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	fixture.taskRun = run
	execution, err := fixture.service.Prepare(context.Background(), fixture.run())
	if err != nil {
		t.Fatal(err)
	}
	state := execution.(*rsyncPublicationExecution)
	t.Cleanup(func() { _ = state.Abandon(backupasset.ErrPublicationSessionAbandoned) })
	if state.attempt.ParentRecoveryPointID != parent.ID || state.parentFence == nil {
		t.Fatalf("unexpected parent %q", state.attempt.ParentRecoveryPointID)
	}
	return state
}

func recordRsyncParentChild(t *testing.T, fixture *rsyncPublicationFixture, child *rsyncPublicationExecution) {
	t.Helper()
	ctx := context.Background()
	input, err := child.RsyncTreePublicationInput()
	if err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "payload.txt"), []byte("managed Catalog payload\n"), 0600); err != nil {
		t.Fatal(err)
	}
	parentFile, err := os.Stat(filepath.Join(fixture.binding.ManagedRootLocator, "points", child.attempt.ParentRecoveryPointID, "tree", "payload.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(source, "payload.txt"), parentFile.ModTime(), parentFile.ModTime()); err != nil {
		t.Fatal(err)
	}
	input.Source = provider.RsyncTreeCommandSource{LocalPath: source}
	strategy, err := provider.NewLocalRsyncTreePublicationStrategy(func() time.Time { return fixture.now })
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := strategy.Prepare(ctx, provider.PublicationPrepareRequest{Attempt: provider.NewRsyncTreePublicationAttempt(child.attempt), RsyncTreeInput: &input})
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
	if _, err := child.RecordProviderCommit(ctx, provider.NewRsyncTreeProviderCommit(commit)); err != nil {
		t.Fatal(err)
	}
	fixture.strategy.reconcile = strategy.Reconcile
}

func rsyncParentPurgeRequest(t *testing.T, fixture *rsyncPublicationFixture, point model.RecoveryPoint) retention.ClaimRequest {
	t.Helper()
	actor := uint(1)
	planID := strings.Repeat("9", 32)
	plan := model.BackupAssetPurgePlan{
		ID: planID, RepositoryID: point.RepositoryID, RequesterID: actor, Revision: 1, ImpactRevision: 1,
		ExpiresAt: fixture.now.Add(time.Hour), Status: string(backupasset.PurgePlanExecuting), ExecuteActorID: &actor,
		ExecuteProofDigest: strings.Repeat("a", 64), ExecuteReasonDigest: strings.Repeat("b", 64),
		ExecuteBoundAt: &fixture.now, CreatedAt: fixture.now, UpdatedAt: fixture.now,
	}
	if err := fixture.db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	item := model.BackupAssetPurgePlanItem{ID: strings.Repeat("8", 32), PlanID: planID, Ordinal: 1, RecoveryPointID: point.ID, ExpectedPointRevision: point.PointRevision, ExpectedCapabilityRevision: point.CapabilityRevision, CreatedAt: fixture.now}
	if err := fixture.db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	return retention.ClaimRequest{RecoveryPointID: point.ID, Operation: backupasset.LifecycleExplicitPurge, PurgePlan: &retention.PurgePlanSnapshot{PlanID: planID, Revision: 1, ActorID: actor, PointRevision: point.PointRevision, CapabilityRevision: point.CapabilityRevision}}
}

func runRsyncParentRetention(t *testing.T, engine string) {
	t.Run("deletion-first", func(t *testing.T) {
		fixture, parent, coordinator, selection := rsyncParentFixture(t, engine)
		ctx := context.Background()
		if _, err := coordinator.Claim(ctx, retention.ClaimRequest{RecoveryPointID: parent.ID, Operation: backupasset.LifecycleRetentionExpire, PolicySelection: &selection}); err != nil {
			t.Fatal(err)
		}
		run := model.TaskRun{TaskID: fixture.task.ID, TriggerType: "manual", Status: "running", StartedAt: timePointer(fixture.now), CreatedAt: fixture.now, UpdatedAt: fixture.now}
		if err := fixture.db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		fixture.taskRun = run
		execution, err := fixture.service.Prepare(ctx, fixture.run())
		if execution != nil {
			_ = execution.Abandon(backupasset.ErrPublicationSessionAbandoned)
		}
		if !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("publication selected expiring parent: %v", err)
		}
		var count int64
		if err := fixture.db.Model(&model.RecoveryPoint{}).Where("repository_id = ? AND state = ?", parent.RepositoryID, backupasset.RecoveryPointPreparing).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("deletion-first left preparing points: %d %v", count, err)
		}
	})
	t.Run("corrupt-child", func(t *testing.T) {
		fixture, parent, coordinator, selection := rsyncParentFixture(t, engine)
		child := prepareRsyncParentChild(t, fixture, parent)
		if err := child.Cancel(nil); err != nil {
			t.Fatal(err)
		}
		var point model.RecoveryPoint
		if err := fixture.db.First(&point, "id = ?", child.attempt.RecoveryPointID).Error; err != nil {
			t.Fatal(err)
		}
		point.EncryptedProviderLocator = strings.TrimSuffix(point.EncryptedProviderLocator, "}") + `,"tagged_attempt":""}`
		if err := fixture.db.Save(&point).Error; err != nil {
			t.Fatal(err)
		}
		_, err := coordinator.Claim(context.Background(), retention.ClaimRequest{RecoveryPointID: parent.ID, Operation: backupasset.LifecycleRetentionExpire, PolicySelection: &selection})
		if !errors.Is(err, backupasset.ErrInvalidState) {
			t.Fatalf("corrupt child claim: %v", err)
		}
	})
	t.Run("preexisting-attempt", func(t *testing.T) {
		fixture, parent, coordinator, selection := rsyncParentFixture(t, engine)
		ctx := context.Background()
		child := prepareRsyncParentChild(t, fixture, parent)
		if err := child.Cancel(nil); err != nil {
			t.Fatal(err)
		}
		if err := fixture.db.Model(&model.RecoveryPointLease{}).Where("recovery_point_id = ? AND holder_type = ?", parent.ID, backupasset.LeaseHolderRsyncParent).Update("lease_expires_at", fixture.now.Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		// Admit the same lifecycle attempt that the old implementation allowed
		// after the transfer lease expired, then restore the durable child.
		if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", child.attempt.RecoveryPointID).Update("state", backupasset.RecoveryPointFailed).Error; err != nil {
			t.Fatal(err)
		}
		attempt, err := coordinator.Claim(ctx, retention.ClaimRequest{RecoveryPointID: parent.ID, Operation: backupasset.LifecycleRetentionExpire, PolicySelection: &selection})
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", child.attempt.RecoveryPointID).Update("state", backupasset.RecoveryPointPreparing).Error; err != nil {
			t.Fatal(err)
		}
		for _, phase := range []backupasset.LifecyclePhase{backupasset.LifecyclePhaseRevoking, backupasset.LifecyclePhaseDraining, backupasset.LifecyclePhaseCleaning, backupasset.LifecyclePhaseProviderDelete} {
			attempt, err = coordinator.Advance(ctx, attempt.ID)
			if err != nil || attempt.Phase != phase {
				t.Fatalf("advance to %s: %+v %v", phase, attempt, err)
			}
		}
		attempt, err = coordinator.Advance(ctx, attempt.ID)
		if err != nil || attempt.Phase != backupasset.LifecyclePhaseBlocked {
			t.Fatalf("legacy provider deletion was not blocked: %+v %v", attempt, err)
		}
		if _, err := os.Stat(filepath.Join(fixture.binding.ManagedRootLocator, "points", parent.ID, "tree", "payload.txt")); err != nil {
			t.Fatalf("legacy attempt deleted parent: %v", err)
		}
	})
	t.Run("unrelated-parent", func(t *testing.T) {
		fixture, seed, coordinator, selection := rsyncParentFixture(t, engine)
		if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", seed.ID).Update("committed_at", fixture.now.Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		parent := publishRetainedHardlinkSuccessor(t, fixture)
		prepareRsyncParentChild(t, fixture, parent)
		if err := fixture.db.First(&seed, "id = ?", seed.ID).Error; err != nil {
			t.Fatal(err)
		}
		selection.Points[0].PointRevision = seed.PointRevision
		if _, err := coordinator.Claim(context.Background(), retention.ClaimRequest{RecoveryPointID: seed.ID, Operation: backupasset.LifecycleRetentionExpire, PolicySelection: &selection}); err != nil {
			t.Fatalf("unrelated parent claim: %v", err)
		}
	})
	for _, stage := range []string{"preparing-expired-lease", "verifying-committed", "verifying-failed"} {
		t.Run(stage, func(t *testing.T) {
			fixture, parent, coordinator, selection := rsyncParentFixture(t, engine)
			ctx := context.Background()
			child := prepareRsyncParentChild(t, fixture, parent)
			if stage == "preparing-expired-lease" {
				if err := child.Cancel(nil); err != nil {
					t.Fatal(err)
				}
				if err := fixture.db.Model(&model.RecoveryPointLease{}).Where("recovery_point_id = ? AND holder_type = ?", parent.ID, backupasset.LeaseHolderRsyncParent).Update("lease_expires_at", fixture.now.Add(-time.Second)).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				recordRsyncParentChild(t, fixture, child)
				var live int64
				if err := fixture.db.Model(&model.RecoveryPointLease{}).Where("recovery_point_id = ? AND status = ?", parent.ID, backupasset.LeaseActive).Count(&live).Error; err != nil || live != 0 {
					t.Fatalf("parent lease after provider commit: count=%d err=%v", live, err)
				}
			}
			retentionRequest := retention.ClaimRequest{RecoveryPointID: parent.ID, Operation: backupasset.LifecycleRetentionExpire, PolicySelection: &selection}
			purgeRequest := rsyncParentPurgeRequest(t, fixture, parent)
			for _, request := range []retention.ClaimRequest{retentionRequest, purgeRequest} {
				if _, err := coordinator.Claim(ctx, request); !errors.Is(err, rsyncparent.ErrInUse) {
					t.Fatalf("claim %s while %s: %v", request.Operation, stage, err)
				}
			}
			// Simulate an attempt admitted before upgrade: the real resolver is
			// invoked with the parent row locked as in the lifecycle adapter.
			resolver := newLifecycleDeleteService(t, fixture.service, fixture.now)
			err := fixture.db.Transaction(func(tx *gorm.DB) error {
				var locked model.RecoveryPoint
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, "id = ?", parent.ID).Error; err != nil {
					return err
				}
				_, err := resolver.ResolveLifecycleDeletePointTx(ctx, tx, strings.Repeat("7", 32), locked, fixture.repository)
				return err
			})
			if !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("old attempt resolver: %v", err)
			}
			if stage == "verifying-committed" {
				outcome, err := fixture.service.ProcessPoint(ctx, child.attempt.RecoveryPointID)
				if err != nil || outcome.State != backupasset.RecoveryPointCommitted {
					t.Fatalf("settle child: %+v %v", outcome, err)
				}
			} else {
				fixture.service.now = func() time.Time { return child.attempt.PointDeadlineAt.Add(time.Second) }
				outcome, err := fixture.service.ProcessPoint(ctx, child.attempt.RecoveryPointID)
				if err != nil || outcome.State != backupasset.RecoveryPointFailed {
					t.Fatalf("fail child: %+v %v", outcome, err)
				}
			}
			attempt, err := coordinator.Claim(ctx, retentionRequest)
			if err != nil {
				t.Fatalf("claim after child settlement: %v", err)
			}
			if stage == "verifying-committed" {
				for attempt.Phase != backupasset.LifecyclePhaseComplete {
					attempt, err = coordinator.Advance(ctx, attempt.ID)
					if err != nil || attempt.Phase == backupasset.LifecyclePhaseBlocked {
						t.Fatalf("delete settled parent: %+v %v", attempt, err)
					}
				}
				session, err := resolver.BeginManagedRsyncPointRead(ctx, fixture.task.ID, child.attempt.RecoveryPointID)
				if err != nil {
					t.Fatalf("read child after ordinary parent deletion: %v", err)
				}
				if err := session.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestRsyncParentRetentionContentionPostgres(t *testing.T) {
	for _, ordering := range []string{"publication-first", "deletion-first"} {
		t.Run(ordering, func(t *testing.T) {
			fixture, parent, coordinator, selection := rsyncParentFixture(t, "postgres")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			run := model.TaskRun{TaskID: fixture.task.ID, TriggerType: "manual", Status: "running", StartedAt: timePointer(fixture.now), CreatedAt: fixture.now, UpdatedAt: fixture.now}
			if err := fixture.db.Create(&run).Error; err != nil {
				t.Fatal(err)
			}
			fixture.taskRun = run
			locked, competing, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var lockedOnce, competingOnce, releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			var armed atomic.Bool
			queryBefore := "parent-test-before-" + ordering
			queryAfter := "parent-test-after-" + ordering
			updateAfter := "parent-test-update-" + ordering
			if err := fixture.db.Callback().Query().Before("gorm:query").Register(queryBefore, func(tx *gorm.DB) {
				if tx.Statement.Table != "backup_repositories" || !armed.Load() {
					return
				}
				if _, hasLock := tx.Statement.Clauses["FOR"]; hasLock {
					competingOnce.Do(func() { close(competing) })
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := fixture.db.Callback().Query().After("gorm:query").Register(queryAfter, func(tx *gorm.DB) {
				if ordering != "publication-first" || tx.Statement.Table != "recovery_points" {
					return
				}
				_, hasLock := tx.Statement.Clauses["FOR"]
				order := tx.Statement.Clauses["ORDER BY"]
				if hasLock && strings.Contains(fmt.Sprint(order.Expression), "committed_at") {
					lockedOnce.Do(func() { armed.Store(true); close(locked); <-release })
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := fixture.db.Callback().Update().After("gorm:update").Register(updateAfter, func(tx *gorm.DB) {
				if ordering == "deletion-first" && tx.Statement.Table == "recovery_points" {
					lockedOnce.Do(func() { armed.Store(true); close(locked); <-release })
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = fixture.db.Callback().Query().Remove(queryBefore)
				_ = fixture.db.Callback().Query().Remove(queryAfter)
				_ = fixture.db.Callback().Update().Remove(updateAfter)
			})
			type prepareResult struct {
				execution *rsyncPublicationExecution
				err       error
			}
			prepareDone := make(chan prepareResult, 1)
			claimDone := make(chan error, 1)
			var workers sync.WaitGroup
			t.Cleanup(func() {
				cancel()
				releaseOnce.Do(func() { close(release) })
				workers.Wait()
			})
			prepare := func() {
				workers.Add(1)
				go func() {
					defer workers.Done()
					execution, err := fixture.service.Prepare(ctx, fixture.run())
					if err != nil {
						prepareDone <- prepareResult{err: err}
						return
					}
					state := execution.(*rsyncPublicationExecution)
					if ctx.Err() != nil {
						_ = state.Abandon(backupasset.ErrPublicationSessionAbandoned)
					}
					prepareDone <- prepareResult{execution: state}
				}()
			}
			claim := func() {
				workers.Add(1)
				go func() {
					defer workers.Done()
					_, err := coordinator.Claim(ctx, retention.ClaimRequest{RecoveryPointID: parent.ID, Operation: backupasset.LifecycleRetentionExpire, PolicySelection: &selection})
					claimDone <- err
				}()
			}
			await := func(ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if ordering == "publication-first" {
				prepare()
			} else {
				claim()
			}
			await(locked)
			if ordering == "publication-first" {
				claim()
			} else {
				prepare()
			}
			await(competing)
			releaseOnce.Do(func() { close(release) })
			var prepared prepareResult
			select {
			case prepared = <-prepareDone:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			var claimErr error
			select {
			case claimErr = <-claimDone:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if prepared.execution != nil {
				defer func() { _ = prepared.execution.Abandon(backupasset.ErrPublicationSessionAbandoned) }()
			}
			if ordering == "publication-first" {
				if prepared.err != nil || prepared.execution == nil || prepared.execution.attempt.ParentRecoveryPointID != parent.ID || !errors.Is(claimErr, backupasset.ErrConflict) {
					t.Fatalf("publication-first prepare=%v claim=%v", prepared.err, claimErr)
				}
			} else if claimErr != nil || !errors.Is(prepared.err, backupasset.ErrConflict) {
				t.Fatalf("deletion-first claim=%v prepare=%v", claimErr, prepared.err)
			}
		})
	}
}
