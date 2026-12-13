package recovery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"
)

// Exercise the preview's actual persisted preflight gate against the real
// PreflightService transition, rather than inventing a ready plan or row.
func TestGuidedPreviewAdmissionAfterRealPreflight(t *testing.T) {
	fixture := newPreflightPersistenceFixture(t)
	ctx := context.Background()
	if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", fixture.planID).Update("endpoint", GuidedPlanEndpoint).Error; err != nil {
		t.Fatal(err)
	}
	loadPlan := func() model.BackupAssetRecoveryPlan {
		var plan model.BackupAssetRecoveryPlan
		if err := fixture.db.Where("id = ?", fixture.planID).Take(&plan).Error; err != nil {
			t.Fatal(err)
		}
		return plan
	}
	admit := func(plan model.BackupAssetRecoveryPlan, now time.Time) error {
		return fixture.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			_, err := guidedPreviewPreflightTx(ctx, tx, plan, now)
			return err
		})
	}
	if err := admit(loadPlan(), fixture.now); !errors.Is(err, ErrRecoveryAPIConflict) {
		t.Fatalf("draft preview: %v", err)
	}
	result, err := fixture.service.EvaluateAndPersist(ctx, fixture.request)
	if err != nil || !result.Persisted {
		t.Fatalf("preflight: %+v, %v", result, err)
	}
	plan := loadPlan()
	if err := admit(plan, fixture.now); err != nil {
		t.Fatalf("preflight-ready preview: %v", err)
	}
	if err := admit(plan, plan.PreflightExpiresAt); !errors.Is(err, ErrRecoveryAPIConflict) {
		t.Fatalf("expired preview: %v", err)
	}
	changed := plan
	changed.SourceRevisionDigest = strings.Repeat("e", 64)
	if changed.SourceRevisionDigest == plan.SourceRevisionDigest {
		changed.SourceRevisionDigest = strings.Repeat("f", 64)
	}
	if err := admit(changed, fixture.now); !errors.Is(err, ErrRecoveryAPIConflict) {
		t.Fatalf("changed preflight binding: %v", err)
	}

	// The same committed preflight now goes through the preview coordinator.
	// Only remote SSH observation is substituted; plan, preflight, source,
	// credentials and target-root revalidation use their real database paths.
	if err := fixture.db.AutoMigrate(&model.Node{}, &model.SSHKey{}, &model.SystemSetting{}, &model.BackupAssetGuidedTarget{}); err != nil {
		t.Fatal(err)
	}
	var node model.Node
	found := fixture.db.Where("id = ?", plan.TargetNodeID).Find(&node)
	if found.Error != nil {
		t.Fatal(found.Error)
	}
	if found.RowsAffected == 0 {
		node = model.Node{ID: plan.TargetNodeID, Name: "preview-node", Host: "127.0.0.1", Username: "preview", BackupDir: "preview-node"}
		if err := fixture.db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
	}
	registry := settings.NewService(fixture.db)
	if err := fixture.db.Transaction(func(tx *gorm.DB) error {
		_, err := registry.RegisterRecoveryTargetRootTx(ctx, tx, settings.RecoveryTargetRootDefinition{
			NodeID: plan.TargetNodeID, RootID: plan.TargetRootID, SafeLabel: "preview root", Locator: plan.EncryptedTargetRootLocator,
			AuthorityRevision: strings.Repeat("a", 32), RootObservationRevision: plan.RootRevision,
			Policy: settings.RecoveryTargetRootPolicy{OverlapPolicyBinding: "overlap-policy-1"},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	clock := fixture.now
	revisions := &recoveryNodeRevisionSourceFake{snapshot: RecoveryNodeRevisionSnapshot{NodeRevision: plan.TargetBaseRevision, CredentialRevision: plan.CredentialScopeRevision}}
	target := &recoverySFTPTarget{now: func() time.Time { return clock }, sessions: &recoveryTargetSessionFactory{resolver: &productionRecoveryTargetNodeSessionResolver{db: fixture.db, revisions: revisions}}}
	input := &GuidedPreviewInput{Images: []string{"nginx:latest"}, Ports: []GuidedPreviewPort{}}
	calls := 0
	observer := func(_ context.Context, _ *gorm.DB, _ TargetPort, _ uint, snapshot guidedObservationSnapshot, _ string) (GuidedLaunchPreview, error) {
		calls++
		if snapshot.preflight.ID != result.Evaluation.Snapshot.ID {
			t.Fatalf("preview used preflight %s", snapshot.preflight.ID)
		}
		return GuidedLaunchPreview{SchemaVersion: 1, ComposeAvailable: true}, nil
	}
	view, err := previewGuidedLaunchTarget(ctx, fixture.db, target, fixture.request.RequesterID, plan.ID, input, observer)
	if err != nil || !view.ComposeAvailable || calls != 1 {
		t.Fatalf("preflight to preview: %+v, calls=%d, error=%v", view, calls, err)
	}
	if _, err := previewGuidedLaunchTarget(ctx, fixture.db, target, fixture.request.RequesterID+1, plan.ID, input, observer); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("other owner preview: %v", err)
	}
	expiring := func(ctx context.Context, db *gorm.DB, target TargetPort, requester uint, snapshot guidedObservationSnapshot, command string) (GuidedLaunchPreview, error) {
		view, err := observer(ctx, db, target, requester, snapshot, command)
		clock = plan.PreflightExpiresAt
		return view, err
	}
	if _, err := previewGuidedLaunchTarget(ctx, fixture.db, target, fixture.request.RequesterID, plan.ID, input, expiring); !errors.Is(err, ErrRecoveryAPIConflict) {
		t.Fatalf("preflight expired during preview: %v", err)
	}
	clock = fixture.now
	changedTarget := func(ctx context.Context, db *gorm.DB, target TargetPort, requester uint, snapshot guidedObservationSnapshot, command string) (GuidedLaunchPreview, error) {
		view, err := observer(ctx, db, target, requester, snapshot, command)
		revisions.snapshot.CredentialRevision = "different-credential"
		return view, err
	}
	if _, err := previewGuidedLaunchTarget(ctx, fixture.db, target, fixture.request.RequesterID, plan.ID, input, changedTarget); !errors.Is(err, ErrRecoveryAPIConflict) {
		t.Fatalf("target binding changed during preview: %v", err)
	}
	revisions.snapshot.CredentialRevision = plan.CredentialScopeRevision
	changedSource := func(ctx context.Context, db *gorm.DB, target TargetPort, requester uint, snapshot guidedObservationSnapshot, command string) (GuidedLaunchPreview, error) {
		view, err := observer(ctx, db, target, requester, snapshot, command)
		if err != nil {
			return view, err
		}
		err = db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", plan.ID).UpdateColumn("source_revision_digest", changed.SourceRevisionDigest).Error
		return view, err
	}
	if _, err := previewGuidedLaunchTarget(ctx, fixture.db, target, fixture.request.RequesterID, plan.ID, input, changedSource); !errors.Is(err, ErrRecoveryAPIConflict) {
		t.Fatalf("source binding changed during preview: %v", err)
	}
}
