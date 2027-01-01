package handlers

import (
	"context"
	"errors"
	"strconv"

	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/runtimeevidence"
	"xirang/backend/internal/task"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type TaskRunHandler struct {
	db                  *gorm.DB
	composedPointLookup ComposedPointLookup
}

type ComposedPointLookup interface {
	BrowsableRsyncPointForRun(context.Context, catalog.AuthorizationScope, uint, uint) (string, error)
	BrowsableComposedPointForRun(context.Context, catalog.AuthorizationScope, uint, uint) (string, error)
}

type taskRunResponse struct {
	model.TaskRun
	Diagnostic   *model.TaskRunDiagnostic `json:"diagnostic,omitempty"`
	LegacyReason string                   `json:"legacy_reason,omitempty"`
}

type taskRunDetailResponse struct {
	taskRunResponse
	DrillEvidence           *model.RestoreDrillEvidence `json:"drill_evidence,omitempty"`
	RsyncRecoveryPointID    string                      `json:"rsync_recovery_point_id,omitempty"`
	ComposedRecoveryPointID string                      `json:"composed_recovery_point_id,omitempty"`
}

// historicalTaskRunReason classifies only fixed, previously persisted errors.
// It does not reconstruct execution stages or persist inferred history.
func historicalTaskRunReason(run model.TaskRun) string {
	if run.DiagnosticJSON != "" {
		return ""
	}
	switch run.LastError {
	case "backup asset operation forbidden: legacy_fallback_blocked":
		return "legacy_fallback_blocked"
	case "rsync export requires a directory source",
		"Rsync 捕获证据生成失败: rsync export requires a directory source",
		"数据库导出物未能纳入备份，已停止传输。Rsync 捕获证据生成失败: rsync export requires a directory source":
		return "rsync_export_requires_directory"
	default:
		return ""
	}
}

func sanitizeTaskRunForResponse(run model.TaskRun) taskRunResponse {
	legacyReason := historicalTaskRunReason(run)
	run.LastError = task.SanitizeRuntimeEvidenceForRead(run.LastError)
	run.SkipReason = task.SanitizeRuntimeEvidenceForRead(run.SkipReason)
	return taskRunResponse{TaskRun: run, Diagnostic: model.DecodeTaskRunDiagnostic(run.DiagnosticJSON), LegacyReason: legacyReason}
}

func sanitizeTaskRunsForResponse(runs []model.TaskRun) []taskRunResponse {
	if runs == nil {
		return nil
	}
	sanitized := make([]taskRunResponse, len(runs))
	for i, run := range runs {
		sanitized[i] = sanitizeTaskRunForResponse(run)
	}
	return sanitized
}

func sanitizeTaskLogForResponse(logEntry model.TaskLog) model.TaskLog {
	logEntry.Message = runtimeevidence.SanitizeTaskLogEvent(logEntry.Message)
	return logEntry
}

func sanitizeTaskLogsForResponse(logs []model.TaskLog) []model.TaskLog {
	if len(logs) == 0 {
		return logs
	}
	sanitized := make([]model.TaskLog, len(logs))
	for i, logEntry := range logs {
		sanitized[i] = sanitizeTaskLogForResponse(logEntry)
	}
	return sanitized
}

func sanitizeRestoreDrillEvidenceForResponse(evidence model.RestoreDrillEvidence) model.RestoreDrillEvidence {
	evidence.RestoreError = task.SanitizeRuntimeEvidenceForRead(evidence.RestoreError)
	evidence.VerifyError = task.SanitizeRuntimeEvidenceForRead(evidence.VerifyError)
	evidence.PostVerifyError = task.SanitizeRuntimeEvidenceForRead(evidence.PostVerifyError)
	evidence.CleanupError = task.SanitizeRuntimeEvidenceForRead(evidence.CleanupError)
	return evidence
}

func NewTaskRunHandler(db *gorm.DB) *TaskRunHandler {
	return &TaskRunHandler{db: db}
}

func (h *TaskRunHandler) SetComposedPointLookup(lookup ComposedPointLookup) {
	h.composedPointLookup = lookup
}

func canReadOrphanedTaskRun(role string) bool {
	return role == "" || role == "admin"
}

// ListByTask godoc
// @Summary      列出任务执行历史
// @Description  返回某任务的执行历史，按 created_at DESC 分页
// @Tags         task-runs
// @Security     Bearer
// @Produce      json
// @Param        id         path      int     true   "任务 ID"
// @Param        page       query     int     false  "页码（默认 1）"
// @Param        page_size  query     int     false  "每页条数（默认 20，最大 100）"
// @Param        status     query     string  false  "状态过滤"
// @Success      200  {object}  handlers.PaginatedResponse{data=[]taskRunResponse}
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /tasks/{id}/runs [get]
func (h *TaskRunHandler) ListByTask(c *gin.Context) {
	if err := withReadonlySnapshot(c.Request.Context(), h.db, func(tx *gorm.DB) error {
		h.listByTask(c, tx)
		return nil
	}); err != nil {
		respondInternalError(c, err)
	}
}

func (h *TaskRunHandler) listByTask(c *gin.Context, tx *gorm.DB) {
	taskID, ok := parseID(c, "id")
	if !ok {
		return
	}

	pg := parsePagination(c, 20, "created_at", map[string]bool{
		"created_at": true, "status": true, "id": true,
	})
	if pg.PageSize > 100 {
		pg.PageSize = 100
	}

	query := tx.WithContext(c.Request.Context()).Model(&model.TaskRun{}).Where("task_id = ?", taskID)
	if middleware.CurrentRole(c) == "operator" {
		var taskEntity model.Task
		result := tx.WithContext(c.Request.Context()).Select("id", "node_id", "executor_type", "backup_sources_json").Where("id = ?", taskID).Limit(1).Find(&taskEntity)
		if result.Error != nil {
			respondInternalError(c, result.Error)
			return
		}
		if result.RowsAffected == 0 {
			respondForbidden(c, "无权访问该任务")
			return
		}
		allowed, err := model.TaskNodesOwned(tx.WithContext(c.Request.Context()), taskEntity, middleware.CurrentUserID(c), false)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		if !allowed {
			respondForbidden(c, "无权访问该任务")
			return
		}
		condition, args := model.TaskSourceOwnership("task_runs.task_id", "task_runs.id", middleware.CurrentUserID(c))
		query = middleware.DrillRunVisibility(query.Where(condition, args...), "task_runs", middleware.CurrentUserID(c))
	}
	if status := c.Query("status"); status != "" {
		query = query.Where("status = ?", status)
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		respondInternalError(c, err)
		return
	}

	var runs []model.TaskRun
	if err := applyPagination(query, pg).Find(&runs).Error; err != nil {
		respondInternalError(c, err)
		return
	}

	respondPaginated(c, sanitizeTaskRunsForResponse(runs), total, pg.Page, pg.PageSize)
}

// Get godoc
// @Summary      获取执行记录详情
// @Description  返回单次任务执行详情，含关联的 Task 基本信息；组合备份执行记录在恢复点可浏览时可包含 composed_recovery_point_id
// @Tags         task-runs
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "执行记录 ID"
// @Success      200  {object}  handlers.Response{data=taskRunDetailResponse}
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /task-runs/{id} [get]
func (h *TaskRunHandler) Get(c *gin.Context) {
	var response *taskRunDetailResponse
	if err := withReadonlySnapshot(c.Request.Context(), h.db, func(tx *gorm.DB) error {
		h.get(c, tx, &response)
		return nil
	}); err != nil {
		respondInternalError(c, err)
		return
	}
	if response == nil {
		return
	}
	run := response.TaskRun
	composed := run.ExecutorTypeSnapshot == backupsource.ExecutorType || (run.ExecutorTypeSnapshot == "" && run.Task.ExecutorType == backupsource.ExecutorType)
	ordinaryBackup := run.TriggerType != "restore" && run.TriggerType != "drill" && run.TriggerType != "migration"
	if ordinaryBackup && h.composedPointLookup != nil && run.Task.ID != 0 && (composed || run.ExecutorTypeSnapshot == "rsync" || (run.ExecutorTypeSnapshot == "" && run.Task.ExecutorType == "rsync")) {
		scope := backupAssetAuthorizationScope(c)
		if catalog.ValidateAuthorizationScope(scope) == nil {
			lookup := h.composedPointLookup.BrowsableRsyncPointForRun
			if composed {
				lookup = h.composedPointLookup.BrowsableComposedPointForRun
			}
			pointID, err := lookup(c.Request.Context(), scope, run.TaskID, run.ID)
			if err != nil {
				logger.Module("task_run_handler").Warn().Str("path", c.FullPath()).Uint("task_id", run.TaskID).Uint("task_run_id", run.ID).Msg("备份恢复点查询失败")
			} else if !composed {
				response.RsyncRecoveryPointID = pointID
			} else {
				response.ComposedRecoveryPointID = pointID
			}
		}
	}
	respondOK(c, response)
}

func (h *TaskRunHandler) get(c *gin.Context, tx *gorm.DB, response **taskRunDetailResponse) {
	runID, ok := parseID(c, "id")
	if !ok {
		return
	}
	role := middleware.CurrentRole(c)

	var run model.TaskRun
	if err := tx.WithContext(c.Request.Context()).Preload("Task", func(db *gorm.DB) *gorm.DB {
		return db.Select("id", "name", "node_id", "rsync_source", "rsync_target", "executor_type", "backup_sources_json")
	}).First(&run, runID).Error; err != nil {
		respondNotFound(c, "执行记录不存在")
		return
	}
	if run.Task.ID == 0 {
		if !canReadOrphanedTaskRun(role) {
			respondForbidden(c, "无权访问该执行记录")
			return
		}
	} else {
		allowed, err := authorizeNodeOwnership(c, tx, run.Task.NodeID)
		if err == nil && allowed && role == "operator" {
			allowed, err = model.TaskNodesOwned(tx.WithContext(c.Request.Context()), run.Task, middleware.CurrentUserID(c), false)
		}
		if err != nil {
			respondInternalError(c, err)
			return
		}
		if !allowed {
			respondForbidden(c, "无权访问该执行记录")
			return
		}
	}

	if role == "operator" {
		allowed, err := taskRunSourcesOwned(c, tx, run.ID)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		if !allowed {
			respondForbidden(c, "无权访问该执行记录")
			return
		}
	}

	var evidence model.RestoreDrillEvidence
	err := tx.WithContext(c.Request.Context()).Where("task_run_id = ?", run.ID).First(&evidence).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		respondInternalError(c, err)
		return
	}
	if role == "operator" && (run.TriggerType == "drill" || err == nil) {
		if err != nil || evidence.TaskID != run.TaskID || run.NodeIDSnapshot == 0 || evidence.SandboxNodeID == 0 {
			respondForbidden(c, "无权访问该执行记录")
			return
		}
		for _, nodeID := range []uint{run.NodeIDSnapshot, evidence.SandboxNodeID} {
			allowed, authErr := authorizeNodeOwnership(c, tx, nodeID)
			if authErr != nil {
				respondInternalError(c, authErr)
				return
			}
			if !allowed {
				respondForbidden(c, "无权访问该执行记录")
				return
			}
		}
	}
	var evidencePtr *model.RestoreDrillEvidence
	if err == nil {
		sanitizedEvidence := sanitizeRestoreDrillEvidenceForResponse(evidence)
		evidencePtr = &sanitizedEvidence
	}

	*response = &taskRunDetailResponse{taskRunResponse: sanitizeTaskRunForResponse(run), DrillEvidence: evidencePtr}
}

func taskRunSourcesOwned(c *gin.Context, tx *gorm.DB, runID uint) (bool, error) {
	condition, args := model.TaskSourceOwnership("task_runs.task_id", "task_runs.id", middleware.CurrentUserID(c))
	var count int64
	err := tx.WithContext(c.Request.Context()).Model(&model.TaskRun{}).Where("task_runs.id = ?", runID).Where(condition, args...).Count(&count).Error
	return count != 0, err
}

// Logs godoc
// @Summary      获取执行记录日志
// @Description  返回单次任务执行的日志列表
// @Tags         task-runs
// @Security     Bearer
// @Produce      json
// @Param        id        path      int     true   "执行记录 ID"
// @Param        limit     query     int     false  "返回条数（默认 200，最大 1000）"
// @Param        before_id query     int     false  "游标：返回此 ID 之前的日志"
// @Param        level     query     string  false  "日志级别过滤"
// @Success      200  {object}  handlers.Response{data=[]model.TaskLog}
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /task-runs/{id}/logs [get]
func (h *TaskRunHandler) Logs(c *gin.Context) {
	if err := withReadonlySnapshot(c.Request.Context(), h.db, func(tx *gorm.DB) error {
		h.logs(c, tx)
		return nil
	}); err != nil {
		respondInternalError(c, err)
	}
}

func (h *TaskRunHandler) logs(c *gin.Context, tx *gorm.DB) {
	runID, ok := parseID(c, "id")
	if !ok {
		return
	}
	role := middleware.CurrentRole(c)
	// ownership 校验：通过 task_run → task → node 链查
	var taskRun model.TaskRun
	if err := tx.WithContext(c.Request.Context()).Select("id", "task_id", "trigger_type").First(&taskRun, runID).Error; err != nil {
		respondNotFound(c, "执行记录不存在")
		return
	}
	var taskEntity model.Task
	if err := tx.WithContext(c.Request.Context()).Select("id", "node_id", "executor_type", "backup_sources_json").First(&taskEntity, taskRun.TaskID).Error; err == nil {
		allowed, authErr := authorizeNodeOwnership(c, tx, taskEntity.NodeID)
		if authErr == nil && allowed && role == "operator" {
			allowed, authErr = model.TaskNodesOwned(tx.WithContext(c.Request.Context()), taskEntity, middleware.CurrentUserID(c), false)
		}
		if authErr != nil {
			respondInternalError(c, authErr)
			return
		}
		if !allowed {
			respondForbidden(c, "无权访问该执行记录")
			return
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		respondInternalError(c, err)
		return
	} else if !canReadOrphanedTaskRun(role) {
		respondForbidden(c, "无权访问该执行记录")
		return
	}

	if role == "operator" {
		allowed, err := taskRunSourcesOwned(c, tx, runID)
		if err != nil {
			respondInternalError(c, err)
			return
		}
		if !allowed {
			respondForbidden(c, "无权访问该执行记录")
			return
		}
	}

	if role == "operator" && taskRun.TriggerType == "drill" {
		var count int64
		query := tx.WithContext(c.Request.Context()).Model(&model.TaskRun{}).Where("id = ?", runID)
		if err := middleware.DrillRunVisibility(query, "task_runs", middleware.CurrentUserID(c)).Count(&count).Error; err != nil {
			respondInternalError(c, err)
			return
		}
		if count == 0 {
			respondForbidden(c, "无权访问该执行记录")
			return
		}
	}

	limit := 200
	if raw := c.Query("limit"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
		}
	}
	if limit > 1000 {
		limit = 1000
	}

	query := tx.WithContext(c.Request.Context()).Model(&model.TaskLog{}).Where("task_run_id = ?", runID)

	if level := c.Query("level"); level != "" {
		query = query.Where("level = ?", level)
	}
	if raw := c.Query("before_id"); raw != "" {
		if beforeID, err := strconv.ParseUint(raw, 10, 64); err == nil && beforeID > 0 {
			query = query.Where("id < ?", beforeID)
		}
	}

	var logs []model.TaskLog
	if err := query.Order("id desc").Limit(limit).Find(&logs).Error; err != nil {
		respondInternalError(c, err)
		return
	}

	respondOK(c, sanitizeTaskLogsForResponse(logs))
}
