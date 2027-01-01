package handlers

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type AlertHandler struct {
	db              *gorm.DB
	alertDispatcher *alerting.Dispatcher
}

type retryDeliveryRequest struct {
	IntegrationID uint `json:"integration_id" binding:"required"`
}

type retryDeliveryResponse struct {
	OK       bool                `json:"ok"`
	Message  string              `json:"message"`
	Delivery model.AlertDelivery `json:"delivery"`
}

type retryFailedDeliveriesResponse struct {
	OK            bool                  `json:"ok"`
	Message       string                `json:"message"`
	TotalFailed   int                   `json:"total_failed"`
	SuccessCount  int                   `json:"success_count"`
	FailedCount   int                   `json:"failed_count"`
	NewDeliveries []model.AlertDelivery `json:"new_deliveries"`
}

type bulkResolveAlertsRequest struct {
	AlertIDs []uint `json:"alert_ids"`
	NodeID   *uint  `json:"node_id"`
}

type bulkResolveAlertsResponse struct {
	ResolvedCount int64 `json:"resolved_count"`
	SkippedCount  int64 `json:"skipped_count"`
}

type deliveryStatsByIntegration struct {
	IntegrationID uint   `json:"integration_id"`
	Name          string `json:"name"`
	Type          string `json:"type"`
	Sent          int64  `json:"sent"`
	Failed        int64  `json:"failed"`
}

type deliveryStatsResponse struct {
	WindowHours   int                          `json:"window_hours"`
	TotalSent     int64                        `json:"total_sent"`
	TotalFailed   int64                        `json:"total_failed"`
	SuccessRate   float64                      `json:"success_rate"`
	ByIntegration []deliveryStatsByIntegration `json:"by_integration"`
}

func NewAlertHandler(db *gorm.DB) *AlertHandler {
	return &AlertHandler{db: db}
}

func (h *AlertHandler) WithAlertDispatcher(alertDispatcher *alerting.Dispatcher) *AlertHandler {
	h.alertDispatcher = alertDispatcher
	return h
}

func (h *AlertHandler) getAlertDispatcher() *alerting.Dispatcher {
	if h.alertDispatcher != nil {
		return h.alertDispatcher
	}
	return alerting.NewDispatcher(h.db, nil, nil)
}

// alertTaskVisibility applies the current and historical task source boundaries
// in addition to the alert's node and the independent drill visibility rules.
func alertTaskVisibility(query *gorm.DB, userID uint) *gorm.DB {
	query = query.Where(`(alerts.task_id IS NULL OR EXISTS (
		SELECT 1 FROM tasks AS alert_current_task
		WHERE alert_current_task.id = alerts.task_id
		AND alert_current_task.node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?)
	))`, userID)
	condition, args := model.TaskSourceOwnership("alerts.task_id", "alerts.task_run_id", userID)
	return query.Where(condition, args...).Where(`NOT EXISTS (SELECT 1 FROM alert_source_nodes AS retained_source
		WHERE retained_source.alert_id = alerts.id AND NOT EXISTS (
		SELECT 1 FROM node_owners AS retained_owner WHERE retained_owner.node_id = retained_source.node_id AND retained_owner.user_id = ?))`, userID)
}

// Repeat the ownership predicate on the mutation itself. An operator may
// lose a source between the initial lookup and the update.
func scopedAlertAction(c *gin.Context, db *gorm.DB) *gorm.DB {
	query := db.Model(&model.Alert{})
	if middleware.CurrentRole(c) != "operator" {
		return query
	}
	userID := middleware.CurrentUserID(c)
	query = query.Where("alerts.node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?)", userID)
	return alertTaskVisibility(middleware.DrillAlertVisibility(query, "alerts", userID), userID)
}

func authorizeAlertOwnership(c *gin.Context, db *gorm.DB, alert model.Alert) (bool, error) {
	allowed, err := authorizeNodeOwnership(c, db, alert.NodeID)
	if err != nil || !allowed || middleware.CurrentRole(c) != "operator" {
		return allowed, err
	}
	var count int64
	query := db.Model(&model.Alert{}).Where("alerts.id = ?", alert.ID)
	query = middleware.DrillAlertVisibility(query, "alerts", middleware.CurrentUserID(c))
	err = alertTaskVisibility(query, middleware.CurrentUserID(c)).Count(&count).Error
	return count > 0, err
}

// List godoc
// @Summary      列出告警
// @Description  返回告警列表（分页），支持按状态、节点、任务、严重级别、关键字过滤
// @Tags         alerts
// @Security     Bearer
// @Produce      json
// @Param        page       query     int     false  "页码（默认 1）"
// @Param        page_size  query     int     false  "每页条数（默认 20，最大 200）"
// @Param        status     query     string  false  "告警状态（open/acked/resolved/unresolved）"
// @Param        node_id    query     int     false  "节点 ID 过滤"
// @Param        task_id    query     int     false  "任务 ID 过滤"
// @Param        severity   query     string  false  "严重级别（critical/warning）"
// @Param        keyword    query     string  false  "关键字模糊搜索"
// @Success      200  {object}  handlers.PaginatedResponse{data=[]model.Alert}
// @Failure      401  {object}  handlers.Response
// @Router       /alerts [get]
func (h *AlertHandler) List(c *gin.Context) {
	query := h.db.Model(&model.Alert{}).Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%")

	if nodeIDs, needFilter, err := ownershipNodeFilter(c, h.db); err != nil {
		respondInternalError(c, err)
		return
	} else if needFilter {
		query = query.Where("node_id IN ?", nodeIDs)
		query = middleware.DrillAlertVisibility(query, "alerts", middleware.CurrentUserID(c))
		query = alertTaskVisibility(query, middleware.CurrentUserID(c))
	}

	status := strings.TrimSpace(c.Query("status"))
	if status != "" {
		if status == "unresolved" {
			query = query.Where("status != ?", "resolved")
		} else {
			query = query.Where("status = ?", status)
		}
	}
	if rawNodeID := strings.TrimSpace(c.Query("node_id")); rawNodeID != "" {
		nodeID, err := strconv.ParseUint(rawNodeID, 10, 64)
		if err == nil {
			query = query.Where("node_id = ?", uint(nodeID))
		}
	}
	if rawTaskID := strings.TrimSpace(c.Query("task_id")); rawTaskID != "" {
		taskID, err := strconv.ParseUint(rawTaskID, 10, 64)
		if err == nil {
			query = query.Where("task_id = ?", uint(taskID))
		}
	}
	if severity := strings.TrimSpace(c.Query("severity")); severity != "" {
		query = query.Where("severity = ?", severity)
	}
	if keyword := strings.TrimSpace(c.Query("keyword")); keyword != "" {
		like := "%" + strings.ToLower(keyword) + "%"
		query = query.Where("LOWER(node_name) LIKE ? OR LOWER(policy_name) LIKE ? OR LOWER(error_code) LIKE ? OR LOWER(message) LIKE ?", like, like, like, like)
	}

	pg := parsePagination(c, 200, "triggered_at", map[string]bool{
		"triggered_at": true, "severity": true, "status": true, "node_name": true,
	})

	var total int64
	if err := query.Count(&total).Error; err != nil {
		respondInternalError(c, err)
		return
	}

	var alerts []model.Alert
	if err := applyPagination(query, pg).Order("id desc").Find(&alerts).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	respondPaginated(c, alerts, total, pg.Page, pg.PageSize)
}

// AlertGroupInfo is the response shape for GET /alerts/:id/group-info.
// SiblingNodeIDs is intentionally empty for now: progressive in-memory
// grouping only tracks counts by key, not individual alert identity.
type AlertGroupInfo struct {
	Count          int    `json:"count"`
	SiblingNodeIDs []uint `json:"sibling_node_ids,omitempty"`
}

// Get godoc
// @Summary      获取告警详情
// @Description  返回单个告警的详细信息
// @Tags         alerts
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "告警 ID"
// @Success      200  {object}  handlers.Response{data=model.Alert}
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /alerts/{id} [get]
func (h *AlertHandler) Get(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var a model.Alert
	if err := h.db.Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%").First(&a, id).Error; err != nil {
		respondNotFound(c, "告警不存在")
		return
	}
	if allowed, err := authorizeAlertOwnership(c, h.db, a); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权访问该告警")
		return
	}
	respondOK(c, a)
}

// GroupInfo godoc
// @Summary      获取告警分组计数
// @Description  返回告警在内存分组窗口内的累计计数
// @Tags         alerts
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "告警 ID"
// @Success      200  {object}  handlers.Response{data=AlertGroupInfo}
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /alerts/{id}/group-info [get]
func (h *AlertHandler) GroupInfo(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var a model.Alert
	if err := h.db.Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%").First(&a, id).Error; err != nil {
		respondNotFound(c, "告警不存在")
		return
	}
	if allowed, err := authorizeAlertOwnership(c, h.db, a); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权访问该告警")
		return
	}

	var node model.Node
	if res := h.db.First(&node, a.NodeID); res.Error != nil {
		logger.Module("api").Warn().
			Uint("alert_id", a.ID).
			Uint("node_id", a.NodeID).
			Err(res.Error).
			Msg("group-info: 节点加载失败，count 将为 0")
	}
	tags := strings.Split(node.Tags, ",")
	cleanTags := make([]string, 0, len(tags))
	for _, t := range tags {
		if v := strings.TrimSpace(t); v != "" {
			cleanTags = append(cleanTags, v)
		}
	}
	key := alerting.GroupKey(a.ErrorCode, a.NodeID, cleanTags)

	respondOK(c, AlertGroupInfo{
		Count:          alerting.GetSharedGrouping().Count(key),
		SiblingNodeIDs: nil,
	})
}

// Ack godoc
// @Summary      确认告警
// @Description  将告警状态标记为已确认（acked）
// @Tags         alerts
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "告警 ID"
// @Success      200  {object}  handlers.Response{data=model.Alert}
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /alerts/{id}/ack [post]
func (h *AlertHandler) Ack(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var alert model.Alert
	if err := h.db.Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%").First(&alert, id).Error; err != nil {
		respondNotFound(c, "告警不存在")
		return
	}
	if allowed, err := authorizeAlertOwnership(c, h.db, alert); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权操作该告警")
		return
	}
	if alert.Status == "resolved" {
		respondOK(c, alert)
		return
	}
	updates := map[string]interface{}{
		"status":     "acked",
		"updated_at": time.Now(),
	}
	if err := scopedAlertAction(c, h.db).Where("id = ? AND status != ?", id, "resolved").Updates(updates).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	if err := scopedAlertAction(c, h.db).Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%").First(&alert, id).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		respondForbidden(c, "无权操作该告警")
		return
	} else if err != nil {
		respondInternalError(c, err)
		return
	}
	respondOK(c, alert)
}

// Resolve godoc
// @Summary      解决告警
// @Description  将告警状态标记为已解决（resolved）
// @Tags         alerts
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "告警 ID"
// @Success      200  {object}  handlers.Response{data=model.Alert}
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /alerts/{id}/resolve [post]
func (h *AlertHandler) Resolve(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var alert model.Alert
	if err := h.db.Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%").First(&alert, id).Error; err != nil {
		respondNotFound(c, "告警不存在")
		return
	}
	if allowed, err := authorizeAlertOwnership(c, h.db, alert); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权操作该告警")
		return
	}
	updates := map[string]interface{}{
		"status":     "resolved",
		"retryable":  false,
		"updated_at": time.Now(),
	}
	if err := scopedAlertAction(c, h.db).Where("id = ?", id).Updates(updates).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	if err := scopedAlertAction(c, h.db).Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%").First(&alert, id).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		respondForbidden(c, "无权操作该告警")
		return
	} else if err != nil {
		respondInternalError(c, err)
		return
	}
	respondOK(c, alert)
}

// BulkResolve godoc
// @Summary      批量解决告警
// @Description  按告警 ID 或节点 ID 批量将未解决告警标记为已解决
// @Tags         alerts
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        body  body      bulkResolveAlertsRequest  true  "批量解决请求"
// @Success      200   {object}  handlers.Response{data=bulkResolveAlertsResponse}
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      403   {object}  handlers.Response
// @Router       /alerts/bulk-resolve [post]
func (h *AlertHandler) BulkResolve(c *gin.Context) {
	var req bulkResolveAlertsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数格式错误")
		return
	}

	if len(req.AlertIDs) == 0 && req.NodeID == nil {
		respondBadRequest(c, "请选择要处理的告警或节点")
		return
	}
	if len(req.AlertIDs) > 0 && req.NodeID != nil {
		respondBadRequest(c, "告警列表和节点不能同时指定")
		return
	}

	var response bulkResolveAlertsResponse
	if err := h.db.Transaction(func(tx *gorm.DB) error {
		query := scopedAlertAction(c, tx).Where("status != ? AND COALESCE(error_code, '') NOT LIKE ?", "resolved", alerting.GuidedRecoveryNotificationPrefix+"%")
		var totalTarget int64
		if req.NodeID != nil {
			if *req.NodeID == 0 {
				return bulkResolveBadRequestError{message: "节点 ID 无效"}
			}
			if allowed, err := authorizeNodeOwnership(c, tx, *req.NodeID); err != nil {
				return err
			} else if !allowed {
				return bulkResolveForbiddenError{message: "无权操作该节点告警"}
			}
			query = query.Where("node_id = ?", *req.NodeID)
			countQuery := scopedAlertAction(c, tx).Where("node_id = ? AND status != ? AND COALESCE(error_code, '') NOT LIKE ?", *req.NodeID, "resolved", alerting.GuidedRecoveryNotificationPrefix+"%")
			if err := countQuery.Count(&totalTarget).Error; err != nil {
				return err
			}
		} else {
			ids := uniqueUintIDs(req.AlertIDs)
			if len(ids) == 0 {
				return bulkResolveBadRequestError{message: "告警 ID 无效"}
			}
			var alerts []model.Alert
			if err := tx.Select("id", "node_id", "status", "task_id", "task_run_id", "error_code").Where("id IN ? AND COALESCE(error_code, '') NOT LIKE ?", ids, alerting.GuidedRecoveryNotificationPrefix+"%").Find(&alerts).Error; err != nil {
				return err
			}
			if len(alerts) != len(ids) {
				return bulkResolveNotFoundError{message: "部分告警不存在"}
			}
			nodeIDs := make([]uint, 0, len(alerts))
			for _, alert := range alerts {
				nodeIDs = append(nodeIDs, alert.NodeID)
			}
			allowedNodes, err := authorizeNodeOwnershipSet(c, tx, nodeIDs)
			if err != nil {
				return err
			}
			for _, alert := range alerts {
				if _, ok := allowedNodes[alert.NodeID]; !ok {
					return bulkResolveForbiddenError{message: "无权操作部分告警"}
				}
				allowed, err := authorizeAlertOwnership(c, tx, alert)
				if err != nil {
					return err
				}
				if !allowed {
					return bulkResolveForbiddenError{message: "无权操作部分告警"}
				}
			}
			totalTarget = int64(len(alerts))
			query = query.Where("id IN ?", ids)
		}

		result := query.Updates(map[string]interface{}{
			"status":     "resolved",
			"retryable":  false,
			"updated_at": time.Now(),
		})
		if result.Error != nil {
			return result.Error
		}

		response = bulkResolveAlertsResponse{
			ResolvedCount: result.RowsAffected,
			SkippedCount:  totalTarget - result.RowsAffected,
		}
		return nil
	}); err != nil {
		var badRequest bulkResolveBadRequestError
		var forbidden bulkResolveForbiddenError
		var notFound bulkResolveNotFoundError
		switch {
		case errors.As(err, &badRequest):
			respondBadRequest(c, badRequest.message)
		case errors.As(err, &forbidden):
			respondForbidden(c, forbidden.message)
		case errors.As(err, &notFound):
			respondNotFound(c, notFound.message)
		default:
			respondInternalError(c, err)
		}
		return
	}

	respondOK(c, response)
}

type bulkResolveBadRequestError struct {
	message string
}

func (e bulkResolveBadRequestError) Error() string {
	return e.message
}

type bulkResolveForbiddenError struct {
	message string
}

func (e bulkResolveForbiddenError) Error() string {
	return e.message
}

type bulkResolveNotFoundError struct {
	message string
}

func (e bulkResolveNotFoundError) Error() string {
	return e.message
}

func uniqueUintIDs(ids []uint) []uint {
	seen := make(map[uint]struct{}, len(ids))
	result := make([]uint, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
	}
	return result
}

// Deliveries godoc
// @Summary      获取告警投递记录
// @Description  返回指定告警的所有通知投递记录
// @Tags         alerts
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "告警 ID"
// @Success      200  {object}  handlers.Response{data=[]model.AlertDelivery}
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /alerts/{id}/deliveries [get]
func (h *AlertHandler) Deliveries(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}

	var alert model.Alert
	if err := h.db.Select("id", "node_id", "task_id", "task_run_id", "error_code").Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%").First(&alert, id).Error; err != nil {
		respondNotFound(c, "告警不存在")
		return
	}
	if allowed, err := authorizeAlertOwnership(c, h.db, alert); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权访问该告警投递记录")
		return
	}

	var deliveries []model.AlertDelivery
	if err := h.db.Where("alert_id = ?", id).Order("id desc").Find(&deliveries).Error; err != nil {
		respondInternalError(c, err)
		return
	}

	respondOK(c, deliveries)
}

// RetryDelivery godoc
// @Summary      重发告警通知
// @Description  向指定通知通道重新发送告警；优先重试该告警和通道最新的既有投递意图（包括升级事件投递），仅无历史投递意图时创建 direct 投递
// @Tags         alerts
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id    path      int                   true  "告警 ID"
// @Param        body  body      retryDeliveryRequest  true  "重发请求（integration_id）"
// @Success      200   {object}  handlers.Response{data=retryDeliveryResponse}
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      403   {object}  handlers.Response
// @Failure      404   {object}  handlers.Response
// @Router       /alerts/{id}/retry-delivery [post]
func (h *AlertHandler) RetryDelivery(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}

	var req retryDeliveryRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.IntegrationID == 0 {
		respondBadRequest(c, "请求参数不合法")
		return
	}

	var alert model.Alert
	if err := h.db.Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%").First(&alert, id).Error; err != nil {
		respondNotFound(c, "告警不存在")
		return
	}
	if allowed, err := authorizeAlertOwnership(c, h.db, alert); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权操作该告警")
		return
	}

	// Keep the existing API contract for a deleted integration while routing
	// all actual work through the durable shared claim/CAS state machine.
	var integration model.Integration
	if err := h.db.First(&integration, req.IntegrationID).Error; err != nil {
		respondNotFound(c, "通知通道不存在")
		return
	}

	delivery, err := h.getAlertDispatcher().RetryDelivery(c.Request.Context(), alert.ID, integration.ID)
	if err != nil && errors.Is(err, gorm.ErrRecordNotFound) {
		respondNotFound(c, "告警、通知通道或投递意图不存在")
		return
	}
	if err != nil && delivery.ID == 0 {
		respondInternalError(c, err)
		return
	}
	if delivery.Status != model.AlertDeliveryStatusSent {
		message := "重发失败"
		if delivery.LastError != "" {
			message += ": " + delivery.LastError
		}
		respondOK(c, retryDeliveryResponse{OK: false, Message: message, Delivery: delivery})
		return
	}
	respondOK(c, retryDeliveryResponse{
		OK:       true,
		Message:  "重发成功",
		Delivery: delivery,
	})
}

// RetryFailedDeliveries godoc
// @Summary      批量重发失败的告警通知
// @Description  按每个逻辑投递意图批量重试；不同升级事件投递保持独立，同一通道的空键历史重复通过 canonical direct 投递合并
// @Tags         alerts
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "告警 ID"
// @Success      200  {object}  handlers.Response{data=retryFailedDeliveriesResponse}
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /alerts/{id}/retry-failed-deliveries [post]
func (h *AlertHandler) RetryFailedDeliveries(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}

	var alert model.Alert
	if err := h.db.Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%").First(&alert, id).Error; err != nil {
		respondNotFound(c, "告警不存在")
		return
	}
	if allowed, err := authorizeAlertOwnership(c, h.db, alert); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权操作该告警")
		return
	}

	var failedRecords []model.AlertDelivery
	if err := h.db.Where("alert_id = ? AND status = ?", alert.ID, "failed").Order("id desc").Find(&failedRecords).Error; err != nil {
		respondInternalError(c, err)
		return
	}

	if len(failedRecords) == 0 {
		respondOK(c, retryFailedDeliveriesResponse{
			OK:            true,
			Message:       "当前告警没有失败投递记录",
			TotalFailed:   0,
			SuccessCount:  0,
			FailedCount:   0,
			NewDeliveries: []model.AlertDelivery{},
		})
		return
	}

	dispatcher := h.getAlertDispatcher()
	candidates, err := dispatcher.CanonicalizeRetryCandidates(c.Request.Context(), alert.ID, failedRecords)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			respondNotFound(c, "告警或通知通道不存在")
		} else {
			respondInternalError(c, err)
		}
		return
	}
	newDeliveries := make([]model.AlertDelivery, 0, len(candidates))
	successCount := 0
	failedCount := 0

	for _, candidate := range candidates {
		newRecord, err := dispatcher.RetryDeliveryByID(c.Request.Context(), candidate.ID)
		if err != nil && newRecord.ID == 0 {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				respondNotFound(c, "告警或通知通道不存在")
			} else {
				respondInternalError(c, err)
			}
			return
		}
		if newRecord.Status == model.AlertDeliveryStatusSent {
			successCount++
		} else {
			failedCount++
		}
		newDeliveries = append(newDeliveries, newRecord)
	}
	message := fmt.Sprintf("批量重发完成：成功 %d，失败 %d", successCount, failedCount)
	respondOK(c, retryFailedDeliveriesResponse{
		OK:            failedCount == 0,
		Message:       message,
		TotalFailed:   len(candidates),
		SuccessCount:  successCount,
		FailedCount:   failedCount,
		NewDeliveries: newDeliveries,
	})
}

// DeliveryStats godoc
// @Summary      获取投递统计
// @Description  返回指定时间窗口内的通知投递统计数据
// @Tags         alerts
// @Security     Bearer
// @Produce      json
// @Param        hours  query     int  false  "统计时间窗口（小时，默认 24，最大 720）"
// @Success      200  {object}  handlers.Response{data=deliveryStatsResponse}
// @Failure      401  {object}  handlers.Response
// @Router       /alerts/delivery-stats [get]
func (h *AlertHandler) DeliveryStats(c *gin.Context) {
	hours := parseDeliveryStatsHours(c.Query("hours"))
	visible, err := h.visibleDeliveries(c, time.Now().UTC().Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		respondInternalError(c, err)
		return
	}
	var totals struct {
		Sent   int64 `gorm:"column:sent"`
		Failed int64 `gorm:"column:failed"`
	}
	if err := visible.
		Select("COALESCE(SUM(CASE WHEN ad.status = 'sent' THEN 1 ELSE 0 END), 0) AS sent, COALESCE(SUM(CASE WHEN ad.status = 'failed' THEN 1 ELSE 0 END), 0) AS failed").
		Scan(&totals).Error; err != nil {
		respondInternalError(c, err)
		return
	}

	byIntQuery := visible.
		Select("ad.integration_id AS integration_id, COALESCE(i.name, '') AS name, COALESCE(i.type, '') AS type, COALESCE(SUM(CASE WHEN ad.status = 'sent' THEN 1 ELSE 0 END), 0) AS sent, COALESCE(SUM(CASE WHEN ad.status = 'failed' THEN 1 ELSE 0 END), 0) AS failed").
		Joins("LEFT JOIN integrations AS i ON i.id = ad.integration_id")

	byIntegration := []deliveryStatsByIntegration{}
	if err := byIntQuery.
		Group("ad.integration_id, i.name, i.type").
		Order("failed DESC, sent DESC, ad.integration_id ASC").
		Scan(&byIntegration).Error; err != nil {
		respondInternalError(c, err)
		return
	}

	for index := range byIntegration {
		if strings.TrimSpace(byIntegration[index].Name) == "" {
			byIntegration[index].Name = fmt.Sprintf("integration-%d", byIntegration[index].IntegrationID)
		}
	}

	total := totals.Sent + totals.Failed
	successRate := 0.0
	if total > 0 {
		successRate = math.Round((float64(totals.Sent)/float64(total))*1000) / 10
	}

	respondOK(c, deliveryStatsResponse{
		WindowHours:   hours,
		TotalSent:     totals.Sent,
		TotalFailed:   totals.Failed,
		SuccessRate:   successRate,
		ByIntegration: byIntegration,
	})
}

// UnreadCount godoc
// @Summary      获取未读告警数量
// @Description  返回当前未读（open 状态）告警的数量统计，按严重级别分组
// @Tags         alerts
// @Security     Bearer
// @Produce      json
// @Success      200  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Router       /alerts/unread-count [get]
func (h *AlertHandler) UnreadCount(c *gin.Context) {
	query := h.db.Model(&model.Alert{}).Where("status = ? AND COALESCE(error_code, '') NOT LIKE ?", "open", alerting.GuidedRecoveryNotificationPrefix+"%")

	if nodeIDs, needFilter, err := ownershipNodeFilter(c, h.db); err != nil {
		respondInternalError(c, err)
		return
	} else if needFilter {
		query = query.Where("node_id IN ?", nodeIDs)
		query = middleware.DrillAlertVisibility(query, "alerts", middleware.CurrentUserID(c))
		query = alertTaskVisibility(query, middleware.CurrentUserID(c))
	}

	var counts struct {
		Total    int64 `gorm:"column:total"`
		Critical int64 `gorm:"column:critical"`
		Warning  int64 `gorm:"column:warning"`
	}
	if err := query.
		Select("COUNT(*) as total, COALESCE(SUM(CASE WHEN severity='critical' THEN 1 ELSE 0 END), 0) as critical, COALESCE(SUM(CASE WHEN severity='warning' THEN 1 ELSE 0 END), 0) as warning").
		Scan(&counts).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	respondOK(c, gin.H{
		"total":    counts.Total,
		"critical": counts.Critical,
		"warning":  counts.Warning,
	})
}

// EscalationEvents returns the escalation timeline for one alert, ordered by level.
func (h *AlertHandler) EscalationEvents(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var a model.Alert
	if err := h.db.WithContext(c.Request.Context()).Where("COALESCE(error_code, '') NOT LIKE ?", alerting.GuidedRecoveryNotificationPrefix+"%").First(&a, id).Error; err != nil {
		respondNotFound(c, "告警不存在")
		return
	}
	if allowed, err := authorizeAlertOwnership(c, h.db, a); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权访问该告警")
		return
	}
	var evs []model.AlertEscalationEvent
	if err := h.db.WithContext(c.Request.Context()).
		Where("alert_id = ?", id).
		Order("level_index ASC").
		Find(&evs).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	respondOK(c, evs)
}

func parseDeliveryStatsHours(raw string) int {
	value := 24
	if strings.TrimSpace(raw) == "" {
		return value
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return value
	}
	if parsed <= 0 {
		return value
	}
	if parsed > 24*30 {
		return 24 * 30
	}
	return parsed
}
