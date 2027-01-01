package runtime

import (
	"context"
	"path"
	"strconv"
	"time"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

const guidedHistoryMaxSafeInteger int64 = 9007199254740991

type guidedHistoryBatchRow struct {
	DatabaseTargetNodeID                                                                     uint
	DatabaseNodeName                                                                         string
	ID, PlanID, RecoveryPointID                                                              string
	TargetNodeID                                                                             uint
	TaskID                                                                                   *uint
	TaskName, NodeName                                                                       string
	State, FailureCategory, WorkspacePhase, TargetMode, TargetRootID                         string
	JobTargetNodeID                                                                          uint
	PlanTargetMode, PlanTargetRootID, ConflictPolicy, RootLocator, RootLocatorDigest         string
	TransitionRevision, PlanTransitionRevision                                               uint64
	EstimatedItems, EstimatedBytes                                                           int64
	CreatedAt, UpdatedAt                                                                     time.Time
	Destination, LaunchDigest, Phase, FailureCode, IntentDigest, PublicationDigest, Receipts string
	PublishedAt                                                                              *time.Time
	DirectPlanID                                                                             *string
	DirectNodeID                                                                             *uint
	DirectRootID, DirectLeaf, DirectDevice, DirectInode, DirectMountID                       *string
}

type guidedHistoryAggregate struct {
	SourceOnlyItems                                                                                       int64
	JobID                                                                                                 string
	TotalItems, CompletedItems, FailedItems, EstimatedBytes, BytesWritten, InvalidItems, DistinctOrdinals int64
	MinOrdinal, MaxOrdinal                                                                                int64
}

func guidedHistoryFailureValid(value string) bool {
	switch value {
	case "", "pre_write_failed", "pre_write_drift", "source_revalidation_failed", "verification_mismatch", "remote_outcome_unresolved", "post_pause_failure", "canceled_after_mutation_arm", "cleanup_key_unavailable", "guided_delivery_failed":
		return true
	default:
		return false
	}
}

func guidedHistoryAggregateValid(row guidedHistoryBatchRow, aggregate guidedHistoryAggregate) bool {
	if row.DatabaseTargetNodeID == 0 && aggregate.SourceOnlyItems != 0 {
		return false
	}
	if aggregate.InvalidItems != 0 || aggregate.TotalItems != row.EstimatedItems || aggregate.EstimatedBytes != row.EstimatedBytes || aggregate.TotalItems > recovery.MaxRecoverySelectionItems || aggregate.BytesWritten < 0 || aggregate.BytesWritten > row.EstimatedBytes || (aggregate.TotalItems > 0 && (aggregate.MinOrdinal != 0 || aggregate.MaxOrdinal != aggregate.TotalItems-1 || aggregate.DistinctOrdinals != aggregate.TotalItems)) {
		return false
	}
	switch recovery.JobState(row.State) {
	case recovery.JobStateQueued:
		return row.FailureCategory == "" && aggregate.CompletedItems == 0 && aggregate.BytesWritten == 0
	case recovery.JobStateRunning, recovery.JobStateCancelRequested, recovery.JobStateCanceled:
		return row.FailureCategory == "" && aggregate.FailedItems == 0
	case recovery.JobStateVerifying, recovery.JobStateSucceeded, recovery.JobStateDegraded:
		return row.FailureCategory == "" && aggregate.CompletedItems == aggregate.TotalItems && aggregate.FailedItems == 0
	case recovery.JobStateNeedsAttention, recovery.JobStateFailed:
		return row.FailureCategory != "" && (row.FailureCategory != "pre_write_failed" || recovery.JobState(row.State) == recovery.JobStateFailed && aggregate.CompletedItems == 0 && aggregate.BytesWritten == 0)
	default:
		return false
	}
}

// loadGuidedHistoryBatch loads only the selected page and aggregates item facts
// in the database. The row-level predicates mirror the existing job API's
// item validation, including contiguous ordinals and safe-integer limits.
func loadGuidedHistoryBatch(ctx context.Context, db *gorm.DB, owner uint, ids []string) (map[string]GuidedJobSummary, error) {
	result := make(map[string]GuidedJobSummary, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	var rows []guidedHistoryBatchRow
	loaded := db.WithContext(ctx).Table("backup_asset_recovery_jobs AS j").
		Joins("JOIN backup_asset_recovery_plans AS p ON p.id = j.plan_id").
		Joins("JOIN backup_asset_recovery_deliveries AS d ON d.job_id = j.id AND d.requester_id = p.requester_id").
		Joins("LEFT JOIN recovery_points AS rp ON rp.id = p.recovery_point_id").Joins("LEFT JOIN nodes AS n ON n.id = p.target_node_id").
		Joins("LEFT JOIN nodes AS yn ON yn.id = p.database_target_node_id").
		Joins("LEFT JOIN backup_asset_guided_targets AS gt ON gt.plan_id = p.id").
		Where("p.requester_id = ? AND p.endpoint = ? AND j.id IN ?", owner, recovery.GuidedPlanEndpoint, ids).
		Select(`j.id, j.plan_id, p.recovery_point_id, p.target_node_id,
			p.database_target_node_id, COALESCE(yn.name, '') AS database_node_name,
			rp.producing_task_id AS task_id, COALESCE(rp.producing_task_name_snapshot, '') AS task_name, COALESCE(n.name, '') AS node_name,
			j.state, j.failure_category, j.workspace_phase, j.target_mode, j.target_root_id, j.target_node_id AS job_target_node_id, j.transition_revision,
			j.estimated_items, j.estimated_bytes, j.created_at, j.updated_at,
			p.target_mode AS plan_target_mode, p.target_root_id AS plan_target_root_id, p.conflict_policy, p.transition_revision AS plan_transition_revision,
			p.encrypted_target_root_locator AS root_locator, p.root_locator_digest,
			d.encrypted_destination AS destination, d.launch_manifest_digest AS launch_digest, d.phase, d.failure_code, d.intent_digest, d.published_at, d.publication_evidence_digest AS publication_digest,
			CASE WHEN j.state IN ('succeeded','canceled','failed','needs_attention') THEN d.encrypted_execution_receipts ELSE '' END AS receipts,
			gt.plan_id AS direct_plan_id, gt.target_node_id AS direct_node_id, gt.target_root_id AS direct_root_id,
			gt.encrypted_leaf AS direct_leaf, gt.parent_device AS direct_device, gt.parent_inode AS direct_inode, gt.parent_mount_id AS direct_mount_id`).Scan(&rows)
	if loaded.Error != nil {
		return nil, guidedReadError(ctx, loaded.Error)
	}
	if len(rows) != len(ids) {
		return nil, recovery.ErrRecoveryAPIUnavailable
	}
	idValid := "length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'"
	zeroTime := "strftime('%Y-%m-%d %H:%M:%S', created_at) = '0001-01-01 00:00:00' OR strftime('%Y-%m-%d %H:%M:%S', updated_at) = '0001-01-01 00:00:00'"
	if db.Name() == "postgres" {
		idValid = "id ~ '^[0-9a-f]{32}$'"
		zeroTime = "created_at = '0001-01-01 00:00:00+00:00' OR updated_at = '0001-01-01 00:00:00+00:00'"
	} else if db.Name() != "sqlite" {
		return nil, recovery.ErrRecoveryAPIUnavailable
	}
	invalid := `NOT (` + idValid + `) OR (` + zeroTime + `) OR ordinal < 0 OR estimated_bytes < 0 OR estimated_bytes > 9007199254740991 OR bytes_written < 0 OR bytes_written > estimated_bytes OR verified_size < 0 OR verified_size > 9007199254740991 OR created_at IS NULL OR updated_at IS NULL OR updated_at < created_at OR operation_kind NOT IN ('create','overwrite','skip','delete') OR outcome NOT IN ('','succeeded','skipped','failed') OR (outcome IN ('','succeeded','skipped') AND failure_category <> '') OR (outcome = 'failed' AND failure_category NOT IN ('pre_write_failed','pre_write_drift','source_revalidation_failed','verification_mismatch','remote_outcome_unresolved','post_pause_failure','canceled_after_mutation_arm','cleanup_key_unavailable','guided_delivery_failed')) OR (outcome = '' AND (bytes_written <> 0 OR verified_size <> 0)) OR (outcome = 'skipped' AND (operation_kind <> 'skip' OR bytes_written <> 0)) OR (outcome = 'succeeded' AND ((operation_kind IN ('create','overwrite') AND (bytes_written <> CASE WHEN source_only THEN 0 ELSE estimated_bytes END OR verified_size <> estimated_bytes)) OR (operation_kind = 'delete' AND (bytes_written <> 0 OR verified_size <> 0)) OR operation_kind = 'skip'))`
	var aggregates []guidedHistoryAggregate
	loaded = db.WithContext(ctx).Table("backup_asset_recovery_job_items").Where("job_id IN ?", ids).
		Select(`job_id, COUNT(*) AS total_items, COUNT(DISTINCT ordinal) AS distinct_ordinals, MIN(ordinal) AS min_ordinal, MAX(ordinal) AS max_ordinal,
		SUM(CASE WHEN outcome IN ('succeeded','skipped','failed') THEN 1 ELSE 0 END) AS completed_items,
		SUM(CASE WHEN outcome = 'failed' THEN 1 ELSE 0 END) AS failed_items,
		SUM(estimated_bytes) AS estimated_bytes, SUM(bytes_written) AS bytes_written,
		SUM(CASE WHEN source_only THEN 1 ELSE 0 END) AS source_only_items,
		SUM(CASE WHEN ` + invalid + ` THEN 1 ELSE 0 END) AS invalid_items`).Group("job_id").Scan(&aggregates)
	if loaded.Error != nil {
		return nil, guidedReadError(ctx, loaded.Error)
	}
	byID := make(map[string]guidedHistoryAggregate, len(aggregates))
	for _, aggregate := range aggregates {
		byID[aggregate.JobID] = aggregate
	}
	var resultSets []model.BackupAssetRecoveryResultSet
	loaded = db.WithContext(ctx).Select("id", "job_id", "state", "plaintext_deadline", "hard_deadline", "cleanup_phase", "cleanup_owner", "cleanup_lease_expires_at", "cleanup_fence", "node_lease_id", "node_fence", "cleanup_attempt", "created_at", "updated_at").Where("job_id IN ?", ids).Find(&resultSets)
	if loaded.Error != nil {
		return nil, guidedReadError(ctx, loaded.Error)
	}
	setsByJob := make(map[string]model.BackupAssetRecoveryResultSet, len(resultSets))
	for _, set := range resultSets {
		if _, exists := setsByJob[set.JobID]; exists {
			return nil, recovery.ErrRecoveryAPIUnavailable
		}
		setsByJob[set.JobID] = set
	}
	for _, row := range rows {
		state := recovery.JobState(row.State)
		if set, exists := setsByJob[row.ID]; exists && !recovery.ValidGuidedHistoryResultSet(set, state) {
			return nil, recovery.ErrRecoveryAPIUnavailable
		}
		if backupasset.ValidateOpaqueID(row.ID) != nil || backupasset.ValidateOpaqueID(row.PlanID) != nil || backupasset.ValidateOpaqueID(row.RecoveryPointID) != nil || !state.Valid() || state == recovery.JobStateDegraded || row.TargetNodeID == 0 || row.JobTargetNodeID == 0 || uint64(row.TargetNodeID) > uint64(guidedHistoryMaxSafeInteger) || uint64(row.JobTargetNodeID) > uint64(guidedHistoryMaxSafeInteger) || row.TargetMode != string(recovery.TargetModeIsolated) || row.PlanTargetMode != string(recovery.TargetModeIsolated) || row.ConflictPolicy != string(recovery.ConflictFailOnConflict) || row.TargetRootID == "" || len(row.TargetRootID) > 32 || row.TransitionRevision == 0 || row.PlanTransitionRevision == 0 || row.EstimatedItems < 0 || row.EstimatedItems > guidedHistoryMaxSafeInteger || row.EstimatedBytes < 0 || row.EstimatedBytes > guidedHistoryMaxSafeInteger || row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() || row.UpdatedAt.Before(row.CreatedAt) || !guidedHistoryFailureValid(row.FailureCategory) || !guidedHistoryAggregateValid(row, byID[row.ID]) {
			return nil, recovery.ErrRecoveryAPIUnavailable
		}
		destination, err := secure.DecryptIfNeeded(row.Destination)
		if err != nil || !validGuidedDestination(destination) || (row.LaunchDigest != "" && !validRecoveryDowngradeDigest(row.LaunchDigest)) {
			return nil, recovery.ErrRecoveryAPIUnavailable
		}
		delivery := model.BackupAssetRecoveryDelivery{JobID: row.ID, EncryptedDestination: destination, LaunchManifestDigest: row.LaunchDigest, Phase: row.Phase, FailureCode: row.FailureCode, IntentDigest: row.IntentDigest, PublishedAt: row.PublishedAt, PublicationEvidenceDigest: row.PublicationDigest}
		switch delivery.Phase {
		case "awaiting_files", "publishing", "published", "starting", "checking", "succeeded", "failed", "unknown":
		default:
			return nil, recovery.ErrRecoveryAPIUnavailable
		}
		switch delivery.FailureCode {
		case "", "conflict", "source_drift", "unavailable", "invalid_request", "launch_failed", "dispatch_unknown", "insufficient_space", "execution_timeout", "readiness_timeout", "readiness_failed":
		default:
			return nil, recovery.ErrRecoveryAPIUnavailable
		}
		published := delivery.PublishedAt != nil
		if (state == recovery.JobStateSucceeded) != (delivery.Phase == "succeeded") || ((delivery.Phase == "awaiting_files" || delivery.Phase == "publishing") && published) || ((delivery.Phase == "published" || delivery.Phase == "starting" || delivery.Phase == "checking" || delivery.Phase == "succeeded") && !published) || ((delivery.Phase == "starting" || delivery.Phase == "checking") && delivery.LaunchManifestDigest == "") {
			return nil, recovery.ErrRecoveryAPIUnavailable
		}
		absolute := ""
		root, err := secure.DecryptIfNeeded(row.RootLocator)
		if err != nil {
			return nil, recovery.ErrRecoveryAPIUnavailable
		}
		if row.DirectPlanID != nil {
			if row.DirectNodeID == nil || row.DirectRootID == nil || row.DirectLeaf == nil || row.DirectDevice == nil || row.DirectInode == nil || row.DirectMountID == nil {
				return nil, recovery.ErrRecoveryAPIUnavailable
			}
			leaf, err := secure.DecryptIfNeeded(*row.DirectLeaf)
			if err != nil {
				return nil, recovery.ErrRecoveryAPIUnavailable
			}
			device, deviceErr := strconv.ParseUint(*row.DirectDevice, 10, 64)
			inode, inodeErr := strconv.ParseUint(*row.DirectInode, 10, 64)
			mount, mountErr := strconv.ParseUint(*row.DirectMountID, 10, 64)
			plan := model.BackupAssetRecoveryPlan{ID: row.PlanID, Endpoint: recovery.GuidedPlanEndpoint, TargetMode: row.PlanTargetMode, ConflictPolicy: row.ConflictPolicy, TargetNodeID: row.TargetNodeID, TargetRootID: row.PlanTargetRootID, EncryptedTargetRootLocator: root, RootLocatorDigest: row.RootLocatorDigest}
			target := model.BackupAssetGuidedTarget{PlanID: *row.DirectPlanID, TargetNodeID: *row.DirectNodeID, TargetRootID: *row.DirectRootID, EncryptedLeaf: leaf, ParentDevice: device, ParentInode: inode, ParentMountID: mount}
			if deviceErr != nil || inodeErr != nil || mountErr != nil || recovery.ValidateGuidedTarget(plan, target) != nil || leaf != destination {
				return nil, recovery.ErrRecoveryAPIUnavailable
			}
			absolute = path.Join(root, leaf)
		}
		dispatchUnknown, receiptKnown := false, false
		var readiness *recovery.GuidedLastCheck
		if plaintext, err := secure.DecryptIfNeeded(row.Receipts); err == nil {
			delivery.EncryptedExecutionReceipts = plaintext
			readiness = recovery.ProjectGuidedReadiness(state, row.FailureCategory, delivery)
			if (state == recovery.JobStateCanceled || state == recovery.JobStateFailed || state == recovery.JobStateNeedsAttention) && (row.Phase == "awaiting_files" || row.Phase == "published" || row.Phase == "starting" || row.Phase == "failed") {
				dispatchUnknown, receiptKnown = recovery.GuidedReceiptDispatchUnknown(delivery)
			}
		}
		guidedDeliveryTerminalProjection(&delivery, state, row.WorkspacePhase, dispatchUnknown, receiptKnown)
		aggregate := byID[row.ID]
		if row.DatabaseTargetNodeID != 0 {
			if row.DatabaseTargetNodeID == row.TargetNodeID || uint64(row.DatabaseTargetNodeID) > uint64(guidedHistoryMaxSafeInteger) {
				return nil, recovery.ErrRecoveryAPIUnavailable
			}
			row.EstimatedBytes, aggregate.BytesWritten, err = recovery.SplitHistoryTotals(ctx, db, owner, row.ID)
			if err != nil {
				return nil, guidedReadError(ctx, err)
			}
		}
		result[row.ID] = GuidedJobSummary{JobID: row.ID, PlanID: row.PlanID, DatabaseTargetNodeID: row.DatabaseTargetNodeID, DatabaseNodeName: row.DatabaseNodeName, RecoveryPointID: row.RecoveryPointID, TargetNodeID: row.TargetNodeID, State: state, Phase: delivery.Phase, CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(), EstimatedBytes: row.EstimatedBytes, TotalItems: aggregate.TotalItems, CompletedItems: aggregate.CompletedItems, BytesWritten: aggregate.BytesWritten, FilesPublished: published, StartRequested: row.LaunchDigest != "", Destination: destination, AbsoluteDestination: absolute, TaskID: row.TaskID, TaskName: row.TaskName, NodeName: row.NodeName, FailureCode: delivery.FailureCode, GuidedReadiness: readiness}
	}
	return result, nil
}
