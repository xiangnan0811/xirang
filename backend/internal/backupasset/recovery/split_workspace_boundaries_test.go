package recovery

import (
	"context"
	"path"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
)

func cleanupRegistration(node uint, locator, revision string) settings.RecoveryTargetRootDefinition {
	return settings.RecoveryTargetRootDefinition{NodeID: node, RootID: "app-root", SafeLabel: "Application", Locator: locator, AuthorityRevision: strings.Repeat(revision, 32), RootObservationRevision: "original-observation", Policy: settings.RecoveryTargetRootPolicy{OverlapPolicyBinding: "exclusive"}}
}

// Use the real direct companion and registry so the SSH revision, path and
// leaf stay unchanged when only the root's permission is withdrawn.
func registerCleanupX(t *testing.T, f *recoveryResultLifecycleFixture, p *model.BackupAssetRecoveryPlan, s *splitTarget) {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var node model.Node
	must(f.db.First(&node, p.TargetNodeID).Error)
	node.Host, node.Username, node.AuthType, node.Password = "app.invalid", "operator", "password", "synthetic-only"
	must(f.db.Save(&node).Error)
	credential, err := guidedCapture(t, f.db, node.ID)
	must(err)
	parent := "/srv/allowed/site"
	s.X.Directory = path.Join(parent, "application")
	s.X.RootID = "guided-" + strings.Repeat("a", 25)
	s.X.NodeRevision, s.X.CredentialRevision = credential.revisions.NodeRevision, credential.revisions.CredentialRevision
	s.X.LocatorDigest, err = settings.RecoveryTargetRootLocatorDigest(node.ID, s.X.RootID, parent)
	must(err)
	s.X.RootRevision = guidedDirectRootRevision(s.X.LocatorDigest, s.X.Parent, "operator")
	must(f.db.Transaction(func(tx *gorm.DB) error {
		_, err := settings.NewService(tx).RegisterRecoveryTargetRootTx(ctx, tx, cleanupRegistration(node.ID, "/srv/allowed", "a"))
		if err != nil {
			return err
		}
		s.X.Registry, _, err = splitRegistry(ctx, tx, node.ID, parent)
		return err
	}))
	if !validDigest(s.X.Registry) {
		t.Fatal("missing registered root authority")
	}
	p.EncryptedTargetRootLocator, p.TargetRootID, p.RootRevision, p.RootLocatorDigest = parent, s.X.RootID, s.X.RootRevision, s.X.LocatorDigest
	p.CredentialScopeRevision, p.TargetBaseRevision = s.X.CredentialRevision, s.X.NodeRevision
	sealed, err := secure.EncryptString(parent)
	must(err)
	must(f.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id=?", p.ID).UpdateColumns(map[string]any{"conflict_policy": string(ConflictFailOnConflict), "encrypted_target_root_locator": sealed, "target_root_id": p.TargetRootID, "root_revision": p.RootRevision, "root_locator_digest": p.RootLocatorDigest, "credential_scope_revision": p.CredentialScopeRevision, "target_base_revision": p.TargetBaseRevision}).Error)
	must(f.db.Create(&model.BackupAssetGuidedTarget{PlanID: p.ID, TargetNodeID: p.TargetNodeID, TargetRootID: p.TargetRootID, EncryptedLeaf: "application", ParentDevice: s.X.Parent.Device, ParentInode: s.X.Parent.Inode, ParentMountID: s.X.Parent.MountID, CreatedAt: f.now}).Error)
	locator := guidedWorkspaceLocatorDirectory + "/" + f.job.ID
	key, err := f.service.workspaceKeys.Active(ctx, backupasset.KeyDomainRecoveryCleanupOwnership)
	must(err)
	marker := recoveryWorkspaceMarkerBindingDigest(key, f.job.ID, p.TargetRootID, p.RootRevision, locator, RecoveryWorkerClaim{WorkerID: f.job.WorkspaceOwner, AttemptFence: f.job.WorkspaceFence})
	encrypted, err := secure.EncryptString(locator)
	must(err)
	f.updateJob(t, map[string]any{"target_root_id": p.TargetRootID, "root_locator_digest": p.RootLocatorDigest, "encrypted_workspace_relative_locator": encrypted, "workspace_binding_digest": recoveryWorkspaceBindingDigest(*p, f.job.ID, locator), "workspace_marker_binding_digest": marker})
}

func TestSplitCleanupRejectsContradictoryProof(t *testing.T) {
	for _, defect := range []string{"publication", "identity", "file", "cleanup", "concurrent", "unconfirmed", "claim"} {
		t.Run(defect, func(t *testing.T) {
			_, s, _, r := splitWorkspaceCleanupFixture(t, newRecoveryResultLifecycleFixture(t), false)
			r.Split.Cleaned = true
			r.Split.Publication = &GuidedPublicationReceipt{Identity: r.Split.Payload.Identity}
			r.Split.PublicationDigest = s.ManifestDigest
			r.Publication = &GuidedPublicationReceipt{Identity: s.X.Parent}
			effect := guidedImportEffect(r.IntentDigest, s.Imports)
			r.PendingEffect = &effect
			r.EffectClaimDigest = s.SelectionDigest
			switch defect {
			case "publication":
				r.Split.PublicationDigest = ""
			case "identity":
				r.Split.Publication.Identity.Inode++
			case "file", "cleanup":
				r.PendingEffect = nil
				r.EffectClaimDigest = ""
				r.Split.Pending = defect
				r.Split.ClaimDigest = s.SelectionDigest
			case "concurrent":
				r.Split.Pending = "pg_verify"
				r.Split.ClaimDigest = s.SelectionDigest
			case "unconfirmed":
				r.Split.Cleaned = false
			case "claim":
				r.EffectClaimDigest = ""
			}
			if complete, err := splitCleanupEvidence(r); complete || err == nil {
				t.Fatalf("inconsistent proof accepted: %v", err)
			}
		})
	}
}

func TestSplitWorkspaceBoundariesSQLite(t *testing.T) {
	testSplitWorkspaceBoundaries(t, newRecoveryResultLifecycleFixture)
}
func TestSplitWorkspaceBoundariesPostgres(t *testing.T) {
	testSplitWorkspaceBoundaries(t, newRecoveryResultLifecyclePostgresFixture)
}
func testSplitWorkspaceBoundaries(t *testing.T, makeFixture func(*testing.T) *recoveryResultLifecycleFixture) {
	for _, scenario := range []string{"pg_import", "pg_verify", "compose_up", "unregistered", "moved", "replaced", "revoked_during_delete", "rotated_y"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			f := makeFixture(t)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			initial, s, d, r := splitWorkspaceCleanupFixture(t, f, true)
			f.releaseWorkspaceCleanupForRetry(t, initial)
			f.setWorkspaceCleanupPhase(t, CleanupPhaseClaimed)
			r.Split.Cleaned = true
			r.Split.Publication = &GuidedPublicationReceipt{Identity: r.Split.Payload.Identity}
			r.Split.PublicationDigest = strings.Repeat("e", 64)
			r.Publication = &GuidedPublicationReceipt{Identity: s.X.Parent}
			effect := guidedImportEffect(r.IntentDigest, s.Imports)
			if scenario != "pg_import" {
				r.Database = &GuidedLaunchEffectReceipt{Effect: effect, PGImported: []string{s.Imports[0].SHA256}, PGIdentities: []string{s.ManifestDigest}, PGContainers: []string{s.SelectionDigest}}
			}
			unknown := false
			switch scenario {
			case "pg_import":
				r.PendingEffect = &effect
				r.EffectClaimDigest = s.ManifestDigest
				unknown = true
			case "pg_verify":
				must(r.beginSplitProbe("starting", *r.Database, s.ManifestDigest))
				unknown = true
			case "compose_up":
				r.Split.Verified = true
				r.PendingEffect = &GuidedLaunchEffect{Kind: GuidedLaunchComposeUp, EffectID: framedDigest("xirang/recovery/guided-launch-effect/v1", r.IntentDigest, d.JobID, "compose_up", "")}
				r.EffectClaimDigest = s.ManifestDigest
				unknown = true
			}
			phase, failure := d.Phase, d.FailureCode
			if unknown {
				phase, failure = "unknown", "dispatch_unknown"
			}
			must(f.db.Transaction(func(tx *gorm.DB) error {
				return saveGuidedDeliveryTx(ctx, tx, d, phase, r, s.ManifestDigest, &f.now, failure, f.now)
			}))
			var before model.BackupAssetRecoveryDelivery
			must(f.db.Take(&before, "job_id=?", d.JobID).Error)
			if unknown {
				if lost, known := GuidedReceiptDispatchUnknown(before); !known || !lost {
					t.Fatal("missing original dispatch evidence")
				}
			}
			if scenario == "rotated_y" {
				must(f.db.Model(&model.Node{}).Where("id=?", s.Y.NodeID).Update("username", "rotated").Error)
			}
			f.service.splitCleanup = func(context.Context, GuidedDeliveryPermit, GuidedDeliveryRequest, []byte, *splitDeliveryReceipt) error {
				t.Fatal("already-cleaned Y received another request")
				return nil
			}
			credential := func() error {
				return f.db.Transaction(func(tx *gorm.DB) error {
					_, err := capturePersistedGuidedCredentialTx(ctx, tx, f.job.PlanID, s.X.NodeID, TargetPurposeCleanup, f.now)
					return err
				})
			}
			revoke := func() {
				t.Helper()
				must(f.db.Transaction(func(tx *gorm.DB) error {
					if err := lockRecoveryTargetRootAuthorityNode(ctx, tx, s.X.NodeID); err != nil {
						return err
					}
					registry := settings.NewService(tx)
					if err := registry.DeleteRecoveryTargetRootTx(ctx, tx, s.X.NodeID, "app-root"); err != nil {
						return err
					}
					if scenario == "moved" || scenario == "replaced" {
						root := "/srv/elsewhere"
						if scenario == "replaced" {
							root = "/srv/allowed"
						}
						_, err := registry.RegisterRecoveryTargetRootTx(ctx, tx, cleanupRegistration(s.X.NodeID, root, "b"))
						return err
					}
					return nil
				}))
			}
			must(credential())
			denyEarly := scenario == "unregistered" || scenario == "moved" || scenario == "replaced"
			if denyEarly {
				revoke()
				if credential() == nil {
					t.Fatal("stale X credential opened")
				}
			}
			drained, _ := f.prepareWorkspaceCleanupDrained(t, "after-expiry")
			checked, err := f.service.ValidateRecoveryWorkspaceCleanup(ctx, drained)
			if denyEarly {
				if err == nil || f.target.removeCalls != 0 || f.target.removeMutations != 0 {
					t.Fatal("withdrawn root authorized cleanup")
				}
				var job model.BackupAssetRecoveryJob
				must(f.db.First(&job, "id=?", d.JobID).Error)
				if job.WorkspaceCleanupRetryAt == nil || job.WorkspacePhase != string(WorkspacePhaseCleanupDue) || job.WorkspaceCleanupOwner != "" {
					t.Fatal("withdrawal did not preserve retryable evidence")
				}
				return
			}
			must(err)
			f.target.plannedMutations = 1
			f.target.removal = OwnedJobDirRemoval{Complete: true, ProgressDigest: framedDigest("removed", d.JobID)}
			if scenario == "revoked_during_delete" {
				f.target.beforeRemoveMutation = func(_ int, _ TargetCleanupPermit, _ RemoveOwnedJobDirRequest) { revoke() }
			}
			f.now = f.now.Add(time.Minute)
			progress, err := f.service.AdvanceRecoveryWorkspaceCleanup(ctx, checked)
			if scenario == "revoked_during_delete" {
				if err == nil || f.target.removeCalls != 1 || f.target.removeMutations != 0 {
					t.Fatalf("late revocation not enforced: %v", err)
				}
				return
			}
			if err != nil || progress.Phase != CleanupPhaseDeleted || f.target.removeMutations != 1 {
				t.Fatalf("X removal %+v %v", progress, err)
			}
			checked.Phase = CleanupPhaseDeleted
			f.now = f.now.Add(time.Minute)
			restarted := *f.service
			progress, err = restarted.AdvanceRecoveryWorkspaceCleanup(ctx, checked)
			if err != nil || progress.Phase != CleanupPhaseTombstoned || !progress.Complete {
				t.Fatalf("cleanup still pending: %+v %v", progress, err)
			}
			var job model.BackupAssetRecoveryJob
			must(f.db.First(&job, "id=?", d.JobID).Error)
			if job.WorkspacePhase != string(WorkspacePhaseCleaned) || job.WorkspaceCleanupRetryAt != nil || job.WorkspaceCleanupOwner != "" {
				t.Fatal("workspace not settled")
			}
			var after model.BackupAssetRecoveryDelivery
			must(f.db.Take(&after, "job_id=?", d.JobID).Error)
			if after.Revision != before.Revision || after.EncryptedExecutionReceipts != before.EncryptedExecutionReceipts || after.FailureCode != before.FailureCode || after.Phase != before.Phase {
				t.Fatal("cleanup rewrote outcome")
			}
			if unknown {
				if lost, known := GuidedReceiptDispatchUnknown(after); !known || !lost {
					t.Fatal("cleanup cleared pending launch")
				}
			}
			if _, err := restarted.ClaimWorkspaceCleanup(ctx, ClaimRecoveryWorkspaceCleanupRequest{JobID: d.JobID, WorkerID: "no-repeat"}); err == nil {
				t.Fatal("cleaned job was re-claimed")
			}
		})
	}
}
