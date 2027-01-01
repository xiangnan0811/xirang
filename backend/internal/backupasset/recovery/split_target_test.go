package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

func TestSplitTargetEvidenceAndCleanup(t *testing.T) {
	db := guidedCredentialDB(t)
	if err := db.AutoMigrate(&model.SystemSetting{}, &model.BackupAssetRecoveryPlan{}, &model.BackupAssetRecoverySplitTarget{}, &model.BackupAssetRecoveryNodeLease{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	makeSide := func(id uint, node, peer, engine string) splitEndpoint {
		t.Helper()
		row := model.Node{ID: id, Name: node, BackupDir: node, Host: node + ".invalid", Username: "example", AuthType: "password", Password: "fixture-only"}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		c, err := guidedCapture(t, db, id)
		if err != nil {
			t.Fatal(err)
		}
		network := recoverytarget.PGNetwork{ID: strings.Repeat("n", 25), Name: "fixture-only", Node: strings.Repeat(node, 25), Peer: strings.Repeat(peer, 25), Engine: strings.Repeat(engine, 64), Digest: strings.Repeat("a", 64), Cluster: strings.Repeat("s", 25), Platform: "linux/amd64"}
		return splitEndpoint{NodeID: id, Directory: "/restore/" + node, RootID: strings.Repeat(node, 32), RootRevision: strings.Repeat("1", 64), NodeRevision: c.revisions.NodeRevision, CredentialRevision: c.revisions.CredentialRevision, Network: network}
	}
	s := splitTarget{X: makeSide(12, "x", "y", "e"), Y: makeSide(8, "y", "x", "f"), ManifestDigest: strings.Repeat("a", 64), AllocationDigest: strings.Repeat("b", 64), SelectionDigest: strings.Repeat("c", 64), Imports: []recoverytarget.PGImportCommand{{Scope: "database", Database: "example", Service: "db", SHA256: strings.Repeat("b", 64)}}}
	plan := model.BackupAssetRecoveryPlan{ID: strings.Repeat("1", 32), RequesterID: 9, Endpoint: GuidedPlanEndpoint, TargetMode: string(TargetModeIsolated), TargetNodeID: s.X.NodeID, TargetRootID: s.X.RootID, RootRevision: s.X.RootRevision, EncryptedTargetRootLocator: "/restore", DatabaseTargetNodeID: s.Y.NodeID, SelectionDigest: s.SelectionDigest, BindingDigest: strings.Repeat("a", 64), CreatedAt: now}
	copyPlan := plan
	if err := db.Create(&copyPlan).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSplitTargetTx(db, plan.ID); err == nil {
		t.Fatal("missing companion silently accepted")
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return persistSplitTarget(ctx, tx, plan, &s) }); err != nil {
		t.Fatal(err)
	}
	var stored model.BackupAssetRecoverySplitTarget
	if err := db.First(&stored).Error; err != nil || !secure.IsEncrypted(stored.Evidence) || strings.Contains(stored.Evidence, "fixture-only") {
		t.Fatal("split evidence was not sealed")
	}
	loaded, err := LoadSplitTargetTx(db, plan.ID)
	if err != nil || !strings.Contains(loaded.Evidence, "fixture-only") {
		t.Fatalf("missing private evidence: %v", err)
	}
	raw, _ := json.Marshal(loaded)
	if string(raw) != "{}" || strings.Contains(fmt.Sprintf("%+v %#v", loaded, loaded), "fixture-only") {
		t.Fatal("target leaked into diagnostic or public output")
	}
	adm := splitLeaseTestAdmission{now: func() time.Time { return now }}
	service := ResultLifecycleService{nodeAdmission: adm, cleanupLeaseTTL: time.Minute}
	job := model.BackupAssetRecoveryJob{ID: strings.Repeat("2", 32), PlanID: plan.ID, TargetNodeID: plan.TargetNodeID}
	err = db.Transaction(func(tx *gorm.DB) error {
		lease, err := service.createRecoveryCleanupNodeLeaseTx(ctx, tx, job, "fixture-cleanup", strings.Repeat("3", 32), now)
		if err != nil {
			return err
		}
		if lease.DatabaseNodeID != s.Y.NodeID || lease.NodeID != s.X.NodeID {
			return errors.New("cleanup did not fence both targets")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Node{}).Where("id=?", s.Y.NodeID).Update("username", "changed").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return BindSplitPlan(ctx, tx, plan) }); err == nil {
		t.Fatal("revoked Y identity still dispatchable")
	}
	if err := db.Model(&model.BackupAssetRecoveryNodeLease{}).Where("job_id=?", job.ID).Updates(map[string]any{"state": "released", "released_at": now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		lease, err := service.createRecoveryCleanupNodeLeaseTx(ctx, tx, job, "rotated-y", strings.Repeat("5", 32), now)
		if err != nil {
			return err
		}
		if lease.DatabaseNodeID != s.Y.NodeID || lease.NodeID != s.X.NodeID {
			return errors.New("lost Y exclusion after rotation")
		}
		return nil
	}); err != nil {
		t.Fatalf("rotated Y blocked independent X cleanup: %v", err)
	}
	if err := db.Model(&model.Node{}).Where("id=?", s.Y.NodeID).Update("archived", true).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return lockSplitNodesTx(ctx, tx, plan) }); err == nil {
		t.Fatal("archived Y locked for mutation")
	}
	// This fixture intentionally lacks SQL immutability triggers to exercise the
	// application-side checks for copied or unsealed data independently.
	for _, bad := range []string{splitEvidencePrefix(stored) + loaded.Evidence, stored.Evidence + "not-ciphertext"} {
		if err := db.Model(&stored).UpdateColumn("evidence", bad).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := LoadSplitTargetTx(db, plan.ID); err == nil {
			t.Fatal("invalid evidence accepted")
		}
	}
	different := stored
	different.PlanID = strings.Repeat("4", 32)
	if err := db.Create(&different).Error; err != nil {
		t.Fatal(err)
	}
	plan.ID = different.PlanID
	if _, err := splitTargetForPlanTx(db, plan); err == nil {
		t.Fatal("cross-plan evidence accepted")
	}
}
