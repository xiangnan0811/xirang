package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"xirang/backend/internal/backupasset/content"
	backupruntime "xirang/backend/internal/backupasset/runtime"
)

type guidedHistoryService interface {
	ListGuidedJobs(context.Context, uint, backupruntime.GuidedJobFilter) (backupruntime.GuidedJobList, error)
}

type guidedRecheckService interface {
	RecheckGuidedRecovery(context.Context, uint, string) (backupruntime.GuidedRecoveryCheckView, error)
}

type guidedLaunchPreviewService interface {
	PreviewGuidedLaunch(context.Context, content.DeliveryActor, content.DeliverySession, string) (backupruntime.GuidedLaunchPreviewView, error)
}

// ListJobs returns only the current owner's guided recovery jobs.
// @Summary      列出引导恢复作业
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Produce      json
// @Param        status query string false "active, history or all" Enums(active,history,all)
// @Param        target_node_id query integer false "target node ID"
// @Param        recovery_point_id query string false "recovery point ID"
// @Param        task_id query integer false "producing task ID"
// @Param        from query string false "created from RFC3339"
// @Param        to query string false "created through RFC3339"
// @Param        cursor query string false "continuation cursor"
// @Param        limit query integer false "page size, 1 to 100"
// @Param        q query string false "task, node or job search"
// @Success      200 {object} handlers.Response{data=backupruntime.GuidedJobList}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-jobs [get]
func (handler *GuidedRecoveryHandler) ListJobs(c *gin.Context) {
	if c == nil || c.Request == nil || c.Request.URL == nil || c.Request.Method != http.MethodGet || c.FullPath() != "/api/v1/recovery-jobs" {
		if c != nil {
			respondBadRequest(c, "请求参数不合法")
		}
		return
	}
	if handler == nil || handler.service == nil {
		respondServiceUnavailable(c, "恢复服务暂不可用")
		return
	}
	authority, ok := guidedRecoveryCurrentAuthority(c)
	if !ok {
		return
	}
	service, ok := handler.service.(guidedHistoryService)
	if !ok {
		respondServiceUnavailable(c, "恢复服务暂不可用")
		return
	}
	values, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	allowed := map[string]bool{"status": true, "target_node_id": true, "recovery_point_id": true, "task_id": true, "from": true, "to": true, "cursor": true, "limit": true, "q": true}
	for key, entries := range values {
		if !allowed[key] || len(entries) != 1 || entries[0] == "" {
			respondBadRequest(c, "请求参数不合法")
			return
		}
	}
	filter := backupruntime.GuidedJobFilter{Status: values.Get("status"), RecoveryPointID: values.Get("recovery_point_id"), Cursor: values.Get("cursor"), Query: values.Get("q"), Limit: 25}
	if filter.Status == "" {
		filter.Status = "all"
	}
	if filter.Status != "all" && filter.Status != "active" && filter.Status != "history" {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	for _, item := range []struct {
		name   string
		target *uint
	}{{"target_node_id", &filter.TargetNodeID}, {"task_id", &filter.TaskID}} {
		if raw := values.Get(item.name); raw != "" {
			value, valid := backupRecoveryCanonicalUint(raw)
			if !valid || value == 0 {
				respondBadRequest(c, "请求参数不合法")
				return
			}
			*item.target = value
		}
	}
	if filter.RecoveryPointID != "" && !backupRecoveryAuthorizationOpaqueID(filter.RecoveryPointID) {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	for _, item := range []struct {
		name   string
		target **time.Time
	}{{"from", &filter.From}, {"to", &filter.To}} {
		if raw := values.Get(item.name); raw != "" {
			value, parseErr := time.Parse(time.RFC3339Nano, raw)
			if parseErr != nil {
				respondBadRequest(c, "请求参数不合法")
				return
			}
			value = value.UTC()
			*item.target = &value
		}
	}
	if filter.From != nil && filter.To != nil && filter.From.After(*filter.To) {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	if raw := values.Get("limit"); raw != "" {
		value, parseErr := strconv.Atoi(raw)
		if parseErr != nil || value < 1 || value > 100 || strconv.Itoa(value) != raw {
			respondBadRequest(c, "请求参数不合法")
			return
		}
		filter.Limit = value
	}
	if len(filter.Query) > 128 || strings.TrimSpace(filter.Query) != filter.Query || len(filter.Cursor) > 2048 {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	result, err := service.ListGuidedJobs(c.Request.Context(), authority.actor.UserID, filter)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	respondOK(c, result)
}

func guidedActionContext(c *gin.Context, workTimeout, writeGrace time.Duration) (context.Context, context.CancelFunc, bool) {
	deadline := time.Now().Add(workTimeout)
	if err := http.NewResponseController(c.Writer).SetWriteDeadline(deadline.Add(writeGrace)); err != nil {
		if !errors.Is(err, http.ErrNotSupported) || c.Request.Context().Value(http.ServerContextKey) != nil {
			respondServiceUnavailable(c, "恢复服务暂不可用")
			return nil, nil, false
		}
	}
	ctx, cancel := context.WithDeadline(c.Request.Context(), deadline)
	return ctx, cancel, true
}

type guidedEmptyActionPayload struct{}

func guidedEmptyPost(c *gin.Context, template string) (guidedRecoveryAuthority, string, bool) {
	if !guidedRecoveryRequest(c, http.MethodPost, template, true) {
		return guidedRecoveryAuthority{}, "", false
	}
	authority, ok := guidedRecoveryCurrentAuthority(c)
	if !ok {
		return guidedRecoveryAuthority{}, "", false
	}
	id, ok := backupAssetOpaqueParam(c, "id")
	if !ok {
		respondBadRequest(c, "请求参数不合法")
		return guidedRecoveryAuthority{}, "", false
	}
	var body *guidedEmptyActionPayload
	if !guidedRecoveryDecode(c, &body, maxBackupRecoveryAuthorizationBodyBytes) {
		return guidedRecoveryAuthority{}, "", false
	}
	if body == nil {
		respondBadRequest(c, "请求参数不合法")
		return guidedRecoveryAuthority{}, "", false
	}
	return authority, id, true
}

// Recheck performs a read-only application readiness check.
// @Summary      重新检查引导恢复应用
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id path string true "job ID"
// @Param        body body guidedEmptyActionPayload true "empty object"
// @Success      200 {object} handlers.Response{data=backupruntime.GuidedRecoveryCheckView}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      409 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-jobs/{id}/recheck [post]
func (handler *GuidedRecoveryHandler) Recheck(c *gin.Context) {
	handler.recheck(c, recoveryPreflightWorkTimeout, recoveryPreflightWriteGrace)
}

func (handler *GuidedRecoveryHandler) recheck(c *gin.Context, workTimeout, writeGrace time.Duration) {
	if handler == nil || handler.service == nil {
		respondServiceUnavailable(c, "恢复服务暂不可用")
		return
	}
	authority, id, ok := guidedEmptyPost(c, "/api/v1/recovery-jobs/:id/recheck")
	if !ok {
		return
	}
	service, ok := handler.service.(guidedRecheckService)
	if !ok {
		respondServiceUnavailable(c, "恢复服务暂不可用")
		return
	}
	ctx, cancel, ok := guidedActionContext(c, workTimeout, writeGrace)
	if !ok {
		return
	}
	defer cancel()
	result, err := service.RecheckGuidedRecovery(ctx, authority.actor.UserID, id)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	respondOK(c, result)
}

// LaunchPreview observes launch capabilities for the current owner's plan.
// @Summary      预览引导恢复启动能力
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id path string true "plan ID"
// @Param        body body guidedEmptyActionPayload true "empty object"
// @Success      200 {object} handlers.Response{data=backupruntime.GuidedLaunchPreviewView}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      409 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-plans/{id}/launch-preview [post]
func (handler *GuidedRecoveryHandler) LaunchPreview(c *gin.Context) {
	handler.launchPreview(c, recoveryPreflightWorkTimeout, recoveryPreflightWriteGrace)
}

func (handler *GuidedRecoveryHandler) launchPreview(c *gin.Context, workTimeout, writeGrace time.Duration) {
	if handler == nil || handler.service == nil {
		respondServiceUnavailable(c, "恢复服务暂不可用")
		return
	}
	authority, id, ok := guidedEmptyPost(c, "/api/v1/recovery-plans/:id/launch-preview")
	if !ok {
		return
	}
	service, ok := handler.service.(guidedLaunchPreviewService)
	if !ok {
		respondServiceUnavailable(c, "恢复服务暂不可用")
		return
	}
	ctx, cancel, ok := guidedActionContext(c, workTimeout, writeGrace)
	if !ok {
		return
	}
	defer cancel()
	result, err := service.PreviewGuidedLaunch(ctx, authority.actor, authority.session, id)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	respondOK(c, result)
}
