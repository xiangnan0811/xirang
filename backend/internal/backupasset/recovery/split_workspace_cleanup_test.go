package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
)

func splitWorkspaceCleanupFixture(t *testing.T, fixture *recoveryResultLifecycleFixture, registered bool) (RecoveryWorkspaceCleanupClaim, *splitTarget, model.BackupAssetRecoveryDelivery, guidedReceipts) {
	t.Helper()
	ctx := context.Background()
	if err := fixture.db.AutoMigrate(&model.Node{}, &model.SSHKey{}, &model.SystemSetting{}, &model.BackupAssetGuidedTarget{}, &model.BackupAssetRecoverySplitTarget{}, &model.BackupAssetRecoveryDelivery{}); err != nil {
		t.Fatal(err)
	}
	fixture.prepareWorkspaceCleanupDue(t)
	claim, err := fixture.service.ClaimWorkspaceCleanup(ctx, ClaimRecoveryWorkspaceCleanupRequest{JobID: fixture.job.ID, WorkerID: "split-cleanup"})
	if err != nil {
		t.Fatal(err)
	}
	fixture.setWorkspaceCleanupPhase(t, CleanupPhaseDeleted)
	claim.Phase = CleanupPhaseDeleted
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", fixture.job.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	s, _ := splitFixture9()
	s.X.NodeID = plan.TargetNodeID
	s.Y.NodeID = plan.TargetNodeID + 10000
	s.X.Directory = path.Join(plan.EncryptedTargetRootLocator, "application")
	s.X.RootID, s.X.RootRevision = plan.TargetRootID, plan.RootRevision
	s.SelectionDigest = plan.SelectionDigest
	if registered {
		registerCleanupX(t, fixture, &plan, s)
	}
	node := model.Node{ID: s.Y.NodeID, Name: "split-cleanup-y", Host: "split-cleanup.invalid", Username: "tester", AuthType: "password", Password: "test-only"}
	if err := fixture.db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	candidate, err := guidedCapture(t, fixture.db, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.Y.NodeRevision, s.Y.CredentialRevision = candidate.revisions.NodeRevision, candidate.revisions.CredentialRevision
	s.Y.RootID = "guided-" + strings.Repeat("a", 25)
	s.Y.LocatorDigest, err = settings.RecoveryTargetRootLocatorDigest(node.ID, s.Y.RootID, path.Dir(s.Y.Directory))
	if err != nil {
		t.Fatal(err)
	}
	s.Y.RootRevision = guidedDirectRootRevision(s.Y.LocatorDigest, s.Y.Parent, "tester")
	plan.Endpoint, plan.DatabaseTargetNodeID = GuidedPlanEndpoint, s.Y.NodeID
	if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", plan.ID).Updates(map[string]any{"endpoint": plan.Endpoint, "database_target_node_id": plan.DatabaseTargetNodeID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.BackupAssetRecoveryNodeLease{}).Where("id = ?", claim.NodeLeaseID).UpdateColumn("database_node_id", s.Y.NodeID).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Transaction(func(tx *gorm.DB) error {
		data, err := jsonMarshalSplitCleanup(s)
		if err != nil {
			return err
		}
		return StoreSplitTargetTx(tx, model.BackupAssetRecoverySplitTarget{PlanID: plan.ID, TargetNodeID: s.Y.NodeID, BindingDigest: plan.BindingDigest, Evidence: data, CreatedAt: plan.CreatedAt})
	}); err != nil {
		t.Fatal(err)
	}
	var job model.BackupAssetRecoveryJob
	if err := fixture.db.Where("id = ?", claim.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	intent, err := guidedDeliveryIntentDigest(plan, job, "application", s.ManifestDigest, "compose", "database")
	if err != nil {
		t.Fatal(err)
	}
	r := guidedReceipts{Version: 1, IntentDigest: intent, Management: "compose", DatabaseScope: "database", Split: &splitDeliveryReceipt{TargetDigest: s.digest(), Directory: s.Y.Directory, NetworkID: s.Y.Network.ID, NodeID: s.Y.NodeID}}
	identity := s.Y.Parent
	r.Split.Workspace, r.Split.Marker = true, strings.Repeat("a", 64)
	r.Split.Inspection = &GuidedDeliveryInspection{Identity: recoverytarget.IdentitySet{Root: identity, Parent: identity}}
	r.Split.Payload = &GuidedPayloadReceipt{Identity: identity}
	d := model.BackupAssetRecoveryDelivery{JobID: job.ID, RequesterID: 1, StartIdempotencyKeyDigest: strings.Repeat("1", 64), StartIntentDigest: strings.Repeat("2", 64), StartProofDigest: strings.Repeat("3", 64), StartSessionDigest: strings.Repeat("4", 64), IntentDigest: intent, EncryptedDestination: "application", LaunchManifestDigest: s.ManifestDigest, Phase: "failed", FailureCode: "launch_failed", Revision: 1, CreatedAt: fixture.now, UpdatedAt: fixture.now}
	d = readinessEncode(t, d, r)
	if err := fixture.db.Create(&d).Error; err != nil {
		t.Fatal(err)
	}
	return claim, s, d, r
}

func jsonMarshalSplitCleanup(s *splitTarget) (string, error) {
	data, err := json.Marshal(s)
	return string(data), err
}

func testSplitWorkspaceCleanup(t *testing.T, fixture *recoveryResultLifecycleFixture, scenario string) {
	t.Helper()
	ctx := context.Background()
	claim, target, d, r := splitWorkspaceCleanupFixture(t, fixture, false)
	store := func() {
		t.Helper()
		encoded := readinessEncode(t, d, r)
		sealed, err := secure.EncryptIfNeeded(encoded.EncryptedExecutionReceipts)
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.db.Model(&model.BackupAssetRecoveryDelivery{}).Where("job_id = ?", d.JobID).Update("encrypted_execution_receipts", sealed).Error; err != nil {
			t.Fatal(err)
		}
	}
	switch scenario {
	case "published":
		r.Split.Publication = &GuidedPublicationReceipt{Identity: r.Split.Payload.Identity}
		r.Split.PublicationDigest = strings.Repeat("c", 64)
		store()
	case "unattempted":
		r.Split.Workspace, r.Split.Marker, r.Split.Inspection, r.Split.Payload = false, "", nil, nil
		store()
	case "already-cleaned", "cleaned-credential-changed":
		r.Split.Cleaned = true
		store()
		if scenario == "cleaned-credential-changed" {
			if err := fixture.db.Model(&model.Node{}).Where("id = ?", target.Y.NodeID).Update("username", "changed").Error; err != nil {
				t.Fatal(err)
			}
		}
	case "pending-write":
		r.Split.Pending, r.Split.ClaimDigest = "prepare", strings.Repeat("b", 64)
		store()
	case "pending-cleanup":
		r.Split.Pending, r.Split.ClaimDigest = "cleanup", strings.Repeat("b", 64)
		store()
	case "credential-changed":
		if err := fixture.db.Model(&model.Node{}).Where("id = ?", target.Y.NodeID).Update("username", "changed").Error; err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	fixture.service.splitCleanup = func(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, marker []byte, receipt *splitDeliveryReceipt) error {
		calls++
		if request.NodeID != target.Y.NodeID || receipt.Marker != r.Split.Marker || receipt.Payload == nil || len(marker) != 0 {
			t.Fatal("cleanup dispatched with wrong target or evidence")
		}
		if err := permit.Validate(ctx, request); err != nil {
			t.Fatalf("permit: %v", err)
		}
		if scenario == "lost" {
			return errors.New("lost response")
		}
		return nil
	}
	err := fixture.service.confirmSplitCleanup(ctx, claim)
	wantCalls := 0
	if scenario == "success" || scenario == "published" || scenario == "lost" {
		wantCalls = 1
	}
	if calls != wantCalls {
		t.Fatalf("dispatches=%d want %d (err=%v)", calls, wantCalls, err)
	}
	if scenario == "pending-write" || scenario == "pending-cleanup" || scenario == "lost" {
		if !errors.Is(err, ErrGuidedDeliveryUnknown) {
			t.Fatalf("unknown dispatch accepted: %v", err)
		}
	} else if scenario == "credential-changed" {
		if err == nil {
			t.Fatal("changed Y credential accepted")
		}
	} else if err != nil {
		t.Fatal(err)
	}
	guard := func() error {
		return fixture.db.Transaction(func(tx *gorm.DB) error {
			var job model.BackupAssetRecoveryJob
			var node model.BackupAssetRecoveryNodeLease
			if err := tx.Where("id = ?", claim.JobID).Take(&job).Error; err != nil {
				return err
			}
			if err := tx.Where("id = ?", claim.NodeLeaseID).Take(&node).Error; err != nil {
				return err
			}
			return splitCleanupConfirmedTx(ctx, tx, job, node)
		})
	}
	if err := guard(); (scenario == "success" || scenario == "published" || scenario == "unattempted" || scenario == "already-cleaned" || scenario == "cleaned-credential-changed") != (err == nil) {
		t.Fatalf("final evidence guard: %v", err)
	}
	if scenario == "success" || scenario == "lost" {
		err = fixture.service.confirmSplitCleanup(ctx, claim)
		if calls != 1 || (scenario == "success" && err != nil) || (scenario == "lost" && !errors.Is(err, ErrGuidedDeliveryUnknown)) {
			t.Fatalf("repeat: calls=%d err=%v", calls, err)
		}
	}
	var after model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", d.JobID).Take(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after.Phase != d.Phase || after.FailureCode != d.FailureCode || after.PublicationEvidenceDigest != d.PublicationEvidenceDigest {
		t.Fatal("cleanup changed terminal delivery")
	}
	stored, err := readGuidedReceipts(after)
	if err != nil {
		t.Fatal(err)
	}
	if scenario == "published" && (stored.Split.Publication == nil || stored.Split.PublicationDigest != r.Split.PublicationDigest) {
		t.Fatal("cleanup removed published evidence")
	}
}

func TestSplitCleanupCompletesOnlyAfterBothTargets(t *testing.T) {
	for _, scenario := range []string{"rotated-y", "revoked-x", "unconfirmed-y", "pending-file", "uploaded-y"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			f := newRecoveryResultLifecycleFixture(t)
			initial, s, d, r := splitWorkspaceCleanupFixture(t, f, false)
			if err := f.db.FirstOrCreate(&model.Node{ID: s.X.NodeID, Name: "cleanup-app", Host: "app.invalid", Username: "tester", BackupDir: "app"}).Error; err != nil {
				t.Fatal(err)
			}
			// Hand off the previous lease. The next cleanup must acquire both
			// nodes from scratch, not rely on an old worker's credentials.
			f.releaseWorkspaceCleanupForRetry(t, initial)
			f.setWorkspaceCleanupPhase(t, CleanupPhaseClaimed)
			if scenario == "rotated-y" || scenario == "revoked-x" {
				r.Split.Cleaned = true
				r.Split.Publication = &GuidedPublicationReceipt{Identity: r.Split.Payload.Identity}
				r.Split.PublicationDigest = strings.Repeat("c", 64)
				if err := f.db.Model(&model.Node{}).Where("id=?", s.Y.NodeID).Update("username", "rotated").Error; err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "pending-file" {
				r.Split.Pending = strings.Repeat("7", 64)
				r.Split.ClaimDigest = strings.Repeat("8", 64)
			}
			if scenario == "uploaded-y" {
				r.Split.Files = map[string]bool{strings.Repeat("f", 64): true}
			}
			sealed, err := secure.EncryptIfNeeded(readinessEncode(t, d, r).EncryptedExecutionReceipts)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.db.Model(&model.BackupAssetRecoveryDelivery{}).Where("job_id=?", d.JobID).UpdateColumn("encrypted_execution_receipts", sealed).Error; err != nil {
				t.Fatal(err)
			}
			calls := 0
			f.service.splitCleanup = func(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, _ []byte, receipt *splitDeliveryReceipt) error {
				calls++
				if request.NodeID != s.Y.NodeID || receipt.Marker != r.Split.Marker || receipt.Payload == nil {
					t.Fatal("wrong Y workspace")
				}
				if err := permit.Validate(ctx, request); err != nil {
					return err
				}
				if scenario == "unconfirmed-y" {
					return ErrGuidedDeliveryUnknown
				}
				return nil
			}
			drained, _ := f.prepareWorkspaceCleanupDrained(t, "second-owner")
			if scenario == "revoked-x" {
				f.target.err = ErrInvalidTargetPermit
			}
			validated, err := f.service.ValidateRecoveryWorkspaceCleanup(ctx, drained)
			if scenario == "revoked-x" {
				if err == nil || f.target.removeCalls != 0 || calls != 0 {
					t.Fatal("lost X access allowed removal")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			f.target.removal = OwnedJobDirRemoval{Complete: true, ProgressDigest: framedDigest("cleanup-x", d.JobID)}
			f.target.plannedMutations = 1
			f.now = f.now.Add(time.Minute)
			progress, err := f.service.AdvanceRecoveryWorkspaceCleanup(ctx, validated)
			if err != nil || progress.Phase != CleanupPhaseDeleted || f.target.removeCalls != 1 {
				t.Fatalf("X removal=%+v err=%v", progress, err)
			}
			validated.Phase = CleanupPhaseDeleted
			f.now = f.now.Add(time.Minute)
			progress, err = f.service.AdvanceRecoveryWorkspaceCleanup(ctx, validated)
			var job model.BackupAssetRecoveryJob
			if loadErr := f.db.First(&job, "id = ?", d.JobID).Error; loadErr != nil {
				t.Fatal(loadErr)
			}
			if scenario == "unconfirmed-y" || scenario == "pending-file" {
				if err == nil || job.WorkspacePhase != string(WorkspacePhaseCleanupDue) || job.WorkspaceCleanupRetryAt == nil || job.WorkspaceCleanupReason != "unconfirmed" || job.WorkspaceCleanupOwner != "" {
					t.Fatalf("unconfirmed Y lost: err=%v phase=%s reason=%s", err, job.WorkspacePhase, job.WorkspaceCleanupReason)
				}
			} else if err != nil || progress.Phase != CleanupPhaseTombstoned || job.WorkspacePhase != string(WorkspacePhaseCleaned) {
				t.Fatalf("finalize=%+v err=%v phase=%s", progress, err, job.WorkspacePhase)
			}
			want := 0
			if scenario == "uploaded-y" || scenario == "unconfirmed-y" {
				want = 1
			}
			if calls != want {
				t.Fatalf("unexpected Y dispatch count %d", calls)
			}
		})
	}
}

func TestSplitWorkspaceCleanupSingleNode(t *testing.T) {
	fixture := newRecoveryResultLifecycleFixture(t)
	fixture.prepareWorkspaceCleanupDue(t)
	claim, err := fixture.service.ClaimWorkspaceCleanup(context.Background(), ClaimRecoveryWorkspaceCleanupRequest{JobID: fixture.job.ID, WorkerID: "single-cleanup"})
	if err != nil {
		t.Fatal(err)
	}
	fixture.setWorkspaceCleanupPhase(t, CleanupPhaseDeleted)
	claim.Phase = CleanupPhaseDeleted
	if err := fixture.service.confirmSplitCleanup(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Transaction(func(tx *gorm.DB) error {
		var job model.BackupAssetRecoveryJob
		var node model.BackupAssetRecoveryNodeLease
		if err := tx.Where("id = ?", claim.JobID).Take(&job).Error; err != nil {
			return err
		}
		if err := tx.Where("id = ?", claim.NodeLeaseID).Take(&node).Error; err != nil {
			return err
		}
		return splitCleanupConfirmedTx(context.Background(), tx, job, node)
	}); err != nil {
		t.Fatal(err)
	}
}
func TestSplitWorkspaceCleanup(t *testing.T) {
	for _, scenario := range []string{"success", "published", "lost", "unattempted", "already-cleaned", "cleaned-credential-changed", "pending-write", "pending-cleanup", "credential-changed"} {
		t.Run(scenario, func(t *testing.T) { testSplitWorkspaceCleanup(t, newRecoveryResultLifecycleFixture(t), scenario) })
	}
}

func TestSplitWorkspaceCleanupPostgres(t *testing.T) {
	for _, scenario := range []string{"success", "published", "lost", "unattempted", "already-cleaned", "cleaned-credential-changed", "pending-write", "pending-cleanup", "credential-changed"} {
		t.Run(scenario, func(t *testing.T) {
			testSplitWorkspaceCleanup(t, newRecoveryResultLifecyclePostgresFixture(t), scenario)
		})
	}
}
