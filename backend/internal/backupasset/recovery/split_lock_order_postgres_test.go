package recovery

import (
	"context"
	"path"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"xirang/backend/internal/model"
)

// This exercises the transactional start-plan helper against the same
// repository and overlapping nodes as a preflight commit. It deliberately does
// not claim to exercise the preceding SSH observations or proof consumption.
func TestSplitGuidedReadyPlanPostgresRepositoryBeforeNodes(t *testing.T) {
	base := newAuthorizationReceiptPostgresMigrationServiceFixtureWithDeleteCount(t, AuthorizationReceiptWriteAuthorize, false, false, 0)
	fixture, request := guidedStartFixtureFromService(t, base)
	db := fixture.db

	var applicationNode model.Node
	if err := db.Where("id = ?", 27).Take(&applicationNode).Error; err != nil {
		t.Fatal(err)
	}
	applicationNode.AuthType, applicationNode.Password = "password", "test-only-password"
	if err := db.Save(&applicationNode).Error; err != nil {
		t.Fatal(err)
	}
	for _, node := range []model.Node{
		{ID: 28, Name: "split-order-y1", Host: "y1.invalid", Username: "tester", AuthType: "password", Password: "test-only-password", BackupDir: "/backup-y1"},
		{ID: 29, Name: "split-order-y2", Host: "y2.invalid", Username: "tester", AuthType: "password", Password: "test-only-password", BackupDir: "/backup-y2"},
	} {
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
	}

	var plan model.BackupAssetRecoveryPlan
	if err := db.Where("id = ?", request.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	var preflight model.BackupAssetRecoveryPreflight
	if err := db.Where("id = ?", request.PreflightID).Take(&preflight).Error; err != nil {
		t.Fatal(err)
	}
	plan.ID, plan.IdempotencyKeyDigest, plan.DatabaseTargetNodeID = strings.Repeat("4", 32), strings.Repeat("4", 64), 28
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	preflight.ID, preflight.PlanID = strings.Repeat("8", 32), plan.ID
	if err := db.Create(&preflight).Error; err != nil {
		t.Fatal(err)
	}
	request.PlanID, request.PreflightID = plan.ID, preflight.ID
	other := plan
	other.ID, other.IdempotencyKeyDigest, other.DatabaseTargetNodeID = strings.Repeat("9", 32), strings.Repeat("9", 64), 29
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("id = ?", plan.ID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("id = ?", other.ID).Take(&other).Error; err != nil {
		t.Fatal(err)
	}
	if plan.ID == other.ID || plan.RepositoryID != other.RepositoryID || plan.TargetNodeID != other.TargetNodeID || plan.DatabaseTargetNodeID == other.DatabaseTargetNodeID {
		t.Fatal("fixture must have distinct plans in one repository sharing only X")
	}

	split, _ := splitFixture9()
	split.X.NodeID, split.X.RootID = plan.TargetNodeID, plan.TargetRootID
	split.X.RootRevision = plan.RootRevision
	split.X.Directory = path.Join(plan.EncryptedTargetRootLocator, "split-order-x")
	split.SelectionDigest = plan.SelectionDigest
	for _, endpoint := range []*splitEndpoint{&split.X, &split.Y} {
		if endpoint == &split.Y {
			endpoint.NodeID = plan.DatabaseTargetNodeID
		}
		credential, err := guidedCapture(t, db, endpoint.NodeID)
		if err != nil {
			t.Fatalf("capture split credential: %v", err)
		}
		endpoint.NodeRevision = credential.revisions.NodeRevision
		endpoint.CredentialRevision = credential.revisions.CredentialRevision
	}
	if err := persistSplitTarget(context.Background(), db, plan, split); err != nil {
		t.Fatalf("persist first split target: %v", err)
	}
	otherSplit := *split
	otherSplit.Y.NodeID = other.DatabaseTargetNodeID
	credential, err := guidedCapture(t, db, otherSplit.Y.NodeID)
	if err != nil {
		t.Fatalf("capture second database credential: %v", err)
	}
	otherSplit.Y.NodeRevision = credential.revisions.NodeRevision
	otherSplit.Y.CredentialRevision = credential.revisions.CredentialRevision
	if err := persistSplitTarget(context.Background(), db, other, &otherSplit); err != nil {
		t.Fatalf("persist second split target: %v", err)
	}
	request.Management, request.DatabaseScope, request.LaunchManifestDigest = "compose", "database", split.ManifestDigest
	if _, err := loadGuidedReadyPlan(context.Background(), db, request, fixture.now, false); err != nil {
		t.Fatalf("validate unlocked start fixture: %v", err)
	}
	before := fixture.effectCounts(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	holder := db.WithContext(ctx).Begin()
	if holder.Error != nil {
		cancel()
		t.Fatal(holder.Error)
	}
	var holderPID int
	if err := holder.Raw("SELECT pg_backend_pid()").Scan(&holderPID).Error; err != nil {
		cancel()
		_ = holder.Rollback().Error
		t.Fatal(err)
	}
	var heldPlan model.BackupAssetRecoveryPlan
	if err := holder.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", other.ID).Take(&heldPlan).Error; err != nil {
		cancel()
		_ = holder.Rollback().Error
		t.Fatal(err)
	}
	if err := lockRecoveryAuthorityRepositoryTx(ctx, holder, heldPlan.RepositoryID); err != nil {
		cancel()
		_ = holder.Rollback().Error
		t.Fatal(err)
	}

	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		result <- db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			_, err := loadGuidedReadyPlan(ctx, tx, request, fixture.now, true)
			return err
		})
	}()
	defer func() {
		cancel()
		_ = holder.Rollback().Error
		<-done
	}()
	waitRepositoryGateWaiter(t, ctx, db, holderPID, plan.RepositoryID, done)

	// PostgreSQL NOWAIT proves the waiting start has not locked either of its
	// nodes; in particular the shared X remains available to the gate holder.
	for _, nodeID := range []uint{plan.TargetNodeID, plan.DatabaseTargetNodeID} {
		var node model.Node
		if err := holder.Clauses(clause.Locking{Strength: "UPDATE", Options: "NOWAIT"}).
			Select("id").Where("id = ?", nodeID).Take(&node).Error; err != nil {
			t.Fatalf("start held node %d while waiting for repository: %v", nodeID, err)
		}
	}
	if err := BindSplitPlan(ctx, holder, heldPlan); err != nil {
		t.Fatalf("repository holder could not bind its split nodes: %v", err)
	}
	if err := holder.Commit().Error; err != nil {
		t.Fatalf("commit repository holder: %v", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("locked guided plan after repository release: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("guided plan did not finish after repository release: %v", ctx.Err())
	}
	for _, expected := range []model.BackupAssetRecoveryPlan{plan, other} {
		var actual model.BackupAssetRecoveryPlan
		if err := db.Where("id = ?", expected.ID).Take(&actual).Error; err != nil {
			t.Fatal(err)
		}
		if actual.State != expected.State || actual.TransitionRevision != expected.TransitionRevision {
			t.Fatalf("plan %s changed state or revision: %s/%d", expected.ID, actual.State, actual.TransitionRevision)
		}
	}
	if after := fixture.effectCounts(t); after != before {
		t.Fatalf("lock-only transactions changed authorization effects: before=%+v after=%+v", before, after)
	}
}
