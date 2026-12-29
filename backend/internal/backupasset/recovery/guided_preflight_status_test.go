package recovery

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

func TestReadGuidedPreflightReusesOnlyBoundSnapshot(t *testing.T) {
	fixture, request := guidedStartFixture(t)
	ctx := context.Background()
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.Where("id = ?", request.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	read := func() GuidedPreflightStatus {
		t.Helper()
		status, err := ReadGuidedPreflight(ctx, fixture.db, request.RequesterID, request.PlanID, fixture.now)
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	if _, err := ReadGuidedPreflight(ctx, fixture.db, request.RequesterID+1, request.PlanID, fixture.now); !errors.Is(err, ErrRecoveryAPIObjectNotFound) {
		t.Fatalf("foreign plan: %v", err)
	}
	for range 2 {
		view := read()
		if view.Status != "ready" || view.PlanRevision != strconv.FormatUint(request.ExpectedPlanRevision, 10) ||
			view.PreflightID != request.PreflightID || view.RemainingMS != plan.PreflightExpiresAt.Sub(fixture.now).Milliseconds() {
			t.Fatalf("wrong review %+v", view)
		}
	}
	if _, err := fixture.service.GuidedStartIntentDigest(ctx, request); err != nil {
		t.Fatalf("the original authorization intent must remain usable: %v", err)
	}
	update := func(field string, value any) {
		t.Helper()
		if err := fixture.db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", request.PlanID).UpdateColumn(field, value).Error; err != nil {
			t.Fatal(err)
		}
	}
	update("capability_revision", "changed-capability")
	if _, err := ReadGuidedPreflight(ctx, fixture.db, request.RequesterID, request.PlanID, fixture.now); !errors.Is(err, ErrRecoveryAPIConflict) {
		t.Fatalf("capability binding changed: %v", err)
	}
	update("capability_revision", plan.CapabilityRevision)
	update("security_decision", "block")
	if view := read(); view.Status != "blocked" || view.PreflightID != "" {
		t.Fatalf("security block became actionable: %+v", view)
	}
	update("state", PlanStateDraft)
	if view := read(); view.Status != "draft" || view.PreflightID != "" {
		t.Fatalf("unexpected draft: %+v", view)
	}
	for _, at := range []time.Time{plan.PreflightExpiresAt, plan.PreflightExpiresAt.Add(time.Minute)} {
		view, err := ReadGuidedPreflight(ctx, fixture.db, request.RequesterID, request.PlanID, at)
		if err != nil || view.Status != "expired" || view.RemainingMS != 0 || view.PreflightID != "" {
			t.Fatalf("expired draft: %+v %v", view, err)
		}
	}
	update("endpoint", "/api/v1/recovery-plans")
	if _, err := ReadGuidedPreflight(ctx, fixture.db, request.RequesterID, request.PlanID, fixture.now); !errors.Is(err, ErrRecoveryAPIObjectNotFound) {
		t.Fatalf("controlled plan: %v", err)
	}
}
