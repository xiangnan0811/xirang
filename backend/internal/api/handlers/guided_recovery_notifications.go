package handlers

import (
	"encoding/json"
	"net/http"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type guidedRecoveryNotificationRow struct {
	JobID                string
	PlanID               string
	State                string
	FailureCategory      string
	Phase                string
	FailureCode          string
	PublishedAt          *time.Time
	LaunchManifestDigest string
	IntentDigest         string
	PublicationDigest    string
	ExecutionReceipts    string
}

type guidedRecoveryNotificationItem struct {
	JobID     string    `json:"job_id"`
	PlanID    string    `json:"plan_id"`
	Outcome   string    `json:"outcome"`
	CreatedAt time.Time `json:"created_at"`
}

type guidedRecoveryNotificationsResponse struct {
	SchemaVersion int                              `json:"schema_version"`
	UnreadCount   int                              `json:"unread_count"`
	Items         []guidedRecoveryNotificationItem `json:"items"`
}

type guidedRecoveryNotificationReadResponse struct {
	SchemaVersion int `json:"schema_version"`
}

func guidedNotificationOutcome(row guidedRecoveryNotificationRow) string {
	plaintext, decryptErr := secure.DecryptIfNeeded(row.ExecutionReceipts)
	if decryptErr == nil {
		delivery := model.BackupAssetRecoveryDelivery{JobID: row.JobID, Phase: row.Phase, FailureCode: row.FailureCode, PublishedAt: row.PublishedAt, PublicationEvidenceDigest: row.PublicationDigest, IntentDigest: row.IntentDigest, LaunchManifestDigest: row.LaunchManifestDigest, EncryptedExecutionReceipts: plaintext}
		if readiness := recovery.ProjectGuidedReadiness(recovery.JobState(row.State), row.FailureCategory, delivery); readiness != nil {
			switch readiness.Status {
			case "ready":
				return "success"
			case "not_ready":
				return "partial"
			case "unknown":
				return "unknown"
			}
		}
	}
	if row.State == "succeeded" {
		if row.LaunchManifestDigest == "" {
			return "files_success"
		}
		return "success"
	}
	unknown := row.Phase == "unknown"
	if row.Phase != "failed" && row.Phase != "unknown" {
		if decryptErr != nil {
			unknown = true
		} else {
			dispatched, known := recovery.GuidedReceiptDispatchUnknown(model.BackupAssetRecoveryDelivery{IntentDigest: row.IntentDigest, EncryptedExecutionReceipts: plaintext})
			switch row.Phase {
			case "awaiting_files":
				unknown = dispatched || (row.State == "canceled" && !known)
			case "published":
				unknown = dispatched
			default:
				unknown = true
			}
		}
	}
	if unknown {
		return "unknown"
	}
	if row.State == "canceled" {
		return "canceled"
	}
	if row.PublishedAt != nil {
		return "partial"
	}
	return "failed"
}

func guidedOwnedNotificationJobs(h *AlertHandler, c *gin.Context) *gorm.DB {
	return h.db.WithContext(c.Request.Context()).Table("backup_asset_recovery_jobs AS j").
		Joins("JOIN backup_asset_recovery_deliveries AS d ON d.job_id = j.id").
		Joins("JOIN backup_asset_recovery_plans AS p ON p.id = j.plan_id AND p.requester_id = d.requester_id").
		Where("p.endpoint = ? AND p.requester_id = ? AND j.state IN ?", recovery.GuidedPlanEndpoint, middleware.CurrentUserID(c), []string{"succeeded", "failed", "needs_attention", "canceled"})
}

// GuidedRecoveryNotifications lists only the requester's unread recovery outcomes.
// @Summary      查询本人未读恢复通知
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Produce      json
// @Success      200 {object} handlers.Response{data=guidedRecoveryNotificationsResponse}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      500 {object} handlers.Response
// @Router       /recovery-jobs/notifications [get]
func (h *AlertHandler) GuidedRecoveryNotifications(c *gin.Context) {
	if !guidedRecoveryRequest(c, http.MethodGet, "/api/v1/recovery-jobs/notifications", false) {
		return
	}
	if middleware.CurrentUserID(c) == 0 {
		respondForbidden(c, "权限不足")
		return
	}
	var receipts []struct {
		ErrorCode string
		CreatedAt time.Time
	}
	if err := h.db.WithContext(c.Request.Context()).Model(&model.Alert{}).
		Select("error_code", "created_at").
		Where("node_id = ? AND error_code LIKE ? AND tags = ?", 0, alerting.GuidedRecoveryNotificationPrefix+"%", "[]").
		Order("created_at DESC, id DESC").Scan(&receipts).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	items := make([]guidedRecoveryNotificationItem, 0)
	if len(receipts) == 0 {
		c.Header("Cache-Control", "private, no-store")
		respondOK(c, guidedRecoveryNotificationsResponse{SchemaVersion: 1, Items: items})
		return
	}
	unread := make(map[string]struct{}, len(receipts))
	for _, receipt := range receipts {
		unread[receipt.ErrorCode] = struct{}{}
	}
	var owned []struct{ JobID string }
	if err := guidedOwnedNotificationJobs(h, c).Select("j.id AS job_id").Scan(&owned).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	jobIDs := make([]string, 0)
	for _, row := range owned {
		if _, ok := unread[alerting.GuidedRecoveryNotificationCode(row.JobID)]; ok {
			jobIDs = append(jobIDs, row.JobID)
		}
	}
	byCode := make(map[string]guidedRecoveryNotificationRow, len(jobIDs))
	for start := 0; start < len(jobIDs); start += 400 {
		end := min(start+400, len(jobIDs))
		var rows []guidedRecoveryNotificationRow
		err := guidedOwnedNotificationJobs(h, c).
			Select(`j.id AS job_id, j.plan_id, j.state, j.failure_category, d.phase, d.failure_code, d.published_at, d.launch_manifest_digest, d.intent_digest, d.publication_evidence_digest AS publication_digest,
				d.encrypted_execution_receipts AS execution_receipts`).
			Where("j.id IN ?", jobIDs[start:end]).Scan(&rows).Error
		if err != nil {
			respondInternalError(c, err)
			return
		}
		for _, row := range rows {
			byCode[alerting.GuidedRecoveryNotificationCode(row.JobID)] = row
		}
	}
	for _, receipt := range receipts {
		if row, ok := byCode[receipt.ErrorCode]; ok {
			items = append(items, guidedRecoveryNotificationItem{JobID: row.JobID, PlanID: row.PlanID, Outcome: guidedNotificationOutcome(row), CreatedAt: receipt.CreatedAt.UTC()})
		}
	}
	c.Header("Cache-Control", "private, no-store")
	respondOK(c, guidedRecoveryNotificationsResponse{SchemaVersion: 1, UnreadCount: len(items), Items: items})
}

// ReadGuidedRecoveryNotification marks one owned recovery notice as read.
// @Summary      标记本人恢复通知已读
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id path string true "job ID"
// @Param        body body object true "空对象"
// @Success      200 {object} handlers.Response{data=guidedRecoveryNotificationReadResponse}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      500 {object} handlers.Response
// @Router       /recovery-jobs/{id}/notification-read [post]
func (h *AlertHandler) ReadGuidedRecoveryNotification(c *gin.Context) {
	if !guidedRecoveryRequest(c, http.MethodPost, "/api/v1/recovery-jobs/:id/notification-read", true) {
		return
	}
	var body map[string]json.RawMessage
	if !guidedRecoveryDecode(c, &body, 4096) {
		return
	}
	if body == nil || len(body) != 0 {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	jobID := c.Param("id")
	if middleware.CurrentUserID(c) == 0 || backupasset.ValidateOpaqueID(jobID) != nil {
		respondNotFound(c, "通知不存在")
		return
	}
	var row guidedRecoveryNotificationRow
	result := guidedOwnedNotificationJobs(h, c).Select("j.id AS job_id").Where("j.id = ?", jobID).Limit(1).Scan(&row)
	if result.Error != nil {
		respondInternalError(c, result.Error)
		return
	}
	if result.RowsAffected != 1 {
		respondNotFound(c, "通知不存在")
		return
	}
	result = h.db.WithContext(c.Request.Context()).Model(&model.Alert{}).
		Where("error_code = ?", alerting.GuidedRecoveryNotificationCode(jobID)).Update("tags", `["read"]`)
	if result.Error != nil {
		respondInternalError(c, result.Error)
		return
	}
	if result.RowsAffected != 1 {
		respondNotFound(c, "通知不存在")
		return
	}
	c.Header("Cache-Control", "private, no-store")
	respondOK(c, guidedRecoveryNotificationReadResponse{SchemaVersion: 1})
}
