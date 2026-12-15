package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
)

func readinessFixture(t *testing.T) (model.BackupAssetRecoveryDelivery, guidedReceipts) {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_GUIDED_READINESS_KEY_FOR_TEST_ONLY")
	now := time.Date(2026, 12, 12, 9, 21, 42, 0, time.UTC)
	identity := recoverytarget.Identity{Inode: 1, MountID: 1}
	jobID := strings.Repeat("a", 32)
	started := true
	receipts := guidedReceipts{
		Version: 1, IntentDigest: strings.Repeat("b", 64), Management: "compose",
		Inspection: &GuidedDeliveryInspection{Identity: recoverytarget.IdentitySet{Root: identity, Parent: identity}},
		Payload:    &GuidedPayloadReceipt{Identity: identity}, Publication: &GuidedPublicationReceipt{Identity: identity},
		Effects:   []GuidedLaunchEffectReceipt{{Effect: GuidedLaunchEffect{Kind: GuidedLaunchComposeUp, EffectID: strings.Repeat("c", 64)}, ProjectName: "xirang-" + jobID, ServicesEvidence: []recoverytarget.LaunchServiceEvidence{{Service: "app", ContainerID: strings.Repeat("d", 64), ImageID: "sha256:" + strings.Repeat("e", 64), NetworkID: strings.Repeat("f", 64), Started: &started}}}},
		Progress:  &GuidedProgress{Stage: "checking", StartedAt: now, DeadlineAt: now.Add(time.Minute), UpdatedAt: now},
		LastCheck: &GuidedLastCheck{Status: "ready", CheckedAt: now.Add(30 * time.Minute)},
	}
	delivery := model.BackupAssetRecoveryDelivery{JobID: jobID, RequesterID: 17, IntentDigest: receipts.IntentDigest, Phase: "failed", FailureCode: "readiness_timeout", PublishedAt: &now, PublicationEvidenceDigest: strings.Repeat("1", 64), LaunchManifestDigest: strings.Repeat("2", 64)}
	return delivery, receipts
}

func readinessEncode(t *testing.T, delivery model.BackupAssetRecoveryDelivery, receipts guidedReceipts) model.BackupAssetRecoveryDelivery {
	t.Helper()
	encoded, err := json.Marshal(receipts)
	if err != nil {
		t.Fatal(err)
	}
	delivery.EncryptedExecutionReceipts = string(encoded)
	return delivery
}

func TestProjectGuidedReadinessRequiresTerminalCheckingAndEvidence(t *testing.T) {
	base, receipts := readinessFixture(t)
	if !GuidedRecheckAvailable(readinessEncode(t, base, receipts)) {
		t.Fatal("confirmed Compose startup should permit recheck after timeout")
	}
	for _, status := range []string{"ready", "not_ready", "unknown"} {
		receipts.LastCheck.Status = status
		got := ProjectGuidedReadiness(JobStateNeedsAttention, "guided_delivery_failed", readinessEncode(t, base, receipts))
		if got == nil || got.Status != status || !got.CheckedAt.Equal(receipts.LastCheck.CheckedAt) {
			t.Fatalf("%s: %+v", status, got)
		}
	}
	receipts.LastCheck.Status = "ready"
	tests := []struct {
		name     string
		state    JobState
		category string
		change   func(*model.BackupAssetRecoveryDelivery, *guidedReceipts)
	}{
		{"unrelated failure", JobStateNeedsAttention, "partial_write", func(*model.BackupAssetRecoveryDelivery, *guidedReceipts) {}},
		{"canceled", JobStateCanceled, "guided_delivery_failed", func(*model.BackupAssetRecoveryDelivery, *guidedReceipts) {}},
		{"launch failure", JobStateNeedsAttention, "guided_delivery_failed", func(d *model.BackupAssetRecoveryDelivery, _ *guidedReceipts) { d.FailureCode = "launch_failed" }},
		{"missing publication proof", JobStateNeedsAttention, "guided_delivery_failed", func(d *model.BackupAssetRecoveryDelivery, _ *guidedReceipts) { d.PublicationEvidenceDigest = "" }},
		{"identity drift", JobStateNeedsAttention, "guided_delivery_failed", func(_ *model.BackupAssetRecoveryDelivery, r *guidedReceipts) { r.Publication.Identity.Inode++ }},
		{"pending dispatch", JobStateNeedsAttention, "guided_delivery_failed", func(_ *model.BackupAssetRecoveryDelivery, r *guidedReceipts) { r.PendingEffect = &GuidedLaunchEffect{} }},
		{"missing service start", JobStateNeedsAttention, "guided_delivery_failed", func(_ *model.BackupAssetRecoveryDelivery, r *guidedReceipts) {
			r.Effects[0].ServicesEvidence[0].Started = nil
			r.Progress = nil
		}},
		{"bad status", JobStateNeedsAttention, "guided_delivery_failed", func(_ *model.BackupAssetRecoveryDelivery, r *guidedReceipts) { r.LastCheck.Status = "other" }},
		{"local rejection before checking", JobStateNeedsAttention, "guided_delivery_failed", func(d *model.BackupAssetRecoveryDelivery, r *guidedReceipts) {
			d.FailureCode = "unavailable"
			r.Progress.Stage = "starting"
		}},
		{"local rejection without stage", JobStateNeedsAttention, "guided_delivery_failed", func(d *model.BackupAssetRecoveryDelivery, r *guidedReceipts) {
			d.FailureCode = "unavailable"
			r.Progress = nil
		}},
		{"old timeout outside checking", JobStateNeedsAttention, "guided_delivery_failed", func(d *model.BackupAssetRecoveryDelivery, r *guidedReceipts) {
			d.FailureCode = "execution_timeout"
			r.Progress.Stage = "starting"
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, r := readinessFixture(t)
			tc.change(&d, &r)
			if got := ProjectGuidedReadiness(tc.state, tc.category, readinessEncode(t, d, r)); got != nil {
				t.Fatalf("unexpected projection: %+v", got)
			}
		})
	}
	for _, code := range []string{"execution_timeout", "unavailable"} {
		base.FailureCode = code
		if got := ProjectGuidedReadiness(JobStateNeedsAttention, "guided_delivery_failed", readinessEncode(t, base, receipts)); got == nil || got.Status != "ready" {
			t.Fatalf("checking failure %s should resolve to the verified status: %+v", code, got)
		}
	}
	receipts.Effects[0].ServicesEvidence[0].Started = nil
	legacy := readinessEncode(t, base, receipts)
	if got := ProjectGuidedReadiness(JobStateNeedsAttention, "guided_delivery_failed", legacy); got != nil || GuidedRecheckAvailable(legacy) {
		t.Fatal("checking without explicit service startup cannot establish readiness")
	}
	receipts.Effects[0].ServicesEvidence[0].Started = new(true)
	base.Phase, base.FailureCode = "succeeded", ""
	if got := ProjectGuidedReadiness(JobStateSucceeded, "", readinessEncode(t, base, receipts)); got == nil {
		t.Fatal("successful execution should be eligible")
	}
}

// The effect shape matches the Engine receipt persisted before bfcb2738:
// no Started, port, service metadata, or Compose fields were recorded.
func TestLegacyEngineCheckingCannotEstablishRecheckReadiness(t *testing.T) {
	delivery, modern := readinessFixture(t)
	delivery.FailureCode = "execution_timeout"
	type oldEffectReceipt struct {
		Effect         GuidedLaunchEffect
		ResourceID     string
		BindIdentities []recoverytarget.Identity
	}
	type oldReceipt struct {
		Version      int                       `json:"version"`
		IntentDigest string                    `json:"intent_digest"`
		Inspection   *GuidedDeliveryInspection `json:"inspection"`
		Payload      *GuidedPayloadReceipt     `json:"payload"`
		Publication  *GuidedPublicationReceipt `json:"publication"`
		Effects      []oldEffectReceipt        `json:"effects"`
		Progress     *GuidedProgress           `json:"progress"`
		LastCheck    *GuidedLastCheck          `json:"last_check"`
	}
	digest := func(c string) string { return strings.Repeat(c, 64) }
	image, network, container := "sha256:"+digest("a"), digest("b"), digest("c")
	binds := []recoverytarget.Identity{}
	old := oldReceipt{Version: 1, IntentDigest: delivery.IntentDigest, Inspection: modern.Inspection, Payload: modern.Payload, Publication: modern.Publication, Progress: modern.Progress, LastCheck: modern.LastCheck,
		Effects: []oldEffectReceipt{
			{Effect: GuidedLaunchEffect{Kind: GuidedLaunchResolveImage, Service: "app", EffectID: digest("1")}, ResourceID: image},
			{Effect: GuidedLaunchEffect{Kind: GuidedLaunchCreateNetwork, Service: "network", EffectID: digest("2")}, ResourceID: network},
			{Effect: GuidedLaunchEffect{Kind: GuidedLaunchCreateContainer, Service: "app", EffectID: digest("3"), ImageID: image, NetworkID: network}, ResourceID: container, BindIdentities: binds},
			{Effect: GuidedLaunchEffect{Kind: GuidedLaunchStart, Service: "app", EffectID: digest("4"), ContainerID: container, BindIdentities: binds}, ResourceID: container},
		}}
	encoded, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	delivery.EncryptedExecutionReceipts = string(encoded)
	facts := GuidedReceiptSummary(delivery)
	if facts == nil || facts.AppStarted != nil {
		t.Fatalf("legacy startup: %+v", facts)
	}
	if GuidedRecheckAvailable(delivery) || ProjectGuidedReadiness(JobStateNeedsAttention, "guided_delivery_failed", delivery) != nil {
		t.Fatal("legacy checking projected readiness without startup evidence")
	}
	receipts, err := readGuidedReceipts(delivery)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guidedRecheckServices(delivery, receipts); !errors.Is(err, ErrRecoveryAPIConflict) {
		t.Fatalf("legacy recheck: %v", err)
	}
}

func TestGuidedRecheckCommitRejectsReverseCompletion(t *testing.T) {
	_, receipts := readinessFixture(t)
	initial := guidedObservationSnapshot{receipts: receipts}
	current := initial
	first := receipts.LastCheck.CheckedAt.Add(time.Minute)
	if !guidedObservationCanCommit(initial, current, first) {
		t.Fatal("first observation rejected")
	}
	current.receipts.LastCheck = &GuidedLastCheck{Status: "not_ready", CheckedAt: first}
	if guidedObservationCanCommit(initial, current, first.Add(time.Minute)) {
		t.Fatal("late completion overwrote an intervening observation")
	}
	if guidedObservationCanCommit(current, current, first) {
		t.Fatal("equal timestamp accepted")
	}
	if !guidedObservationCanCommit(current, current, first.Add(time.Second)) {
		t.Fatal("fresh observation rejected")
	}
	changed := current
	changed.delivery.LaunchManifestDigest = "another identity"
	if guidedObservationCanCommit(current, changed, first.Add(time.Second)) {
		t.Fatal("changed target identity accepted")
	}
}

func readinessTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = pool.Close() })
	return db
}

func TestGuidedRecheckPersistenceRejectsReverseCompletion(t *testing.T) {
	db := readinessTestDB(t)
	if err := db.AutoMigrate(&model.BackupAssetRecoveryDelivery{}); err != nil {
		t.Fatal(err)
	}
	delivery, receipts := readinessFixture(t)
	delivery = readinessEncode(t, delivery, receipts)
	if err := db.Create(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	initial := guidedObservationSnapshot{delivery: delivery, receipts: receipts}
	readCurrent := func(tx *gorm.DB) guidedObservationSnapshot {
		var stored model.BackupAssetRecoveryDelivery
		if err := tx.Where("job_id = ?", delivery.JobID).First(&stored).Error; err != nil {
			t.Fatal(err)
		}
		decoded, err := readGuidedReceipts(stored)
		if err != nil {
			t.Fatal(err)
		}
		return guidedObservationSnapshot{delivery: stored, receipts: decoded}
	}
	first := GuidedCheck{SchemaVersion: 1, CheckedAt: receipts.LastCheck.CheckedAt.Add(time.Minute), Status: "not_ready"}
	if err := db.Transaction(func(tx *gorm.DB) error { return guidedCommitCheckTx(tx, initial, readCurrent(tx), first) }); err != nil {
		t.Fatalf("first completion: %v", err)
	}
	late := GuidedCheck{SchemaVersion: 1, CheckedAt: first.CheckedAt.Add(time.Minute), Status: "ready"}
	if err := db.Transaction(func(tx *gorm.DB) error { return guidedCommitCheckTx(tx, initial, readCurrent(tx), late) }); !errors.Is(err, ErrRecoveryAPIConflict) {
		t.Fatalf("late completion: %v", err)
	}
	current := readCurrent(db)
	if current.receipts.LastCheck == nil || current.receipts.LastCheck.Status != "not_ready" || !current.receipts.LastCheck.CheckedAt.Equal(first.CheckedAt) {
		t.Fatalf("committed result was overwritten: %+v", current.receipts.LastCheck)
	}
}

func TestRecoveryJobProjectsPersistedReadinessWithoutChangingOutcome(t *testing.T) {
	db := readinessTestDB(t)
	if err := db.AutoMigrate(&model.BackupAssetRecoveryPlan{}, &model.BackupAssetRecoveryJob{}, &model.BackupAssetRecoveryJobItem{}, &model.BackupAssetRecoveryResultSet{}, &model.BackupAssetRecoveryDelivery{}); err != nil {
		t.Fatal(err)
	}
	delivery, receipts := readinessFixture(t)
	delivery = readinessEncode(t, delivery, receipts)
	now := *delivery.PublishedAt
	planID := strings.Repeat("3", 32)
	plan := model.BackupAssetRecoveryPlan{ID: planID, RequesterID: 17, Endpoint: GuidedPlanEndpoint, State: string(PlanStateExecuted), TransitionRevision: 1, TargetMode: string(TargetModeIsolated), TargetNodeID: 9, TargetRootID: "root", ConflictPolicy: string(ConflictFailOnConflict), CreatedAt: now, UpdatedAt: now}
	job := model.BackupAssetRecoveryJob{ID: delivery.JobID, PlanID: planID, State: string(JobStateNeedsAttention), FailureCategory: "guided_delivery_failed", TransitionRevision: 2, TargetMode: string(TargetModeIsolated), TargetNodeID: 9, TargetRootID: "root", CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	service, err := NewAPIService(APIServiceDependencies{DB: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	view, err := service.GetJob(context.Background(), 17, job.ID)
	if err != nil || view.State != JobStateNeedsAttention || view.FailureCategory != RecoveryPublicFailureGuidedDeliveryFailed || view.GuidedReadiness == nil || view.GuidedReadiness.Status != "ready" {
		t.Fatalf("view=%+v err=%v", view, err)
	}
	if _, err := service.GetJob(context.Background(), 18, job.ID); !errors.Is(err, ErrRecoveryAPIObjectNotFound) {
		t.Fatalf("foreign job: %v", err)
	}
	receipts.LastCheck = &GuidedLastCheck{Status: "unknown", CheckedAt: receipts.LastCheck.CheckedAt.Add(time.Minute)}
	updated := readinessEncode(t, delivery, receipts)
	if err := db.Model(&model.BackupAssetRecoveryDelivery{}).Where("job_id = ?", job.ID).Update("encrypted_execution_receipts", updated.EncryptedExecutionReceipts).Error; err != nil {
		t.Fatal(err)
	}
	view, err = service.GetJob(context.Background(), 17, job.ID)
	if err != nil || view.GuidedReadiness == nil || view.GuidedReadiness.Status != "unknown" || view.State != JobStateNeedsAttention {
		t.Fatalf("refreshed view=%+v err=%v", view, err)
	}
}
