package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"xirang/backend/internal/backupasset"
	backuprepository "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type ComposedBackupActivator interface {
	ActivateComposedBackup(context.Context, uint, string, backuprepository.RequestContext) error
}

type ComposedBackupHandler struct {
	tasks       *TaskHandler
	activator   ComposedBackupActivator
	featureLive func() (bool, error)
}

func NewComposedBackupHandler(tasks *TaskHandler, activator ComposedBackupActivator, featureLive func() (bool, error)) *ComposedBackupHandler {
	return &ComposedBackupHandler{tasks: tasks, activator: activator, featureLive: featureLive}
}

type composedBackupPreflightRequest struct {
	NodeID        uint            `json:"node_id"`
	BackupSources json.RawMessage `json:"backup_sources"`
}

type composedBackupPreflightResponse struct {
	Ready   bool                           `json:"ready"`
	Sources []executor.ComposedSourceProbe `json:"sources"`
}

type composedBackupActivateRequest struct {
	ExpectedRevision string `json:"expected_revision"`
}

func (h *ComposedBackupHandler) available(c *gin.Context) bool {
	if h.featureLive != nil {
		if live, err := h.featureLive(); err == nil && live {
			return true
		}
	}
	respondBackupCapabilityError(c, http.StatusServiceUnavailable, backupasset.CapabilityReason{Code: backupasset.CapabilityFeatureDisabled}, "")
	return false
}

// Preflight godoc
// @Summary 预检多来源备份
// @Tags tasks
// @Security Bearer
// @Accept json
// @Produce json
// @Param request body composedBackupPreflightRequest true "来源与所属节点"
// @Success 200 {object} handlers.Response{data=composedBackupPreflightResponse}
// @Router /tasks/composed/preflight [post]
func (h *ComposedBackupHandler) Preflight(c *gin.Context) {
	if !h.available(c) {
		return
	}
	var request composedBackupPreflightRequest
	if err := decodeStrictBackupRepositoryJSON(c, &request); err != nil || request.NodeID == 0 {
		respondBadRequest(c, "多来源备份预检参数无效")
		return
	}
	config, err := backupsource.Decode(string(request.BackupSources))
	if err != nil {
		respondBadRequest(c, "多来源备份配置无效")
		return
	}
	raw, err := backupsource.Encode(config)
	if err != nil {
		respondBadRequest(c, "多来源备份配置无效")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	var node model.Node
	if err := h.tasks.db.WithContext(ctx).Preload("SSHKey").First(&node, request.NodeID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			respondNotFound(c, "节点不存在")
		} else {
			respondInternalError(c, err)
		}
		return
	}
	resolveCredential := func(ctx context.Context, id uint) (model.AppCredential, error) {
		var credential model.AppCredential
		err := h.tasks.db.WithContext(ctx).First(&credential, id).Error
		return credential, err
	}
	resolveNode := func(ctx context.Context, id uint) (model.Node, error) {
		var current model.Node
		err := h.tasks.db.WithContext(ctx).Preload("SSHKey").Where("archived = ?", false).First(&current, id).Error
		return current, err
	}
	sources := executor.ProbeComposedSourcesWithNodes(ctx, model.Task{
		NodeID: node.ID, Node: node, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: raw,
	}, resolveCredential, resolveNode)
	ready := len(sources) == len(config.Sources)
	for _, source := range sources {
		ready = ready && source.Status == "ready"
	}
	respondOK(c, composedBackupPreflightResponse{Ready: ready, Sources: sources})
}

// Activate godoc
// @Summary 激活多来源备份任务的受管仓库
// @Tags tasks
// @Security Bearer
// @Accept json
// @Produce json
// @Param id path int true "任务 ID"
// @Param request body composedBackupActivateRequest true "预期任务修订"
// @Success 200 {object} handlers.Response{data=taskResponse}
// @Router /tasks/{id}/composed/activate [post]
func (h *ComposedBackupHandler) Activate(c *gin.Context) {
	if !h.available(c) {
		return
	}
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var request composedBackupActivateRequest
	if err := decodeStrictBackupRepositoryJSON(c, &request); err != nil {
		respondBadRequest(c, "多来源备份设置参数无效")
		return
	}
	if _, err := task.ParseTaskRevision(request.ExpectedRevision); err != nil {
		respondBadRequest(c, "预期任务修订无效")
		return
	}
	ctx := c.Request.Context()
	if err := h.activator.ActivateComposedBackup(ctx, id, request.ExpectedRevision, backupRepositoryRequestContext(c)); err != nil {
		if respondRsyncVersioningPreflightReason(c, err) {
			return
		}
		respondTaskRsyncVersioningError(c, err)
		return
	}
	var taskEntity model.Task
	if err := h.tasks.db.WithContext(ctx).Preload("Node").First(&taskEntity, id).Error; err != nil {
		respondInternalError(c, err)
		return
	}
	respondOK(c, h.tasks.taskResponse(ctx, taskEntity))
}
