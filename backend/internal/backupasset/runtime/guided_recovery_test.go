package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
)

func TestGuidedLegacyClusterDiscovery(t *testing.T) {
	const sql = "--\n-- PostgreSQL database cluster dump\n--\nCREATE ROLE postgres;\nALTER ROLE postgres WITH SUPERUSER INHERIT CREATEROLE CREATEDB LOGIN REPLICATION BYPASSRLS;\n-- Dumped from database version 16.2\n-- PostgreSQL database cluster dump complete\n--\n"
	for _, tc := range []string{"host", "docker", "long", "mixed", "missing_proof", "missing_node", "invalid_header", "truncated", "different_digest", "revoked", "read_failure", "large"} {
		t.Run(tc, func(t *testing.T) {
			f := newGuidedDiscoveryFixture()
			f.point.ComposedSource = false
			f.point.SourceProofStored = true
			f.point.ProducingNodeID = 2
			f.point.Semantics = backupasset.PointXirangManifest
			file := &f.entries[2]
			file.RelativePath = "app/.xirang-postgres.sql"
			f.payload = sql
			ids := []string{file.AssetRef.EntryID}
			switch tc {
			case "docker":
				file.RelativePath = ".xirang-docker-postgres.sql"
			case "long":
				f.payload = strings.Replace(sql, "-- PostgreSQL database cluster dump complete", strings.Repeat(" ", 4<<20)+"\n-- PostgreSQL database cluster dump complete", 1)
			case "large":
				f.payload = strings.Replace(sql, "-- PostgreSQL database cluster dump complete", strings.Repeat(" ", 5<<20)+"\n-- PostgreSQL database cluster dump complete", 1)
			case "mixed":
				ids = append(ids, f.entries[4].AssetRef.EntryID)
			case "missing_proof":
				f.point.SourceProofStored = false
			case "missing_node":
				f.point.ProducingNodeID = 0
			case "invalid_header":
				f.payload = "xx" + sql[2:]
			case "truncated":
				f.payload = sql[:len(sql)-20]
			case "revoked":
				f.afterClose = func() { f.revoked = true }
			case "read_failure":
				f.openErr = errors.New("private detail")
			}
			digest := sha256.Sum256([]byte(f.payload))
			file.ContentDigest = hex.EncodeToString(digest[:])
			file.Size = int64(len(f.payload))
			if tc == "different_digest" {
				file.ContentDigest = strings.Repeat("a", 64)
			}
			deps := f.dependencies()
			deps.maxBytes = 8 << 20
			result, err := detectGuidedRecoveryLaunch(context.Background(), deps, f.actor, f.session, f.point.RepositoryID, f.point.ID, f.point.Catalog.Generation.ID, ids)
			switch tc {
			case "host", "docker", "long", "large":
				if err != nil || result.Method != "postgres_cluster" || result.Status != recoverylaunch.Supported || result.ManifestDigest != file.ContentDigest || f.openCount != 1 {
					t.Fatalf("detection=%v err=%v opens=%d", result, err, f.openCount)
				}
			case "different_digest", "revoked", "read_failure":
				if err == nil || result.Method != "" || strings.Contains(err.Error(), "private detail") {
					t.Fatalf("accepted stale or unavailable source: %v", err)
				}
			default:
				if err != nil || result.Status != recoverylaunch.Unsupported || result.Method != "" {
					t.Fatalf("unexpected result=%v err=%v", result, err)
				}
				if (tc == "mixed" || tc == "missing_proof" || tc == "missing_node") && f.openCount != 0 {
					t.Fatal("opened an ineligible dump")
				}
			}
		})
	}
}

func guidedReadinessReceipt(t *testing.T, jobID, status string, checked time.Time) string {
	t.Helper()
	id := recoverytarget.Identity{Device: 1, Inode: 2, MountID: 3}
	started := true
	receipt, err := json.Marshal(map[string]any{
		"version": 1, "intent_digest": "intent",
		"inspection":  recovery.GuidedDeliveryInspection{Identity: recoverytarget.IdentitySet{Root: id, Parent: id}},
		"payload":     recovery.GuidedPayloadReceipt{Identity: id},
		"publication": recovery.GuidedPublicationReceipt{Identity: id},
		"management":  "compose",
		"effects":     []recovery.GuidedLaunchEffectReceipt{{Effect: recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchComposeUp, EffectID: strings.Repeat("1", 64)}, ProjectName: "xirang-" + jobID, ServicesEvidence: []recoverytarget.LaunchServiceEvidence{{Service: "app", ContainerID: strings.Repeat("2", 64), ImageID: "sha256:" + strings.Repeat("3", 64), NetworkID: strings.Repeat("4", 64), Started: &started}}}},
		"last_check":  recovery.GuidedLastCheck{Status: status, CheckedAt: checked},
	})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := secure.EncryptString(string(receipt))
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

func TestControlledJobLookupUsesOwnerAndOriginalPlanEndpoint(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_plans (id TEXT PRIMARY KEY, requester_id INTEGER, endpoint TEXT)`,
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, plan_id TEXT)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	plan, empty, guided, other, job := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32), strings.Repeat("d", 32), strings.Repeat("e", 32)
	for _, row := range []struct{ id, endpoint string }{{plan, "/api/v1/recovery-plans"}, {empty, "/api/v1/recovery-plans"}, {guided, recovery.GuidedPlanEndpoint}, {other, "/other"}} {
		if err := db.Exec("INSERT INTO backup_asset_recovery_plans VALUES (?, ?, ?)", row.id, 7, row.endpoint).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec("INSERT INTO backup_asset_recovery_jobs VALUES (?, ?)", job, plan).Error; err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{contentAuthorizer: &runtimeContentAuthorizer{db: db}}
	ctx := context.Background()
	id, err := runtime.GetControlledJob(ctx, 7, plan)
	if err != nil || id == nil || *id != job {
		t.Fatalf("job=%v err=%v", id, err)
	}
	id, err = runtime.GetControlledJob(ctx, 7, empty)
	if err != nil || id != nil {
		t.Fatalf("empty job=%v err=%v", id, err)
	}
	for _, tc := range []struct {
		owner uint
		plan  string
	}{{8, plan}, {0, plan}, {7, guided}, {7, other}, {7, strings.Repeat("f", 32)}, {7, "invalid"}} {
		if _, err := runtime.GetControlledJob(ctx, tc.owner, tc.plan); !errors.Is(err, backupasset.ErrNotFound) {
			t.Fatalf("owner=%d plan=%q err=%v", tc.owner, tc.plan, err)
		}
	}
	if err := db.Exec("UPDATE backup_asset_recovery_jobs SET id = ? WHERE plan_id = ?", "invalid", plan).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.GetControlledJob(ctx, 7, plan); !errors.Is(err, recovery.ErrRecoveryAPIUnavailable) {
		t.Fatalf("invalid stored job err=%v", err)
	}
}

func TestGuidedDurableReadsAreOwnerScopedAndProjectOnlySafeFields(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_GUIDED_VIEW_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	// Delivery reads do not require source tables.
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_plans (id TEXT PRIMARY KEY, requester_id INTEGER, endpoint TEXT, target_mode TEXT, conflict_policy TEXT, target_node_id INTEGER, target_root_id TEXT, encrypted_target_root_locator TEXT, root_locator_digest TEXT)`,
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, plan_id TEXT, state TEXT, workspace_phase TEXT, failure_category TEXT)`,
		`CREATE TABLE backup_asset_recovery_attempts (id TEXT PRIMARY KEY, job_id TEXT, created_at DATETIME, closed_at DATETIME)`,
		`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT PRIMARY KEY, requester_id INTEGER, encrypted_destination TEXT, launch_manifest_digest TEXT, phase TEXT, published_at DATETIME, failure_code TEXT, intent_digest TEXT, encrypted_execution_receipts TEXT, publication_evidence_digest TEXT)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AutoMigrate(&model.BackupAssetGuidedTarget{}); err != nil {
		t.Fatal(err)
	}
	planID, jobID, emptyPlan, legacyPlan := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32), strings.Repeat("d", 32)
	for _, row := range []struct{ id, endpoint string }{{planID, recovery.GuidedPlanEndpoint}, {emptyPlan, recovery.GuidedPlanEndpoint}, {legacyPlan, "/api/v1/recovery-plans"}} {
		if err := db.Exec("INSERT INTO backup_asset_recovery_plans (id, requester_id, endpoint) VALUES (?, ?, ?)", row.id, 7, row.endpoint).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec("INSERT INTO backup_asset_recovery_jobs VALUES (?, ?, ?, ?, ?)", jobID, planID, string(recovery.JobStateNeedsAttention), string(recovery.WorkspacePhaseNone), "guided_delivery_failed").Error; err != nil {
		t.Fatal(err)
	}
	ciphertext, err := secure.EncryptString("restores/app")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO backup_asset_recovery_deliveries VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)", jobID, 7, ciphertext, strings.Repeat("e", 64), "failed", time.Now().UTC(), "launch_failed", "intent", "", "").Error; err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{contentAuthorizer: &runtimeContentAuthorizer{db: db}}
	ctx := context.Background()
	id, err := runtime.GetGuidedJob(ctx, 7, planID)
	if err != nil || id == nil || *id != jobID {
		t.Fatalf("job=%v err=%v", id, err)
	}
	id, err = runtime.GetGuidedJob(ctx, 7, emptyPlan)
	if err != nil || id != nil {
		t.Fatalf("empty job=%v err=%v", id, err)
	}
	for _, plan := range []string{planID, legacyPlan} {
		owner := uint(8)
		if plan == legacyPlan {
			owner = 7
		}
		if _, err := runtime.GetGuidedJob(ctx, owner, plan); !errors.Is(err, backupasset.ErrNotFound) {
			t.Fatalf("foreign/legacy job: %v", err)
		}
	}
	view, err := runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.JobID != jobID || view.Destination != "restores/app" || view.Phase != "failed" || view.FailureCode != "launch_failed" || !view.FilesPublished || !view.StartRequested {
		t.Fatalf("view=%+v err=%v", view, err)
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if view.AbsoluteDestination != "" || strings.Contains(string(encoded), "absolute_destination") {
		t.Fatal("registered delivery gained an absolute destination")
	}
	for _, secret := range []string{ciphertext, strings.Repeat("e", 64), "receipt", "requester"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("private data in projection: %s", encoded)
		}
	}
	if _, err := runtime.GetGuidedDelivery(ctx, 8, jobID); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("foreign delivery: %v", err)
	}
	now := time.Now().UTC()
	for _, status := range []string{"ready", "not_ready", "unknown"} {
		sealed := guidedReadinessReceipt(t, jobID, status, now.Add(time.Minute))
		if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET failure_code = ?, publication_evidence_digest = ?, encrypted_execution_receipts = ? WHERE job_id = ?", "readiness_timeout", strings.Repeat("a", 64), sealed, jobID).Error; err != nil {
			t.Fatal(err)
		}
		view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
		if err != nil || !view.RecheckAvailable || view.GuidedReadiness == nil || view.GuidedReadiness.Status != status || !view.GuidedReadiness.CheckedAt.Equal(now.Add(time.Minute)) || view.FailureCode != "readiness_timeout" {
			t.Fatalf("delivery readiness %s: view=%+v err=%v", status, view, err)
		}
		if view.BusinessStatus != "unverified" || view.DatabaseStatus != "not_requested" {
			t.Fatalf("service observation inferred business or database success: %+v", view)
		}
	}
	// Old engine receipts could reach checking without recording whether start
	// actually succeeded. Reopening the delivery must not infer that fact.
	identity := recoverytarget.Identity{Device: 1, Inode: 2, MountID: 3}
	image, network, container := "sha256:"+strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64)
	binds := []recoverytarget.Identity{}
	for _, status := range []string{"", "not_ready", "unknown"} {
		legacy := map[string]any{
			"version": 1, "intent_digest": "intent",
			"inspection": recovery.GuidedDeliveryInspection{Identity: recoverytarget.IdentitySet{Root: identity, Parent: identity}},
			"payload":    recovery.GuidedPayloadReceipt{Identity: identity}, "publication": recovery.GuidedPublicationReceipt{Identity: identity},
			"progress": recovery.GuidedProgress{Stage: "checking", StartedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Hour)},
			"effects": []recovery.GuidedLaunchEffectReceipt{
				{Effect: recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchResolveImage, Service: "app", EffectID: strings.Repeat("4", 64)}, ResourceID: image},
				{Effect: recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchCreateNetwork, Service: "network", EffectID: strings.Repeat("5", 64)}, ResourceID: network},
				{Effect: recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchCreateContainer, Service: "app", EffectID: strings.Repeat("6", 64), ImageID: image, NetworkID: network}, ResourceID: container, BindIdentities: binds},
				{Effect: recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchStart, Service: "app", EffectID: strings.Repeat("7", 64), ContainerID: container, BindIdentities: binds}, ResourceID: container},
			},
		}
		if status != "" {
			legacy["last_check"] = recovery.GuidedLastCheck{Status: status, CheckedAt: now.Add(time.Minute)}
		}
		encoded, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		sealed, err := secure.EncryptString(string(encoded))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET failure_code = ?, encrypted_execution_receipts = ? WHERE job_id = ?", "execution_timeout", sealed, jobID).Error; err != nil {
			t.Fatal(err)
		}
		view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
		if err != nil || view.RecheckAvailable || view.AppStarted != nil || view.GuidedReadiness != nil || view.StoppedStage != "checking" {
			t.Fatalf("legacy start with %q observation: view=%+v err=%v", status, view, err)
		}
	}
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET failure_code = ? WHERE job_id = ?", "launch_failed", jobID).Error; err != nil {
		t.Fatal(err)
	}
	view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.GuidedReadiness != nil {
		t.Fatalf("non-readiness error was upgraded: view=%+v err=%v", view, err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET failure_code = ?, publication_evidence_digest = ? WHERE job_id = ?", "readiness_timeout", "", jobID).Error; err != nil {
		t.Fatal(err)
	}
	view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.GuidedReadiness != nil {
		t.Fatalf("old record without publication evidence was upgraded: view=%+v err=%v", view, err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET failure_code = ? WHERE job_id = ?", "launch_failed", jobID).Error; err != nil {
		t.Fatal(err)
	}
	receipt, err := json.Marshal(map[string]any{"version": 1, "intent_digest": "intent", "progress": recovery.GuidedProgress{Stage: "verifying", StartedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	sealedReceipt, err := secure.EncryptString(string(receipt))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET encrypted_execution_receipts = ? WHERE job_id = ?", sealedReceipt, jobID).Error; err != nil {
		t.Fatal(err)
	}
	view, err = runtime.GetGuidedDelivery(context.Background(), 7, jobID)
	if err != nil || view.Progress == nil || view.Progress.Stage != "verifying" {
		t.Fatalf("terminal progress: view=%+v err=%v", view, err)
	}
	attemptID := strings.Repeat("9", 32)
	if err := db.Exec("INSERT INTO backup_asset_recovery_attempts (id, job_id, created_at, closed_at) VALUES (?, ?, ?, ?)", attemptID, jobID, now, now).Error; err != nil {
		t.Fatal(err)
	}
	view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.FinishedAt == nil || !view.FinishedAt.Equal(now) || view.StoppedStage != "verifying" {
		t.Fatalf("terminal facts: view=%+v err=%v", view, err)
	}
	live := &guidedProgressSnapshotStub{attemptID: attemptID, progress: &recovery.GuidedProgress{Stage: "uploading", StartedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Hour)}}
	publication := newManagedRecoveryPublication()
	if err := publication.publish(&managedRecoveryGraph{guidedProgress: live}); err != nil {
		t.Fatal(err)
	}
	runtime.recoveryManager = &managedRecoveryRuntime{publication: publication}
	view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.Progress == nil || view.Progress.Stage != "uploading" {
		t.Fatalf("first terminal poll did not see live attempt: view=%+v err=%v", view, err)
	}
	if err := db.Exec("INSERT INTO backup_asset_recovery_attempts (id, job_id, created_at) VALUES (?, ?, ?)", strings.Repeat("8", 32), jobID, now.Add(time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.Progress == nil || view.Progress.Stage != "verifying" || view.FinishedAt != nil {
		t.Fatalf("stale attempt replaced durable progress or completion: view=%+v err=%v", view, err)
	}
	finalReceipt, err := json.Marshal(map[string]any{"version": 1, "intent_digest": "intent", "progress": recovery.GuidedProgress{Stage: "checking", StartedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	finalCiphertext, err := secure.EncryptString(string(finalReceipt))
	if err != nil {
		t.Fatal(err)
	}
	live.onSnapshot = func() {
		live.onSnapshot = nil
		live.progress = nil
		if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET encrypted_execution_receipts = ? WHERE job_id = ?", finalCiphertext, jobID).Error; err != nil {
			t.Fatal(err)
		}
	}
	view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.Progress == nil || view.Progress.Stage != "checking" || view.Phase != "failed" || view.FailureCode != "launch_failed" {
		t.Fatalf("terminal tracker-to-receipt handoff: view=%+v err=%v", view, err)
	}
	runtime.recoveryManager = nil
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET encrypted_execution_receipts = ? WHERE job_id = ?", "enc:v2:invalid", jobID).Error; err != nil {
		t.Fatal(err)
	}
	view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.Progress != nil || view.Phase != "failed" {
		t.Fatalf("corrupt diagnostics affected delivery: view=%+v err=%v", view, err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET encrypted_execution_receipts = ? WHERE job_id = ?", "", jobID).Error; err != nil {
		t.Fatal(err)
	}
	rootID := "guided-" + strings.Repeat("f", 25)
	root := "/private/restore-parent"
	rootDigest, err := settings.RecoveryTargetRootLocatorDigest(27, rootID, root)
	if err != nil {
		t.Fatal(err)
	}
	rootCiphertext, err := secure.EncryptString(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_plans SET target_mode = ?, conflict_policy = ?, target_node_id = ?, target_root_id = ?, encrypted_target_root_locator = ?, root_locator_digest = ? WHERE id = ?", "isolated", "fail_on_conflict", 27, rootID, rootCiphertext, rootDigest, planID).Error; err != nil {
		t.Fatal(err)
	}
	leafCiphertext, err := secure.EncryptString("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET encrypted_destination = ? WHERE job_id = ?", leafCiphertext, jobID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.BackupAssetGuidedTarget{PlanID: planID, TargetNodeID: 27, TargetRootID: rootID, EncryptedLeaf: "app", ParentDevice: 1, ParentInode: 2, ParentMountID: 3}).Error; err != nil {
		t.Fatal(err)
	}
	view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.Destination != "app" || view.AbsoluteDestination != root+"/app" {
		t.Fatalf("direct projection: view=%+v err=%v", view, err)
	}
	encoded, err = json.Marshal(view)
	if err != nil || !strings.Contains(string(encoded), `"absolute_destination":"/private/restore-parent/app"`) || strings.Contains(string(encoded), rootCiphertext) || strings.Contains(string(encoded), "parent_inode") {
		t.Fatalf("direct projection encoded unsafe or incomplete: %s, %v", encoded, err)
	}
	if _, err := runtime.GetGuidedDelivery(ctx, 8, jobID); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("foreign direct delivery: %v", err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET encrypted_destination = ? WHERE job_id = ?", ciphertext, jobID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.GetGuidedDelivery(ctx, 7, jobID); !errors.Is(err, recovery.ErrRecoveryAPIUnavailable) {
		t.Fatalf("switched direct delivery: %v", err)
	}
	if err := db.Where("plan_id = ?", planID).Delete(&model.BackupAssetGuidedTarget{}).Error; err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ column, value string }{{"phase", "private-phase"}, {"failure_code", "private-failure"}, {"encrypted_destination", "../escape"}} {
		if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET "+change.column+" = ? WHERE job_id = ?", change.value, jobID).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := runtime.GetGuidedDelivery(ctx, 7, jobID); !errors.Is(err, recovery.ErrRecoveryAPIUnavailable) {
			t.Fatalf("unsafe %s: %v", change.column, err)
		}
		if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET encrypted_destination = ?, phase = ?, failure_code = ? WHERE job_id = ?", ciphertext, "failed", "launch_failed", jobID).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		jobState, phase, failure string
		published                bool
		wantPhase, wantFailure   string
	}{
		{"canceled", "awaiting_files", "", false, "awaiting_files", ""},
		{"failed", "publishing", "", false, "unknown", "dispatch_unknown"},
		{"needs_attention", "starting", "", true, "unknown", "dispatch_unknown"},
		{"canceled", "checking", "", true, "unknown", "dispatch_unknown"},
		{"failed", "published", "", true, "failed", "unavailable"},
		{"failed", "failed", "execution_timeout", false, "failed", "execution_timeout"},
		{"needs_attention", "failed", "execution_timeout", true, "failed", "execution_timeout"},
		{"running", "publishing", "", false, "publishing", ""},
		{"succeeded", "succeeded", "", true, "succeeded", ""},
	} {
		var publishedAt any
		if test.published {
			publishedAt = time.Now().UTC()
		}
		if err := db.Exec("UPDATE backup_asset_recovery_jobs SET state = ? WHERE id = ?", test.jobState, jobID).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET phase = ?, failure_code = ?, published_at = ? WHERE job_id = ?", test.phase, test.failure, publishedAt, jobID).Error; err != nil {
			t.Fatal(err)
		}
		view, err := runtime.GetGuidedDelivery(ctx, 7, jobID)
		if err != nil || view.Phase != test.wantPhase || view.FailureCode != test.wantFailure || view.FilesPublished != test.published {
			t.Fatalf("state %s phase %s: view=%+v err=%v", test.jobState, test.phase, view, err)
		}
	}
	// Commit a representative receipt with two logical databases sharing
	// one instance. The read path must not infer an application start.
	hash, containerID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	frame := sha256.New()
	field := func(s string) {
		_, _ = frame.Write(binary.BigEndian.AppendUint64(nil, uint64(len(s))))
		_, _ = frame.Write([]byte(s))
	}
	field("xirang/recovery/guided-pg-import/v1")
	_, _ = frame.Write(binary.BigEndian.AppendUint64(nil, 3))
	field("intent")
	field(hash)
	field(hash)
	pg := recovery.GuidedLaunchEffect{Kind: "pg_import", EffectID: hex.EncodeToString(frame.Sum(nil))}
	for _, tc := range []struct{ state, phase, dispatch, wantPhase, wantDB string }{
		{"canceled", "awaiting_files", "", "awaiting_files", "failed"},
		{"needs_attention", "starting", "", "failed", "failed"},
		{"needs_attention", "starting", "import", "unknown", "unknown"},
		{"failed", "failed", "import", "unknown", "unknown"},
		{"canceled", "starting", "compose", "unknown", "imported"},
		{"failed", "failed", "confirmed", "failed", "imported"},
	} {
		r := map[string]any{"version": 1, "intent_digest": "intent", "management": "compose", "database_scope": "database"}
		var published any
		if tc.phase != "awaiting_files" {
			published = now
			r["publication"] = recovery.GuidedPublicationReceipt{Identity: identity}
		}
		if tc.dispatch == "import" {
			r["pending_effect"] = pg
		}
		if tc.wantDB == "imported" {
			r["database"] = recovery.GuidedLaunchEffectReceipt{Effect: pg, PGImported: []string{hash, hash}, PGContainers: []string{containerID, containerID}}
			if tc.dispatch == "compose" {
				r["pending_effect"] = recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchComposeUp, EffectID: hash}
			}
		}
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		sealed, err := secure.EncryptString(string(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("UPDATE backup_asset_recovery_jobs SET state=? WHERE id=?", tc.state, jobID).Error; err != nil {
			t.Fatal(err)
		}
		code := ""
		if tc.phase == "failed" {
			code = "launch_failed"
		}
		if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET phase=?,failure_code=?,published_at=?,publication_evidence_digest=?,encrypted_execution_receipts=? WHERE job_id=?", tc.phase, code, published, hash, sealed, jobID).Error; err != nil {
			t.Fatal(err)
		}
		view, err := runtime.GetGuidedDelivery(ctx, 7, jobID)
		if err != nil || view.Phase != tc.wantPhase || view.DatabaseStatus != tc.wantDB || view.AppStarted != nil || view.BusinessStatus != "unverified" || tc.wantPhase == "unknown" && view.FailureCode != "dispatch_unknown" {
			t.Fatalf("case %+v: view=%+v err=%v", tc, view, err)
		}
		if tc.wantDB == "imported" {
			if len(view.DatabaseContainerIDs) != 1 || view.DatabaseContainerIDs[0] != containerID {
				t.Fatal("shared instance not projected exactly once")
			}
		} else if view.DatabaseContainerIDs != nil {
			t.Fatal("unconfirmed identity projected")
		}
	}
	uncertain, err := secure.EncryptString(`{"version":1,"intent_digest":"intent","prepare_dispatched":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_jobs SET state = ?, workspace_phase = ? WHERE id = ?", "canceled", "none", jobID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET phase = ?, failure_code = ?, published_at = ?, encrypted_execution_receipts = ? WHERE job_id = ?", "awaiting_files", "", nil, uncertain, jobID).Error; err != nil {
		t.Fatal(err)
	}
	view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.Phase != "unknown" || view.FailureCode != "dispatch_unknown" {
		t.Fatalf("canceled pending dispatch lost uncertainty: view=%+v err=%v", view, err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_jobs SET workspace_phase = ? WHERE id = ?", "writing", jobID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET encrypted_execution_receipts = ? WHERE job_id = ?", "", jobID).Error; err != nil {
		t.Fatal(err)
	}
	view, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || view.Phase != "failed" || view.FailureCode != "unavailable" {
		t.Fatalf("non-pristine cancellation projection: view=%+v err=%v", view, err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_jobs SET state = ? WHERE id = ?", "succeeded", jobID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE backup_asset_recovery_deliveries SET phase = ? WHERE job_id = ?", "starting", jobID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.GetGuidedDelivery(ctx, 7, jobID); !errors.Is(err, recovery.ErrRecoveryAPIUnavailable) {
		t.Fatalf("inconsistent success: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := runtime.GetGuidedDelivery(cancelled, 7, jobID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}

func TestGuidedDeliveryFencesProgressDuringAttemptTakeover(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_GUIDED_TAKEOVER_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_plans (id TEXT PRIMARY KEY, requester_id INTEGER, endpoint TEXT, target_mode TEXT, conflict_policy TEXT, target_node_id INTEGER, target_root_id TEXT, encrypted_target_root_locator TEXT, root_locator_digest TEXT)`,
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, plan_id TEXT, state TEXT, workspace_phase TEXT, failure_category TEXT)`,
		`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT PRIMARY KEY, requester_id INTEGER, encrypted_destination TEXT, launch_manifest_digest TEXT, phase TEXT, published_at DATETIME, failure_code TEXT, intent_digest TEXT, encrypted_execution_receipts TEXT, publication_evidence_digest TEXT)`,
		`CREATE TABLE backup_asset_recovery_attempts (id TEXT PRIMARY KEY, job_id TEXT, owner_id TEXT, fence INTEGER, state TEXT, created_at DATETIME, closed_at DATETIME)`,
		`CREATE TABLE backup_asset_recovery_node_leases (job_id TEXT, attempt_id TEXT, owner_id TEXT, fence INTEGER, state TEXT)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AutoMigrate(&model.BackupAssetGuidedTarget{}); err != nil {
		t.Fatal(err)
	}
	jobID, planID, oldID, newID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32), strings.Repeat("d", 32)
	now := time.Date(2026, 12, 12, 9, 7, 0, 0, time.UTC)
	transferred := int64(190000000)
	oldProgress := recovery.GuidedProgress{AttemptID: oldID, Stage: "uploading", StartedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Hour), TransferredBytes: &transferred}
	receipt, err := json.Marshal(map[string]any{"version": 1, "intent_digest": "intent", "progress": oldProgress})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := secure.EncryptString(string(receipt))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO backup_asset_recovery_plans (id, requester_id, endpoint) VALUES (?, ?, ?)`, []any{planID, 7, recovery.GuidedPlanEndpoint}},
		{`INSERT INTO backup_asset_recovery_jobs VALUES (?, ?, ?, ?, ?)`, []any{jobID, planID, "running", "none", ""}},
		{`INSERT INTO backup_asset_recovery_deliveries VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, []any{jobID, 7, "restores/app", "", "awaiting_files", nil, "", "intent", sealed, ""}},
		{`INSERT INTO backup_asset_recovery_attempts VALUES (?, ?, ?, ?, ?, ?, ?)`, []any{oldID, jobID, "old-worker", 1, "running", now, nil}},
		{`INSERT INTO backup_asset_recovery_node_leases VALUES (?, ?, ?, ?, ?)`, []any{jobID, oldID, "old-worker", 1, "active"}},
	} {
		if err := db.Exec(statement.query, statement.args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	live := &guidedProgressSnapshotStub{attemptID: oldID, progress: &oldProgress}
	publication := newManagedRecoveryPublication()
	if err := publication.publish(&managedRecoveryGraph{guidedProgress: live}); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{contentAuthorizer: &runtimeContentAuthorizer{db: db}, recoveryManager: &managedRecoveryRuntime{publication: publication}}
	ctx := context.Background()
	before, err := runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || before.Progress == nil || before.Progress.AttemptID != oldID {
		t.Fatalf("before takeover: view=%+v err=%v", before, err)
	}
	// Commit the same attempt and node-lease transitions as takeover while the
	// old tracker is still registered, immediately after taking its snapshot.
	live.onSnapshot = func() {
		live.onSnapshot = nil
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec(`UPDATE backup_asset_recovery_attempts SET state = ?, closed_at = ? WHERE id = ?`, "lost", now.Add(time.Second), oldID).Error; err != nil {
				return err
			}
			if err := tx.Exec(`INSERT INTO backup_asset_recovery_attempts VALUES (?, ?, ?, ?, ?, ?, ?)`, newID, jobID, "new-worker", 2, "running", now.Add(time.Second), nil).Error; err != nil {
				return err
			}
			return tx.Exec(`UPDATE backup_asset_recovery_node_leases SET attempt_id = ?, owner_id = ?, fence = ? WHERE job_id = ?`, newID, "new-worker", 2, jobID).Error
		}); err != nil {
			t.Fatal(err)
		}
	}
	window, err := runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || window.Progress != nil {
		t.Fatalf("takeover window exposed old progress: view=%+v err=%v", window, err)
	}
	live.progress = nil
	window, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || window.Progress != nil {
		t.Fatalf("stale persisted progress after takeover: view=%+v err=%v", window, err)
	}
	unattributed := oldProgress
	unattributed.AttemptID = ""
	unattributedReceipt, err := json.Marshal(map[string]any{"version": 1, "intent_digest": "intent", "progress": unattributed})
	if err != nil {
		t.Fatal(err)
	}
	unattributedSealed, err := secure.EncryptString(string(unattributedReceipt))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE backup_asset_recovery_deliveries SET encrypted_execution_receipts = ? WHERE job_id = ?`, unattributedSealed, jobID).Error; err != nil {
		t.Fatal(err)
	}
	window, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || window.Progress != nil {
		t.Fatalf("unattributed persisted progress after takeover: view=%+v err=%v", window, err)
	}
	if err := db.Exec(`UPDATE backup_asset_recovery_deliveries SET encrypted_execution_receipts = ? WHERE job_id = ?`, sealed, jobID).Error; err != nil {
		t.Fatal(err)
	}
	live.attemptID = newID
	live.progress = &recovery.GuidedProgress{AttemptID: newID, Stage: "preparing", StartedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Hour)}
	current, err := runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || current.Progress == nil || current.Progress.AttemptID != newID || current.Progress.TransferredBytes != nil {
		t.Fatalf("new attempt: view=%+v err=%v", current, err)
	}
	live.progress.AttemptID = ""
	current, err = runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || current.Progress != nil {
		t.Fatalf("unattributed live progress: view=%+v err=%v", current, err)
	}
	if err := db.Exec(`UPDATE backup_asset_recovery_jobs SET state = ?, failure_category = ? WHERE id = ?`, "needs_attention", "guided_delivery_failed", jobID).Error; err != nil {
		t.Fatal(err)
	}
	live.progress = nil
	terminal, err := runtime.GetGuidedDelivery(ctx, 7, jobID)
	if err != nil || terminal.Progress == nil || terminal.Progress.AttemptID != oldID {
		t.Fatalf("terminal historical progress: view=%+v err=%v", terminal, err)
	}
}

type guidedProgressSnapshotStub struct {
	progress   *recovery.GuidedProgress
	attemptID  string
	onSnapshot func()
}

func (stub *guidedProgressSnapshotStub) SnapshotWithAttempt(string) (*recovery.GuidedProgress, string) {
	if stub.onSnapshot != nil {
		stub.onSnapshot()
	}
	return stub.progress, stub.attemptID
}

type guidedFacadeBackend struct {
	result recovery.GuidedStartResult
	err    error
}

func (backend *guidedFacadeBackend) ReplayAuthorization(context.Context, recovery.RecoveryAuthorizationRequest) (recovery.RecoveryAuthorizationResult, bool, error) {
	return recovery.RecoveryAuthorizationResult{}, false, nil
}
func (backend *guidedFacadeBackend) Authorize(context.Context, recovery.RecoveryAuthorizationRequest) (recovery.RecoveryAuthorizationResult, error) {
	return recovery.RecoveryAuthorizationResult{}, nil
}
func (backend *guidedFacadeBackend) GuidedStartIntentDigest(context.Context, recovery.GuidedStartRequest) (string, error) {
	return "digest", backend.err
}
func (backend *guidedFacadeBackend) StartGuidedRecovery(context.Context, recovery.GuidedStartRequest) (recovery.GuidedStartResult, error) {
	return backend.result, backend.err
}

func TestGuidedStartUsesAdmissionAndWakesOnlySuccessfulJob(t *testing.T) {
	jobID := strings.Repeat("a", 32)
	backend := &guidedFacadeBackend{result: recovery.GuidedStartResult{JobID: jobID}}
	worker := &managedRecoveryWorker{wake: make(chan string, 1)}
	publication := newManagedRecoveryPublication()
	graph := &managedRecoveryGraph{admissionEnabled: true, authorization: backend, worker: worker}
	if err := publication.publish(graph); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{recoveryAuthorization: &managedRecoveryAuthorizationFacade{publication: publication}}
	request := recovery.GuidedStartRequest{}
	if digest, err := runtime.GuidedStartIntentDigest(context.Background(), request); err != nil || digest != "digest" {
		t.Fatalf("digest=%q err=%v", digest, err)
	}
	for _, replay := range []bool{false, true} {
		backend.result.Replay = replay
		if _, err := runtime.StartGuidedRecovery(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-worker.wake:
			if got != jobID {
				t.Fatalf("wake %q", got)
			}
		default:
			t.Fatal("missing wake")
		}
	}
	backend.err = errors.New("failed")
	if _, err := runtime.StartGuidedRecovery(context.Background(), request); err == nil {
		t.Fatal("expected failure")
	}
	select {
	case <-worker.wake:
		t.Fatal("woke failed start")
	default:
	}
	publication.unpublish()
	if _, err := runtime.StartGuidedRecovery(context.Background(), request); !errors.Is(err, recovery.ErrRecoveryPlanUnavailable) {
		t.Fatalf("unpublished: %v", err)
	}
}
