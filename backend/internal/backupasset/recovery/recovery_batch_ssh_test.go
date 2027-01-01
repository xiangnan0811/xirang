package recovery

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
)

func TestRecoveryBatchSplitBackupSSHAuthority(t *testing.T) {
	db := guidedCredentialDB(t)
	ctx := context.Background()
	purpose := guidedRequiredPurposes() + "," + sshutil.PurposeTaskBackup
	xKey := model.SSHKey{ID: 40, Name: "x", PrivateKey: guidedCredentialPrivateKey(t), AllowedPurposes: purpose}
	yKey := model.SSHKey{ID: 30, Name: "y", PrivateKey: guidedCredentialPrivateKey(t), AllowedPurposes: purpose}
	for _, key := range []*model.SSHKey{&xKey, &yKey} {
		if err := db.Create(key).Error; err != nil {
			t.Fatal(err)
		}
	}
	x := model.Node{ID: 11, Name: "x", Host: "x.invalid", Username: "test", AuthType: "key", SSHKeyID: &xKey.ID, BackupDir: "x"}
	y := model.Node{ID: 10, Name: "y", Host: "y.invalid", Username: "test", AuthType: "key", SSHKeyID: &yKey.ID, BackupDir: "y"}
	for _, node := range []*model.Node{&x, &y} {
		if err := db.Create(node).Error; err != nil {
			t.Fatal(err)
		}
	}
	capture := func(id uint) string {
		t.Helper()
		c, err := guidedCapture(t, db, id)
		if err != nil {
			t.Fatal(err)
		}
		return c.revisions.CredentialRevision
	}
	plan := model.BackupAssetRecoveryPlan{TargetNodeID: x.ID, DatabaseTargetNodeID: y.ID, CredentialScopeRevision: capture(x.ID)}
	revision := capture(y.ID)
	check := func(want bool) {
		t.Helper()
		err := db.Transaction(func(tx *gorm.DB) error { return ValidateSplitBackupSSHTx(ctx, tx, plan, revision) })
		if want && err != nil || !want && !errors.Is(err, ErrSplitTargetUnavailable) {
			t.Fatalf("authorized=%v: %v", want, err)
		}
	}
	check(true)
	if err := db.Model(&yKey).UpdateColumn("allowed_purposes", guidedRequiredPurposes()).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	original := revision
	revision = capture(y.ID)
	check(false) // recovery still works, backup authority does not
	revision = original
	if err := db.Model(&yKey).UpdateColumn("allowed_purposes", purpose).Error; err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := db.Model(&xKey).UpdateColumn("fingerprint", "changed").Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	plan.CredentialScopeRevision = capture(x.ID)
	check(true)
	if err := db.Model(&y).UpdateColumn("ssh_key_id", xKey.ID).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	revision = capture(y.ID)
	check(true)
	if err := db.Model(&xKey).UpdateColumn("allowed_node_ids", "11").Error; err != nil {
		t.Fatal(err)
	}
	check(false)
}
