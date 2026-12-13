package recovery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"

	"github.com/golang-jwt/jwt/v5"

	"gorm.io/gorm"
)

func guidedStartFixture(t *testing.T) (*authorizationReceiptServiceFixture, GuidedStartRequest) {
	t.Helper()
	fixture := newAuthorizationReceiptSQLiteMigrationServiceFixture(t, AuthorizationReceiptWriteAuthorize, false, false)
	return guidedStartFixtureFromService(t, fixture)
}

func guidedStartFixtureFromService(t *testing.T, fixture *authorizationReceiptServiceFixture) (*authorizationReceiptServiceFixture, GuidedStartRequest) {
	t.Helper()
	if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", fixture.request.PlanID).
		Update("endpoint", GuidedPlanEndpoint).Error; err != nil {
		t.Fatal(err)
	}
	manager := auth.NewJWTManager("guided-recovery-test-signing-key", time.Hour)
	manager.SetDB(fixture.db)
	request := GuidedStartRequest{
		RequesterID: fixture.request.RequesterID,
		Session: RecoveryAuthorizationSession{
			JTI: strings.Repeat("d", 32), UserID: fixture.request.RequesterID, Role: "admin",
			TokenVersion: 1, ExpiresAt: fixture.now.Add(30 * time.Minute),
		},
		JWTManager: manager, PlanID: fixture.request.PlanID, ExpectedPlanRevision: fixture.request.ExpectedPlanRevision,
		PreflightID: fixture.request.PreflightID, IdempotencyKey: "guided-start-idempotency-key-0001",
		Destination: "restores/selected-run", LaunchManifestDigest: strings.Repeat("a", 64),
	}
	digest, err := fixture.service.GuidedStartIntentDigest(context.Background(), request)
	if err != nil {
		t.Fatalf("read guided intent: %v", err)
	}
	var user model.User
	if err := fixture.db.Where("id = ?", request.RequesterID).Take(&user).Error; err != nil {
		t.Fatal(err)
	}
	request.Proof, _, err = manager.GenerateBoundStepUpToken(user, request.Session.JTI, digest)
	if err != nil {
		t.Fatal(err)
	}
	return fixture, request
}

// scopedGuidedStartFixture inserts a separate direct plan and its matching
// items and preflight without changing the original fixture's bindings.
func scopedGuidedStartFixture(t *testing.T) (*authorizationReceiptServiceFixture, GuidedStartRequest, model.BackupAssetRecoveryPlan) {
	t.Helper()
	fixture, request := guidedStartFixture(t)
	return scopedGuidedStartFixtureFromService(t, fixture, request)
}

func scopedGuidedStartFixtureFromService(t *testing.T, fixture *authorizationReceiptServiceFixture, request GuidedStartRequest) (*authorizationReceiptServiceFixture, GuidedStartRequest, model.BackupAssetRecoveryPlan) {
	t.Helper()
	return scopedGuidedStartFixtureFromServiceWithCredential(t, fixture, request, false)
}

func scopedGuidedStartFixtureFromServiceWithCredential(t *testing.T, fixture *authorizationReceiptServiceFixture, request GuidedStartRequest, realCredential bool) (*authorizationReceiptServiceFixture, GuidedStartRequest, model.BackupAssetRecoveryPlan) {
	t.Helper()
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", request.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	var items []model.BackupAssetRecoveryPlanItem
	if err := fixture.db.Where("plan_id = ?", plan.ID).Order("ordinal").Find(&items).Error; err != nil {
		t.Fatal(err)
	}
	var preflight model.BackupAssetRecoveryPreflight
	if err := fixture.db.Where("id = ?", request.PreflightID).Take(&preflight).Error; err != nil {
		t.Fatal(err)
	}
	refs := make([]backupasset.AssetRef, 0, len(items))
	for _, item := range items {
		refs = append(refs, backupasset.AssetRef{RecoveryPointID: item.RecoveryPointID, EntryID: item.EntryID})
	}
	rootID := "guided-" + strings.Repeat("a", 25)
	root := "/private/restore-parent"
	digest, err := settings.RecoveryTargetRootLocatorDigest(plan.TargetNodeID, rootID, root)
	if err != nil {
		t.Fatal(err)
	}
	products, encoded := mustAuthorizationReceiptOperationSnapshot(t, refs, nil, false, rootID, digest)
	plan.ID = strings.Repeat("4", 32)
	plan.IdempotencyKeyDigest = strings.Repeat("4", 64)
	plan.TargetRootID = rootID
	plan.EncryptedTargetRootLocator = root
	plan.RootLocatorDigest = digest
	plan.EncryptedTargetRelativePath = products.Rows[0].TargetRelativeLocator
	plan.PathDigest = products.Rows[0].TargetPathDigest
	plan.RootRevision = guidedDirectRootRevision(digest, recoverytarget.Identity{Device: 9, Inode: 10, MountID: 11}, strings.Repeat("f", 64))
	plan.OperationSetDigest, plan.DeleteSetDigest = products.OperationSetDigest, products.DeleteSetDigest
	if realCredential {
		var node model.Node
		if err := fixture.db.Where("id = ?", plan.TargetNodeID).Take(&node).Error; err != nil {
			t.Fatal(err)
		}
		node.AuthType, node.Password = "password", "FAKE_DIRECT_DEADLINE_PASSWORD"
		if err := fixture.db.Save(&node).Error; err != nil {
			t.Fatal(err)
		}
		credential, err := guidedCapture(t, fixture.db, node.ID)
		if err != nil {
			t.Fatal(err)
		}
		plan.TargetBaseRevision, plan.CredentialScopeRevision = credential.revisions.NodeRevision, credential.revisions.CredentialRevision
		plan.FilesystemRevision = framedDigest("xirang/recovery/guided-direct-filesystem/v1", "9", "11")
	}
	plan.EstimatedItems, plan.EstimatedBytes = products.Impact.EstimatedItems, products.Impact.EstimatedBytes
	if err := fixture.db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Create(&model.BackupAssetGuidedTarget{PlanID: plan.ID, TargetNodeID: plan.TargetNodeID, TargetRootID: rootID, EncryptedLeaf: "app", ParentDevice: 9, ParentInode: 10, ParentMountID: 11, CreatedAt: fixture.now}).Error; err != nil {
		t.Fatal(err)
	}
	for index := range items {
		items[index].ID = fmt.Sprintf("%032x", index+9)
		items[index].PlanID = plan.ID
		if err := fixture.db.Create(&items[index]).Error; err != nil {
			t.Fatal(err)
		}
	}
	preflight.ID = strings.Repeat("8", 32)
	preflight.PlanID = plan.ID
	preflight.TargetRootID, preflight.RootLocatorDigest, preflight.PathDigest = rootID, digest, plan.PathDigest
	preflight.NodeRevision = plan.TargetBaseRevision
	preflight.TargetRevision = plan.RootRevision
	preflight.OperationSetDigest, preflight.DeleteSetDigest = plan.OperationSetDigest, plan.DeleteSetDigest
	preflight.EncryptedOperationRows = encoded
	preflight.EstimatedItems, preflight.EstimatedBytes = plan.EstimatedItems, plan.EstimatedBytes
	if err := fixture.db.Create(&preflight).Error; err != nil {
		t.Fatal(err)
	}
	request.PlanID, request.PreflightID = plan.ID, preflight.ID
	request.Destination = "app"
	if err := fixture.db.Where("id = ?", request.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	return fixture, request, plan
}

func TestGuidedAdmissionDeadlineBounds(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		direct                          bool
		execution, grant, session, want time.Duration
	}{
		{"direct grant", true, 20 * time.Minute, 10 * time.Minute, 30 * time.Minute, 20 * time.Minute},
		{"direct execution", true, 6 * time.Minute, 10 * time.Minute, 30 * time.Minute, 6 * time.Minute},
		{"direct session", true, 20 * time.Minute, 15 * time.Minute, 8 * time.Minute, 20 * time.Minute},
		{"direct expired", true, 20 * time.Minute, 10 * time.Minute, 30 * time.Minute, 0},
		{"registered preflight", false, 20 * time.Minute, 10 * time.Minute, 30 * time.Minute, 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fixture *authorizationReceiptServiceFixture
			var request GuidedStartRequest
			if tc.direct {
				fixture, request, _ = scopedGuidedStartFixture(t)
			} else {
				fixture, request = guidedStartFixture(t)
			}
			ctx := context.Background()
			expires := fixture.now.Add(30 * time.Second)
			if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", request.PlanID).Update("preflight_expires_at", expires).Error; err != nil {
				t.Fatal(err)
			}
			var trigger string
			if err := fixture.db.Raw("SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?", "trg_backup_asset_recovery_preflights_immutable").Scan(&trigger).Error; err != nil || trigger == "" {
				t.Fatal("missing preflight trigger", err)
			}
			if err := fixture.db.Exec("DROP TRIGGER trg_backup_asset_recovery_preflights_immutable").Error; err != nil {
				t.Fatal(err)
			}
			if err := fixture.db.Model(&model.BackupAssetRecoveryPreflight{}).Where("id = ?", request.PreflightID).Update("expires_at", expires).Error; err != nil {
				t.Fatal(err)
			}
			if err := fixture.db.Exec(trigger).Error; err != nil {
				t.Fatal(err)
			}
			fixture.service.policy.ExecutionTimeout = tc.execution
			fixture.service.writeGrantTTL = tc.grant
			request.Session.ExpiresAt = fixture.now.Add(tc.session)
			intent, err := fixture.service.GuidedStartIntentDigest(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			var user model.User
			if err := fixture.db.First(&user, request.RequesterID).Error; err != nil {
				t.Fatal(err)
			}
			request.Proof, _, err = request.JWTManager.GenerateBoundStepUpToken(user, request.Session.JTI, intent)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == 0 {
				fixture.now = expires
				if _, err := fixture.service.StartGuidedRecovery(ctx, request); err == nil {
					t.Fatal("admitted an expired preflight")
				}
				if count := guidedCount(t, fixture, "backup_asset_recovery_jobs"); count != 0 {
					t.Fatalf("expired preflight created %d jobs", count)
				}
				return
			}
			result, err := fixture.service.StartGuidedRecovery(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			var lease model.RecoveryPointLease
			if err := fixture.db.Where("owner_id = ? AND holder_type = ?", result.JobID, backupasset.LeaseHolderRecoveryJob).Take(&lease).Error; err != nil {
				t.Fatal(err)
			}
			if want := fixture.now.Add(tc.want); !lease.AbsoluteDeadline.Equal(want) {
				t.Fatalf("deadline = %v, want %v", lease.AbsoluteDeadline, want)
			}
		})
	}
}

func TestGuidedScopedIntentRejectsSwitchBeforeProofConsumption(t *testing.T) {
	fixture, request, _ := scopedGuidedStartFixture(t)
	ctx := context.Background()
	intent, err := fixture.service.GuidedStartIntentDigest(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	var user model.User
	if err := fixture.db.First(&user, request.RequesterID).Error; err != nil {
		t.Fatal(err)
	}
	request.Proof, _, err = request.JWTManager.GenerateBoundStepUpToken(user, request.Session.JTI, intent)
	if err != nil {
		t.Fatal(err)
	}
	changed := request
	changed.Destination = "another-app"
	if _, err := fixture.service.GuidedStartIntentDigest(ctx, changed); !errors.Is(err, ErrAuthorizationDenied) {
		t.Fatalf("switched intent: %v", err)
	}
	if _, err := fixture.service.StartGuidedRecovery(ctx, changed); !errors.Is(err, ErrAuthorizationDenied) {
		t.Fatalf("switched start: %v", err)
	}
	claims, err := request.JWTManager.VerifyGuidedRecoveryProof(fixture.db, request.Proof, request.RequesterID, request.Session.Role, request.Session.TokenVersion, request.Session.JTI, intent)
	if err != nil {
		t.Fatalf("proof changed by rejected start: %v", err)
	}
	proofDigest := framedDigest(recoveryAuthorizationProofDomain, claims.ID)
	if used, err := guidedProofUsed(ctx, fixture.db, proofDigest); err != nil || used {
		t.Fatalf("rejected start consumed proof: used=%v, err=%v", used, err)
	}
	if guidedCount(t, fixture, "backup_asset_recovery_grants") != 0 || guidedCount(t, fixture, "backup_asset_recovery_deliveries") != 0 {
		t.Fatal("rejected start created durable effects")
	}
	if _, err := fixture.service.StartGuidedRecovery(ctx, request); err != nil {
		t.Fatalf("start with frozen destination: %v", err)
	}
	if used, err := guidedProofUsed(ctx, fixture.db, proofDigest); err != nil || !used {
		t.Fatalf("accepted start did not consume proof: used=%v, err=%v", used, err)
	}
}

func guidedCount(t *testing.T, fixture *authorizationReceiptServiceFixture, table string) int64 {
	t.Helper()
	var count int64
	if err := fixture.db.Table(table).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func TestGuidedStartAtomicReceiptReplayAndConflict(t *testing.T) {
	fixture, request := guidedStartFixture(t)
	ctx := context.Background()
	intent, err := fixture.service.GuidedStartIntentDigest(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	first, err := fixture.service.StartGuidedRecovery(ctx, request)
	if err != nil || first.Replay || first.PlanID != request.PlanID || first.JobID == "" {
		t.Fatalf("start = %+v, %v", first, err)
	}
	var job model.BackupAssetRecoveryJob
	if err := fixture.db.Where("id = ?", first.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", first.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	wantDeliveryIntent, err := guidedDeliveryIntentDigest(
		model.BackupAssetRecoveryPlan{ID: job.PlanID, BindingDigest: job.PlanBindingDigest,
			TargetNodeID: job.TargetNodeID, TargetRootID: job.TargetRootID, RootLocatorDigest: job.RootLocatorDigest},
		job, request.Destination, request.LaunchManifestDigest,
	)
	if err != nil || delivery.IntentDigest != wantDeliveryIntent || delivery.StartIntentDigest != intent ||
		delivery.EncryptedDestination != request.Destination || delivery.Phase != "awaiting_files" {
		t.Fatalf("delivery binding mismatch: %v", err)
	}
	var raw struct{ EncryptedDestination string }
	if err := fixture.db.Table(delivery.TableName()).Select("encrypted_destination").Where("job_id = ?", job.ID).Take(&raw).Error; err != nil {
		t.Fatal(err)
	}
	if !secure.IsEncrypted(raw.EncryptedDestination) || raw.EncryptedDestination == request.Destination {
		t.Fatal("destination was not encrypted at rest")
	}
	var grant model.BackupAssetRecoveryGrant
	if err := fixture.db.Where("id = ?", job.AuthorityGrantID).Take(&grant).Error; err != nil {
		t.Fatal(err)
	}
	if grant.ConsumedAt == nil || job.State != string(JobStateQueued) ||
		guidedCount(t, fixture, "backup_asset_recovery_job_items") == 0 ||
		guidedCount(t, fixture, "recovery_point_leases") != 1 ||
		guidedCount(t, fixture, "backup_asset_recovery_node_leases") != 1 {
		t.Fatal("guided job, lease, or consumed grant state is incomplete")
	}
	var oldReceiptCount int64
	if err := fixture.db.Model(&model.BackupAssetRecoveryEvidence{}).Where("kind = ?", "authorization_receipt").Count(&oldReceiptCount).Error; err != nil || oldReceiptCount != 0 {
		t.Fatalf("unexpected legacy receipts: count=%d error=%v", oldReceiptCount, err)
	}
	withoutProof := request
	withoutProof.Proof = ""
	if got, err := fixture.service.StartGuidedRecovery(ctx, withoutProof); err != nil || !got.Replay || got.JobID != first.JobID {
		t.Fatalf("receipt replay without proof = %+v, %v", got, err)
	}
	replay, err := fixture.service.StartGuidedRecovery(ctx, request)
	if err != nil || !replay.Replay || replay.JobID != first.JobID {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	lookup := request
	lookup.LaunchManifestDigest = ""
	if got, found, err := fixture.service.LookupGuidedStartReplay(ctx, lookup, true); err != nil || !found || got.JobID != first.JobID || !got.Replay {
		t.Fatalf("receipt lookup = %+v, found=%v, err=%v", got, found, err)
	}
	if _, found, err := fixture.service.LookupGuidedStartReplay(ctx, lookup, false); !found || !errors.Is(err, ErrAuthorizationIdempotencyConflict) {
		t.Fatalf("changed launch lookup: found=%v, err=%v", found, err)
	}
	for name, change := range map[string]func(*GuidedStartRequest){
		"plan":        func(r *GuidedStartRequest) { r.PlanID = strings.Repeat("9", 32) },
		"preflight":   func(r *GuidedStartRequest) { r.PreflightID = strings.Repeat("9", 32) },
		"revision":    func(r *GuidedStartRequest) { r.ExpectedPlanRevision++ },
		"destination": func(r *GuidedStartRequest) { r.Destination = "restores/another" },
		"management":  func(r *GuidedStartRequest) { r.Management = "compose" },
		"key":         func(r *GuidedStartRequest) { r.IdempotencyKey = "guided-start-idempotency-key-0002" },
	} {
		t.Run("lookup-"+name, func(t *testing.T) {
			changed := lookup
			change(&changed)
			if _, found, err := fixture.service.LookupGuidedStartReplay(ctx, changed, true); !found || !errors.Is(err, ErrAuthorizationIdempotencyConflict) {
				t.Fatalf("mismatched receipt: found=%v, err=%v", found, err)
			}
		})
	}
	changedSessionLookup := lookup
	changedSessionLookup.Session.JTI = strings.Repeat("e", 32)
	if _, found, err := fixture.service.LookupGuidedStartReplay(ctx, changedSessionLookup, true); !found || !errors.Is(err, ErrAuthorizationSessionMismatch) {
		t.Fatalf("changed session lookup: found=%v, err=%v", found, err)
	}
	var user model.User
	if err := fixture.db.First(&user, request.RequesterID).Error; err != nil {
		t.Fatal(err)
	}
	lookup.Proof, _, err = request.JWTManager.GenerateBoundStepUpToken(user, request.Session.JTI, intent)
	if err != nil {
		t.Fatal(err)
	}
	if got, found, err := fixture.service.LookupGuidedStartReplay(ctx, lookup, true); err != nil || !found || !got.Replay || got.JobID != first.JobID {
		t.Fatalf("receipt lookup with different proof = %+v, found=%v, err=%v", got, found, err)
	}
	for name, change := range map[string]func(*GuidedStartRequest){
		"destination": func(r *GuidedStartRequest) { r.Destination = "restores/different-run" },
		"launch":      func(r *GuidedStartRequest) { r.LaunchManifestDigest = "" },
		"management":  func(r *GuidedStartRequest) { r.Management = "compose" },
		"revision":    func(r *GuidedStartRequest) { r.ExpectedPlanRevision++ },
		"preflight":   func(r *GuidedStartRequest) { r.PreflightID = strings.Repeat("9", 32) },
	} {
		t.Run(name, func(t *testing.T) {
			changed := request
			change(&changed)
			if _, err := fixture.service.StartGuidedRecovery(ctx, changed); !errors.Is(err, ErrAuthorizationIdempotencyConflict) {
				t.Fatalf("changed replay error = %v", err)
			}
		})
	}
	changedSession := request
	changedSession.Session.JTI = strings.Repeat("e", 32)
	if _, err := fixture.service.StartGuidedRecovery(ctx, changedSession); !errors.Is(err, ErrAuthorizationSessionMismatch) {
		t.Fatalf("changed session replay error = %v", err)
	}
	if guidedCount(t, fixture, "backup_asset_recovery_deliveries") != 1 ||
		guidedCount(t, fixture, "backup_asset_recovery_jobs") != 1 ||
		guidedCount(t, fixture, "backup_asset_recovery_grants") != 1 {
		t.Fatal("replay created duplicate effects")
	}
}

func TestGuidedStartReplayAfterProofExpiryWithUnavailableSource(t *testing.T) {
	fixture, request := guidedStartFixture(t)
	ctx := context.Background()
	first, err := fixture.service.StartGuidedRecovery(ctx, request)
	if err != nil || first.Replay {
		t.Fatalf("start = %+v, %v", first, err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", first.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	claims, err := request.JWTManager.VerifyGuidedRecoveryProof(fixture.db, request.Proof, request.RequesterID, request.Session.Role, request.Session.TokenVersion, request.Session.JTI, delivery.StartIntentDigest)
	if err != nil {
		t.Fatal(err)
	}
	fixture.advanceTo(claims.ExpiresAt.Add(time.Minute))
	if !fixture.now.Before(request.Session.ExpiresAt) || !fixture.now.Before(delivery.CreatedAt.Add(fixture.dependencies.ReceiptReplayTTL)) {
		t.Fatal("test must remain within the session and receipt replay period")
	}
	if err := fixture.db.Model(&model.RecoveryPoint{}).
		Where("id IN (SELECT recovery_point_id FROM backup_asset_recovery_plans WHERE id = ?)", request.PlanID).
		Update("physical_availability", "offline").Error; err != nil {
		t.Fatal(err)
	}
	before := fixture.effectCounts(t)
	deliveries := guidedCount(t, fixture, "backup_asset_recovery_deliveries")
	var sourceReads, writes int
	if err := fixture.db.Callback().Query().Before("gorm:query").Register("guided_replay_forbid_source", func(tx *gorm.DB) {
		if tx.Statement.Table == "recovery_points" || tx.Statement.Table == "backup_repositories" {
			sourceReads++
			_ = tx.AddError(errors.New("source unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, callback := range []struct {
		register func(string, func(*gorm.DB)) error
		name     string
	}{
		{fixture.db.Callback().Create().Before("gorm:create").Register, "guided_replay_create"},
		{fixture.db.Callback().Update().Before("gorm:update").Register, "guided_replay_update"},
		{fixture.db.Callback().Delete().Before("gorm:delete").Register, "guided_replay_delete"},
	} {
		if err := callback.register(callback.name, func(*gorm.DB) { writes++ }); err != nil {
			t.Fatal(err)
		}
	}
	lookup := request
	lookup.LaunchManifestDigest = ""
	assertReplay := func(label string) {
		t.Helper()
		got, found, err := fixture.service.LookupGuidedStartReplay(ctx, lookup, true)
		if err != nil || !found || !got.Replay || got.PlanID != first.PlanID || got.JobID != first.JobID {
			t.Fatalf("%s replay = %+v, found=%v, err=%v", label, got, found, err)
		}
	}
	assertReplay("original proof after simulated expiry")

	// The JWT verifier uses wall time, so also exercise a signed, wall-clock
	// expired token with the same proof ID to catch accidental re-verification.
	claims.IssuedAt = jwt.NewNumericDate(time.Now().UTC().Add(-7 * time.Minute))
	claims.ExpiresAt = jwt.NewNumericDate(claims.IssuedAt.Add(auth.StepUpProofTTLForAction(auth.StepUpActionAssetGuidedRecover)))
	lookup.Proof, err = jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("guided-recovery-test-signing-key"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := request.JWTManager.VerifyGuidedRecoveryProof(fixture.db, lookup.Proof, request.RequesterID, request.Session.Role, request.Session.TokenVersion, request.Session.JTI, claims.StepUpIntentDigest); !errors.Is(err, auth.ErrGuidedRecoveryProofInvalid) {
		t.Fatalf("expired proof unexpectedly verified: %v", err)
	}
	assertReplay("expired proof")
	if sourceReads != 0 || writes != 0 || fixture.effectCounts(t) != before || guidedCount(t, fixture, "backup_asset_recovery_deliveries") != deliveries {
		t.Fatalf("replay accessed source or changed effects: source reads=%d writes=%d", sourceReads, writes)
	}
}

func TestGuidedStartShortSessionBoundsGrantAndRejectsInsufficientProofWindow(t *testing.T) {
	fixture, request := guidedStartFixture(t)
	ctx := context.Background()
	request.Session.ExpiresAt = fixture.now.Add(4 * time.Minute)
	if _, err := fixture.service.GuidedStartIntentDigest(ctx, request); !errors.Is(err, ErrAuthorizationProofLifetime) {
		t.Fatalf("short session intent = %v", err)
	}
	request.Session.ExpiresAt = fixture.now.Add(8 * time.Minute)
	intent, err := fixture.service.GuidedStartIntentDigest(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	var user model.User
	if err := fixture.db.First(&user, request.RequesterID).Error; err != nil {
		t.Fatal(err)
	}
	request.Proof, _, err = request.JWTManager.GenerateBoundStepUpToken(user, request.Session.JTI, intent)
	if err != nil {
		t.Fatal(err)
	}
	result, err := fixture.service.StartGuidedRecovery(ctx, request)
	if err != nil {
		t.Fatalf("start with eight-minute session: %v", err)
	}
	var job model.BackupAssetRecoveryJob
	if err := fixture.db.Where("id = ?", result.JobID).Take(&job).Error; err != nil {
		t.Fatal(err)
	}
	var grant model.BackupAssetRecoveryGrant
	if err := fixture.db.Where("id = ?", job.AuthorityGrantID).Take(&grant).Error; err != nil {
		t.Fatal(err)
	}
	if grant.ExpiresAt.After(request.Session.ExpiresAt) {
		t.Fatal("grant outlives the session")
	}
}

func TestGuidedStartRollbackPreservesProof(t *testing.T) {
	fixture, request := guidedStartFixture(t)
	fixture.service.beforePersist = func(authorizationPersistStage) error { return errors.New("injected failure") }
	if _, err := fixture.service.StartGuidedRecovery(context.Background(), request); !isAuthorizationFault(err) {
		t.Fatalf("injected failure = %v", err)
	}
	for _, table := range []string{"backup_asset_recovery_jobs", "backup_asset_recovery_grants",
		"backup_asset_recovery_job_items", "backup_asset_recovery_deliveries", "recovery_point_leases",
		"backup_asset_recovery_attempts", "backup_asset_recovery_node_leases"} {
		if count := guidedCount(t, fixture, table); count != 0 {
			t.Fatalf("rollback left %d rows in %s", count, table)
		}
	}
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", request.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if plan.State != string(PlanStatePreflightReady) || plan.TransitionRevision != request.ExpectedPlanRevision {
		t.Fatal("rollback changed the plan")
	}
	fixture.service.beforePersist = nil
	if result, err := fixture.service.StartGuidedRecovery(context.Background(), request); err != nil || result.Replay || result.JobID == "" {
		t.Fatalf("retry after rollback = %+v, %v", result, err)
	}
}

func TestGuidedStartRequiresExactIntentAndLegacyCannotStart(t *testing.T) {
	fixture, request := guidedStartFixture(t)
	ctx := context.Background()
	legacy := fixture.request
	if _, err := fixture.service.Authorize(ctx, legacy); !errors.Is(err, ErrAuthorizationDenied) {
		t.Fatalf("legacy authorization of guided plan = %v", err)
	}
	withoutProof := request
	withoutProof.Proof = ""
	if _, err := fixture.service.StartGuidedRecovery(ctx, withoutProof); !errors.Is(err, ErrAuthorizationDenied) {
		t.Fatalf("fresh start without proof = %v", err)
	}
	changed := request
	changed.Destination = "restores/other-run"
	if _, err := fixture.service.StartGuidedRecovery(ctx, changed); !errors.Is(err, ErrAuthorizationDenied) {
		t.Fatalf("proof bound to another destination = %v", err)
	}
	for _, destination := range []string{"", "jobs/example", "/absolute", "a/../b", "a//b", "a\\b", strings.Repeat("x", 256), "a/\u0085"} {
		changed = request
		changed.Destination = destination
		if _, err := fixture.service.GuidedStartIntentDigest(ctx, changed); !errors.Is(err, ErrInvalidRecoveryAuthorization) {
			t.Fatalf("destination %q was accepted: %v", destination, err)
		}
		if _, err := fixture.service.StartGuidedRecovery(ctx, changed); !errors.Is(err, ErrInvalidRecoveryAuthorization) {
			t.Fatalf("start accepted destination %q: %v", destination, err)
		}
	}
	if guidedCount(t, fixture, "backup_asset_recovery_grants") != 0 || guidedCount(t, fixture, "backup_asset_recovery_jobs") != 0 {
		t.Fatal("denied authorization created effects")
	}
}

func TestGuidedDestinationMatchesTargetLimits(t *testing.T) {
	cases := []struct {
		path  string
		valid bool
	}{
		{"recovery/" + strings.Repeat("界", 85), true},
		{strings.Repeat("a/", 2047) + "aa", true},
		{strings.Repeat("a/", 2047) + "aaa", false},
		{"recovery/" + strings.Repeat("界", 86), false},
		{"jobs", false},
		{"jobs/run", false},
		{"jobs-other/run", true},
		{"C:/run", false},
		{"recovery/a\x1fb", false},
		{"recovery/a\x7fb", false},
		{"recovery/a\u0080b", false},
		{"recovery/a\u009fb", false},
		{"recovery/a\u00a0b", true},
		{"recovery/" + string([]byte{0xff}), false},
	}
	for _, test := range cases {
		if got := ValidGuidedRecoveryDestination(test.path); got != test.valid {
			t.Errorf("valid destination %q = %t, want %t", test.path, got, test.valid)
		}
	}
}

func TestGuidedStartRejectsRevokedSessionAndStaleUser(t *testing.T) {
	t.Run("revoked session", func(t *testing.T) {
		fixture, request := guidedStartFixture(t)
		if err := request.JWTManager.RevokeSession(request.Session.JTI, request.RequesterID, request.Session.ExpiresAt); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.StartGuidedRecovery(context.Background(), request); !errors.Is(err, ErrAuthorizationDenied) {
			t.Fatalf("revoked session = %v", err)
		}
	})
	t.Run("changed user", func(t *testing.T) {
		fixture, request := guidedStartFixture(t)
		if err := fixture.db.Model(&model.User{}).Where("id = ?", request.RequesterID).Update("token_version", 2).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.StartGuidedRecovery(context.Background(), request); !errors.Is(err, ErrAuthorizationDenied) {
			t.Fatalf("stale user = %v", err)
		}
	})
}

type guidedRevokingAuthority struct {
	manager *auth.JWTManager
	session RecoveryAuthorizationSession
}

func (authority guidedRevokingAuthority) ObserveRecoveryAuthority(context.Context, RecoveryAuthorityBinding) (RecoveryAuthorityObservation, error) {
	return RecoveryAuthorityObservation{}, authority.manager.RevokeSession(authority.session.JTI, authority.session.UserID, authority.session.ExpiresAt)
}

func (guidedRevokingAuthority) RevalidateRecoveryAuthorityTx(context.Context, *gorm.DB, RecoveryAuthorityBinding, RecoveryAuthorityObservation) error {
	return nil
}

func TestGuidedStartRejectsSessionRevokedDuringObservation(t *testing.T) {
	fixture, request := guidedStartFixture(t)
	fixture.service.liveRevalidator = guidedRevokingAuthority{manager: request.JWTManager, session: request.Session}
	if _, err := fixture.service.StartGuidedRecovery(context.Background(), request); !errors.Is(err, ErrAuthorizationDenied) {
		t.Fatalf("session revoked before transaction = %v", err)
	}
	if guidedCount(t, fixture, "backup_asset_recovery_grants") != 0 || guidedCount(t, fixture, "backup_asset_recovery_jobs") != 0 {
		t.Fatal("session revoked during observation created effects")
	}
}

type guidedChangedAuthority struct{}

func (guidedChangedAuthority) ObserveRecoveryAuthority(context.Context, RecoveryAuthorityBinding) (RecoveryAuthorityObservation, error) {
	return RecoveryAuthorityObservation{}, nil
}

func (guidedChangedAuthority) RevalidateRecoveryAuthorityTx(context.Context, *gorm.DB, RecoveryAuthorityBinding, RecoveryAuthorityObservation) error {
	return ErrRecoveryTargetChanged
}

func TestGuidedStartRejectsAuthorityDriftAndExpiredPreflight(t *testing.T) {
	t.Run("authority drift", func(t *testing.T) {
		fixture, request := guidedStartFixture(t)
		fixture.service.liveRevalidator = guidedChangedAuthority{}
		if _, err := fixture.service.StartGuidedRecovery(context.Background(), request); !errors.Is(err, ErrAuthorizationDenied) {
			t.Fatalf("changed authority = %v", err)
		}
		if guidedCount(t, fixture, "backup_asset_recovery_grants") != 0 || guidedCount(t, fixture, "backup_asset_recovery_jobs") != 0 {
			t.Fatal("changed authority created effects")
		}
	})
	t.Run("expired preflight", func(t *testing.T) {
		fixture, request := guidedStartFixture(t)
		request.Session.ExpiresAt = fixture.now.Add(2 * time.Hour)
		fixture.now = fixture.now.Add(61 * time.Minute)
		if _, err := fixture.service.GuidedStartIntentDigest(context.Background(), request); !errors.Is(err, ErrAuthorizationDenied) {
			t.Fatalf("expired preflight challenge = %v", err)
		}
	})
}

func TestGuidedStartConcurrentReplay(t *testing.T) {
	fixture, request := guidedStartFixture(t)
	type response struct {
		result GuidedStartResult
		err    error
	}
	start := make(chan struct{})
	responses := make(chan response, 2)
	for range 2 {
		go func() {
			<-start
			result, err := fixture.service.StartGuidedRecovery(context.Background(), request)
			responses <- response{result: result, err: err}
		}()
	}
	close(start)
	first, second := <-responses, <-responses
	if first.err != nil || second.err != nil || first.result.JobID == "" ||
		first.result.JobID != second.result.JobID || first.result.Replay == second.result.Replay {
		t.Fatalf("concurrent starts: first=%+v, second=%+v", first, second)
	}
	if guidedCount(t, fixture, "backup_asset_recovery_deliveries") != 1 ||
		guidedCount(t, fixture, "backup_asset_recovery_jobs") != 1 ||
		guidedCount(t, fixture, "backup_asset_recovery_grants") != 1 {
		t.Fatal("concurrent start duplicated effects")
	}
}

func TestGuidedStartRejectsLegacyProofAndSourceDrift(t *testing.T) {
	t.Run("legacy action", func(t *testing.T) {
		fixture, request := guidedStartFixture(t)
		var user model.User
		if err := fixture.db.Where("id = ?", request.RequesterID).Take(&user).Error; err != nil {
			t.Fatal(err)
		}
		var err error
		request.Proof, _, err = request.JWTManager.GenerateStepUpToken(user, auth.StepUpActionAssetRecover, request.Session.JTI)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.StartGuidedRecovery(context.Background(), request); !errors.Is(err, ErrAuthorizationDenied) {
			t.Fatalf("legacy action authorized guided start: %v", err)
		}
	})
	t.Run("source drift", func(t *testing.T) {
		fixture, request := guidedStartFixture(t)
		if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id IN (SELECT recovery_point_id FROM backup_asset_recovery_plans WHERE id = ?)", request.PlanID).
			Update("manifest_digest", strings.Repeat("9", 64)).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.StartGuidedRecovery(context.Background(), request); !errors.Is(err, ErrAuthorizationDenied) {
			t.Fatalf("drifted source authorized: %v", err)
		}
		if guidedCount(t, fixture, "backup_asset_recovery_jobs") != 0 || guidedCount(t, fixture, "backup_asset_recovery_deliveries") != 0 {
			t.Fatal("drifted source created effects")
		}
	})
}

func TestGuidedPlanRequiresIsolatedFailOnConflict(t *testing.T) {
	fixture := newPlanServiceTestFixture(t, false)
	request := fixture.request
	request.Endpoint = GuidedPlanEndpoint
	if _, err := normalizeCreatePlanRequest(request, fixture.now); err != nil {
		t.Fatalf("valid guided plan rejected: %v", err)
	}
	request.Plan.Binding.ConflictPolicy = ConflictOverwriteSelected
	if _, err := normalizeCreatePlanRequest(request, fixture.now); !errors.Is(err, ErrInvalidRecoveryPlan) {
		t.Fatalf("guided overwrite plan accepted: %v", err)
	}
	request = fixture.request
	request.Endpoint = GuidedPlanEndpoint
	request.Plan.Binding.Target.Mode = TargetModeInPlace
	if _, err := normalizeCreatePlanRequest(request, fixture.now); !errors.Is(err, ErrInvalidRecoveryPlan) {
		t.Fatalf("guided in-place plan accepted: %v", err)
	}
}
