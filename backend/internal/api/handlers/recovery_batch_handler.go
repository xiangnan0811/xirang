package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	backupruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/task"
)

const (
	batchPreflightPath = "/api/v1/recovery-batches/preflight"
	batchFollowupPath  = "/api/v1/recovery-jobs/:id/followup"
)

type RecoveryBatchHandler struct {
	db     *gorm.DB
	assets *backupruntime.Runtime
	runner task.TaskRunner
}

func NewRecoveryBatchHandler(db *gorm.DB, assets *backupruntime.Runtime, runner task.TaskRunner) *RecoveryBatchHandler {
	return &RecoveryBatchHandler{db: db, assets: assets, runner: runner}
}

func (h *RecoveryBatchHandler) authorize(c *gin.Context, method, route string) (guidedRecoveryAuthority, bool) {
	if !guidedRecoveryRequest(c, method, route, method == http.MethodPost) {
		return guidedRecoveryAuthority{}, false
	}
	auth, ok := guidedRecoveryCurrentAuthority(c)
	if !ok {
		return auth, false
	}
	if auth.actor.Role != "admin" {
		respondForbidden(c, "权限不足")
		return auth, false
	}
	if h == nil || h.db == nil || h.assets == nil {
		respondServiceUnavailable(c, "恢复服务暂不可用")
		return auth, false
	}
	return auth, true
}

// Preflight godoc
// @Summary 联合检查多个已预检的恢复计划
// @Tags backup-assets-recovery
// @Security Bearer
// @Accept json
// @Produce json
// @Param request body backupruntime.RecoveryBatchRequest true "逐任务计划"
// @Success 200 {object} handlers.Response{data=backupruntime.RecoveryBatchView}
// @Failure 400,401,403,413,503 {object} handlers.Response
// @Router /recovery-batches/preflight [post]
func (h *RecoveryBatchHandler) Preflight(c *gin.Context) {
	auth, ok := h.authorize(c, http.MethodPost, batchPreflightPath)
	if !ok {
		return
	}
	var req backupruntime.RecoveryBatchRequest
	if !guidedRecoveryDecode(c, &req, 256<<10) {
		return
	}
	if !req.Valid() {
		respondBadRequest(c, "请为每个任务选择一个有效的恢复点和目标")
		return
	}
	view, err := h.assets.RecoveryBatchPreflight(c.Request.Context(), auth.actor, auth.session, req)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	respondOK(c, view)
}

type recoveryFollowupRequest struct {
	SchemaVersion        int    `json:"schema_version"`
	Action               string `json:"action" enums:"restore_only,create,migrate"`
	Scope                string `json:"scope,omitempty" enums:"directory_only"`
	ExpectedTaskRevision string `json:"expected_task_revision,omitempty"`
}

func (r recoveryFollowupRequest) valid() bool {
	if r.SchemaVersion != 1 || (r.Action == "create" && r.Scope != "directory_only") || (r.Action != "create" && r.Scope != "") {
		return false
	}
	if r.Action == "restore_only" {
		return true
	}
	_, err := task.ParseTaskRevision(r.ExpectedTaskRevision)
	return err == nil && (r.Action == "create" || r.Action == "migrate")
}

// Followup godoc
// @Summary 为已交付的恢复目录安排后续备份
// @Tags backup-assets-recovery
// @Security Bearer
// @Accept json
// @Produce json
// @Param id path string true "恢复作业"
// @Param request body recoveryFollowupRequest true "安排方式及原任务版本"
// @Success 200 {object} handlers.Response{data=task.RecoveryFollowupView}
// @Failure 400,401,403,404,409,413,503 {object} handlers.Response
// @Router /recovery-jobs/{id}/followup [post]
func (h *RecoveryBatchHandler) Followup(c *gin.Context) { h.followup(c, http.MethodPost) }

// GetFollowup godoc
// @Summary 查询本人恢复作业的后续备份回执
// @Tags backup-assets-recovery
// @Security Bearer
// @Produce json
// @Param id path string true "恢复作业"
// @Success 200 {object} handlers.Response{data=task.RecoveryFollowupView}
// @Failure 400,401,403,404,503 {object} handlers.Response
// @Router /recovery-jobs/{id}/followup [get]
func (h *RecoveryBatchHandler) GetFollowup(c *gin.Context) { h.followup(c, http.MethodGet) }

func (h *RecoveryBatchHandler) followup(c *gin.Context, method string) {
	auth, ok := h.authorize(c, method, batchFollowupPath)
	if !ok {
		return
	}
	job := c.Param("id")
	if !backupRecoveryAuthorizationOpaqueID(job) {
		respondBadRequest(c, "恢复作业编号无效")
		return
	}
	var req recoveryFollowupRequest
	if method == http.MethodPost {
		if !guidedRecoveryDecode(c, &req, maxBackupRecoveryAuthorizationBodyBytes) {
			return
		}
		if !req.valid() {
			respondBadRequest(c, "请选择后续备份方式并核对原任务版本")
			return
		}
	}
	ctx := c.Request.Context()
	owner := auth.actor.UserID
	delivery, err := h.assets.GetGuidedDelivery(ctx, owner, job)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	if h.respondExistingFollowup(c, owner, job, req.Action, method == http.MethodGet, false) {
		return
	}
	if req.Action == "restore_only" {
		respondOK(c, task.RecoveryFollowupView{SchemaVersion: 1, Action: req.Action})
		return
	}
	source, err := h.assets.RecoveryFollowupSource(ctx, auth.actor, auth.session, delivery, req.Action, req.ExpectedTaskRevision)
	if err != nil {
		if h.respondExistingFollowup(c, owner, job, req.Action, false, false) {
			return
		}
		if errors.Is(err, task.ErrFollowupScope) {
			respondFollowupScope(c)
		} else {
			respondGuidedRecoveryError(c, err)
		}
		return
	}
	if source.MappedSources != "" || source.VersionMode != "" {
		service := h.assets.RepositoryService()
		if service == nil {
			respondServiceUnavailable(c, "备份仓库暂不可用")
			return
		}
		source.Activate = func(id uint, revision string) error {
			if source.VersionMode != "" {
				return service.ActivateRecoveryRsync(ctx, job, id, revision, source.VersionMode, backupRepositoryRequestContext(c))
			}
			return service.ActivateComposedBackup(ctx, id, revision, backupRepositoryRequestContext(c))
		}
	}
	view, err := task.ApplyRecoveryFollowup(ctx, h.db, h.runner, source, req.Action, req.ExpectedTaskRevision, taskAutoLinkGrant(c))
	if (err != nil || view.Replay || req.Action == "migrate") && h.respondExistingFollowup(c, owner, job, req.Action, false, !view.Replay && view.TaskID != 0) {
		return
	}
	switch {
	case errors.Is(err, task.ErrFollowupScope):
		respondFollowupScope(c)
	case errors.Is(err, backupasset.ErrConflict), task.IsTaskValidationError(err):
		respondConflict(c, "请核对原任务版本、计划依赖、运行状态及恢复目录")
	case errors.Is(err, backupasset.ErrForbidden):
		respondForbidden(c, "权限不足")
	case err != nil:
		respondServiceUnavailable(c, "后续备份结果待确认，请查询原回执")
	default:
		respondOK(c, view)
	}
}

// Re-read after a competing request may have committed while this request
// was still probing the old task. This path never repeats a write.
func (h *RecoveryBatchHandler) respondExistingFollowup(c *gin.Context, owner uint, job, action string, read, committed bool) bool {
	prior, err := task.ReadRecoveryFollowup(c.Request.Context(), h.db, owner, job)
	if err != nil {
		respondServiceUnavailable(c, "后续备份回执暂不可用")
		return true
	}
	if !prior.Replay && !read {
		return false
	}
	if !read && prior.Action != action {
		respondConflict(c, "该作业已安排后续备份，请查看原回执")
		return true
	}
	if committed {
		prior.Replay = false
	}
	prior.CheckSchedule(c.Request.Context(), h.runner)
	respondOK(c, prior)
	return true
}

func respondFollowupScope(c *gin.Context) {
	respondConflictData(c, "无法确认重建后的完整备份范围，原计划未改变", map[string]any{"reason": map[string]any{"code": "followup_scope_unverified", "params": map[string]string{}}})
}
