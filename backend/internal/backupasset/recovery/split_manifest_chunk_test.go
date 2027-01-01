package recovery

import (
	"context"
	"strings"
	"testing"

	"xirang/backend/internal/model"
)

// Use a real consumed grant and active worker fences. No source observer is
// installed after admission: a block cannot reopen the point to authorize itself.
func TestSplitManifestChunkAuthoritySQLite(t *testing.T) {
	ctx := t.Context()
	f := newAuthorizationReceiptServiceFixture(t, AuthorizationReceiptExecute)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	granted, err := f.service.Authorize(ctx, f.request)
	must(err)
	c := newRecoveryWorkerCoordinator(t, f)
	claim, err := c.claimJob(ctx, granted.JobID, "chunk-test")
	must(err)
	_, err = c.PrepareFirstWrite(ctx, claim)
	must(err)
	c.liveRevalidator = nil
	db := f.db
	must(db.AutoMigrate(&model.Node{}, &model.SSHKey{}, &model.SystemSetting{}, &model.BackupAssetRecoveryDelivery{}))
	var job model.BackupAssetRecoveryJob
	must(db.Take(&job, "id = ?", claim.JobID).Error)
	s, _ := splitFixture9()
	s.X.NodeID, s.Y.NodeID = job.TargetNodeID, job.TargetNodeID+1
	for _, e := range []*splitEndpoint{&s.X, &s.Y} {
		node := model.Node{ID: e.NodeID, Name: e.Network.Node, Host: e.Network.Node + ".invalid", Username: "test", BackupDir: e.Network.Node, AuthType: "password", Password: "synthetic-test"}
		must(db.Save(&node).Error)
		candidate, err := guidedCapture(t, db, node.ID)
		must(err)
		e.NodeRevision, e.CredentialRevision = candidate.revisions.NodeRevision, candidate.revisions.CredentialRevision
	}
	must(db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", job.PlanID).UpdateColumn("database_target_node_id", s.Y.NodeID).Error)
	must(db.Model(&model.BackupAssetRecoveryNodeLease{}).Where("id = ?", claim.NodeLeaseID).UpdateColumn("database_node_id", s.Y.NodeID).Error)
	must(db.Create(&model.BackupAssetRecoveryDelivery{JobID: job.ID, RequesterID: f.request.RequesterID, Phase: "awaiting_files", Revision: 9, IntentDigest: strings.Repeat("a", 64)}).Error)
	launch := splitLaunch{target: s, claim: claim, coordinator: c, uploadRevision: 9, x: GuidedDeliveryRequest{PlanID: job.PlanID, PlanBindingDigest: job.PlanBindingDigest}}
	transfer := context.WithValue(ctx, splitUploadPermitKey{}, GuidedDeliveryPermit{request: launch.y, validate: launch.validateUploadChunk})
	for _, tc := range []struct {
		name   string
		model  any
		key    string
		id     any
		column string
		value  any
	}{
		{"grant revoked", &model.BackupAssetRecoveryGrant{}, "id", job.AuthorityGrantID, "revoked_at", f.now},
		{"application access revoked", &model.Node{}, "id", s.X.NodeID, "archived", true},
		{"database identity changed", &model.Node{}, "id", s.Y.NodeID, "username", "rotated"},
		{"source lease lost", &model.RecoveryPointLease{}, "id", claim.SourceFence.LeaseID, "lease_expires_at", f.now},
		{"Y released", &model.BackupAssetRecoveryNodeLease{}, "id", claim.NodeLeaseID, "database_node_id", 0},
		{"node fence lost", &model.BackupAssetRecoveryNodeLease{}, "id", claim.NodeLeaseID, "fence", claim.NodeFence + 1},
		{"attempt superseded", &model.BackupAssetRecoveryAttempt{}, "id", claim.AttemptID, "fence", claim.AttemptFence + 1},
		{"receipt advanced", &model.BackupAssetRecoveryDelivery{}, "job_id", job.ID, "revision", 10},
		{"job revision changed", &model.BackupAssetRecoveryJob{}, "id", job.ID, "transition_revision", job.TransitionRevision + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			c.db = tx
			defer func() {
				c.db = db
				if err := tx.Rollback().Error; err != nil {
					t.Fatal(err)
				}
			}()
			file := &blockedSplitWrite{started: make(chan struct{}), resume: make(chan struct{})}
			close(file.resume)
			writer := guidedObservedUploadWriter{ctx: transfer, file: file}
			if _, err := writer.Write([]byte("first")); err != nil {
				t.Fatal(err)
			}
			changed := tx.Model(tc.model).Where(tc.key+" = ?", tc.id).UpdateColumn(tc.column, tc.value)
			if changed.Error != nil || changed.RowsAffected != 1 {
				t.Fatalf("could not revoke: %v", changed.Error)
			}
			if n, err := writer.Write([]byte("second")); n != 0 || err == nil || file.writes.Load() != 1 {
				t.Fatal("stale permit wrote another chunk")
			}
		})
	}
}
