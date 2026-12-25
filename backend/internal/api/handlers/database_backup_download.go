package handlers

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/middleware"
)

type HistoricalDatabaseTicketIssuer interface {
	IssueHistoricalDatabaseTicket(context.Context, string, content.IssueRequest) (content.IssuedTicket, bool, error)
}

type DatabaseBackupDownloadHandler struct {
	Content *BackupContentHandler
	Issuer  HistoricalDatabaseTicketIssuer
}

type databaseBackupTicketPayload struct {
	SchemaVersion int `json:"schema_version"`
}

// Issue godoc
// @Summary 为核验并通过扫描的旧数据库副本申请下载
// @Tags tasks
// @Security Bearer
// @Param artifactId path string true "副本标识"
// @Param body body databaseBackupTicketPayload true "请求版本"
// @Success 200 {object} handlers.Response
// @Router /database-backup-artifacts/{artifactId}/delivery-ticket [post]
func (handler *DatabaseBackupDownloadHandler) Issue(c *gin.Context) {
	if c == nil || c.Request == nil || c.Request.URL == nil || c.Request.URL.RawQuery != "" {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	c.Header("Cache-Control", "private, no-store")
	if handler == nil || handler.Content == nil || handler.Issuer == nil {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	config, ok := handler.Content.loadConfig(c.Request.Context())
	if !ok {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	artifactID := strings.TrimSpace(c.Param("artifactId"))
	var payload databaseBackupTicketPayload
	if backupasset.ValidateOpaqueID(artifactID) != nil || decodeStrictBackupContentJSON(c, &payload) != nil || payload.SchemaVersion != 1 {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	actor := content.DeliveryActor{UserID: middleware.CurrentUserID(c), Username: c.GetString(middleware.CtxUsername), Role: middleware.CurrentRole(c)}
	binding, exists := middleware.CurrentSessionBinding(c)
	if !exists || actor.UserID == 0 || binding.UserID != actor.UserID || binding.Role != actor.Role || backupasset.ValidateOpaqueID(binding.JTI) != nil || !binding.ExpiresAt.After(time.Now()) {
		respondUnauthorized(c, "会话无效")
		return
	}
	if actor.Role != "admin" {
		respondForbidden(c, "权限不足")
		return
	}
	renderer, profile := content.RendererAttachment, content.ProfileOriginalV1
	ticketPayload := backupContentTicketPayload{SchemaVersion: 1, Action: content.DeliveryDownload, Renderer: &renderer, Profile: &profile, hasRenderer: true, hasProfile: true}
	proof, ok := handler.Content.deliveryProof(c, ticketPayload, actor)
	if !ok {
		return
	}
	secure, err := handler.Content.schemePolicy.SecureCookie(c.Request, config.transportOptions())
	if err != nil {
		respondBackupContentSecureTransportRequired(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), config.TicketTimeout)
	defer cancel()
	ticket, pending, err := handler.Issuer.IssueHistoricalDatabaseTicket(ctx, artifactID, content.IssueRequest{
		Actor:   actor,
		Session: content.DeliverySession{JTI: binding.JTI, UserID: binding.UserID, Role: binding.Role, TokenVersion: binding.TokenVersion, ExpiresAt: binding.ExpiresAt.UTC()},
		Action:  content.DeliveryDownload, Renderer: renderer, Profile: profile, Proof: proof, SecureCookie: secure,
	})
	if err != nil {
		respondBackupContentIssueError(c, err)
		return
	}
	if pending {
		respondOK(c, gin.H{"state": "pending"})
		return
	}
	if !validIssuedBackupContentTicket(ticket, ticketPayload, secure) {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	metadata, err := handler.historicalGrantMetadata(ctx, artifactID, actor.UserID, binding.JTI, ticket)
	if err != nil {
		respondServiceUnavailable(c, "备份内容服务暂不可用")
		return
	}
	http.SetCookie(c.Writer, ticket.Cookie)
	respondOK(c, gin.H{"state": "ready", "ticket": ticket.Descriptor, "filename": metadata.Filename,
		"max_request_bytes": metadata.MaxBytesPerRequest, "max_cumulative_bytes": metadata.MaxCumulativeBytes,
		"max_requests": metadata.MaxRequests})
}

type historicalGrantMetadata struct {
	Filename           string
	MaxBytesPerRequest int64
	MaxCumulativeBytes int64
	MaxRequests        int64
}

func (handler *DatabaseBackupDownloadHandler) historicalGrantMetadata(ctx context.Context, artifactID string, userID uint, sessionID string, ticket content.IssuedTicket) (historicalGrantMetadata, error) {
	var metadata historicalGrantMetadata
	if handler.Content.db == nil || ticket.Cookie == nil {
		return metadata, content.ErrContentUnavailable
	}
	deliveryID := strings.TrimPrefix(ticket.Descriptor.ContentURL, "/api/v1/asset-content/")
	if backupasset.ValidateOpaqueID(deliveryID) != nil {
		return metadata, content.ErrContentUnavailable
	}
	result := handler.Content.db.WithContext(ctx).Table("backup_asset_delivery_grants AS grants").
		Select("repositories.display_name AS filename, grants.max_bytes_per_request, grants.max_cumulative_bytes, grants.max_requests").
		Joins("JOIN database_backup_artifacts AS artifacts ON artifacts.point_id = grants.recovery_point_id").
		Joins("JOIN backup_repositories AS repositories ON repositories.id = artifacts.repository_id").
		Where("artifacts.id = ? AND grants.delivery_id = ? AND grants.owner_user_id = ? AND grants.session_jti = ? AND grants.state = ?", artifactID, deliveryID, userID, sessionID, content.DeliveryActive).
		Limit(1).Scan(&metadata)
	if result.Error != nil || result.RowsAffected != 1 ||
		(metadata.Filename != "database-backup.sql" && metadata.Filename != "database-backup.rdb") ||
		metadata.MaxBytesPerRequest <= 0 || metadata.MaxCumulativeBytes < metadata.MaxBytesPerRequest || metadata.MaxRequests <= 0 {
		return historicalGrantMetadata{}, content.ErrContentUnavailable
	}
	return metadata, nil
}
