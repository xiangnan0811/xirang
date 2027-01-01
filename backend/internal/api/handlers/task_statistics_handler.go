package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/taskstats"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// TaskStatisticsHandler serves the task-only historical statistics endpoint.
type TaskStatisticsHandler struct {
	db *gorm.DB
}

func NewTaskStatisticsHandler(db *gorm.DB) *TaskStatisticsHandler {
	return &TaskStatisticsHandler{db: db}
}

// taskStatisticsPayload deliberately contains only the public task statistics
// contract. DisallowUnknownFields below makes node_ids and client-supplied
// ownership fields hard failures instead of silently ignored input.
type taskStatisticsPayload struct {
	Metric      string                `json:"metric"`
	Filters     taskStatisticsFilters `json:"filters"`
	Aggregation string                `json:"aggregation"`
	Start       time.Time             `json:"start"`
	End         time.Time             `json:"end"`
}

type taskStatisticsFilters struct {
	TaskIDs []uint `json:"task_ids,omitempty"`
}

// Query returns authorized historical task-run statistics.
// @Summary 查询历史任务统计
// @Tags tasks
// @Accept json
// @Produce json
// @Security Bearer
// @Param request body taskStatisticsPayload true "任务指标、聚合方式与半开时间窗口"
// @Success 200 {object} handlers.Response{data=taskstats.QueryResponse}
// @Failure 400 {object} handlers.Response
// @Failure 401 {object} handlers.Response
// @Failure 403 {object} handlers.Response
// @Router /tasks/statistics/query [post]
func (h *TaskStatisticsHandler) Query(c *gin.Context) {
	payload, err := decodeTaskStatisticsPayload(c.Request.Body)
	if err != nil {
		respondBadRequest(c, err.Error())
		return
	}

	req := taskstats.QueryRequest{
		Metric:      payload.Metric,
		Filters:     taskstats.Filters{TaskIDs: payload.Filters.TaskIDs},
		Aggregation: payload.Aggregation,
		Start:       payload.Start.UTC(),
		End:         payload.End.UTC(),
	}

	var response *taskstats.QueryResponse
	forbidden := false
	err = withReadonlySnapshot(c.Request.Context(), h.db, func(db *gorm.DB) error {
		ownedIDs, needFilter, err := ownershipNodeFilter(c, db)
		if err != nil {
			return err
		}
		if needFilter {
			if len(req.Filters.TaskIDs) > 0 {
				allowed, err := h.authorizeExplicitTasks(c, db, req.Filters.TaskIDs)
				if err != nil {
					return err
				}
				if !allowed {
					forbidden = true
					return nil
				}
			}
			req.RestrictToNodeIDs(ownedIDs)
		}
		response, err = taskstats.Query(c.Request.Context(), db, req)
		return err
	})
	if forbidden && err == nil {
		respondForbidden(c, "无权查询未授权节点上的任务统计")
		return
	}
	if err != nil {
		switch {
		case errors.Is(err, taskstats.ErrInvalidMetric),
			errors.Is(err, taskstats.ErrInvalidAggregation),
			errors.Is(err, taskstats.ErrInvalidTimeRange):
			respondBadRequest(c, err.Error())
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			c.AbortWithStatus(499)
		default:
			respondInternalError(c, err)
		}
		return
	}
	respondOK(c, response)
}

func decodeTaskStatisticsPayload(reader io.Reader) (taskStatisticsPayload, error) {
	var payload taskStatisticsPayload
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return taskStatisticsPayload{}, err
	}

	var extra interface{}
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return taskStatisticsPayload{}, errors.New("request body must contain one JSON object")
		}
		return taskStatisticsPayload{}, err
	}
	return payload, nil
}

// authorizeExplicitTasks checks every requested task against the operator's
// owned node set. Missing tasks are forbidden too, avoiding a partial result or
// a fallback to an unrestricted query.
func (h *TaskStatisticsHandler) authorizeExplicitTasks(c *gin.Context, db *gorm.DB, taskIDs []uint) (bool, error) {
	var tasks []model.Task
	if err := db.WithContext(c.Request.Context()).Select("id, node_id, executor_type, backup_sources_json").Where("id IN ?", taskIDs).Find(&tasks).Error; err != nil {
		return false, err
	}
	byID := make(map[uint]bool, len(tasks))
	for _, task := range tasks {
		allowed, err := model.TaskNodesOwned(db, task, middleware.CurrentUserID(c), false)
		if err != nil {
			return false, err
		}
		if allowed {
			condition, args := model.TaskSourceOwnership("tasks.id", "", middleware.CurrentUserID(c))
			var count int64
			if err := db.WithContext(c.Request.Context()).Model(&model.Task{}).Where("tasks.id = ?", task.ID).Where(condition, args...).Count(&count).Error; err != nil {
				return false, err
			}
			allowed = count != 0
		}
		byID[task.ID] = allowed
	}
	for _, taskID := range taskIDs {
		if !byID[taskID] {
			return false, nil
		}
	}
	return true, nil
}
