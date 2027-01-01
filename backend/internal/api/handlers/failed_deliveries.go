package handlers

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Both aggregates and the drill-down use this relation. A missing parent is
// countable for the full-fleet roles only. Never infer ownership from a cursor.
func (h *AlertHandler) visibleDeliveries(c *gin.Context, from time.Time) (*gorm.DB, error) {
	nodeIDs, needFilter, err := ownershipNodeFilter(c, h.db)
	if err != nil {
		return nil, err
	}
	query := h.db.WithContext(c.Request.Context()).Table("alert_deliveries AS ad").
		Where("ad.created_at >= ?", from).
		Where("NOT EXISTS (SELECT 1 FROM alerts AS private_alert WHERE private_alert.id = ad.alert_id AND private_alert.error_code LIKE ?)", alerting.GuidedRecoveryNotificationPrefix+"%").
		Where("(ad.status = 'sent' OR NOT EXISTS (SELECT 1 FROM alerts AS retired_alert WHERE retired_alert.id = ad.alert_id AND retired_alert.delivery_reason = ?))", "feature_retired")
	if needFilter {
		visibleAlerts := h.db.Model(&model.Alert{}).Select("id").Where("node_id IN ?", nodeIDs)
		visibleAlerts = middleware.DrillAlertVisibility(visibleAlerts, "alerts", middleware.CurrentUserID(c))
		visibleAlerts = alertTaskVisibility(visibleAlerts, middleware.CurrentUserID(c))
		query = query.Where("ad.alert_id IN (?)", visibleAlerts)
	}
	// Start each consumer with a fresh statement, including the two aggregates.
	return query.Session(&gorm.Session{}), nil
}

type failedDelivery struct {
	ID              uint       `json:"id"`
	AlertID         *uint      `json:"alert_id"`
	IntegrationID   uint       `json:"integration_id"`
	IntegrationName string     `json:"integration_name"`
	CreatedAt       time.Time  `json:"created_at"`
	AttemptCount    int        `json:"attempt_count"`
	NextRetryAt     *time.Time `json:"next_retry_at"`
}

type failedDeliveryPage struct {
	WindowHours int              `json:"window_hours"`
	Items       []failedDelivery `json:"items"`
	NextCursor  *string          `json:"next_cursor"`
}

// The cursor fixes the time range, not delivery status or access. A retry
// can remove a row between pages. Re-read permissions and status on every GET.
type deliveryPosition struct {
	end time.Time
	at  time.Time
	id  int64
}

func deliveryPagePosition(raw string, hours int, integrationID int64, now time.Time) (deliveryPosition, bool) {
	if raw == "" {
		return deliveryPosition{end: now}, true
	}
	var pos deliveryPosition
	parts := strings.SplitN(raw, ",", 5)
	if len(parts) != 5 || parts[0] != strconv.Itoa(hours) || parts[1] != strconv.FormatInt(integrationID, 10) {
		return pos, false
	}
	end, e1 := strconv.ParseInt(parts[2], 10, 64)
	at, e2 := strconv.ParseInt(parts[3], 10, 64)
	id, e3 := strconv.ParseInt(parts[4], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || id <= 0 {
		return pos, false
	}
	pos = deliveryPosition{end: time.Unix(0, end).UTC(), at: time.Unix(0, at).UTC(), id: id}
	return pos, !pos.end.After(now) && !pos.end.Before(now.Add(-time.Hour)) &&
		!pos.at.After(pos.end) && !pos.at.Before(pos.end.Add(-time.Duration(hours)*time.Hour))
}

// FailedDeliveries godoc
// @Summary      分页查看当前投递失败的记录
// @Description  按投递创建时间和编号倒序，与投递统计使用相同可见范围。每页最多 20 条。下一页沿用首次读取的时间窗，游标一小时内有效。原告警缺失时 alert_id 为空。仅返回定位字段，不返回渠道端点和原始错误。
// @Tags         alerts
// @Security     Bearer
// @Produce      json
// @Param        hours           query int    false "统计窗口小时数，默认 24，最大 720"
// @Param        integration_id  query int    false "仅查看指定渠道"
// @Param        cursor          query string false "上一页返回的 next_cursor，须使用相同窗口和渠道"
// @Success      200 {object} handlers.Response{data=failedDeliveryPage}
// @Failure      400,401,403,500 {object} handlers.Response
// @Router       /alerts/failed-deliveries [get]
func (h *AlertHandler) FailedDeliveries(c *gin.Context) {
	const pageSize = 20
	hours := parseDeliveryStatsHours(c.Query("hours"))
	var integrationID int64
	if raw, present := c.GetQuery("integration_id"); present {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			respondBadRequest(c, "无效的通知渠道编号")
			return
		}
		integrationID = id
	}
	pos, ok := deliveryPagePosition(c.Query("cursor"), hours, integrationID, time.Now().UTC())
	if !ok {
		respondBadRequest(c, "分页位置无效或已过期，请刷新后重试")
		return
	}
	visible, err := h.visibleDeliveries(c, pos.end.Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		respondInternalError(c, err)
		return
	}
	query := visible.Where("ad.status = ? AND ad.created_at <= ?", model.AlertDeliveryStatusFailed, pos.end)
	if integrationID != 0 {
		query = query.Where("ad.integration_id = ?", integrationID)
	}
	if pos.id != 0 {
		query = query.Where("(ad.created_at < ? OR (ad.created_at = ? AND ad.id < ?))", pos.at, pos.at, pos.id)
	}
	page := failedDeliveryPage{WindowHours: hours, Items: make([]failedDelivery, 0, pageSize+1)}
	// The migrated PostgreSQL column is a UTC wall clock (TIMESTAMP), while
	// next_retry_at is TIMESTAMPTZ. Make the former an instant before pgx
	// applies the configured scan zone. Keep the indexed sort key unchanged.
	createdAt := "ad.created_at"
	if h.db.Name() == "postgres" {
		createdAt = "ad.created_at AT TIME ZONE 'UTC' AS created_at"
	}
	err = query.Select(`ad.id, a.id AS alert_id, ad.integration_id, COALESCE(i.name, '') AS integration_name,
		ad.attempt_count, ad.next_retry_at, ` + createdAt).
		Joins("LEFT JOIN alerts AS a ON a.id = ad.alert_id").
		Joins("LEFT JOIN integrations AS i ON i.id = ad.integration_id").
		Order("ad.created_at DESC, ad.id DESC").Limit(pageSize + 1).Scan(&page.Items).Error
	if err != nil {
		respondInternalError(c, err)
		return
	}
	if len(page.Items) > pageSize {
		page.Items = page.Items[:pageSize]
		last := page.Items[pageSize-1]
		cursor := fmt.Sprintf("%d,%d,%d,%d,%d", hours, integrationID, pos.end.UnixNano(), last.CreatedAt.UnixNano(), last.ID)
		page.NextCursor = &cursor
	}
	respondOK(c, page)
}
