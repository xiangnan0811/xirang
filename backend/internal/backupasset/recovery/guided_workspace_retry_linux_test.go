//go:build linux

package recovery

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
	"xirang/backend/internal/sshutil"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/sys/unix"
)

// Exercise the direct parent probe and its exit-42 directory check followed
// by a real SFTP Lstat. The remote job was only reserved before the crash.
func TestGuidedDirectCleanupMissingReservedWorkspace(t *testing.T) {
	t.Run("first missing observation", func(t *testing.T) { testGuidedMissingWorkspace(t, false) })
	t.Run("due missing recheck", func(t *testing.T) { testGuidedMissingWorkspace(t, true) })
}

func testGuidedMissingWorkspace(t *testing.T, recheck bool) {
	t.Helper()
	f := newRecoveryResultLifecycleFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := f.db.AutoMigrate(&model.BackupAssetGuidedTarget{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	password := rand.Text()
	addr, hostKey, sessions, subsystems := guidedObservationSSHServer(t, &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, got []byte) (*ssh.Permissions, error) {
		if string(got) != password {
			return nil, errors.New("wrong fixture credential")
		}
		return nil, nil
	}})
	known := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(known, []byte(knownhosts.Line([]string{addr.String()}, hostKey)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_KNOWN_HOSTS_PATH", known)
	node := model.Node{ID: 3, Name: "cleanup", Host: "127.0.0.1", Port: addr.Port, Username: "test", AuthType: "password", Password: password}
	if err := f.db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	candidate, err := guidedCapture(t, f.db, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := newRecoverySourceStrictKnownHostVerifier(known)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifier.Verify(addr.String(), addr, hostKey); err != nil {
		t.Fatal(err)
	}
	host, ok := recoverySourceAuthenticatedNodeIdentity(verifier.Proof(), node.ID, addr.String())
	if !ok {
		t.Fatal("missing authenticated host")
	}
	parent := t.TempDir()
	privateRoot := filepath.Join(parent, guidedWorkspaceLocatorDirectory)
	if err := os.Mkdir(privateRoot, 0700); err != nil {
		t.Fatal(err)
	}
	var stat unix.Stat_t
	var mount unix.Statx_t
	if err := unix.Stat(parent, &stat); err != nil {
		t.Fatal(err)
	}
	if err := unix.Statx(unix.AT_FDCWD, parent, 0, unix.STATX_MNT_ID, &mount); err != nil {
		t.Fatal(err)
	}
	identity := recoverytarget.Identity{Device: uint64(stat.Dev), Inode: stat.Ino, MountID: mount.Mnt_id}
	var plan model.BackupAssetRecoveryPlan
	if err := f.db.Where("id = ?", f.job.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	plan.TargetNodeID = node.ID
	plan.TargetRootID = "guided-" + strings.Repeat("a", 25)
	plan.RootLocatorDigest, err = settings.RecoveryTargetRootLocatorDigest(node.ID, plan.TargetRootID, parent)
	if err != nil {
		t.Fatal(err)
	}
	plan.RootRevision = guidedDirectRootRevision(plan.RootLocatorDigest, identity, host)
	encryptedParent, err := secure.EncryptString(parent)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", plan.ID).UpdateColumns(map[string]any{
		"endpoint": GuidedPlanEndpoint, "conflict_policy": string(ConflictFailOnConflict), "target_node_id": node.ID, "target_root_id": plan.TargetRootID,
		"encrypted_target_root_locator": encryptedParent, "root_locator_digest": plan.RootLocatorDigest, "root_revision": plan.RootRevision,
		"target_base_revision": candidate.revisions.NodeRevision, "credential_scope_revision": candidate.revisions.CredentialRevision,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&model.BackupAssetGuidedTarget{PlanID: plan.ID, TargetNodeID: node.ID, TargetRootID: plan.TargetRootID, EncryptedLeaf: "restored", ParentDevice: identity.Device, ParentInode: identity.Inode, ParentMountID: identity.MountID, CreatedAt: f.now}).Error; err != nil {
		t.Fatal(err)
	}
	workspace := guidedWorkspaceLocatorDirectory + "/" + f.job.ID
	encryptedWorkspace, err := secure.EncryptString(workspace)
	if err != nil {
		t.Fatal(err)
	}
	key, err := f.service.workspaceKeys.Active(ctx, backupasset.KeyDomainRecoveryCleanupOwnership)
	if err != nil {
		t.Fatal(err)
	}
	marker := recoveryWorkspaceMarkerBindingDigest(key, f.job.ID, plan.TargetRootID, plan.RootRevision, workspace, RecoveryWorkerClaim{WorkerID: f.job.WorkspaceOwner, AttemptFence: f.job.WorkspaceFence})
	if err := f.db.Model(&model.BackupAssetRecoveryAttempt{}).Where("job_id = ?", f.job.ID).UpdateColumns(map[string]any{"state": string(AttemptStateLost), "mutation_armed": true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&model.BackupAssetRecoveryJobItem{}).Where("job_id = ?", f.job.ID).UpdateColumns(map[string]any{"outcome": "", "bytes_written": 0, "verified_size": 0, "verified_digest": ""}).Error; err != nil {
		t.Fatal(err)
	}
	if realNow := time.Now().UTC(); realNow.After(f.now) {
		f.now = realNow
	}
	f.updateJob(t, map[string]any{
		"state": string(JobStateNeedsAttention), "failure_category": "guided_delivery_failed", "target_node_id": node.ID, "target_root_id": plan.TargetRootID, "root_locator_digest": plan.RootLocatorDigest,
		"encrypted_workspace_relative_locator": encryptedWorkspace, "workspace_binding_digest": recoveryWorkspaceBindingDigest(plan, f.job.ID, workspace), "workspace_marker_binding_digest": marker,
		"workspace_marker_validation_attempt_id": "", "workspace_marker_validation_attempt_fence": 0, "workspace_marker_validation_node_fence": 0,
		"workspace_phase": string(WorkspacePhaseCleanupDue), "workspace_cleanup_phase": string(CleanupPhaseDrained), "workspace_cleanup_attempt": 2772, "workspace_cleanup_fence": 2772, "updated_at": f.now,
	})
	if recheck {
		f.updateJob(t, map[string]any{
			"workspace_cleanup_reason": "workspace_missing", "workspace_cleanup_retry_at": f.now,
			"updated_at": f.now.Add(-8 * time.Hour),
		})
	}
	now := func() time.Time { return f.now }
	f.service.target, err = NewProductionTarget(ProductionTargetDependencies{DB: f.db, Revisions: &recoveryNodeRevisionSourceFake{}, Dialer: sshutil.NewNodeDialer(f.db), WorkspaceKeys: f.service.workspaceKeys, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	request := ClaimRecoveryWorkspaceCleanupRequest{JobID: f.job.ID, WorkerID: "restart"}
	claim, err := f.service.ClaimWorkspaceCleanup(ctx, request)
	if err != nil || claim.Phase != CleanupPhaseDrained || claim.CleanupAttempt != 2773 {
		t.Fatalf("claim: %v %v", claim.Phase, err)
	}
	_, err = f.service.ValidateRecoveryWorkspaceCleanup(ctx, claim)
	assertSanitizedCleanupValidationFailure(t, err)
	api := APIService{db: f.db, now: now}
	job, err := api.ProjectJob(ctx, plan.RequesterID, f.job.ID)
	if recheck {
		if err != nil || job.WorkspaceCleanup == nil || job.WorkspaceCleanup.Status != "stopped" || job.WorkspaceCleanup.Reason != "workspace_missing" || job.WorkspaceCleanup.RetryAt != nil || job.State != JobStateNeedsAttention || job.FailureCategory != RecoveryPublicFailureGuidedDeliveryFailed || job.Progress.CompletedItems != 0 {
			t.Fatalf("unverified cleanup: %v %v", job.WorkspaceCleanup, err)
		}
		if sessions.Load() < 3 || subsystems.Load() != 1 {
			t.Fatal("stop requires a fresh remote observation")
		}
		var stopped model.BackupAssetRecoveryJob
		if err := f.db.Where("id = ?", f.job.ID).Take(&stopped).Error; err != nil {
			t.Fatal(err)
		}
		if !emptyRecoveryMarkerValidation(stopped) || stopped.WorkspaceMarkerBindingDigest != marker || stopped.WorkspaceCleanupAttempt != 2773 || stopped.WorkspaceCleanupReason != "workspace_missing" || stopped.WorkspaceCleanupRetryAt != nil || stopped.WorkspaceCleanupPhase != string(CleanupPhaseDrained) || stopped.WorkspacePhase != string(WorkspacePhaseCleanupDue) || stopped.WorkspaceCleanupOwner != "" || stopped.WorkspaceCleanupNodeLeaseID != nil || !stopped.UpdatedAt.Equal(f.now) {
			t.Fatal("missing stop evidence or retained lease")
		}
		restarted := *f.service
		f.now = f.now.Add(30 * 24 * time.Hour)
		if due, err := restarted.ListScheduledCleanupCandidates(ctx, 1); err != nil || len(due) != 0 {
			t.Fatalf("stopped job scheduled: %v %v", due, err)
		}
		if _, err := restarted.ClaimWorkspaceCleanup(ctx, request); !errors.Is(err, ErrRecoveryResultCleanupConflict) {
			t.Fatalf("stopped job claimed: %v", err)
		}
		if entries, err := os.ReadDir(privateRoot); err != nil || len(entries) != 0 {
			t.Fatalf("private root changed after stop: %v", err)
		}
		return
	}
	if err != nil || job.WorkspaceCleanup == nil || job.WorkspaceCleanup.Reason != "workspace_missing" || job.WorkspaceCleanup.Status != "retry" || job.WorkspaceCleanup.RetryAt == nil || !job.WorkspaceCleanup.RetryAt.Equal(f.now.Add(8*time.Hour)) || job.State != JobStateNeedsAttention || job.FailureCategory != RecoveryPublicFailureGuidedDeliveryFailed || job.Progress.CompletedItems != 0 {
		t.Fatalf("job: %v cleanup=%+v state=%s sessions=%d sftp=%d", err, job.WorkspaceCleanup, job.State, sessions.Load(), subsystems.Load())
	}
	if sessions.Load() < 3 || subsystems.Load() != 1 {
		t.Fatal("direct SSH parent, directory and SFTP probes required")
	}
	restarted := *f.service
	f.now = job.WorkspaceCleanup.RetryAt.Add(-time.Microsecond)
	if due, err := restarted.ListScheduledCleanupCandidates(ctx, 1); err != nil || len(due) != 0 {
		t.Fatalf("premature schedule: %v %v", due, err)
	}
	if _, err := restarted.ClaimWorkspaceCleanup(ctx, request); !errors.Is(err, ErrRecoveryResultCleanupConflict) {
		t.Fatalf("premature claim: %v", err)
	}
	var stored model.BackupAssetRecoveryJob
	if err := f.db.Where("id = ?", f.job.ID).Take(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if !emptyRecoveryMarkerValidation(stored) || stored.WorkspaceMarkerBindingDigest != marker || stored.WorkspaceCleanupAttempt != 2773 || stored.WorkspacePhase != string(WorkspacePhaseCleanupDue) || stored.WorkspaceCleanupPhase != string(CleanupPhaseDrained) || stored.WorkspaceCleanupOwner != "" {
		t.Fatal("missing workspace advanced cleanup or rewrote ownership evidence")
	}
	if entries, err := os.ReadDir(privateRoot); err != nil || len(entries) != 0 {
		t.Fatalf("private root changed: %v", err)
	}
	f.now = *job.WorkspaceCleanup.RetryAt
	if due, err := restarted.ListScheduledCleanupCandidates(ctx, 1); err != nil || len(due) != 1 || due[0].ID != f.job.ID {
		t.Fatalf("missing due retry: %v %v", due, err)
	}
}
