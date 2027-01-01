package middleware

import (
	"net/http"
	"strconv"

	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// CurrentUserID 从 gin 上下文获取当前登录用户 ID。
func CurrentUserID(c *gin.Context) uint {
	v, _ := c.Get(CtxUserID)
	id, _ := v.(uint)
	return id
}

// OwnershipNodeCheck 对象级 ownership 中间件——仅对 operator 角色生效。
// 从路径参数 :id 读取节点 ID，校验当前 operator 是否为该节点的 owner。
// admin 和 viewer 不受约束，直接放行。
func OwnershipNodeCheck(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		role := CurrentRole(c)
		if role == "admin" || role == "viewer" {
			c.Next()
			return
		}
		if role != "operator" {
			respondAPIError(c, http.StatusForbidden, "权限不足")
			c.Abort()
			return
		}

		nodeIDStr := c.Param("id")
		nodeID, err := strconv.ParseUint(nodeIDStr, 10, 64)
		if err != nil {
			respondAPIError(c, http.StatusBadRequest, "无效的节点 ID")
			c.Abort()
			return
		}

		userID := CurrentUserID(c)
		var count int64
		if err := db.Model(&model.NodeOwner{}).
			Where("node_id = ? AND user_id = ?", nodeID, userID).
			Count(&count).Error; err != nil {
			respondAPIError(c, http.StatusInternalServerError, "服务器内部错误")
			c.Abort()
			return
		}
		if count == 0 {
			respondAPIError(c, http.StatusForbidden, "无权访问该节点")
			c.Abort()
			return
		}
		c.Next()
	}
}

// OwnedNodeIDs 返回指定用户拥有的节点 ID 列表（用于 operator 列表过滤）。
func OwnedNodeIDs(db *gorm.DB, userID uint) ([]uint, error) {
	var ids []uint
	if err := db.Model(&model.NodeOwner{}).Where("user_id = ?", userID).Pluck("node_id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

// OwnershipTaskCheck operator 通过 task :id 访问时，校验任务所属节点是否为当前 operator 的 owner。
func OwnershipTaskCheck(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		role := CurrentRole(c)
		if role == "admin" || role == "viewer" {
			c.Next()
			return
		}
		if role != "operator" {
			respondAPIError(c, http.StatusForbidden, "权限不足")
			c.Abort()
			return
		}

		taskIDStr := c.Param("id")
		taskID, err := strconv.ParseUint(taskIDStr, 10, 64)
		if err != nil {
			respondAPIError(c, http.StatusBadRequest, "无效的任务 ID")
			c.Abort()
			return
		}

		var task model.Task
		result := db.WithContext(c.Request.Context()).Select("id", "node_id", "executor_type", "backup_sources_json").Where("id = ?", taskID).Limit(1).Find(&task)
		if result.Error != nil {
			respondAPIError(c, http.StatusInternalServerError, "服务器内部错误")
			c.Abort()
			return
		}
		allowed := false
		if result.RowsAffected != 0 {
			allowed, err = model.TaskNodesOwned(db.WithContext(c.Request.Context()), task, CurrentUserID(c), false)
			if err != nil {
				respondAPIError(c, http.StatusInternalServerError, "服务器内部错误")
				c.Abort()
				return
			}
		}
		if !allowed {
			respondAPIError(c, http.StatusForbidden, "无权访问该任务")
			c.Abort()
			return
		}
		c.Next()
	}
}
