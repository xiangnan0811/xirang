package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"xirang/backend/internal/backupasset"
	repositorypkg "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/backuphealth"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

const confidenceFactPageSize = 128

const confidenceRunColumns = `r.id, r.task_id, r.node_id_snapshot, r.executor_type_snapshot, r.resource_key,
 r.backup_config_fingerprint, r.backup_generation_state, r.trigger_type, r.status,
 r.started_at, r.finished_at, r.created_at, r.verify_status,
 CASE WHEN COALESCE(r.last_error, '') = '' THEN '' ELSE 'recorded' END AS last_error`

// confidenceRankedRuns returns only the newest run in each requested group.
// partition is a fixed SQL fragment supplied by this package.
func confidenceRankedRuns(db *gorm.DB, base *gorm.DB, partition string) ([]model.TaskRun, error) {
	ranked := base.Select(confidenceRunColumns + ", ROW_NUMBER() OVER (PARTITION BY " + partition + " ORDER BY r.created_at DESC, r.id DESC) AS confidence_rank")
	var runs []model.TaskRun
	err := db.Table("(?) AS confidence_ranked", ranked).Where("confidence_rank = 1").Find(&runs).Error
	return runs, err
}

// Select each task's latest applicable non-backup run without letting another
// task, or a proven obsolete restore source, hide its current failure.
func confidenceFallbackRuns(ctx context.Context, db *gorm.DB, taskIDs []uint, fingerprints map[uint]string) ([]model.TaskRun, error) {
	var runCase, sourceCase strings.Builder
	runCase.WriteString("CASE r.task_id")
	sourceCase.WriteString("CASE r.task_id")
	var args []any
	for _, id := range taskIDs {
		if fingerprints[id] != "" {
			runCase.WriteString(" WHEN ? THEN ?")
			sourceCase.WriteString(" WHEN ? THEN ?")
			args = append(args, id, fingerprints[id])
		}
	}
	runIdentity, sourceIdentity := "r.backup_config_fingerprint", "source_run.backup_config_fingerprint"
	if len(args) > 0 {
		runCase.WriteString(" ELSE r.backup_config_fingerprint END")
		sourceCase.WriteString(" ELSE source_run.backup_config_fingerprint END")
		runIdentity, sourceIdentity = runCase.String(), sourceCase.String()
	}
	base := db.WithContext(ctx).Table("task_runs AS r").
		Joins("JOIN tasks AS current_task ON current_task.id = r.task_id AND current_task.node_id = r.node_id_snapshot").
		Where("r.task_id IN ? AND LOWER(TRIM(COALESCE(r.trigger_type, ''))) NOT IN ('drill', 'migration') AND (LOWER(TRIM(COALESCE(r.trigger_type, ''))) = 'restore' OR LOWER(TRIM(COALESCE(r.executor_type_snapshot, ''))) NOT IN ('rsync', 'restic', 'rclone'))", taskIDs).
		Where("(TRIM(COALESCE(r.backup_config_fingerprint, '')) = '' OR r.backup_config_fingerprint = "+runIdentity+")", args...).
		Where(`NOT EXISTS (SELECT 1 FROM task_runs AS source_run
			WHERE source_run.id = r.backup_source_run_id AND source_run.task_id = r.task_id
			AND source_run.status = 'success' AND source_run.node_id_snapshot > 0
			AND LOWER(TRIM(COALESCE(source_run.trigger_type, ''))) NOT IN ('restore', 'drill', 'migration')
			AND (source_run.node_id_snapshot <> current_task.node_id OR
			(TRIM(COALESCE(source_run.backup_config_fingerprint, '')) <> '' AND source_run.backup_config_fingerprint <> `+sourceIdentity+`)))`, args...)
	runs, err := confidenceRankedRuns(db.WithContext(ctx), base, "r.task_id")
	if err == nil {
		sort.Slice(runs, func(i, j int) bool { return confidenceRunAfter(runs[i], runs[j]) })
	}
	return runs, err
}

func confidenceRelevantRuns(ctx context.Context, db *gorm.DB, taskIDs, ownedIDs []uint, needFilter bool, fingerprints map[uint]string) ([]model.TaskRun, error) {
	base := db.WithContext(ctx).Table("task_runs AS r").Joins("JOIN tasks AS current_task ON current_task.id = r.task_id AND current_task.node_id = r.node_id_snapshot").Where("r.task_id IN ?", taskIDs)
	writer := base.Session(&gorm.Session{}).Where("LOWER(TRIM(COALESCE(r.trigger_type, ''))) NOT IN ? AND TRIM(COALESCE(r.backup_generation_state, '')) <> ?", []string{"restore", "drill", "migration"}, model.TaskRunGenerationStateNoStart)
	result, err := confidenceRankedRuns(db.WithContext(ctx), writer, "r.task_id, r.node_id_snapshot")
	if err != nil {
		return nil, err
	}
	var identityCase strings.Builder
	identityCase.WriteString("CASE r.task_id")
	var identityArgs []any
	for _, id := range taskIDs {
		identityCase.WriteString(" WHEN ? THEN ?")
		identityArgs = append(identityArgs, id, fingerprints[id])
	}
	identityCase.WriteString(" ELSE '' END")
	attempt := base.Session(&gorm.Session{}).Where(backuphealth.ClassifiedAttemptPredicate("r")).
		Where("(LOWER(TRIM(COALESCE(r.trigger_type, ''))) = 'migration' OR TRIM(COALESCE(r.backup_config_fingerprint, '')) = '' OR r.backup_config_fingerprint = "+identityCase.String()+")", identityArgs...)
	runs, err := confidenceRankedRuns(db.WithContext(ctx), attempt, "r.task_id, CASE WHEN LOWER(TRIM(COALESCE(r.trigger_type, ''))) = 'migration' THEN 1 ELSE 0 END")
	if err != nil {
		return nil, err
	}
	result = append(result, runs...)
	old := db.WithContext(ctx).Table("task_runs AS r").Joins("JOIN tasks AS current_task ON current_task.id = r.task_id AND current_task.node_id <> r.node_id_snapshot").Where("r.task_id IN ? AND r.node_id_snapshot > ? AND LOWER(TRIM(COALESCE(r.trigger_type, ''))) NOT IN ?", taskIDs, model.TaskRunNodeIDLegacyUnknown, []string{"restore", "drill"})
	if needFilter {
		old = old.Where("r.node_id_snapshot IN ?", ownedIDs)
	}
	runs, err = confidenceRankedRuns(db.WithContext(ctx), old, "r.task_id")
	if err != nil {
		return nil, err
	}
	return append(result, runs...), nil
}

type confidenceResourceHead struct {
	run   model.TaskRun
	valid bool
}

// Resource reservations precede the pre-hook. Only a unique terminal writer
// ordered by finished_at proves the mutable head; unfinished or tied writers
// remain ambiguous and prevent selecting any older completion.
func confidenceResourceHeads(ctx context.Context, db *gorm.DB, keys []string) (map[string]confidenceResourceHead, error) {
	heads := make(map[string]confidenceResourceHead, len(keys))
	if len(keys) == 0 {
		return heads, nil
	}
	base := db.WithContext(ctx).Table("task_runs AS r").Where("r.resource_key IN ? AND LOWER(TRIM(COALESCE(r.trigger_type, ''))) NOT IN ? AND TRIM(COALESCE(r.backup_generation_state, '')) <> ?", keys, []string{"restore", "drill", "migration"}, model.TaskRunGenerationStateNoStart)
	ranked := base.Select(confidenceRunColumns + `, ROW_NUMBER() OVER (PARTITION BY r.resource_key ORDER BY
		CASE WHEN r.finished_at IS NULL THEN 0 ELSE 1 END, r.finished_at DESC, r.id DESC) AS confidence_rank`)
	var runs []model.TaskRun
	if err := db.WithContext(ctx).Table("(?) AS confidence_ranked", ranked).Where("confidence_rank <= 2").Order("resource_key, confidence_rank").Find(&runs).Error; err != nil {
		return nil, err
	}
	for _, run := range runs {
		head, exists := heads[run.ResourceKey]
		if !exists {
			heads[run.ResourceKey] = confidenceResourceHead{run: run, valid: run.FinishedAt != nil && !run.FinishedAt.IsZero() && run.Status == model.TaskRunStatusSuccess && run.BackupGenerationState == model.TaskRunGenerationStateVerified}
			continue
		}
		if head.run.FinishedAt == nil || run.FinishedAt == nil || head.run.FinishedAt.Equal(*run.FinishedAt) {
			head.valid = false
			heads[run.ResourceKey] = head
		}
	}
	return heads, nil
}

const confidenceDrillColumns = `d.id, d.policy_id, d.task_id, d.task_run_id, d.source_task_run_id, d.sandbox_node_id,
 d.status, d.failed_step, d.confidence_eligible, d.started_at, d.finished_at, d.created_at`

// confidenceHistoricalDrillPredicate mirrors confidenceDrillSourceObsolete
// for bounded SQL scoring and preview selection. Missing source identity is
// deliberately not classified as historical.
func confidenceHistoricalDrillPredicate(taskIDs []uint, fingerprints map[uint]string) (string, []any) {
	var identityCase strings.Builder
	identityCase.WriteString("CASE current_task.id")
	var args []any
	for _, taskID := range taskIDs {
		if fingerprints[taskID] == "" {
			continue
		}
		identityCase.WriteString(" WHEN ? THEN ?")
		args = append(args, taskID, fingerprints[taskID])
	}
	identityExpression := "source_run.backup_config_fingerprint"
	if len(args) > 0 {
		identityCase.WriteString(" ELSE source_run.backup_config_fingerprint END")
		identityExpression = identityCase.String()
	}
	predicate := `EXISTS (
		SELECT 1 FROM restore_drill_evidences AS drill_evidence
		JOIN task_runs AS drill_run ON drill_run.id = drill_evidence.task_run_id AND drill_run.task_id = drill_evidence.task_id
		JOIN task_runs AS source_run ON source_run.id = drill_evidence.source_task_run_id AND source_run.task_id = drill_evidence.task_id
		JOIN tasks AS current_task ON current_task.id = drill_evidence.task_id
		WHERE drill_evidence.task_run_id = alerts.task_run_id AND drill_evidence.task_id = alerts.task_id
		AND drill_evidence.sandbox_node_id = alerts.node_id AND LOWER(TRIM(COALESCE(drill_run.trigger_type, ''))) = 'drill'
		AND source_run.status = 'success' AND source_run.node_id_snapshot > 0
		AND LOWER(TRIM(COALESCE(source_run.trigger_type, ''))) NOT IN ('restore', 'drill', 'migration')
		AND (source_run.node_id_snapshot <> current_task.node_id OR
			(TRIM(COALESCE(source_run.backup_config_fingerprint, '')) <> '' AND source_run.backup_config_fingerprint <> ` + identityExpression + `)))`
	return predicate, args
}

func confidenceDrillSourceObsolete(task model.Task, source model.TaskRun, exists bool, fingerprint string) bool {
	return exists && source.TaskID == task.ID && source.Status == model.TaskRunStatusSuccess &&
		confidenceOrdinaryTrigger(source.TriggerType) && model.IsTaskRunNodeSnapshotAuthoritative(source.NodeIDSnapshot) &&
		((source.NodeIDSnapshot != task.NodeID) ||
			(strings.TrimSpace(source.BackupConfigFingerprint) != "" && fingerprint != "" && source.BackupConfigFingerprint != fingerprint))
}

// confidenceVisibleDrills pages until every task has its latest non-obsolete
// drill or its history is exhausted. Only five historical previews are kept.
func confidenceVisibleDrills(ctx context.Context, db *gorm.DB, policyID uint, taskIDs, ownedIDs []uint, needFilter bool, tasks map[uint]model.Task, fingerprints map[uint]string) ([]model.RestoreDrillEvidence, map[uint]bool, error) {
	base := db.WithContext(ctx).Table("restore_drill_evidences AS d").Where("d.policy_id = ? AND d.task_id IN ?", policyID, taskIDs)
	if needFilter {
		base = base.Where("d.sandbox_node_id IN ? AND d.task_run_id IN (SELECT id FROM task_runs WHERE node_id_snapshot IN ?) AND (d.source_task_run_id IS NULL OR d.source_task_run_id IN (SELECT id FROM task_runs WHERE node_id_snapshot IN ?))", ownedIDs, ownedIDs, ownedIDs)
	}
	remaining := make(map[uint]bool, len(taskIDs))
	for _, id := range taskIDs {
		remaining[id] = true
	}
	var selected []model.RestoreDrillEvidence
	selectedIDs := make(map[uint]bool)
	obsolete := make(map[uint]bool)
	current := make(map[uint]bool)
	historicalCount := 0
	var cursorTime time.Time
	var cursorID uint
	for len(remaining) > 0 {
		ids := make([]uint, 0, len(remaining))
		for id := range remaining {
			ids = append(ids, id)
		}
		query := base.Session(&gorm.Session{}).Select(confidenceDrillColumns).Where("d.task_id IN ?", ids)
		if cursorID != 0 {
			query = query.Where("d.created_at < ? OR (d.created_at = ? AND d.id < ?)", cursorTime, cursorTime, cursorID)
		}
		var page []model.RestoreDrillEvidence
		if err := query.Order("d.created_at DESC, d.id DESC").Limit(confidenceFactPageSize).Find(&page).Error; err != nil {
			return nil, nil, err
		}
		if len(page) == 0 {
			break
		}
		var sourceIDs []uint
		for _, drill := range page {
			if drill.SourceTaskRunID != nil {
				sourceIDs = append(sourceIDs, *drill.SourceTaskRunID)
			}
		}
		sourceRuns, err := confidenceRunIDs(db.WithContext(ctx), sourceIDs)
		if err != nil {
			return nil, nil, err
		}
		sources := make(map[uint]model.TaskRun, len(sourceRuns))
		for _, run := range sourceRuns {
			sources[run.ID] = run
		}
		for _, drill := range page {
			task := tasks[drill.TaskID]
			source, exists := sources[uintFromPtr(drill.SourceTaskRunID)]
			stale := confidenceDrillSourceObsolete(task, source, exists, fingerprints[drill.TaskID])
			if stale || !remaining[drill.TaskID] {
				if historicalCount < 5 {
					selected = append(selected, drill)
					selectedIDs[drill.ID] = true
					obsolete[drill.TaskRunID] = stale
					historicalCount++
				}
				continue
			}
			selected = append(selected, drill)
			selectedIDs[drill.ID] = true
			current[drill.TaskID] = true
			delete(remaining, drill.TaskID)
		}
		last := page[len(page)-1]
		cursorTime, cursorID = last.CreatedAt, last.ID
		if len(page) < confidenceFactPageSize {
			break
		}
	}
	if historicalCount < 5 && len(current) > 0 {
		ranked := base.Session(&gorm.Session{}).Select(confidenceDrillColumns + ", ROW_NUMBER() OVER (PARTITION BY d.task_id ORDER BY d.created_at DESC, d.id DESC) AS confidence_rank")
		var previews []model.RestoreDrillEvidence
		if err := db.WithContext(ctx).Table("(?) AS confidence_ranked", ranked).Where("confidence_rank <= 2").Order("created_at DESC, id DESC").Find(&previews).Error; err != nil {
			return nil, nil, err
		}
		for _, drill := range previews {
			if historicalCount == 5 {
				break
			}
			if current[drill.TaskID] && !selectedIDs[drill.ID] {
				selected = append(selected, drill)
				selectedIDs[drill.ID] = true
				historicalCount++
			}
		}
	}
	return selected, obsolete, nil
}

func confidenceRunIDs(db *gorm.DB, ids []uint) ([]model.TaskRun, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var runs []model.TaskRun
	err := db.Table("task_runs AS r").Select(confidenceRunColumns).Where("r.id IN ?", ids).Find(&runs).Error
	return runs, err
}

// confidenceFactResolver validates pages without per-fact database lookups.
// Its caches are scoped to the enclosing read-only snapshot.
type confidenceFactResolver struct {
	db              *gorm.DB
	tasks           map[uint]model.Task
	fingerprints    map[uint]string
	resourceKeys    map[uint]string
	links           map[uint]model.TaskRepositoryLink
	repairs         map[uint]model.DatabaseBackupRepair
	runs            map[uint]model.TaskRun
	writers         map[uint]model.TaskRun
	resourceWriters map[string]confidenceResourceHead
	repositories    map[string]model.BackupRepository
	bindings        map[uint]repositorypkg.ConfidenceManagedRsyncBinding
	bindingLoaded   map[uint]bool
	bindingValid    map[uint]bool
}

func (r *confidenceFactResolver) applicable(ctx context.Context, facts []model.BackupCompletion) (map[uint]model.BackupCompletion, error) {
	var runIDs []uint
	var pointIDs []string
	for _, fact := range facts {
		if fact.TaskRunID != nil {
			if _, exists := r.runs[*fact.TaskRunID]; !exists {
				runIDs = append(runIDs, *fact.TaskRunID)
			}
		}
		if fact.FactKind == model.BackupCompletionKindManagedCommitted && fact.EvidenceRef != "" {
			pointIDs = append(pointIDs, fact.EvidenceRef)
		}
	}
	runs, err := confidenceRunIDs(r.db.WithContext(ctx), runIDs)
	if err != nil {
		return nil, err
	}
	pageRuns := make(map[uint]model.TaskRun, len(runs))
	for _, run := range runs {
		pageRuns[run.ID] = run
	}
	points := make(map[string]model.RecoveryPoint, len(pointIDs))
	if len(pointIDs) > 0 {
		var rows []model.RecoveryPoint
		if err := r.db.WithContext(ctx).Select("id", "repository_id", "producing_task_id", "producing_task_run_id", "producing_node_id_snapshot", "lineage_json", "consistency_json", "state", "semantics", "committed_at", "physical_availability").Where("id IN ?", pointIDs).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, point := range rows {
			points[point.ID] = point
		}
	}
	valid := make(map[uint]model.BackupCompletion)
	for _, fact := range facts {
		if fact.TaskID == nil || fact.TaskRunID == nil {
			continue
		}
		task, taskOK := r.tasks[*fact.TaskID]
		run, runOK := r.runs[*fact.TaskRunID]
		if !runOK {
			run, runOK = pageRuns[*fact.TaskRunID]
		}
		executorMatches := strings.EqualFold(strings.TrimSpace(run.ExecutorTypeSnapshot), strings.TrimSpace(fact.ExecutorType)) ||
			(strings.EqualFold(strings.TrimSpace(run.ExecutorTypeSnapshot), "composed") && strings.EqualFold(strings.TrimSpace(fact.ExecutorType), "rsync") && fact.FactKind == model.BackupCompletionKindManagedCommitted)
		if !taskOK || !runOK || !model.IsTaskRunNodeSnapshotAuthoritative(run.NodeIDSnapshot) || run.TaskID != task.ID ||
			run.NodeIDSnapshot != task.NodeID || fact.NodeID != task.NodeID || r.fingerprints[task.ID] == "" ||
			run.BackupConfigFingerprint != r.fingerprints[task.ID] || !confidenceOrdinaryTrigger(run.TriggerType) || !executorMatches {
			continue
		}
		if repair, ok := r.repairs[task.ID]; ok && task.PolicyID != nil && task.Source == "policy" && task.ExecutorType == "rsync" &&
			repair.NodeID == task.NodeID && repair.PolicyID == *task.PolicyID && repair.NewTarget == task.RsyncTarget &&
			(repair.UpdatedAt.IsZero() || run.CreatedAt.IsZero() || !run.CreatedAt.After(repair.UpdatedAt)) {
			continue
		}
		link, linked := r.links[task.ID]
		if linked && link.PublicationMode != string(backupasset.PublicationLegacyMutable) {
			point, exists := points[fact.EvidenceRef]
			if fact.FactKind != model.BackupCompletionKindManagedCommitted || !exists || !r.managedPointMatches(fact, run, link, point) {
				continue
			}
			if fact.ExecutorType == string(backupasset.ProviderRsync) {
				if !r.bindingLoaded[task.ID] {
					binding, ok, err := repositorypkg.LoadConfidenceManagedRsyncBinding(ctx, r.db, task.ID)
					if err != nil {
						return nil, err
					}
					r.bindings[task.ID], r.bindingValid[task.ID], r.bindingLoaded[task.ID] = binding, ok, true
				}
				if !r.bindingValid[task.ID] || !r.bindings[task.ID].Applicable(point) {
					continue
				}
			}
		} else {
			if fact.FactKind != model.BackupCompletionKindLegacyTransferCompleted || run.Status != model.TaskRunStatusSuccess ||
				run.FinishedAt == nil || !run.FinishedAt.Truncate(time.Microsecond).Equal(fact.CompletedAt.Truncate(time.Microsecond)) {
				continue
			}
			if expected := r.resourceKeys[task.ID]; expected != "" && run.ResourceKey != expected {
				continue
			}
			if run.ResourceKey != "" {
				head, ok := r.resourceWriters[run.ResourceKey]
				if !ok || !head.valid || head.run.ID != run.ID {
					continue
				}
			} else if later, ok := r.writers[task.ID]; ok && confidenceRunAfter(later, run) {
				continue
			}
		}
		valid[run.ID] = fact
	}
	return valid, nil
}

func (r *confidenceFactResolver) managedPointMatches(fact model.BackupCompletion, run model.TaskRun, link model.TaskRepositoryLink, point model.RecoveryPoint) bool {
	if link.TaskID == nil || *link.TaskID != run.TaskID || link.NodeIDSnapshot != run.NodeIDSnapshot ||
		point.State != string(backupasset.RecoveryPointCommitted) || point.CommittedAt == nil || point.CommittedAt.IsZero() ||
		!point.CommittedAt.Equal(fact.CompletedAt) || point.RepositoryID != link.RepositoryID || point.ProducingTaskID == nil ||
		*point.ProducingTaskID != run.TaskID || point.ProducingTaskRunID == nil || *point.ProducingTaskRunID != run.ID ||
		point.ProducingNodeIDSnapshot != run.NodeIDSnapshot || point.PhysicalAvailability != string(backupasset.PhysicalOnline) {
		return false
	}
	lineage, err := backupasset.DecodePublicationLineage(point.LineageJSON)
	if err != nil || lineage.TaskID != run.TaskID || lineage.TaskRunID != run.ID || lineage.TaskRepositoryLinkID != link.ID {
		return false
	}
	fullSeed := link.PublicationMode == string(backupasset.PublicationVersionedHardlink) && lineage.PublicationMode == string(backupasset.PublicationVersionedFullCopy)
	if link.PublicationMode != lineage.PublicationMode && !fullSeed {
		return false
	}
	if point.Semantics != string(backupasset.PointNativeSnapshot) && point.Semantics != string(backupasset.PointXirangManifest) {
		return false
	}
	repository, exists := r.repositories[point.RepositoryID]
	if !exists || !strings.EqualFold(repository.ProviderKind, fact.ExecutorType) || repository.RepositoryIdentity == nil || strings.TrimSpace(*repository.RepositoryIdentity) == "" {
		return false
	}
	if repository.ProviderKind == string(backupasset.ProviderRestic) || repository.ProviderKind == string(backupasset.ProviderRclone) {
		proof, err := backupasset.DecodePublicationConsistency(point.ConsistencyJSON)
		digest := sha256.Sum256([]byte(*repository.RepositoryIdentity))
		return err == nil && string(proof.Provider) == repository.ProviderKind && proof.RepositoryIdentityDigest == hex.EncodeToString(digest[:]) && proof.ProviderCommitDigest != ""
	}
	return repository.ProviderKind == string(backupasset.ProviderRsync)
}

func (r *confidenceFactResolver) latest(ctx context.Context, taskIDs []uint) (map[uint]model.BackupCompletion, error) {
	unresolved := make(map[uint]bool, len(taskIDs))
	for _, id := range taskIDs {
		unresolved[id] = true
	}
	latest := make(map[uint]model.BackupCompletion, len(taskIDs))
	var cursorTime time.Time
	var cursorID uint
	for len(unresolved) > 0 {
		ids := make([]uint, 0, len(unresolved))
		for id := range unresolved {
			ids = append(ids, id)
		}
		query := r.db.WithContext(ctx).Where("task_id IN ? AND evidence_status = ?", ids, model.BackupCompletionEvidenceVerified)
		if cursorID != 0 {
			query = query.Where("completed_at < ? OR (completed_at = ? AND id < ?)", cursorTime, cursorTime, cursorID)
		}
		var page []model.BackupCompletion
		if err := query.Order("completed_at DESC, id DESC").Limit(confidenceFactPageSize).Find(&page).Error; err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		valid, err := r.applicable(ctx, page)
		if err != nil {
			return nil, err
		}
		for _, fact := range page {
			if fact.TaskID == nil || fact.TaskRunID == nil || !unresolved[*fact.TaskID] {
				continue
			}
			if _, ok := valid[*fact.TaskRunID]; ok {
				latest[*fact.TaskID] = fact
				delete(unresolved, *fact.TaskID)
			}
		}
		last := page[len(page)-1]
		cursorTime, cursorID = last.CompletedAt, last.ID
		if len(page) < confidenceFactPageSize {
			break
		}
	}
	return latest, nil
}

func (r *confidenceFactResolver) sources(ctx context.Context, runIDs []uint) (map[uint]model.BackupCompletion, error) {
	if len(runIDs) == 0 {
		return map[uint]model.BackupCompletion{}, nil
	}
	var facts []model.BackupCompletion
	if err := r.db.WithContext(ctx).Where("task_run_id IN ? AND evidence_status = ?", runIDs, model.BackupCompletionEvidenceVerified).Find(&facts).Error; err != nil {
		return nil, err
	}
	return r.applicable(ctx, facts)
}

func assignConfidenceCompletions(ctx *confidencePolicyContext, latest map[uint]model.BackupCompletion) {
	covered := true
	for _, task := range ctx.Tasks {
		fact, ok := latest[task.ID]
		if !ok {
			covered = false
			continue
		}
		if ctx.LatestCompletion == nil || fact.CompletedAt.Before(ctx.LatestCompletion.CompletedAt) {
			selected := fact
			ctx.LatestCompletion = &selected
		}
	}
	if !covered {
		ctx.LatestCompletion = nil
	}
	for i := range ctx.Targets {
		var oldest *time.Time
		complete, hasTask := true, false
		for _, task := range ctx.Tasks {
			if task.NodeID != ctx.Targets[i].NodeID {
				continue
			}
			hasTask = true
			fact, ok := latest[task.ID]
			if !ok {
				complete = false
				break
			}
			if oldest == nil || fact.CompletedAt.Before(*oldest) {
				completedAt := fact.CompletedAt.UTC()
				oldest = &completedAt
			}
		}
		if hasTask && complete {
			ctx.Targets[i].LastBackupAt = oldest
		}
	}
}

func assignConfidenceDrills(ctx *confidencePolicyContext, drills []model.RestoreDrillEvidence, runs map[uint]model.TaskRun, sources map[uint]model.BackupCompletion, obsolete map[uint]bool) {
	seen := make(map[uint]bool)
	var current []model.RestoreDrillEvidence
	for _, drill := range drills {
		if obsolete[drill.TaskRunID] {
			if len(ctx.HistoricalDrills) < 5 {
				ctx.HistoricalDrills = append(ctx.HistoricalDrills, drill)
			}
			continue
		}
		drillRun, ok := runs[drill.TaskRunID]
		sourceID := uintFromPtr(drill.SourceTaskRunID)
		sourceRun, sourceExists := runs[sourceID]
		sourceFact, sourceApplicable := sources[sourceID]
		if !ok || drillRun.TaskID != drill.TaskID || !strings.EqualFold(strings.TrimSpace(drillRun.TriggerType), "drill") ||
			drillRun.Status != model.TaskRunStatusSuccess || drill.Status != "success" || !sourceExists || !sourceApplicable ||
			uintFromPtr(sourceFact.TaskID) != drill.TaskID || sourceRun.NodeIDSnapshot != drillRun.NodeIDSnapshot ||
			drillRun.CreatedAt.IsZero() || sourceFact.CompletedAt.After(drillRun.CreatedAt) {
			drill.ConfidenceEligible = false
		}
		if seen[drill.TaskID] {
			if len(ctx.HistoricalDrills) < 5 {
				ctx.HistoricalDrills = append(ctx.HistoricalDrills, drill)
			}
		} else {
			seen[drill.TaskID] = true
			current = append(current, drill)
		}
	}
	ctx.DrillCoverageMissing = len(seen) < len(ctx.Tasks)
	// The panel consumes the first drill, so prioritize current failures and
	// unqualified evidence over another task's successful drill.
	for _, rank := range []int{0, 1, 2} {
		for _, drill := range current {
			priority := 2
			if drill.Status == "failed" {
				priority = 0
			} else if !drill.ConfidenceEligible {
				priority = 1
			}
			if priority != rank {
				continue
			}
			if ctx.LatestDrill == nil {
				selected := drill
				ctx.LatestDrill = &selected
			} else {
				ctx.OtherDrills = append(ctx.OtherDrills, drill)
			}
		}
	}
}

func confidenceOrdinaryTrigger(trigger string) bool {
	switch strings.ToLower(strings.TrimSpace(trigger)) {
	case "restore", "drill", "migration":
		return false
	default:
		return true
	}
}
