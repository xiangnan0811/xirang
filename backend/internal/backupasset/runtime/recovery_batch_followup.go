package runtime

import (
	"context"
	"path"
	"strconv"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
)

// RecoveryFollowupSource resolves a successfully delivered location without
// trusting a second user-supplied target. Partial selections can seed a new
// manual task but must not replace the original schedule.
func (r *Runtime) RecoveryFollowupSource(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, delivery GuidedRecoveryDeliveryView, action, revision string) (task.RecoveryFollowupSource, error) {
	var empty task.RecoveryFollowupSource
	if r.guidedReadDB() == nil || r.contentSession == nil || r.catalogService == nil {
		return empty, recovery.ErrRecoveryAPIUnavailable
	}
	if actor.UserID == 0 || actor.Role != "admin" || actor.UserID != session.UserID || actor.Role != session.Role || r.contentSession.Validate(ctx, session) != nil {
		return empty, backupasset.ErrForbidden
	}
	if delivery.Phase != "succeeded" || !delivery.FilesPublished || delivery.FinishedAt == nil || !recovery.ValidGuidedRecoveryDestination(delivery.Destination) {
		return empty, recovery.ErrRecoveryAPIConflict
	}
	db := r.guidedReadDB().WithContext(ctx)
	var plan model.BackupAssetRecoveryPlan
	found := db.Model(&model.BackupAssetRecoveryPlan{}).Select("backup_asset_recovery_plans.*").Joins("JOIN backup_asset_recovery_jobs j ON j.plan_id=backup_asset_recovery_plans.id AND j.plan_binding_digest=backup_asset_recovery_plans.binding_digest").Where("j.id = ? AND j.state = ? AND backup_asset_recovery_plans.requester_id = ? AND backup_asset_recovery_plans.endpoint = ?", delivery.JobID, recovery.JobStateSucceeded, actor.UserID, recovery.GuidedPlanEndpoint).Limit(1).Find(&plan)
	if found.Error != nil {
		return empty, recovery.ErrRecoveryAPIUnavailable
	}
	if found.RowsAffected != 1 || !path.IsAbs(plan.EncryptedTargetRootLocator) || plan.TargetMode != string(recovery.TargetModeIsolated) {
		return empty, recovery.ErrRecoveryAPIConflict
	}
	point, err := r.catalogService.GetRecoveryPoint(ctx, plan.RecoveryPointID, catalog.AuthorizationScope{Role: actor.Role, UserID: actor.UserID})
	if err != nil {
		return empty, err
	}
	if point.RepositoryID != plan.RepositoryID || point.ID != plan.RecoveryPointID {
		return empty, recovery.ErrRecoveryAPIConflict
	}
	var source model.RecoveryPoint
	found = db.Select("producing_task_id").Where("id = ? AND repository_id = ?", plan.RecoveryPointID, plan.RepositoryID).Limit(1).Find(&source)
	if found.Error != nil {
		return empty, recovery.ErrRecoveryAPIUnavailable
	}
	if source.ProducingTaskID == nil || *source.ProducingTaskID == 0 {
		return empty, recovery.ErrRecoveryAPIConflict
	}
	if plan.DatabaseTargetNodeID != 0 && (action != "migrate" || !point.ComposedSource || !delivery.StartRequested) {
		return empty, task.ErrFollowupScope
	}
	if action == "migrate" {
		var row model.BackupAssetRecoveryDelivery
		if err := db.Where("job_id = ? AND requester_id = ?", delivery.JobID, actor.UserID).Take(&row).Error; err != nil {
			return empty, recovery.ErrRecoveryAPIUnavailable
		}
		if !recovery.GuidedFidelityConfirmed(row) || !point.ComposedSource && !recovery.GuidedWholeTreeConfirmed(plan, row) {
			return empty, task.ErrFollowupScope
		}
	}
	resolved := task.RecoveryFollowupSource{
		JobID: delivery.JobID, RequesterID: actor.UserID, TaskID: *source.ProducingTaskID,
		NodeID: plan.TargetNodeID, Directory: path.Join(plan.EncryptedTargetRootLocator, delivery.Destination),
		MatchesNode: followupNodeMatch(plan.TargetBaseRevision, delivery.AbsoluteDestination != ""),
	}
	if err := r.resolveFollowupScope(ctx, actor, session, plan, delivery, point, action, revision, &resolved); err != nil {
		return empty, err
	}
	return resolved, nil
}

// Match the endpoint under the task service's node lock. The two plan types
// bind different node fields. Neither comparison reads any credential material.
func followupNodeMatch(expected string, direct bool) func(model.Node) bool {
	return func(node model.Node) bool {
		keyID := ""
		if node.SSHKeyID != nil {
			keyID = strconv.FormatUint(uint64(*node.SSHKeyID), 10)
		}
		domain := managedRecoveryNodeRevisionDomain
		values := []string{strconv.FormatUint(uint64(node.ID), 10), node.Host, strconv.Itoa(node.Port), node.Username, node.AuthType, keyID}
		if direct {
			domain = "xirang/recovery/guided-node-revision/v1"
			values = append(values, node.Tags, node.BasePath, node.BackupDir)
		}
		return managedRecoveryRevisionDigest(domain, append(values, strconv.FormatBool(node.Archived))...) == expected
	}
}
