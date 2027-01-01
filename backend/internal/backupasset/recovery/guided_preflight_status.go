package recovery

import (
	"context"
	"strconv"
	"time"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

// GuidedPreflightStatus exposes an existing review, never an authorization.
// RemainingMS is calculated on the server, not from the browser's wall clock.
type GuidedPreflightStatus struct {
	AbsoluteDestination         string `json:"absolute_destination,omitempty"`
	DatabaseTargetNodeID        uint   `json:"database_target_node_id,omitempty"`
	DatabaseAbsoluteDestination string `json:"database_absolute_destination,omitempty"`
	SchemaVersion               int    `json:"schema_version"`
	PlanID                      string `json:"plan_id"`
	PlanRevision                string `json:"plan_revision"`
	Status                      string `json:"status"`
	RemainingMS                 int64  `json:"remaining_ms"`
	PreflightID                 string `json:"preflight_id,omitempty"`
}

// ReadGuidedPreflight performs no probe, grant or state transition. Intent and
// Start still revalidate the frozen destination and all authorization bindings.
func ReadGuidedPreflight(ctx context.Context, db *gorm.DB, owner uint, id string, now time.Time) (GuidedPreflightStatus, error) {
	var empty GuidedPreflightStatus
	if db == nil || owner == 0 || !validOpaqueID(id) || now.IsZero() {
		return empty, ErrRecoveryAPIObjectNotFound
	}
	var plan model.BackupAssetRecoveryPlan
	read := db.WithContext(ctx).Omit("EncryptedSourceLocator", "EncryptedTargetRootLocator", "EncryptedTargetRelativePath", "EncryptedOverrideReason").
		Where("id = ? AND requester_id = ? AND endpoint = ?", id, owner, GuidedPlanEndpoint).Limit(1).Find(&plan)
	if read.Error != nil {
		return empty, recoveryAPIError(ctx)
	}
	if read.RowsAffected != 1 || plan.TransitionRevision == 0 || plan.TargetMode != string(TargetModeIsolated) ||
		plan.ConflictPolicy != string(ConflictFailOnConflict) || plan.PreflightExpiresAt.IsZero() {
		return empty, ErrRecoveryAPIObjectNotFound
	}
	state := PlanState(plan.State)
	if state != PlanStateDraft && state != PlanStatePreflightReady {
		return empty, ErrRecoveryAPIConflict
	}
	view := GuidedPreflightStatus{SchemaVersion: 1, PlanID: id, PlanRevision: strconv.FormatUint(plan.TransitionRevision, 10),
		Status: "draft", RemainingMS: plan.PreflightExpiresAt.Sub(now).Milliseconds()}
	if plan.DatabaseTargetNodeID != 0 {
		target, err := readSplitTarget(ctx, db, plan.ID, plan.DatabaseTargetNodeID)
		if err != nil {
			return empty, ErrRecoveryAPIUnavailable
		}
		view.AbsoluteDestination = target.X.Directory
		view.DatabaseTargetNodeID, view.DatabaseAbsoluteDestination = target.Y.NodeID, target.Y.Directory
	}
	if view.RemainingMS <= 0 {
		view.Status, view.RemainingMS = "expired", 0
		return view, nil
	}
	if state == PlanStateDraft {
		return view, nil
	}
	// A security denial can also be committed as preflight_ready.
	if plan.SecurityDecision != string(SecurityDecisionAllowClean) && plan.SecurityDecision != string(SecurityDecisionAdminOverride) {
		view.Status = "blocked"
		return view, nil
	}
	var snapshots []model.BackupAssetRecoveryPreflight
	read = db.WithContext(ctx).Where("plan_id = ? AND revision = ?", id, plan.PreflightRevision).Limit(2).Find(&snapshots)
	if read.Error != nil {
		return empty, recoveryAPIError(ctx)
	}
	if len(snapshots) != 1 || validateAuthorizationPreflightBindings(plan, snapshots[0], now) != nil {
		return empty, ErrRecoveryAPIConflict
	}
	rows, err := decodeRecoveryOperationRows(snapshots[0].EncryptedOperationRows)
	if err != nil {
		return empty, ErrRecoveryAPIConflict
	}
	products, err := NewOperationProducts(RecoveryOperationProductsInput{
		TargetMode: TargetModeIsolated, ConflictPolicy: ConflictFailOnConflict, Operations: rows,
		Limits: RecoveryOperationLimits{MaxRows: exactSelectionMaxItems, MaxItems: exactSelectionMaxItems,
			MaxBytes: plan.EstimatedBytes, MaxImpactRows: exactSelectionMaxItems},
	})
	if err != nil || products.OperationSetDigest != plan.OperationSetDigest || products.DeleteSetDigest != plan.DeleteSetDigest ||
		products.Impact.EstimatedItems != plan.EstimatedItems || products.Impact.EstimatedBytes != plan.EstimatedBytes ||
		products.Impact.OverwriteCount != 0 || products.Impact.DeleteCount != 0 {
		return empty, ErrRecoveryAPIConflict
	}
	view.Status, view.PreflightID = "ready", snapshots[0].ID
	return view, nil
}
