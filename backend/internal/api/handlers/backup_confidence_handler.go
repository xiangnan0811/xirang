package handlers

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	repositorypkg "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/backuphealth"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/util"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	confidenceStatusHealthy      = "healthy"
	confidenceStatusWarning      = "warning"
	confidenceStatusAtRisk       = "at_risk"
	confidenceStatusInsufficient = "insufficient"
)

type BackupConfidenceHandler struct {
	db                *gorm.DB
	hiddenTasks       []uint
	hiddenTasksLoaded bool
}

func NewBackupConfidenceHandler(db *gorm.DB) *BackupConfidenceHandler {
	return &BackupConfidenceHandler{db: db}
}

type backupConfidenceSummary struct {
	Healthy      int `json:"healthy"`
	Warning      int `json:"warning"`
	AtRisk       int `json:"at_risk"`
	Insufficient int `json:"insufficient"`
	Total        int `json:"total"`
}

type backupConfidenceResponse struct {
	GeneratedAt time.Time               `json:"generated_at"`
	Summary     backupConfidenceSummary `json:"summary"`
	Items       []backupConfidenceItem  `json:"items"`
}

type backupConfidenceItem struct {
	ID         string                     `json:"id"`
	Scope      string                     `json:"scope"`
	PolicyID   uint                       `json:"policy_id,omitempty"`
	PolicyName string                     `json:"policy_name,omitempty"`
	NodeID     uint                       `json:"node_id,omitempty"`
	NodeName   string                     `json:"node_name,omitempty"`
	Status     string                     `json:"status"`
	Score      int                        `json:"score"`
	Reasons    []backupConfidenceReason   `json:"reasons"`
	Evidence   []backupConfidenceEvidence `json:"evidence"`
	NextSteps  []backupConfidenceNextStep `json:"next_steps"`
	Targets    []backupConfidenceTarget   `json:"targets,omitempty"`
}

type backupConfidenceTarget struct {
	NodeID       uint       `json:"node_id"`
	NodeName     string     `json:"node_name"`
	LastBackupAt *time.Time `json:"last_backup_at,omitempty"`
}

type backupConfidenceReason struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

type backupConfidenceEvidence struct {
	Type       string     `json:"type"`
	Status     string     `json:"status"`
	Message    string     `json:"message"`
	ObservedAt *time.Time `json:"observed_at,omitempty"`
	TaskID     uint       `json:"task_id,omitempty"`
	TaskRunID  uint       `json:"task_run_id,omitempty"`
	AlertID    uint       `json:"alert_id,omitempty"`
}

type backupConfidenceNextStep struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

type confidencePolicyContext struct {
	Policy                 model.Policy
	Tasks                  []model.Task
	FallbackRuns           []model.TaskRun
	FallbackBeforeRepair   map[uint]bool
	LatestBackupRun        *model.TaskRun
	OtherBackupRuns        []model.TaskRun
	OldNodeRuns            []model.TaskRun
	HistoricalBackupRuns   map[uint]bool
	HistoricalMigrations   []model.TaskRun
	HistoricalAttempts     []model.TaskRun
	BackupBeforeRepair     bool
	LatestCompletion       *model.BackupCompletion
	LatestDrill            *model.RestoreDrillEvidence
	DrillCoverageMissing   bool
	OtherDrills            []model.RestoreDrillEvidence
	HistoricalDrills       []model.RestoreDrillEvidence
	OpenAlerts             []model.Alert
	AlertFindings          map[string]bool
	HistoricalVerifyAlerts map[uint]bool
	HistoricalDrillAlerts  map[uint]bool
	Targets                []backupConfidenceTarget
}

// Get godoc
// @Summary      获取备份可信度
// @Description  聚合策略、节点、执行记录、恢复演练、校验、RPO/RTO 和告警证据，返回可解释的备份可信度
// @Tags         overview
// @Security     Bearer
// @Produce      json
// @Success      200  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Router       /overview/backup-confidence [get]
func (h *BackupConfidenceHandler) Get(c *gin.Context) {
	now := time.Now().UTC()

	var items []backupConfidenceItem
	err := withReadonlySnapshot(c.Request.Context(), h.db, func(tx *gorm.DB) error {
		reader := &BackupConfidenceHandler{db: tx}
		policies, err := reader.loadVisiblePolicies(c)
		if err != nil {
			return err
		}
		items = make([]backupConfidenceItem, 0, len(policies))
		for _, policy := range policies {
			ctx, err := reader.loadPolicyContext(c, policy)
			if err != nil {
				return err
			}
			items = append(items, buildBackupConfidenceItem(now, ctx))
		}
		return nil
	})
	if err != nil {
		respondInternalError(c, err)
		return
	}

	summary := backupConfidenceSummary{Total: len(items)}
	for _, item := range items {
		switch item.Status {
		case confidenceStatusHealthy:
			summary.Healthy++
		case confidenceStatusWarning:
			summary.Warning++
		case confidenceStatusAtRisk:
			summary.AtRisk++
		case confidenceStatusInsufficient:
			summary.Insufficient++
		}
	}

	respondOK(c, backupConfidenceResponse{
		GeneratedAt: now,
		Summary:     summary,
		Items:       items,
	})
}

func (h *BackupConfidenceHandler) loadVisiblePolicies(c *gin.Context) ([]model.Policy, error) {
	query := h.db.WithContext(c.Request.Context()).Where("enabled = ? AND is_template = ?", true, false).Order("id asc")
	if nodeIDs, needFilter, err := ownershipNodeFilter(c, h.db); err != nil {
		return nil, err
	} else if needFilter {
		if len(nodeIDs) == 0 {
			return []model.Policy{}, nil
		}
		query = query.Where("id IN (SELECT policy_id FROM policy_nodes WHERE node_id IN ?)", nodeIDs)
		query = query.Preload("Nodes", "id IN ?", nodeIDs)
	} else {
		query = query.Preload("Nodes")
	}

	var policies []model.Policy
	if err := query.Find(&policies).Error; err != nil {
		return nil, err
	}
	return policies, nil
}
func (h *BackupConfidenceHandler) loadPolicyContext(c *gin.Context, policy model.Policy) (confidencePolicyContext, error) {
	ctx := confidencePolicyContext{Policy: policy}
	ownedIDs, needFilter, err := ownershipNodeFilter(c, h.db)
	if err != nil {
		return ctx, err
	}
	targetNodeIDs := make([]uint, 0, len(policy.Nodes))
	for _, node := range policy.Nodes {
		targetNodeIDs = append(targetNodeIDs, node.ID)
	}
	var tasks []model.Task
	taskQuery := h.db.WithContext(c.Request.Context()).
		Preload("Node").Preload("Policy").
		Where("policy_id = ? AND archived_at IS NULL AND LOWER(TRIM(executor_type)) IN ?", policy.ID, backuphealth.AttemptExecutors()).
		Order("id asc")
	if len(targetNodeIDs) > 0 {
		taskQuery = taskQuery.Where("node_id IN ?", targetNodeIDs)
	} else {
		taskQuery = taskQuery.Where("1 = 0")
	}
	if needFilter {
		condition, args := model.TaskSourceOwnership("tasks.id", "", middleware.CurrentUserID(c))
		taskQuery = taskQuery.Where(condition, args...)
		if !h.hiddenTasksLoaded {
			h.hiddenTasks, err = model.TaskIDsWithUnownedSources(h.db.WithContext(c.Request.Context()), ownedIDs)
			if err != nil {
				return ctx, err
			}
			h.hiddenTasksLoaded = true
		}
		if len(h.hiddenTasks) > 0 {
			taskQuery = taskQuery.Where("tasks.id NOT IN ?", h.hiddenTasks)
		}
	}
	if err := taskQuery.Find(&tasks).Error; err != nil {
		return ctx, err
	}
	ctx.Tasks = tasks

	if len(policy.Nodes) > 0 {
		ctx.Targets = make([]backupConfidenceTarget, 0, len(policy.Nodes))
		for _, node := range policy.Nodes {
			ctx.Targets = append(ctx.Targets, backupConfidenceTarget{NodeID: node.ID, NodeName: node.Name})
		}
	}

	taskIDs := make([]uint, 0, len(tasks))
	for _, task := range tasks {
		taskIDs = append(taskIDs, task.ID)
	}
	applicableSources := make(map[uint]model.BackupCompletion)
	fingerprints := make(map[uint]string, len(tasks))
	obsoleteDrills := make(map[uint]bool)
	visibleRuns := make(map[uint]model.TaskRun)
	var drills []model.RestoreDrillEvidence
	if len(taskIDs) > 0 {
		taskByID := make(map[uint]model.Task, len(tasks))
		taskResourceKeys := make(map[uint]string)
		var resourceKeys []string
		for _, task := range tasks {
			taskByID[task.ID] = task
			fingerprints[task.ID] = model.TaskRunBackupConfigFingerprint(task)
			if resource, ok := model.TaskRunResourceIdentityForTask(task); ok {
				taskResourceKeys[task.ID] = resource.Key
				resourceKeys = append(resourceKeys, resource.Key)
			}
		}
		var links []model.TaskRepositoryLink
		if err := h.db.WithContext(c.Request.Context()).Select("id", "task_id", "node_id_snapshot", "repository_id", "publication_mode", "linked_at", "unlinked_at").Where("task_id IN ? AND unlinked_at IS NULL", taskIDs).Find(&links).Error; err != nil {
			return ctx, err
		}
		linksByTask := make(map[uint]model.TaskRepositoryLink, len(links))
		var repositoryIDs []string
		for _, link := range links {
			if link.TaskID != nil {
				linksByTask[*link.TaskID] = link
				repositoryIDs = append(repositoryIDs, link.RepositoryID)
			}
		}
		var repairs []model.DatabaseBackupRepair
		if err := h.db.WithContext(c.Request.Context()).Where("task_id IN ? AND state = ?", taskIDs, "ready").Find(&repairs).Error; err != nil {
			return ctx, err
		}
		repairByTask := make(map[uint]model.DatabaseBackupRepair, len(repairs))
		for _, repair := range repairs {
			repairByTask[repair.TaskID] = repair
		}
		repositories := make(map[string]model.BackupRepository)
		if len(repositoryIDs) > 0 {
			var rows []model.BackupRepository
			if err := h.db.WithContext(c.Request.Context()).Select("id", "provider_kind", "repository_identity", "status").Where("id IN ?", repositoryIDs).Find(&rows).Error; err != nil {
				return ctx, err
			}
			for _, row := range rows {
				repositories[row.ID] = row
			}
		}
		userID := middleware.CurrentUserID(c)
		runs, err := confidenceRelevantRuns(c.Request.Context(), h.db, taskIDs, ownedIDs, needFilter, userID, fingerprints)
		if err != nil {
			return ctx, err
		}
		resourceWriters, err := repositorypkg.VerifiedMutableRcloneHeads(c.Request.Context(), h.db, resourceKeys)
		if err != nil {
			return ctx, err
		}
		if !needFilter || len(ownedIDs) > 0 {
			drills, obsoleteDrills, err = confidenceVisibleDrills(c.Request.Context(), h.db, policy.ID, taskIDs, ownedIDs, needFilter, userID, taskByID, fingerprints)
			if err != nil {
				return ctx, err
			}
		}
		var drillRunIDs, sourceRunIDs []uint
		for _, drill := range drills {
			drillRunIDs = append(drillRunIDs, drill.TaskRunID)
			if drill.SourceTaskRunID != nil {
				sourceRunIDs = append(sourceRunIDs, *drill.SourceTaskRunID)
				drillRunIDs = append(drillRunIDs, *drill.SourceTaskRunID)
			}
		}
		drillRuns, err := confidenceRunIDs(h.db.WithContext(c.Request.Context()), drillRunIDs)
		if err != nil {
			return ctx, err
		}
		runs = append(runs, drillRuns...)
		writers := make(map[uint]model.TaskRun)
		for _, run := range runs {
			visibleRuns[run.ID] = run
			if !confidenceOrdinaryTrigger(run.TriggerType) || run.BackupGenerationState == model.TaskRunGenerationStateNoStart {
				continue
			}
			if task, ok := taskByID[run.TaskID]; ok && task.NodeID == run.NodeIDSnapshot {
				if prior, exists := writers[run.TaskID]; !exists || confidenceRunAfter(run, prior) {
					writers[run.TaskID] = run
				}
			}
		}
		resolver := confidenceFactResolver{db: h.db, tasks: taskByID, fingerprints: fingerprints, resourceKeys: taskResourceKeys, needFilter: needFilter, userID: userID,
			links: linksByTask, repairs: repairByTask, runs: visibleRuns, writers: writers, resourceWriters: resourceWriters,
			repositories: repositories, bindings: make(map[uint]repositorypkg.ConfidenceManagedRsyncBinding),
			bindingLoaded: make(map[uint]bool), bindingValid: make(map[uint]bool)}
		latestByTask, err := resolver.latest(c.Request.Context(), taskIDs)
		if err != nil {
			return ctx, err
		}
		applicableSources, err = resolver.sources(c.Request.Context(), sourceRunIDs)
		if err != nil {
			return ctx, err
		}
		assignConfidenceCompletions(&ctx, latestByTask)
		ctx.FallbackRuns, err = confidenceFallbackRuns(c.Request.Context(), h.db, taskIDs, fingerprints, needFilter, userID)
		if err != nil {
			return ctx, err
		}

		latestByTaskRun := make(map[uint]model.TaskRun)
		historicalAttemptIDs := make(map[uint]bool)
		oldNodeByTask := make(map[uint]model.TaskRun)
		ownedNodes := make(map[uint]bool, len(ownedIDs))
		for _, nodeID := range ownedIDs {
			ownedNodes[nodeID] = true
		}
		for _, run := range runs {
			task, ok := taskByID[run.TaskID]
			if !ok {
				continue
			}
			if run.NodeIDSnapshot != task.NodeID {
				trigger := strings.ToLower(strings.TrimSpace(run.TriggerType))
				if model.IsTaskRunNodeSnapshotAuthoritative(run.NodeIDSnapshot) && (!needFilter || ownedNodes[run.NodeIDSnapshot]) && trigger != "drill" && trigger != "restore" {
					if prior, exists := oldNodeByTask[run.TaskID]; !exists || confidenceRunAfter(run, prior) {
						oldNodeByTask[run.TaskID] = run
					}
				}
				continue
			}
			executor := strings.ToLower(strings.TrimSpace(run.ExecutorTypeSnapshot))
			trigger := strings.ToLower(strings.TrimSpace(run.TriggerType))
			if trigger == "migration" {
				if len(ctx.HistoricalMigrations) < 5 {
					ctx.HistoricalMigrations = append(ctx.HistoricalMigrations, run)
				}
				continue
			}
			if confidenceOrdinaryTrigger(run.TriggerType) && strings.TrimSpace(run.BackupConfigFingerprint) != "" && fingerprints[task.ID] != "" && run.BackupConfigFingerprint != fingerprints[task.ID] {
				if !historicalAttemptIDs[run.ID] && len(ctx.HistoricalAttempts) < 5 {
					ctx.HistoricalAttempts = append(ctx.HistoricalAttempts, run)
					historicalAttemptIDs[run.ID] = true
				}
				continue
			}
			if !slices.Contains(backuphealth.AttemptExecutors(), executor) || trigger == "restore" || trigger == "drill" {
				continue
			}
			previous, exists := latestByTaskRun[run.TaskID]
			if !exists || run.CreatedAt.After(previous.CreatedAt) || (run.CreatedAt.Equal(previous.CreatedAt) && run.ID > previous.ID) {
				latestByTaskRun[run.TaskID] = run
			}
		}
		var latestBackupRun *model.TaskRun
		for _, task := range tasks {
			if run, ok := latestByTaskRun[task.ID]; ok && (latestBackupRun == nil || confidenceRunAfter(run, *latestBackupRun)) {
				selected := run
				latestBackupRun = &selected
			}
		}
		ctx.LatestBackupRun = latestBackupRun
		ctx.HistoricalBackupRuns = make(map[uint]bool)
		for _, task := range tasks {
			if historical, ok := oldNodeByTask[task.ID]; ok {
				ctx.OldNodeRuns = append(ctx.OldNodeRuns, historical)
			}
			run, ok := latestByTaskRun[task.ID]
			if !ok || (latestBackupRun != nil && run.ID == latestBackupRun.ID) {
				continue
			}
			ctx.OtherBackupRuns = append(ctx.OtherBackupRuns, run)
			if repair, ok := repairByTask[task.ID]; ok && task.PolicyID != nil && task.Source == "policy" && task.ExecutorType == "rsync" &&
				repair.NodeID == task.NodeID && repair.PolicyID == *task.PolicyID && repair.NewTarget == task.RsyncTarget &&
				!run.CreatedAt.IsZero() && run.FinishedAt != nil && !run.FinishedAt.Before(run.CreatedAt) && run.FinishedAt.Before(repair.UpdatedAt) {
				ctx.HistoricalBackupRuns[run.ID] = true
			}
		}
		projectionIDs := make([]uint, 0, len(ctx.FallbackRuns)+1)
		projectionSeen := make(map[uint]bool, len(ctx.FallbackRuns)+1)
		for _, run := range ctx.FallbackRuns {
			projectionIDs = append(projectionIDs, run.TaskID)
			projectionSeen[run.TaskID] = true
		}
		if latestBackupRun != nil && !projectionSeen[latestBackupRun.TaskID] {
			projectionIDs = append(projectionIDs, latestBackupRun.TaskID)
		}
		ctx.FallbackBeforeRepair = make(map[uint]bool)
		if len(repairByTask) > 0 && len(ctx.FallbackRuns) > 0 {
			var activeIDs []uint
			if err := h.db.WithContext(c.Request.Context()).Model(&model.TaskRun{}).Distinct("task_id").
				Where("task_id IN ? AND status IN ?", projectionIDs, model.TaskRunActiveStatuses()).Pluck("task_id", &activeIDs).Error; err != nil {
				return ctx, err
			}
			active := make(map[uint]bool, len(activeIDs))
			for _, id := range activeIDs {
				active[id] = true
			}
			for _, run := range ctx.FallbackRuns {
				task := taskByID[run.TaskID]
				repair, ok := repairByTask[run.TaskID]
				if ok && task.PolicyID != nil && task.Source == "policy" && task.ExecutorType == "rsync" &&
					repair.NodeID == task.NodeID && repair.PolicyID == *task.PolicyID && repair.NewTarget == task.RsyncTarget &&
					!active[task.ID] && task.Status != model.TaskRunStatusRunning && task.Status != model.TaskRunStatusRetrying &&
					!repair.UpdatedAt.IsZero() && !run.CreatedAt.IsZero() && run.FinishedAt != nil &&
					!run.FinishedAt.Before(run.CreatedAt) && run.FinishedAt.Before(repair.UpdatedAt) &&
					(task.LastRunAt == nil || !task.LastRunAt.After(*run.FinishedAt)) {
					ctx.FallbackBeforeRepair[run.ID] = true
				}
			}
		}
		if len(projectionIDs) > 0 {
			var rows []taskReadRow
			query := taskReadQuery(h.db.WithContext(c.Request.Context()), true, needFilter, middleware.CurrentUserID(c)).Where("tasks.id IN ?", projectionIDs)
			if err := query.Find(&rows).Error; err != nil {
				return ctx, err
			}
			if err := projectTaskDatabaseRepairs(c.Request.Context(), h.db, rows); err != nil {
				return ctx, err
			}
			for _, row := range rows {
				if row.DatabaseRepair == nil || row.DatabaseRepair.LastFinishedRelation != "before_repair" || row.LastFinishedRunID == nil {
					continue
				}
				if latestBackupRun != nil && row.ID == latestBackupRun.TaskID && *row.LastFinishedRunID == latestBackupRun.ID {
					ctx.BackupBeforeRepair = true
				}
				ctx.FallbackBeforeRepair[*row.LastFinishedRunID] = true
			}
		}

	}

	// Only attach drill evidence when the operator can see both ends:
	// source task (via visible taskIDs) AND sandbox node (owned set).
	// No visible tasks → no policy-wide fallback (would leak unowned drills).
	if len(taskIDs) > 0 && (!needFilter || len(ownedIDs) > 0) {
		assignConfidenceDrills(&ctx, drills, visibleRuns, applicableSources, obsoleteDrills)
	}

	alerts, findings, historicalDrillAlerts, err := h.loadOpenAlerts(c, policy, taskIDs, targetNodeIDs, fingerprints)
	if err != nil {
		return ctx, err
	}
	ctx.OpenAlerts = alerts
	ctx.AlertFindings = findings
	ctx.HistoricalDrillAlerts = historicalDrillAlerts
	ctx.HistoricalVerifyAlerts, err = historicalVerificationAlerts(h.db.WithContext(c.Request.Context()), alerts)
	if err != nil {
		return ctx, err
	}

	return ctx, nil
}

func confidenceRunAfter(a, b model.TaskRun) bool {
	return a.CreatedAt.After(b.CreatedAt) || (a.CreatedAt.Equal(b.CreatedAt) && a.ID > b.ID)
}

// Only a verification alert tied to the same task, node and completed ordinary
// run can become historical. Unmatched, cross-node and ambiguous evidence stays current.
func historicalVerificationAlerts(db *gorm.DB, alerts []model.Alert) (map[uint]bool, error) {
	result := make(map[uint]bool)
	var ids []uint
	for _, alert := range alerts {
		if strings.HasPrefix(alert.ErrorCode, "XR-VRFY-") && alert.TaskID != nil && alert.TaskRunID != nil {
			ids = append(ids, alert.ID)
		}
	}
	if len(ids) == 0 {
		return result, nil
	}
	var rows []struct {
		AlertID    uint
		CreatedAt  time.Time
		FinishedAt *time.Time
		ReadyAt    time.Time
	}
	err := db.Table("alerts AS alert").
		Select("alert.id AS alert_id, run.created_at, run.finished_at, repair.updated_at AS ready_at").
		Joins("JOIN task_runs AS run ON run.id = alert.task_run_id AND run.task_id = alert.task_id AND run.node_id_snapshot = alert.node_id").
		Joins("JOIN tasks AS task_entity ON task_entity.id = run.task_id AND task_entity.node_id = run.node_id_snapshot").
		Joins("JOIN database_backup_repairs AS repair ON repair.task_id = task_entity.id AND repair.node_id = task_entity.node_id AND repair.policy_id = task_entity.policy_id AND repair.new_target = task_entity.rsync_target").
		Where("alert.id IN ? AND task_entity.source = ? AND task_entity.executor_type = ? AND repair.state = ? AND run.node_id_snapshot > ? AND run.status IN ? AND LOWER(TRIM(COALESCE(run.trigger_type, ''))) NOT IN ('restore', 'drill', 'migration')", ids, "policy", "rsync", "ready", model.TaskRunNodeIDLegacyUnknown, model.TaskRunTerminalStatuses()).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !row.CreatedAt.IsZero() && !row.ReadyAt.IsZero() && row.FinishedAt != nil && !row.FinishedAt.Before(row.CreatedAt) && row.FinishedAt.Before(row.ReadyAt) {
			result[row.AlertID] = true
		}
	}
	return result, nil
}

func (h *BackupConfidenceHandler) loadOpenAlerts(c *gin.Context, policy model.Policy, taskIDs []uint, targetNodeIDs []uint, fingerprints map[uint]string) ([]model.Alert, map[string]bool, map[uint]bool, error) {
	findings := make(map[string]bool)
	historicalDrillAlerts := make(map[uint]bool)
	if len(targetNodeIDs) == 0 {
		return []model.Alert{}, findings, historicalDrillAlerts, nil
	}
	query := h.db.WithContext(c.Request.Context()).Model(&model.Alert{}).Where("status != ? AND node_id IN ?", "resolved", targetNodeIDs)
	if middleware.CurrentRole(c) == "operator" {
		query = middleware.DrillAlertVisibility(query, "alerts", middleware.CurrentUserID(c))
		query = alertTaskVisibility(query, middleware.CurrentUserID(c))
		condition, args := model.TaskSourceOwnership("source_evidence.task_id", "source_evidence.source_task_run_id", middleware.CurrentUserID(c))
		query = query.Where(`NOT EXISTS (SELECT 1 FROM restore_drill_evidences AS source_evidence
			WHERE source_evidence.task_run_id = alerts.task_run_id AND source_evidence.source_task_run_id IS NOT NULL
			AND NOT (`+condition+`))`, args...)
		ownedIDs, _, err := ownershipNodeFilter(c, h.db)
		if err != nil {
			return nil, nil, nil, err
		}
		query = query.Where(`NOT EXISTS (SELECT 1 FROM restore_drill_evidences AS source_evidence
			WHERE source_evidence.task_run_id = alerts.task_run_id AND source_evidence.source_task_run_id IS NOT NULL
			AND source_evidence.source_task_run_id NOT IN (SELECT id FROM task_runs WHERE node_id_snapshot IN ?))`, ownedIDs)
		if len(taskIDs) == 0 {
			query = query.Where("alerts.task_id IS NULL")
		} else {
			query = query.Where("(alerts.task_id IS NULL OR alerts.task_id IN ?)", taskIDs)
		}
	}
	if len(taskIDs) > 0 {
		query = query.Where("task_id IN ? OR policy_name = ? OR error_code = ?", taskIDs, policy.Name, fmt.Sprintf("XR-INTG-%d", policy.ID))
	} else {
		query = query.Where("policy_name = ? OR error_code = ?", policy.Name, fmt.Sprintf("XR-INTG-%d", policy.ID))
	}
	integrity := "SUBSTR(COALESCE(alerts.error_code, ''), 1, 8) = ?"
	verification := "SUBSTR(COALESCE(alerts.error_code, ''), 1, 8) = ?"
	drill := "SUBSTR(COALESCE(alerts.error_code, ''), 1, 9) = ?"
	historical := confidenceHistoricalVerificationPredicate
	historicalArgs := []any{"policy", "rsync", "ready", model.TaskRunNodeIDLegacyUnknown, model.TaskRunTerminalStatuses(), time.Time{}, time.Time{}}
	historicalDrill, historicalDrillArgs := confidenceHistoricalDrillPredicate(taskIDs, fingerprints)
	scoped := query.Session(&gorm.Session{}).Select("alerts.id, alerts.error_code, alerts.task_id, alerts.task_run_id, alerts.node_id")
	summarySQL := "COALESCE(MAX(CASE WHEN " + integrity + " THEN 1 ELSE 0 END), 0) AS integrity, " +
		"COALESCE(MAX(CASE WHEN " + verification + " AND NOT (" + historical + ") THEN 1 ELSE 0 END), 0) AS verification, " +
		"COALESCE(MAX(CASE WHEN " + drill + " AND NOT (" + historicalDrill + ") THEN 1 ELSE 0 END), 0) AS drill"
	summaryArgs := append([]any{"XR-INTG-", "XR-VRFY-"}, historicalArgs...)
	summaryArgs = append(summaryArgs, "XR-DRILL-")
	summaryArgs = append(summaryArgs, historicalDrillArgs...)
	var summary struct{ Integrity, Verification, Drill int }
	if err := h.db.WithContext(c.Request.Context()).Table("(?) AS alerts", scoped).Select(summarySQL, summaryArgs...).Scan(&summary).Error; err != nil {
		return nil, nil, nil, err
	}
	findings["integrity_alert"] = summary.Integrity != 0
	findings["verification_alert"] = summary.Verification != 0
	findings["drill_alert"] = summary.Drill != 0
	actionable := "(" + integrity + " OR (" + drill + " AND NOT (" + historicalDrill + ")) OR (" + verification + " AND NOT (" + historical + ")))"
	args := append([]any{"XR-INTG-", "XR-DRILL-"}, historicalDrillArgs...)
	args = append(args, "XR-VRFY-")
	args = append(args, historicalArgs...)
	order := clause.OrderBy{Expression: clause.Expr{SQL: "CASE WHEN " + actionable + " THEN 0 ELSE 1 END, alerts.triggered_at DESC, alerts.id DESC", Vars: args}}
	var alerts []model.Alert
	if err := query.Session(&gorm.Session{}).Order(order).Limit(5).Find(&alerts).Error; err != nil {
		return nil, nil, nil, err
	}
	var drillAlertIDs []uint
	for _, alert := range alerts {
		if strings.HasPrefix(alert.ErrorCode, "XR-DRILL-") && alert.TaskID != nil && alert.TaskRunID != nil {
			drillAlertIDs = append(drillAlertIDs, alert.ID)
		}
	}
	if len(drillAlertIDs) > 0 {
		var rows []struct{ ID uint }
		if err := h.db.WithContext(c.Request.Context()).Model(&model.Alert{}).Select("alerts.id").Where("alerts.id IN ?", drillAlertIDs).Where(historicalDrill, historicalDrillArgs...).Find(&rows).Error; err != nil {
			return nil, nil, nil, err
		}
		for _, row := range rows {
			historicalDrillAlerts[row.ID] = true
		}
	}
	return alerts, findings, historicalDrillAlerts, nil
}

const confidenceHistoricalVerificationPredicate = `EXISTS (
	SELECT 1 FROM task_runs AS run
	JOIN tasks AS task_entity ON task_entity.id = run.task_id AND task_entity.node_id = run.node_id_snapshot
	JOIN database_backup_repairs AS repair ON repair.task_id = task_entity.id AND repair.node_id = task_entity.node_id AND repair.policy_id = task_entity.policy_id AND repair.new_target = task_entity.rsync_target
	WHERE run.id = alerts.task_run_id AND run.task_id = alerts.task_id AND run.node_id_snapshot = alerts.node_id
	AND task_entity.source = ? AND task_entity.executor_type = ? AND repair.state = ? AND run.node_id_snapshot > ?
	AND run.status IN ? AND LOWER(TRIM(COALESCE(run.trigger_type, ''))) NOT IN ('restore', 'drill', 'migration')
	AND run.created_at IS NOT NULL AND run.finished_at IS NOT NULL AND repair.updated_at IS NOT NULL
	AND run.created_at > ? AND repair.updated_at > ? AND run.finished_at >= run.created_at AND run.finished_at < repair.updated_at)`

func buildBackupConfidenceItem(now time.Time, ctx confidencePolicyContext) backupConfidenceItem {
	item := backupConfidenceItem{
		ID:         fmt.Sprintf("policy-%d", ctx.Policy.ID),
		Scope:      "policy",
		PolicyID:   ctx.Policy.ID,
		PolicyName: ctx.Policy.Name,
		Score:      100,
		Targets:    ctx.Targets,
		Reasons:    []backupConfidenceReason{},
		Evidence:   []backupConfidenceEvidence{},
		NextSteps:  []backupConfidenceNextStep{},
	}
	if len(ctx.Targets) == 1 {
		item.NodeID = ctx.Targets[0].NodeID
		item.NodeName = ctx.Targets[0].NodeName
	}

	if len(ctx.Tasks) == 0 {
		item.addFinding("no_task", "critical", "策略尚未关联可执行任务", 35, "create_task", "为该策略创建或关联备份任务")
	}

	var attempts []model.TaskRun
	if ctx.LatestBackupRun != nil {
		attempts = append(attempts, *ctx.LatestBackupRun)
	}
	attempts = append(attempts, ctx.OtherBackupRuns...)
	for i := range attempts {
		run := &attempts[i]
		beforeRepair := ctx.HistoricalBackupRuns[run.ID] || (ctx.LatestBackupRun != nil && run.ID == ctx.LatestBackupRun.ID && ctx.BackupBeforeRepair)
		item.Evidence = append(item.Evidence, backupConfidenceEvidence{
			Type:       "backup_attempt",
			Status:     run.Status,
			Message:    buildRunEvidenceMessage(run, "最近备份执行"),
			ObservedAt: preferredRunTime(run),
			TaskID:     run.TaskID,
			TaskRunID:  run.ID,
		})
		if beforeRepair {
			item.Evidence[len(item.Evidence)-1].Message = buildRunEvidenceMessage(run, "修复前备份执行")
		} else if run.Status == "failed" || run.Status == "canceled" {
			item.addFinding("recent_backup_failed", "critical", "有任务的最近一次备份未成功", 35, "rerun_backup", "修复失败原因后重新执行备份")
		} else if run.Status != "success" {
			item.addFinding("backup_not_completed", "warning", "最近一次备份尚未完成", 12, "check_running_backup", "确认备份任务是否仍在执行")
		}
		if !beforeRepair && run.VerifyStatus == "failed" {
			item.addFinding("verify_failed", "critical", "最近备份校验失败", 25, "inspect_verify", "查看校验日志并修复源/目标差异")
		} else if !beforeRepair && run.VerifyStatus == "warning" {
			item.addFinding("verify_warning", "warning", "最近备份校验存在告警", 12, "inspect_verify", "查看校验告警并确认样本一致性")
		} else if !beforeRepair && ctx.Policy.VerifyEnabled && run.Status == "success" && run.VerifyStatus == "none" {
			item.addFinding("verify_missing", "warning", "策略已启用校验但最近备份没有校验证据", 8, "enable_verify", "确认备份校验配置与执行日志")
		}
	}
	if ctx.LatestCompletion == nil {
		item.addFinding("no_successful_backup", "critical", "已验证的备份尚未覆盖该策略的全部任务", 30, "run_backup", "检查缺少备份证据的任务并执行备份")
		item.Evidence = append(item.Evidence, backupConfidenceEvidence{Type: "backup", Status: "missing", Message: "缺少覆盖整个策略的已验证备份证据"})
	} else {
		completedAt := ctx.LatestCompletion.CompletedAt.UTC()
		item.Evidence = append(item.Evidence, backupConfidenceEvidence{
			Type:       "backup",
			Status:     ctx.LatestCompletion.FactKind,
			Message:    "已验证的备份覆盖该策略的全部任务，时间取各任务最近完成时间中最早的一次",
			ObservedAt: &completedAt,
			TaskID:     uintFromPtr(ctx.LatestCompletion.TaskID),
			TaskRunID:  uintFromPtr(ctx.LatestCompletion.TaskRunID),
		})
	}

	backupsByTask := make(map[uint]*model.TaskRun, len(attempts))
	for i := range attempts {
		backupsByTask[attempts[i].TaskID] = &attempts[i]
	}
	var historicalFallbacks []model.TaskRun
	for i := range ctx.FallbackRuns {
		run := &ctx.FallbackRuns[i]
		if run.Status != "failed" && run.Status != "canceled" {
			continue
		}
		if ctx.FallbackBeforeRepair[run.ID] || confidenceFallbackSuperseded(run, backupsByTask[run.TaskID]) {
			if len(historicalFallbacks) < 5 {
				historicalFallbacks = append(historicalFallbacks, *run)
			}
			continue
		}
		item.Evidence = append(item.Evidence, backupConfidenceEvidence{
			Type: "task_attempt", Status: run.Status, Message: buildRunEvidenceMessage(run, "最近任务执行"),
			ObservedAt: preferredRunTime(run), TaskID: run.TaskID, TaskRunID: run.ID,
		})
		item.addFinding("recent_run_failed", "warning", "最近一次任务执行未成功", 12, "inspect_latest_run", "查看最近一次任务执行日志")
	}

	if ctx.Policy.RPOMinutes > 0 {
		if ctx.LatestCompletion == nil {
			item.addFinding("rpo_unknown", "warning", "缺少已验证备份可用事实，无法证明 RPO 达标", 14, "run_backup", "先完成一次成功备份以恢复 RPO 证据")
		} else {
			observedAt := ctx.LatestCompletion.CompletedAt.UTC()
			actualMinutes := int(now.Sub(observedAt).Minutes())
			item.Evidence = append(item.Evidence, backupConfidenceEvidence{
				Type:       "rpo",
				Status:     "observed",
				Message:    fmt.Sprintf("最近成功备份距今约 %d 分钟，目标 RPO 为 %d 分钟", actualMinutes, ctx.Policy.RPOMinutes),
				ObservedAt: &observedAt,
				TaskID:     uintFromPtr(ctx.LatestCompletion.TaskID),
				TaskRunID:  uintFromPtr(ctx.LatestCompletion.TaskRunID),
			})
			if actualMinutes > ctx.Policy.RPOMinutes {
				item.addFinding("rpo_exceeded", "critical", fmt.Sprintf("RPO 超限：最近成功备份距今约 %d 分钟，目标 %d 分钟", actualMinutes, ctx.Policy.RPOMinutes), 30, "run_backup", "立即执行备份并检查调度是否正常")
			}
		}
	}
	if ctx.LatestDrill == nil || ctx.DrillCoverageMissing {
		item.addFinding("drill_missing", "warning", "部分任务缺少恢复演练证据，生产演练未开放", 20, "inspect_recovery_point", "生产演练未开放，请在备份文件中检查具体恢复点的限制")
		item.Evidence = append(item.Evidence, backupConfidenceEvidence{Type: "drill", Status: "missing", Message: buildDrillEvidenceMessage(nil)})
	}
	if ctx.LatestDrill != nil {
		drills := append([]model.RestoreDrillEvidence{*ctx.LatestDrill}, ctx.OtherDrills...)
		for i := range drills {
			drill := &drills[i]
			item.Evidence = append(item.Evidence, backupConfidenceEvidence{
				Type:       "drill",
				Status:     drill.Status,
				Message:    buildDrillEvidenceMessage(drill),
				ObservedAt: preferredDrillTime(drill),
				TaskID:     drill.TaskID,
				TaskRunID:  drill.TaskRunID,
			})
			if drill.Status == "failed" {
				item.addFinding("drill_failed", "critical", drillFailureMessage(drill), 35, "inspect_recovery_point", "查看历史失败原因并核对恢复点，生产演练未开放")
			} else if !drill.ConfidenceEligible {
				item.addFinding("drill_not_confident", "warning", "最近恢复演练不能作为可信恢复证据", 24, "inspect_recovery_point", "在备份文件中核对恢复点，生产演练未开放")
			}
		}
	}
	for i := range historicalFallbacks {
		run := &historicalFallbacks[i]
		prefix := "历史任务执行"
		if ctx.FallbackBeforeRepair[run.ID] {
			prefix = "修复前任务执行"
		}
		item.Evidence = append(item.Evidence, backupConfidenceEvidence{Type: "task_attempt", Status: run.Status,
			Message: buildRunEvidenceMessage(run, prefix), ObservedAt: preferredRunTime(run), TaskID: run.TaskID, TaskRunID: run.ID})
	}
	for i := range ctx.HistoricalAttempts {
		run := &ctx.HistoricalAttempts[i]
		item.Evidence = append(item.Evidence, backupConfidenceEvidence{Type: "task_attempt", Status: run.Status,
			Message: buildRunEvidenceMessage(run, "历史配置备份执行"), ObservedAt: preferredRunTime(run), TaskID: run.TaskID, TaskRunID: run.ID})
	}
	for i := range ctx.HistoricalMigrations {
		run := &ctx.HistoricalMigrations[i]
		item.Evidence = append(item.Evidence, backupConfidenceEvidence{Type: "task_attempt", Status: run.Status,
			Message: buildRunEvidenceMessage(run, "历史迁移执行"), ObservedAt: preferredRunTime(run), TaskID: run.TaskID, TaskRunID: run.ID})
	}
	for i := range ctx.OldNodeRuns {
		run := &ctx.OldNodeRuns[i]
		item.Evidence = append(item.Evidence, backupConfidenceEvidence{Type: "task_attempt", Status: run.Status,
			Message: buildRunEvidenceMessage(run, "历史节点备份执行"), ObservedAt: preferredRunTime(run), TaskID: run.TaskID, TaskRunID: run.ID})
	}
	for i := range ctx.HistoricalDrills {
		drill := &ctx.HistoricalDrills[i]
		item.Evidence = append(item.Evidence, backupConfidenceEvidence{Type: "task_attempt", Status: drill.Status,
			Message: "历史演练：" + buildDrillEvidenceMessage(drill), ObservedAt: preferredDrillTime(drill), TaskID: drill.TaskID, TaskRunID: drill.TaskRunID})
	}

	shownAlerts := 0
	for pass := range 2 {
		for _, alert := range ctx.OpenAlerts {
			historicalVerify := ctx.HistoricalVerifyAlerts[alert.ID]
			historicalDrill := ctx.HistoricalDrillAlerts[alert.ID]
			historical := historicalVerify || historicalDrill
			actionable := !historical && (strings.HasPrefix(alert.ErrorCode, "XR-INTG-") || strings.HasPrefix(alert.ErrorCode, "XR-VRFY-") || strings.HasPrefix(alert.ErrorCode, "XR-DRILL-"))
			if shownAlerts == 5 || (pass == 0) != actionable {
				continue
			}
			message := sanitizeConfidenceMessage(alert.Message)
			if historicalVerify {
				message = "修复前校验告警：" + message
			} else if historicalDrill {
				message = "历史演练告警：" + message
			}
			item.Evidence = append(item.Evidence, backupConfidenceEvidence{
				Type: "alert", Status: alert.Severity, Message: message, ObservedAt: &alert.TriggeredAt,
				TaskRunID: uintFromPtr(alert.TaskRunID), AlertID: alert.ID,
			})
			shownAlerts++
		}
	}
	for _, alert := range ctx.OpenAlerts {
		if ctx.HistoricalVerifyAlerts[alert.ID] || ctx.HistoricalDrillAlerts[alert.ID] {
			continue
		}
		switch {
		case strings.HasPrefix(alert.ErrorCode, "XR-INTG-"):
			item.addAlertFinding("integrity_alert")
		case strings.HasPrefix(alert.ErrorCode, "XR-VRFY-"):
			item.addAlertFinding("verification_alert")
		case strings.HasPrefix(alert.ErrorCode, "XR-DRILL-"):
			item.addAlertFinding("drill_alert")
		}
	}
	for _, code := range []string{"integrity_alert", "verification_alert", "drill_alert"} {
		if ctx.AlertFindings[code] {
			item.addAlertFinding(code)
		}
	}

	item.Status = confidenceStatusFor(item.Score, item.Reasons)
	if item.Status != confidenceStatusHealthy && len(item.NextSteps) == 0 {
		item.NextSteps = append(item.NextSteps, backupConfidenceNextStep{Code: "inspect_evidence", Label: "查看证据并处理异常项"})
	}
	return item
}

// A failure becomes historical only when a later ordinary attempt for the
// same task is proven by its observed time. Unknown or tied times remain current.
func confidenceFallbackSuperseded(failure, backup *model.TaskRun) bool {
	if failure == nil || backup == nil || failure.TaskID != backup.TaskID {
		return false
	}
	failureAt, backupAt := preferredRunTime(failure), preferredRunTime(backup)
	return failureAt != nil && backupAt != nil && !failureAt.IsZero() && !backupAt.IsZero() && backupAt.After(*failureAt)
}

func (item *backupConfidenceItem) addAlertFinding(code string) {
	switch code {
	case "integrity_alert":
		item.addFinding(code, "critical", "存在未解决的完整性校验告警", 28, "resolve_integrity_alert", "处理完整性校验告警并重新校验")
	case "verification_alert":
		item.addFinding(code, "warning", "存在未解决的备份校验告警", 16, "resolve_verify_alert", "查看校验告警并修复差异")
	case "drill_alert":
		item.addFinding(code, "critical", "存在未解决的恢复演练告警", 24, "resolve_drill_alert", "查看历史演练证据并处理告警，生产演练未开放")
	}
}

func (item *backupConfidenceItem) addFinding(code string, severity string, message string, penalty int, nextCode string, nextLabel string) {
	for _, reason := range item.Reasons {
		if reason.Code == code {
			return
		}
	}
	item.Reasons = append(item.Reasons, backupConfidenceReason{Code: code, Severity: severity, Message: message})
	item.Score -= penalty
	if item.Score < 0 {
		item.Score = 0
	}
	if nextCode != "" {
		for _, step := range item.NextSteps {
			if step.Code == nextCode {
				return
			}
		}
		item.NextSteps = append(item.NextSteps, backupConfidenceNextStep{Code: nextCode, Label: nextLabel})
	}
}

func confidenceStatusFor(score int, reasons []backupConfidenceReason) string {
	hasCritical := false
	hasInsufficient := false
	for _, reason := range reasons {
		if reason.Code == "drill_missing" || reason.Code == "no_successful_backup" || reason.Code == "no_task" {
			hasInsufficient = true
		}
		if reason.Severity == "critical" {
			hasCritical = true
		}
	}
	if hasCritical || score < 60 {
		return confidenceStatusAtRisk
	}
	if hasInsufficient {
		return confidenceStatusInsufficient
	}
	if len(reasons) > 0 || score < 90 {
		return confidenceStatusWarning
	}
	return confidenceStatusHealthy
}

func buildRunEvidenceMessage(run *model.TaskRun, prefix string) string {
	if run == nil {
		return prefix + "缺失"
	}
	parts := []string{prefix + "状态 " + run.Status}
	if run.VerifyStatus != "" && run.VerifyStatus != "none" {
		parts = append(parts, "校验 "+run.VerifyStatus)
	}
	if run.LastError != "" {
		parts = append(parts, "错误已记录")
	}
	return strings.Join(parts, "，")
}

func buildDrillEvidenceMessage(e *model.RestoreDrillEvidence) string {
	if e == nil {
		return "没有恢复演练证据；生产演练未开放"
	}
	parts := []string{"恢复演练状态 " + e.Status}
	if e.FailedStep != "" {
		parts = append(parts, "失败步骤 "+e.FailedStep)
	}
	if e.ConfidenceEligible {
		parts = append(parts, "可作为恢复信心证据")
	} else {
		parts = append(parts, "不能作为恢复信心证据")
	}
	return strings.Join(parts, "，")
}

func drillFailureMessage(e *model.RestoreDrillEvidence) string {
	if e == nil || e.FailedStep == "" {
		return "最近恢复演练失败"
	}
	return "最近恢复演练失败，失败步骤：" + e.FailedStep
}

var (
	confidenceSensitivePathPattern = regexp.MustCompile(`/(?:etc|usr|bin|sbin|boot|dev|proc|sys|run|var/run)(?:/[^\s，。；;]*)?`)
	confidenceSensitiveKeyPattern  = regexp.MustCompile(`(?i)(authorization|bearer|token|api[_-]?key|secret|password)=\*\*\*`)
)

func sanitizeConfidenceMessage(message string) string {
	message = util.SanitizeMessage(message)
	message = confidenceSensitivePathPattern.ReplaceAllString(message, "<路径已隐藏>")
	message = confidenceSensitiveKeyPattern.ReplaceAllString(message, "敏感信息=***")
	message = strings.NewReplacer(
		"private_key", "敏感信息",
		"PrivateKey", "敏感信息",
		"private key", "敏感信息",
		"Private key", "敏感信息",
		"PRIVATE KEY", "敏感信息",
	).Replace(message)
	return message
}

func preferredRunTime(run *model.TaskRun) *time.Time {
	if run == nil {
		return nil
	}
	if run.FinishedAt != nil {
		return run.FinishedAt
	}
	if run.StartedAt != nil {
		return run.StartedAt
	}
	return &run.CreatedAt
}

func preferredDrillTime(e *model.RestoreDrillEvidence) *time.Time {
	if e == nil {
		return nil
	}
	if e.FinishedAt != nil {
		return e.FinishedAt
	}
	if e.StartedAt != nil {
		return e.StartedAt
	}
	return &e.CreatedAt
}

func uintFromPtr(value *uint) uint {
	if value == nil {
		return 0
	}
	return *value
}
