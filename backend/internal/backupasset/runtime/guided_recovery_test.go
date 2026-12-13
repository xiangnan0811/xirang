package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
)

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
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, plan_id TEXT, state TEXT, workspace_phase TEXT)`,
		`CREATE TABLE backup_asset_recovery_attempts (id TEXT PRIMARY KEY, job_id TEXT, created_at DATETIME, closed_at DATETIME)`,
		`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT PRIMARY KEY, requester_id INTEGER, encrypted_destination TEXT, launch_manifest_digest TEXT, phase TEXT, published_at DATETIME, failure_code TEXT, intent_digest TEXT, encrypted_execution_receipts TEXT)`,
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
	if err := db.Exec("INSERT INTO backup_asset_recovery_jobs VALUES (?, ?, ?, ?)", jobID, planID, string(recovery.JobStateNeedsAttention), string(recovery.WorkspacePhaseNone)).Error; err != nil {
		t.Fatal(err)
	}
	ciphertext, err := secure.EncryptString("restores/app")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO backup_asset_recovery_deliveries VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)", jobID, 7, ciphertext, strings.Repeat("e", 64), "failed", time.Now().UTC(), "launch_failed", "intent", "").Error; err != nil {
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
