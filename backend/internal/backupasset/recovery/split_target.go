package recovery

import (
	"context"
	"encoding/json"
	"path"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

// Both destinations share a single lease lifetime, fence and attempt. The
// database node is also indexed on that lease, not renewed independently.
func planWriteNodes(plan model.BackupAssetRecoveryPlan) []uint {
	x, y := plan.TargetNodeID, plan.DatabaseTargetNodeID
	if y == 0 {
		return []uint{x}
	}
	if y < x {
		return []uint{y, x}
	}
	return []uint{x, y}
}

func lockSplitNodesTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan) error {
	if plan.DatabaseTargetNodeID == 0 {
		return nil
	}
	if plan.TargetNodeID == plan.DatabaseTargetNodeID || plan.TargetNodeID == 0 || plan.Endpoint != GuidedPlanEndpoint || plan.TargetMode != string(TargetModeIsolated) {
		return ErrAuthorizationDenied
	}
	for _, id := range planWriteNodes(plan) {
		q := tx.WithContext(ctx)
		var loaded *gorm.DB
		switch tx.Name() {
		case "sqlite":
			loaded = q.Exec("UPDATE nodes SET id=id WHERE id=? AND archived=false", id)
		case "postgres":
			var node model.Node
			loaded = q.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id=? AND archived=false", id).Take(&node)
		default:
			return ErrAuthorizationUnavailable
		}
		if loaded.Error != nil || loaded.RowsAffected != 1 {
			return ErrRecoveryTargetChanged
		}
	}
	return nil
}

func splitEvidencePrefix(row model.BackupAssetRecoverySplitTarget) string {
	return "xirang/recovery/split-target/v1/" + row.PlanID + "/" + strconv.FormatUint(uint64(row.TargetNodeID), 10) + "/" + row.BindingDigest + "\n"
}

// StoreSplitTargetTx runs inside plan creation. Bind the encrypted payload to
// its immutable row so swapping evidence between plans cannot change routing.
func StoreSplitTargetTx(tx *gorm.DB, row model.BackupAssetRecoverySplitTarget) error {
	if !validOpaqueID(row.PlanID) || row.TargetNodeID == 0 || !validDigest(row.BindingDigest) || !json.Valid([]byte(row.Evidence)) {
		return ErrRecoveryTargetChanged
	}
	var err error
	row.Evidence, err = secure.EncryptString(splitEvidencePrefix(row) + row.Evidence)
	if err != nil {
		return ErrAuthorizationUnavailable
	}
	if err := tx.Create(&row).Error; err != nil {
		return ErrAuthorizationUnavailable
	}
	return nil
}

// LoadSplitTargetTx uses the plan as authority, including for old single-node
// plans. A missing companion on a split plan is never interpreted as same-host.
func LoadSplitTargetTx(tx *gorm.DB, planID string) (*model.BackupAssetRecoverySplitTarget, error) {
	var plan model.BackupAssetRecoveryPlan
	if !validOpaqueID(planID) {
		return nil, ErrRecoveryPlanUnavailable
	}
	if err := tx.Select("id", "database_target_node_id", "binding_digest").Where("id=?", planID).Take(&plan).Error; err != nil {
		return nil, ErrRecoveryPlanUnavailable
	}
	return splitTargetForPlanTx(tx, plan)
}

func splitTargetForPlanTx(tx *gorm.DB, plan model.BackupAssetRecoveryPlan) (*model.BackupAssetRecoverySplitTarget, error) {
	if plan.DatabaseTargetNodeID == 0 {
		return nil, nil
	}
	var row model.BackupAssetRecoverySplitTarget
	if err := tx.Where("plan_id=? AND target_node_id=? AND binding_digest=?", plan.ID, plan.DatabaseTargetNodeID, plan.BindingDigest).Take(&row).Error; err != nil {
		return nil, ErrRecoveryTargetChanged
	}
	if !secure.IsEncrypted(row.Evidence) {
		return nil, ErrRecoveryTargetChanged
	}
	plain, err := secure.DecryptString(row.Evidence)
	if err != nil {
		return nil, ErrRecoveryTargetChanged
	}
	evidence, ok := strings.CutPrefix(plain, splitEvidencePrefix(row))
	if !ok || !json.Valid([]byte(evidence)) {
		return nil, ErrRecoveryTargetChanged
	}
	row.Evidence = evidence
	return &row, nil
}

func BindSplitPlan(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan) error {
	if plan.DatabaseTargetNodeID == 0 {
		return nil
	}
	if err := lockSplitNodesTx(ctx, tx, plan); err != nil {
		return err
	}
	return validateLockedSplitTx(ctx, tx, plan)
}
func validateLockedSplitTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan) error {
	row, err := splitTargetForPlanTx(tx.WithContext(ctx), plan)
	if err != nil {
		return err
	}
	return ValidateSplitTargetTx(ctx, tx, plan, *row)
}
func (service *AuthorizationService) admitPlanTargetsTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan) error {
	return admitSplitNodesTx(ctx, tx, service.nodeAdmission, plan)
}
func admitSplitNodesTx(ctx context.Context, tx *gorm.DB, admission RecoveryNodeAdmission, plan model.BackupAssetRecoveryPlan) error {
	return readmitSplitNodesTx(ctx, tx, admission, plan, "")
}

// A direct target may originally have had no registered roots. An empty
// current registry is only equivalent when it was empty at authorization.
func splitCleanupXRegistryTx(tx *gorm.DB, plan model.BackupAssetRecoveryPlan) (string, error) {
	row, err := splitTargetForPlanTx(tx, plan)
	if err != nil {
		return "", err
	}
	binding, err := decodeSplitTarget(row, plan.ID, plan.DatabaseTargetNodeID)
	if err != nil || binding.X.NodeID != plan.TargetNodeID || binding.X.RootRevision != plan.RootRevision || binding.SelectionDigest != plan.SelectionDigest || binding.X.RootID != plan.TargetRootID || path.Dir(binding.X.Directory) != plan.EncryptedTargetRootLocator {
		return "", ErrRecoveryResultCleanupConflict
	}
	return binding.X.Registry, nil
}

// The caller holds X's authority node lock. Do not involve Y's current
// credentials or registration after its own cleanup was confirmed.
func checkSplitCleanupXRegistryTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan, frozen string) error {
	current, _, err := splitRegistry(ctx, tx, plan.TargetNodeID, plan.EncryptedTargetRootLocator)
	if err != nil || current != frozen {
		return ErrRecoveryTargetChanged
	}
	return nil
}

// Cleanup still fences both nodes and checks the immutable placement. Each
// target must validate its own access before removal. A rotated Y credential
// must not prevent removal of an already independent, verified X workspace.
func (service *ResultLifecycleService) admitCleanupNodesTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan) error {
	if err := lockSplitNodesTx(ctx, tx, plan); err != nil {
		return err
	}
	for _, id := range planWriteNodes(plan) {
		if err := service.nodeAdmission.AdmitRecoveryTx(ctx, tx, id); err != nil {
			return err
		}
	}
	_, err := splitCleanupXRegistryTx(tx, plan)
	return err
}

type splitReadmission interface {
	ReadmitRecoveryTx(context.Context, *gorm.DB, uint, string) error
}

func readmitSplitNodesTx(ctx context.Context, tx *gorm.DB, admission RecoveryNodeAdmission, plan model.BackupAssetRecoveryPlan, expiredID string) error {
	if plan.DatabaseTargetNodeID == 0 {
		return admission.AdmitRecoveryTx(ctx, tx, plan.TargetNodeID)
	}
	if err := lockSplitNodesTx(ctx, tx, plan); err != nil {
		return err
	}
	for _, id := range planWriteNodes(plan) {
		if expiredID == "" {
			if err := admission.AdmitRecoveryTx(ctx, tx, id); err != nil {
				return err
			}
		} else {
			next, ok := admission.(splitReadmission)
			if !ok {
				return ErrRecoveryWorkerFenceLost
			}
			if err := next.ReadmitRecoveryTx(ctx, tx, id, expiredID); err != nil {
				return err
			}
		}
	}
	return validateLockedSplitTx(ctx, tx, plan)
}
