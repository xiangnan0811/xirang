package handlers

import (
	"xirang/backend/internal/auth"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/ws"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type WSHandler struct {
	hub        *ws.Hub
	jwtManager *auth.JWTManager
	db         *gorm.DB
}

func NewWSHandler(hub *ws.Hub, jwtManager *auth.JWTManager, db *gorm.DB) *WSHandler {
	return &WSHandler{hub: hub, jwtManager: jwtManager, db: db}
}

// ServeWS godoc
// @Summary      WebSocket 日志推送
// @Description  建立 WebSocket 连接，实时推送任务日志（JWT 通过首条消息认证）
// @Tags         websocket
// @Produce      json
// @Success      101
// @Failure      401  {object}  handlers.Response
// @Failure      503  {object}  handlers.Response
// @Router       /ws/logs [get]
func (h *WSHandler) ServeWS(c *gin.Context) {
	if h.hub == nil || h.jwtManager == nil {
		respondServiceUnavailable(c, "websocket 服务不可用")
		return
	}
	// WebSocket 无法通过 HTTP 头传递 JWT，认证在升级后通过首条消息完成。
	// 此处同时校验 token、RBAC 权限以及 operator 的对象级可见性边界。
	h.hub.ServeWS(c, func(token string) (ws.AccessScope, error) {
		claims, err := authorizeRealtimeToken(c.Request.Context(), token, h.jwtManager, h.db, realtimeAuthRequirements{Permission: "tasks:read"})
		if err != nil {
			return ws.AccessScope{}, err
		}
		access := ws.AccessScope{Role: claims.Role, UserID: claims.UserID}
		if claims.Role != "operator" || h.db == nil {
			return access, nil
		}

		nodeIDs, err := middleware.OwnedNodeIDs(h.db, claims.UserID)
		if err != nil {
			return ws.AccessScope{}, err
		}
		access.AllowedNodeIDs = make(map[uint]struct{}, len(nodeIDs))
		for _, nodeID := range nodeIDs {
			access.AllowedNodeIDs[nodeID] = struct{}{}
		}
		return access, nil
	})
}
