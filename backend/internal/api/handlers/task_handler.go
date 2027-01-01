package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"xirang/backend/internal/apperr"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset"
	backuprepository "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/credentialaudit"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/repository"
	gormrepo "xirang/backend/internal/repository/gorm"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type TaskRunner interface {
	TriggerManual(taskID uint) (uint, error)
	TriggerRestore(taskID uint, targetPath string) (uint, error)
	SyncSchedule(task model.Task) error
	RemoveSchedule(taskID uint)
	Cancel(taskID uint) error
	Pause(taskID uint, cancelRunning bool) error
	Resume(taskID uint) error
	SetSkipNext(taskID uint) error
}

type TaskHandler struct {
	db                 *gorm.DB
	runner             TaskRunner
	svc                *task.TaskApiService
	jwtManager         *auth.JWTManager
	rsyncVersioning    TaskRsyncVersioningService
	rcloneVersioning   TaskRcloneVersioningService
	previewFeatureLive func() (bool, error)
}

func NewTaskHandler(db *gorm.DB, runner TaskRunner) *TaskHandler {
	return &TaskHandler{db: db, runner: runner}
}

// WithTaskApiService injects a TaskApiService for business logic delegation.
func (h *TaskHandler) WithTaskApiService(svc *task.TaskApiService) *TaskHandler {
	h.svc = svc
	return h
}

// service returns the injected TaskApiService, or lazily creates one
// from the handler's db and runner (backward-compatible with tests).
func (h *TaskHandler) service() *task.TaskApiService {
	if h.svc != nil {
		return h.svc
	}
	nodeRepo := gormrepo.NewNodeRepository(h.db)
	policyRepo := gormrepo.NewPolicyRepository(h.db)
	taskRepo := gormrepo.NewTaskRepository(h.db)
	return task.NewTaskApiService(taskRepo, nodeRepo, policyRepo, h.runner).WithArchiveService(h.archiveService())
}

func (h *TaskHandler) archiveService() *task.ArchiveService {
	return task.NewArchiveService(task.ArchiveDependencies{
		DB: h.db,
		RemoveSchedule: func(taskID uint) error {
			if h.runner == nil {
				return nil
			}
			h.runner.RemoveSchedule(taskID)
			return nil
		},
		WriteTx: task.NewArchiveAuditWriteTx(h.db, nil),
	})
}

func archiveRequestContext(c *gin.Context) context.Context {
	ctx := c.Request.Context()
	if requestID := strings.TrimSpace(c.GetString(middleware.RequestIDKey)); requestID != "" {
		ctx = task.WithArchiveCorrelationID(ctx, requestID)
	}
	actor := backupasset.AuditActor{
		UserID:   middleware.CurrentUserID(c),
		Username: c.GetString(middleware.CtxUsername),
		Role:     middleware.CurrentRole(c),
	}
	if actor.UserID == 0 && strings.TrimSpace(actor.Username) == "" && strings.TrimSpace(actor.Role) == "" {
		return ctx
	}
	return task.WithArchiveActor(ctx, actor)
}

func (h *TaskHandler) WithJWTManager(jwtManager *auth.JWTManager) *TaskHandler {
	h.jwtManager = jwtManager
	return h
}

// WithRsyncVersioningService installs the narrow, safe publication summary
// projection used by Task responses. Task CRUD remains independent from the
// managed-root and Provider mutation boundary.
func (h *TaskHandler) WithRsyncVersioningService(service TaskRsyncVersioningService) *TaskHandler {
	h.rsyncVersioning = service
	return h
}

// WithRcloneVersioningService installs the safe Rclone publication summary
// projection. Provider locators and write-only binding inputs remain private
// to the repository service.
func (h *TaskHandler) WithRcloneVersioningService(service TaskRcloneVersioningService) *TaskHandler {
	h.rcloneVersioning = service
	return h
}

// WithPreviewFeatureLive supplies a check called before opening a read snapshot.
func (h *TaskHandler) WithPreviewFeatureLive(check func() (bool, error)) *TaskHandler {
	h.previewFeatureLive = check
	return h
}

func (h *TaskHandler) canExposePreview(c *gin.Context) bool {
	if middleware.CurrentRole(c) != "admin" || h.previewFeatureLive == nil {
		return false
	}
	live, err := h.previewFeatureLive()
	return err == nil && live
}

func redactTaskPreview(response *taskResponse, allowed bool) {
	if !allowed && response.RsyncPublication != nil {
		response.RsyncPublication.PreviewRecoveryPointID = ""
		response.RsyncPublication.PreviewBrowseState = ""
	}
}

type taskRequest struct {
	Name            string          `json:"name" binding:"required"`
	NodeID          uint            `json:"node_id" binding:"required"`
	PolicyID        *uint           `json:"policy_id"`
	DependsOnTaskID *uint           `json:"depends_on_task_id"`
	Command         string          `json:"command"`
	RsyncSource     string          `json:"rsync_source"`
	RsyncTarget     string          `json:"rsync_target"`
	ExecutorType    string          `json:"executor_type"`
	ExecutorConfig  string          `json:"executor_config"`
	BackupSources   json.RawMessage `json:"backup_sources"`
	Enabled         *bool           `json:"enabled"`
	// Omitted inherits the policy schedule; an explicit empty string creates a manual task.
	CronSpec *string `json:"cron_spec"`
}

// taskUpdateRequest keeps raw JSON members so omitted fields remain
// distinguishable from explicit empty/null values. Create requests retain the
// historical complete task shape above; updates use this separate protocol.
type taskUpdateRequest struct {
	ExpectedRevision json.RawMessage `json:"expected_revision"`
	Name             json.RawMessage `json:"name"`
	NodeID           json.RawMessage `json:"node_id"`
	PolicyID         json.RawMessage `json:"policy_id"`
	DependsOnTaskID  json.RawMessage `json:"depends_on_task_id"`
	Command          json.RawMessage `json:"command"`
	RsyncSource      json.RawMessage `json:"rsync_source"`
	RsyncTarget      json.RawMessage `json:"rsync_target"`
	ExecutorType     json.RawMessage `json:"executor_type"`
	CronSpec         json.RawMessage `json:"cron_spec"`
	ExecutorSettings json.RawMessage `json:"executor_settings"`
	ExecutorSecrets  json.RawMessage `json:"executor_secrets"`
	BackupSources    json.RawMessage `json:"backup_sources"`
}

// TaskUpdateExecutorSettingsSchema describes the optional executor settings
// accepted by the typed Swagger task update body.
type TaskUpdateExecutorSettingsSchema struct {
	ExcludePatterns   []string `json:"exclude_patterns"`
	RepositoryVersion *int     `json:"repository_version" extensions:"x-nullable"`
	BandwidthLimit    string   `json:"bandwidth_limit"`
	Transfers         int      `json:"transfers"`
}

// TaskUpdateExecutorSecretsSchema describes the optional executor secrets
// accepted by the typed Swagger task update body.
type TaskUpdateExecutorSecretsSchema struct {
	RepositoryPassword string `json:"repository_password" format:"password"`
}

// TaskUpdateRequestSchema is the typed Swagger body schema for the
// presence-aware update protocol. Runtime decoding intentionally uses
// taskUpdateRequest above so omission, explicit empty values, and nullable
// relationship clears remain distinguishable.
type TaskUpdateRequestSchema struct {
	ExpectedRevision string `json:"expected_revision" binding:"required" minLength:"1" maxLength:"20" example:"1789344404185193005"`
	Name             string `json:"name"`
	NodeID           uint   `json:"node_id"`
	PolicyID         *uint  `json:"policy_id" extensions:"x-nullable"`
	DependsOnTaskID  *uint  `json:"depends_on_task_id" extensions:"x-nullable"`
	Command          string `json:"command"`
	RsyncSource      string `json:"rsync_source"`
	RsyncTarget      string `json:"rsync_target"`
	ExecutorType     string `json:"executor_type"`
	// An explicit empty string clears the schedule; omission preserves it.
	CronSpec         string                            `json:"cron_spec"`
	ExecutorSettings *TaskUpdateExecutorSettingsSchema `json:"executor_settings"`
	ExecutorSecrets  *TaskUpdateExecutorSecretsSchema  `json:"executor_secrets"`
	BackupSources    *backupsource.Config              `json:"backup_sources"`
}

func parseTaskUpdateRequest(req taskUpdateRequest) (task.UpdateTaskInput, error) {
	var result task.UpdateTaskInput
	if len(req.ExpectedRevision) == 0 {
		return result, fmt.Errorf("expected_revision is required")
	}
	var revision string
	if isJSONNull(req.ExpectedRevision) || json.Unmarshal(req.ExpectedRevision, &revision) != nil {
		return result, fmt.Errorf("expected_revision must be a string")
	}
	result.ExpectedRevision = revision

	var err error
	result.Name, err = parsePresentTaskString(req.Name, "name")
	if err != nil {
		return result, err
	}
	result.NodeID, err = parsePresentTaskUint(req.NodeID, "node_id", false)
	if err != nil {
		return result, err
	}
	result.PolicyID, result.PolicyIDSet, err = parseNullableTaskUint(req.PolicyID, "policy_id")
	if err != nil {
		return result, err
	}
	result.DependsOnTaskID, result.DependsOnTaskIDSet, err = parseNullableTaskUint(req.DependsOnTaskID, "depends_on_task_id")
	if err != nil {
		return result, err
	}
	result.Command, err = parsePresentTaskString(req.Command, "command")
	if err != nil {
		return result, err
	}
	result.RsyncSource, err = parsePresentTaskString(req.RsyncSource, "rsync_source")
	if err != nil {
		return result, err
	}
	result.RsyncTarget, err = parsePresentTaskString(req.RsyncTarget, "rsync_target")
	if err != nil {
		return result, err
	}
	result.ExecutorType, err = parsePresentTaskString(req.ExecutorType, "executor_type")
	if err != nil {
		return result, err
	}
	result.CronSpec, err = parsePresentTaskString(req.CronSpec, "cron_spec")
	if err != nil {
		return result, err
	}
	if len(req.BackupSources) > 0 {
		cfg, parseErr := backupsource.Decode(string(req.BackupSources))
		if parseErr != nil {
			return result, fmt.Errorf("invalid backup_sources")
		}
		raw, parseErr := backupsource.Encode(cfg)
		if parseErr != nil {
			return result, parseErr
		}
		result.BackupSourcesJSON = &raw
	}
	if len(req.ExecutorSettings) > 0 {
		if isJSONNull(req.ExecutorSettings) {
			return result, fmt.Errorf("executor_settings must be an object")
		}
		settings, parseErr := task.ParseExecutorSettingsPatch(req.ExecutorSettings)
		if parseErr != nil {
			return result, parseErr
		}
		result.ExecutorSettings = &settings
	}
	if len(req.ExecutorSecrets) > 0 {
		if isJSONNull(req.ExecutorSecrets) {
			return result, fmt.Errorf("executor_secrets must be an object")
		}
		secrets, parseErr := task.ParseExecutorSecretsPatch(req.ExecutorSecrets)
		if parseErr != nil {
			return result, parseErr
		}
		result.ExecutorSecrets = &secrets
	}
	return result, nil
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func parsePresentTaskString(raw json.RawMessage, field string) (*string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if isJSONNull(raw) {
		return nil, fmt.Errorf("%s must not be null", field)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("%s must be a string", field)
	}
	return &value, nil
}

func parsePresentTaskUint(raw json.RawMessage, field string, allowNull bool) (*uint, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if isJSONNull(raw) {
		if allowNull {
			return nil, nil
		}
		return nil, fmt.Errorf("%s must not be null", field)
	}
	var value uint
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("%s must be an integer", field)
	}
	return &value, nil
}

func parseNullableTaskUint(raw json.RawMessage, field string) (*uint, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if isJSONNull(raw) {
		return nil, true, nil
	}
	value, err := parsePresentTaskUint(raw, field, false)
	return value, true, err
}

type taskPolicyResponse struct {
	ID      uint   `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

func taskPolicyResponseFor(policy *model.Policy) *taskPolicyResponse {
	if policy == nil {
		return nil
	}
	return &taskPolicyResponse{ID: policy.ID, Name: policy.Name, Enabled: policy.Enabled}
}

func sanitizeTaskForResponse(taskEntity model.Task) model.Task {
	taskEntity.LastError = task.SanitizeRuntimeEvidenceForRead(taskEntity.LastError)
	// Policy is projected explicitly by taskResponse below. Never let the
	// persistence model's decrypted hooks/drill scripts cross this boundary.
	taskEntity.Policy = nil
	return taskEntity
}

type taskLatestTerminalMeta struct {
	ID         *uint
	Status     *string
	FinishedAt *time.Time
	DurationMs *int64
}

type taskDatabaseRepairSummary struct {
	State                string     `json:"state"`
	ReadyAt              *time.Time `json:"ready_at,omitempty"`
	LastFinishedRelation string     `json:"last_finished_relation"`
}

// taskResponse embeds the stable Task JSON shape and adds only explicit safe
// nested Policy, executor settings/status, revision, latest terminal run
// completion metadata, and publication projections. It never serializes the
// encrypted executor_config.
type taskResponse struct {
	model.Task
	// Authoritative on list and detail reads; omitted from partial write responses.
	HasActiveRun              *bool                                 `json:"has_active_run,omitempty"`
	HasQueuedExecution        *bool                                 `json:"has_queued_execution,omitempty"`
	ActiveRunStatus           *string                               `json:"active_run_status,omitempty"`
	ActiveStartedAt           *time.Time                            `json:"active_started_at,omitempty"`
	Policy                    *taskPolicyResponse                   `json:"policy,omitempty"`
	Revision                  string                                `json:"revision"`
	PolicyRevision            string                                `json:"policy_revision"`
	ExecutorSettings          any                                   `json:"executor_settings"`
	BackupSources             *backupsource.Config                  `json:"backup_sources,omitempty"`
	ExecutorSecretsConfigured any                                   `json:"executor_secrets_configured"`
	LastFinishedAt            *time.Time                            `json:"last_finished_at,omitempty"`
	LastDurationMs            *int64                                `json:"last_duration_ms,omitempty"`
	LastFinishedRunID         *uint                                 `json:"last_finished_run_id,omitempty"`
	LastFinishedStatus        *string                               `json:"last_finished_status,omitempty"`
	DatabaseRepair            *taskDatabaseRepairSummary            `json:"database_repair,omitempty"`
	RsyncPublication          *backupasset.RsyncVersioningSummary   `json:"rsync_publication,omitempty"`
	RclonePublication         *backupasset.RclonePublicationSummary `json:"rclone_publication,omitempty"`
}

func (h *TaskHandler) taskResponse(ctx context.Context, taskEntity model.Task) taskResponse {
	return h.taskResponseWithMeta(ctx, taskEntity, nil)
}

type rsyncVersioningSummaryTxProvider interface {
	RsyncVersioningSummaryTx(ctx context.Context, db *gorm.DB, taskID uint) (backupasset.RsyncVersioningSummary, error)
}

type rcloneVersioningSummaryTxProvider interface {
	RcloneVersioningSummaryTx(ctx context.Context, db *gorm.DB, taskID uint) (backupasset.RclonePublicationSummary, error)
}

func (h *TaskHandler) runTaskReadTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return withReadonlySnapshot(ctx, h.db, fn)
}

func (h *TaskHandler) taskResponseWithMeta(ctx context.Context, taskEntity model.Task, meta *taskLatestTerminalMeta) taskResponse {
	return h.taskResponseWithMetaTx(ctx, nil, taskEntity, meta)
}

func (h *TaskHandler) taskResponseWithMetaTx(ctx context.Context, tx *gorm.DB, taskEntity model.Task, meta *taskLatestTerminalMeta) taskResponse {
	policy := taskPolicyResponseFor(taskEntity.Policy)
	response := taskResponse{
		Task:     sanitizeTaskForResponse(taskEntity),
		Policy:   policy,
		Revision: task.TaskRevision(taskEntity),
	}
	if taskEntity.Policy != nil {
		response.PolicyRevision = task.PolicyRevision(*taskEntity.Policy)
	}
	if meta != nil {
		response.LastFinishedAt = meta.FinishedAt
		response.LastDurationMs = meta.DurationMs
		response.LastFinishedRunID = meta.ID
		response.LastFinishedStatus = meta.Status
	}
	if taskEntity.ExecutorType == backupsource.ExecutorType {
		if cfg, err := backupsource.Decode(taskEntity.BackupSourcesJSON); err == nil {
			response.BackupSources = &cfg
		}
	}
	if settings, err := task.ProjectExecutorSettings(taskEntity.ExecutorType, taskEntity.ExecutorConfig); err == nil {
		response.ExecutorSettings = settings
	}
	if configured, err := task.ProjectExecutorSecretsConfigured(taskEntity.ExecutorConfig); err == nil {
		response.ExecutorSecretsConfigured = configured
	}
	if h == nil {
		return response
	}
	executorType := strings.ToLower(strings.TrimSpace(taskEntity.ExecutorType))

	if (executorType == "rsync" || executorType == backupsource.ExecutorType) && h.rsyncVersioning != nil {
		var summary backupasset.RsyncVersioningSummary
		var err error
		txUsed := false
		if tx != nil {
			if txProvider, ok := h.rsyncVersioning.(rsyncVersioningSummaryTxProvider); ok {
				txUsed = true
				summary, err = txProvider.RsyncVersioningSummaryTx(ctx, tx, taskEntity.ID)
			} else {
				summary, err = h.rsyncVersioning.RsyncVersioningSummary(ctx, taskEntity.ID)
			}
		} else {
			summary, err = h.rsyncVersioning.RsyncVersioningSummary(ctx, taskEntity.ID)
		}
		if err != nil || summary.Validate() != nil || (txUsed && response.Revision != "" && summary.TaskRevision != response.Revision) {
			summary = backupasset.RsyncVersioningSummary{
				Mode: backupasset.PublicationLegacyMutable, State: backupasset.RsyncVersioningBlocked,
				ReasonCode: backupasset.RsyncVersioningReasonUnsupported, CapabilityRevision: 1,
				TaskRevision: response.Revision,
			}
		}
		response.RsyncPublication = &summary
	}
	if executorType == "rclone" && h.rcloneVersioning != nil {
		var summary backupasset.RclonePublicationSummary
		var err error
		txUsed := false
		if tx != nil {
			if txProvider, ok := h.rcloneVersioning.(rcloneVersioningSummaryTxProvider); ok {
				txUsed = true
				summary, err = txProvider.RcloneVersioningSummaryTx(ctx, tx, taskEntity.ID)
			} else {
				summary, err = h.rcloneVersioning.RcloneVersioningSummary(ctx, taskEntity.ID)
			}
		} else {
			summary, err = h.rcloneVersioning.RcloneVersioningSummary(ctx, taskEntity.ID)
		}
		if err != nil || (txUsed && response.Revision != "" && summary.TaskRevision != response.Revision) {
			summary = backupasset.RclonePublicationSummary{TaskRevision: response.Revision}
		}
		summary = backupasset.SafeRclonePublicationSummary(summary)
		response.RclonePublication = &summary
	}
	return response
}

type taskReadRow struct {
	model.Task            `gorm:"embedded"`
	LastFinishedAt        *time.Time `gorm:"column:last_finished_at"`
	LastFinishedCreatedAt *time.Time `gorm:"column:last_finished_created_at"`
	LastFinishedRunID     *uint      `gorm:"column:last_finished_run_id"`
	LastFinishedStatus    *string    `gorm:"column:last_finished_status"`
	LastDurationMs        *int64     `gorm:"column:last_duration_ms"`
	LatestVerifyStatus    *string    `gorm:"column:latest_verify_status"`
	LatestRunStatus       *string    `gorm:"column:latest_run_status"`
	LatestRunID           *uint      `gorm:"column:latest_run_id"`
	LatestAnyRunID        *uint      `gorm:"column:latest_any_run_id"`
	HiddenStatus          bool
	HiddenError           bool
	HiddenRetry           bool
	HiddenTime            bool
	HiddenVerification    bool
	HasActiveRun          bool                       `gorm:"-"`
	HasQueuedExecution    bool                       `gorm:"-"`
	ActiveRunStatus       *string                    `gorm:"-"`
	ActiveStartedAt       *time.Time                 `gorm:"-"`
	DatabaseRepair        *taskDatabaseRepairSummary `gorm:"-"`
}

func (row *taskReadRow) projectVerification() {
	// Task state caches the last execution, which may predate a source edit.
	// Never fall back to that cache when the execution is not visible.
	if row.HiddenError {
		row.LastError = ""
	}
	if row.HiddenVerification {
		row.VerifyStatus = "none"
	}
	if row.HiddenRetry {
		row.RetryCount = 0
	}
	if row.HiddenTime {
		row.LastRunAt = nil
	}
	if row.HiddenStatus {
		row.Status = model.TaskRunStatusPending
		if row.LatestRunStatus != nil {
			row.Status = *row.LatestRunStatus
		}
		if row.ActiveRunStatus != nil {
			row.Status, row.LastRunAt = *row.ActiveRunStatus, row.ActiveStartedAt
		}
	}
	if row.DatabaseRepair != nil && row.DatabaseRepair.State == "ready" && (row.DatabaseRepair.LastFinishedRelation == "before_repair" || row.DatabaseRepair.LastFinishedRelation == "unknown" && row.LatestVerifyStatus != nil && *row.LatestVerifyStatus == "passed") {
		row.VerifyStatus = "none"
		return
	}
	if row.LatestVerifyStatus == nil {
		if row.Status == model.TaskRunStatusFailed || row.Status == model.TaskRunStatusRetrying {
			row.VerifyStatus = "none"
		}
		return
	}
	row.VerifyStatus = *row.LatestVerifyStatus
	if row.VerifyStatus == "passed" && row.LatestRunStatus != nil &&
		(*row.LatestRunStatus == model.TaskRunStatusFailed || *row.LatestRunStatus == model.TaskRunStatusCanceled) {
		row.VerifyStatus = "none"
	}
}

func (row taskReadRow) latestTerminalMeta() *taskLatestTerminalMeta {
	if row.LastFinishedAt == nil {
		return nil
	}
	finishedUTC := row.LastFinishedAt.UTC()
	return &taskLatestTerminalMeta{ID: row.LastFinishedRunID, Status: row.LastFinishedStatus, FinishedAt: &finishedUTC, DurationMs: row.LastDurationMs}
}

func (h *TaskHandler) taskResponsesTx(ctx context.Context, tx *gorm.DB, tasks []taskReadRow) []taskResponse {
	responses := make([]taskResponse, 0, len(tasks))
	for _, row := range tasks {
		row.projectVerification()
		response := h.taskResponseWithMetaTx(ctx, tx, row.Task, row.latestTerminalMeta())
		response.HasActiveRun = &row.HasActiveRun
		response.HasQueuedExecution = &row.HasQueuedExecution
		response.ActiveRunStatus = row.ActiveRunStatus
		response.ActiveStartedAt = row.ActiveStartedAt
		response.DatabaseRepair = row.DatabaseRepair
		responses = append(responses, response)
	}
	return responses
}

// projectTaskDatabaseRepairs only uses records still bound to the current task,
// node, policy and target. UpdatedAt is the connecting-to-ready transition time.
func projectTaskDatabaseRepairs(ctx context.Context, tx *gorm.DB, rows []taskReadRow) error {
	if len(rows) == 0 || !tx.Migrator().HasTable(&model.DatabaseBackupRepair{}) {
		return nil
	}
	ids := make([]uint, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}
	var repairs []model.DatabaseBackupRepair
	if err := tx.WithContext(ctx).Where("task_id IN ?", ids).Find(&repairs).Error; err != nil {
		return err
	}
	byID := make(map[uint]model.DatabaseBackupRepair, len(repairs))
	for _, repair := range repairs {
		byID[repair.TaskID] = repair
	}
	// Hidden or cross-node activity must not make an old terminal run look current.
	active := make(map[uint]bool)
	if len(repairs) > 0 {
		hasRuns, err := hasTaskRunTable(ctx, tx)
		if err != nil {
			return err
		}
		if hasRuns {
			var activeIDs []uint
			if err := tx.WithContext(ctx).Model(&model.TaskRun{}).Distinct("task_id").Where("task_id IN ? AND status IN ?", ids, model.TaskRunActiveStatuses()).Pluck("task_id", &activeIDs).Error; err != nil {
				return err
			}
			for _, id := range activeIDs {
				active[id] = true
			}
		}
	}
	for i := range rows {
		row := &rows[i]
		r, ok := byID[row.ID]
		if !ok || row.Source != "policy" || row.ExecutorType != "rsync" || row.PolicyID == nil || *row.PolicyID != r.PolicyID || row.NodeID == 0 || row.NodeID != r.NodeID || row.RsyncTarget != r.NewTarget || (r.State != "ready" && r.State != "connecting" && r.State != "reserved") {
			continue
		}
		summary := &taskDatabaseRepairSummary{State: r.State, LastFinishedRelation: "unknown"}
		if r.State == "ready" && !r.UpdatedAt.IsZero() {
			ready := r.UpdatedAt.UTC()
			summary.ReadyAt = &ready
			if !active[row.ID] && row.Status != model.TaskRunStatusRunning && row.Status != model.TaskRunStatusRetrying && row.LastFinishedRunID != nil && row.LatestRunID != nil && row.LatestAnyRunID != nil && *row.LastFinishedRunID == *row.LatestRunID && *row.LastFinishedRunID == *row.LatestAnyRunID && row.LastFinishedAt != nil && row.LastFinishedCreatedAt != nil && !row.LastFinishedCreatedAt.IsZero() && !row.LastFinishedAt.Before(*row.LastFinishedCreatedAt) && (row.LastRunAt == nil || !row.LastRunAt.After(*row.LastFinishedAt)) {
				if row.LastFinishedAt.Before(ready) {
					summary.LastFinishedRelation = "before_repair"
				} else if row.LastFinishedCreatedAt.After(ready) {
					summary.LastFinishedRelation = "after_repair"
				}
			}
		}
		row.DatabaseRepair = summary
	}
	return nil
}

// projectTaskActivity reads at most one row per task in the task snapshot.
// A running attempt takes precedence, otherwise use the newest active attempt.
// Status, started time and progress always describe the same authorized row.
func projectTaskActivity(ctx context.Context, tx *gorm.DB, tasks []taskReadRow, hasRuns, needOwnerFilter bool, userID uint) error {
	ids := make([]uint, len(tasks))
	for i := range tasks {
		ids[i] = tasks[i].ID
		tasks[i].Progress = nil
		tasks[i].HasActiveRun = false
		tasks[i].HasQueuedExecution = false
		tasks[i].ActiveRunStatus = nil
		tasks[i].ActiveStartedAt = nil
	}
	if len(ids) == 0 {
		return nil
	}
	byID := make(map[uint]*taskReadRow, len(tasks))
	for i := range tasks {
		byID[tasks[i].ID] = &tasks[i]
	}
	hasQueue, err := hasTaskTable(ctx, tx, "task_cron_occurrences")
	if err != nil {
		return err
	}
	if hasQueue {
		var queued []uint
		if err := tx.WithContext(ctx).Model(&model.TaskCronOccurrence{}).Distinct("task_id").
			Where("task_id IN ? AND state = ? AND task_run_id IS NULL", ids, model.TaskCronOccurrenceStateQueued).
			Pluck("task_id", &queued).Error; err != nil {
			return err
		}
		for _, id := range queued {
			byID[id].HasQueuedExecution = true
		}
	}
	if !hasRuns {
		return nil
	}
	var runs []struct {
		TaskID    uint
		Status    string
		StartedAt *time.Time
		Progress  *int
	}
	candidates := tx.WithContext(ctx).Table("task_runs AS visible_candidate").Select("visible_candidate.*")
	if needOwnerFilter {
		candidates = middleware.DrillRunVisibility(candidates, "visible_candidate", userID)
		condition, args := model.TaskSourceOwnership("visible_candidate.task_id", "visible_candidate.id", userID)
		candidates = candidates.Where(condition, args...)
	}
	if err := tx.WithContext(ctx).Raw(`
		SELECT active.task_id, selected.status, selected.started_at,
		  CASE WHEN selected.status = ? THEN selected.progress ELSE NULL END AS progress
		FROM (
		  SELECT candidate.task_id, COALESCE(MAX(CASE WHEN candidate.status = ? THEN candidate.id ELSE NULL END), MAX(candidate.id)) AS selected_id
		  FROM (?) AS candidate
		  JOIN tasks AS task_entity ON task_entity.id = candidate.task_id
		    AND task_entity.node_id = candidate.node_id_snapshot
		  WHERE candidate.task_id IN ? AND candidate.node_id_snapshot > ? AND candidate.status IN ?
		  GROUP BY candidate.task_id
		) AS active JOIN task_runs AS selected ON selected.id = active.selected_id`,
		model.TaskRunStatusRunning, model.TaskRunStatusRunning, candidates, ids, model.TaskRunNodeIDLegacyUnknown, model.TaskRunActiveStatuses()).Scan(&runs).Error; err != nil {
		return err
	}
	for _, run := range runs {
		row := byID[run.TaskID]
		row.HasActiveRun = true
		row.ActiveRunStatus = &run.Status
		if run.StartedAt != nil {
			started := run.StartedAt.UTC()
			row.ActiveStartedAt = &started
		}
		row.Progress = run.Progress
	}
	return nil
}

func hasTaskRunTable(ctx context.Context, db *gorm.DB) (bool, error) {
	return hasTaskTable(ctx, db, "task_runs")
}

func hasTaskTable(ctx context.Context, db *gorm.DB, table string) (bool, error) {
	if db == nil {
		return false, nil
	}
	switch db.Name() {
	case "postgres":
		// Resolve through PostgreSQL's search_path, just like the read query.
		var count int64
		if err := db.WithContext(ctx).Raw(`SELECT COUNT(*) FROM pg_catalog.pg_class WHERE oid = pg_catalog.to_regclass(?)`, table).Scan(&count).Error; err != nil {
			return false, err
		}
		return count > 0, nil
	default:
		var count int64
		if err := db.WithContext(ctx).Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&count).Error; err != nil {
			return false, err
		}
		return count > 0, nil
	}
}

// taskNodesVisible checks the primary node and all explicit v2 source nodes.
func taskNodesVisible(taskEntity model.Task, owned map[uint]struct{}) bool {
	ids, err := model.TaskNodeIDs(taskEntity)
	if err != nil {
		return false
	}
	for _, id := range ids {
		if _, ok := owned[id]; !ok {
			return false
		}
	}
	return true
}

func ownedTaskNodeSet(ids []uint) map[uint]struct{} {
	owned := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		owned[id] = struct{}{}
	}
	return owned
}

func taskReadQuery(db *gorm.DB, hasRuns, needOwnerFilter bool, userID uint) *gorm.DB {
	query := db.Model(&model.Task{}).Preload("Node").Preload("Policy")
	if !hasRuns {
		return query.Select("tasks.*")
	}
	finishedOrder := "candidate.finished_at"
	if db.Name() == "sqlite" {
		finishedOrder = model.SQLiteTaskTimeOrder(finishedOrder)
	}
	fields := "tasks.*, latest_finished_runs.id AS last_finished_run_id, latest_finished_runs.status AS last_finished_status, latest_finished_runs.created_at AS last_finished_created_at, latest_finished_runs.finished_at AS last_finished_at, latest_finished_runs.duration_ms AS last_duration_ms, latest_backup_run.id AS latest_run_id, latest_any_run.id AS latest_any_run_id, latest_backup_run.verify_status AS latest_verify_status, latest_backup_run.status AS latest_run_status"
	var scope string
	var args []any
	if needOwnerFilter {
		condition, params := model.TaskSourceOwnership("candidate.task_id", "candidate.id", userID)
		scope, args = " AND "+condition, params
		// latest_any_run is internal evidence for repair ordering. It must
		// still see hidden runs but must never supply response metadata.
		fields += `, (hidden_cache.status IS NOT NULL) AS hidden_status,
		 (hidden_cache.last_run_at IS NOT NULL) AS hidden_time,
		 (hidden_cache.last_error IS NOT NULL) AS hidden_error,
		 (hidden_cache.retry_count IS NOT NULL) AS hidden_retry,
		 (hidden_cache.verify_status IS NOT NULL) AS hidden_verification`
	}
	query = query.Select(fields).Joins(
		`LEFT JOIN task_runs AS latest_finished_runs ON latest_finished_runs.id = (
			SELECT candidate.id FROM task_runs AS candidate
			WHERE candidate.task_id = tasks.id
			  AND candidate.node_id_snapshot = tasks.node_id
			  AND candidate.node_id_snapshot > ?
			  AND candidate.finished_at IS NOT NULL
			  AND candidate.status IN ?
			  AND LOWER(TRIM(COALESCE(candidate.trigger_type, ''))) NOT IN ('restore', 'drill', 'migration')
			`+scope+` ORDER BY `+finishedOrder+` DESC, candidate.id DESC LIMIT 1
		)`, append([]any{model.TaskRunNodeIDLegacyUnknown, model.TaskRunTerminalStatuses()}, args...)...).Joins(
		`LEFT JOIN task_runs AS latest_any_run ON latest_any_run.id = (
			SELECT candidate.id FROM task_runs AS candidate
			WHERE candidate.task_id = tasks.id
			  AND LOWER(TRIM(COALESCE(candidate.trigger_type, ''))) NOT IN ('restore', 'drill', 'migration')
			ORDER BY candidate.id DESC LIMIT 1
		)`)
	return model.JoinTaskStatus(query, needOwnerFilter, userID, nil)
}

// List godoc
// @Summary      列出任务
// @Description  返回任务列表（分页）。has_queued_execution 表示尚未生成运行的排队定时执行。has_active_run 包含当前节点的 pending、running 和 retrying 执行，progress 仅在 running 时提供（包括 0）。
// @Tags         tasks
// @Security     Bearer
// @Produce      json
// @Param        page       query     int     false  "页码（默认 1）"
// @Param        page_size  query     int     false  "每页条数（默认 20，最大 100）"
// @Param        status     query     string  false  "任务状态过滤"
// @Param        node_id    query     int     false  "节点 ID 过滤"
// @Param        policy_id  query     int     false  "策略 ID 过滤"
// @Param        keyword     query     string  false  "关键字模糊搜索"
// @Param        sort        query     string  false  "排序字段（如 -recent_activity、-last_finished_at、-last_run_at、-created_at）"
// @Param        sort_by     query     string  false  "排序字段"
// @Param        sort_order  query     string  false  "排序方向（asc/desc）"
// @Success      200  {object}  handlers.PaginatedResponse{data=[]taskResponse}
// @Failure      401  {object}  handlers.Response
// @Router       /tasks [get]
func (h *TaskHandler) List(c *gin.Context) {
	ctx := c.Request.Context()

	status := strings.TrimSpace(c.Query("status"))
	var filterNodeID *uint
	if rawNodeID := strings.TrimSpace(c.Query("node_id")); rawNodeID != "" {
		if parsed, parseErr := strconv.ParseUint(rawNodeID, 10, 64); parseErr == nil {
			v := uint(parsed)
			filterNodeID = &v
		}
	}
	var filterPolicyID *uint
	if rawPolicyID := strings.TrimSpace(c.Query("policy_id")); rawPolicyID != "" {
		if parsed, parseErr := strconv.ParseUint(rawPolicyID, 10, 64); parseErr == nil {
			v := uint(parsed)
			filterPolicyID = &v
		}
	}
	keyword := strings.TrimSpace(c.Query("keyword"))

	pg := parsePagination(c, 100, "created_at", map[string]bool{
		"id": true, "created_at": true, "updated_at": true, "status": true, "name": true,
		"node_id": true, "policy_id": true, "last_run_at": true, "next_run_at": true,
		"last_finished_at": true, "recent_activity": true,
	})

	var total int64
	var responses []taskResponse
	allowPreview := h.canExposePreview(c)
	err := h.runTaskReadTx(ctx, func(tx *gorm.DB) error {
		nodeIDs, needFilter, err := ownershipNodeFilter(c, tx)
		if err != nil {
			return err
		}
		hasRuns, err := hasTaskRunTable(ctx, tx)
		if err != nil {
			return err
		}
		orderClause := resolveTaskListSort(c, hasRuns, tx.Name() == "sqlite")

		query := tx.WithContext(ctx).Model(&model.Task{}).Where("tasks.archived_at IS NULL")
		if needFilter {
			query = query.Where("tasks.node_id IN ?", nodeIDs)
			hidden, err := model.TaskIDsWithUnownedSources(tx.WithContext(ctx), nodeIDs)
			if err != nil {
				return err
			}
			if len(hidden) != 0 {
				query = query.Where("tasks.id NOT IN ?", hidden)
			}
		}
		if filterNodeID != nil {
			query = query.Where("tasks.node_id = ?", *filterNodeID)
		}
		if filterPolicyID != nil {
			query = query.Where("tasks.policy_id = ?", *filterPolicyID)
		}
		if keyword != "" {
			escaped := strings.NewReplacer("%", "\\%", "_", "\\_").Replace(keyword)
			fuzzyKeyword := "%" + escaped + "%"
			query = query.Where("tasks.name LIKE ? ESCAPE '\\' OR tasks.command LIKE ? ESCAPE '\\' OR tasks.rsync_source LIKE ? ESCAPE '\\' OR tasks.rsync_target LIKE ? ESCAPE '\\'", fuzzyKeyword, fuzzyKeyword, fuzzyKeyword, fuzzyKeyword)
		}

		// Use the same visibility rule for filtering, ordering and output. A
		// status filter must not reveal an otherwise hidden cached execution.
		const visibleStatus = model.VisibleTaskStatus
		const visibleLastRun = `(CASE WHEN hidden_cache.last_run_at IS NULL THEN tasks.last_run_at ELSE NULL END)`
		filterVisibleStatus := needFilter && hasRuns
		if status != "" && !filterVisibleStatus {
			query = query.Where("tasks.status = ?", status)
		}
		findQuery := taskReadQuery(query.Session(&gorm.Session{}), hasRuns, needFilter, middleware.CurrentUserID(c))
		if filterVisibleStatus {
			orderClause = strings.NewReplacer("tasks.status", visibleStatus, "tasks.last_run_at", visibleLastRun).Replace(orderClause)
			if status != "" {
				findQuery = findQuery.Where(visibleStatus+" = ?", status)
				query = findQuery.Session(&gorm.Session{})
			}
		}
		if err := query.Count(&total).Error; err != nil {
			return err
		}

		var tasks []taskReadRow
		offset := (pg.Page - 1) * pg.PageSize
		if err := findQuery.Order(orderClause).Offset(offset).Limit(pg.PageSize).Find(&tasks).Error; err != nil {
			return err
		}

		if err := projectTaskActivity(ctx, tx, tasks, hasRuns, needFilter, middleware.CurrentUserID(c)); err != nil {
			return err
		}
		if err := projectTaskDatabaseRepairs(ctx, tx, tasks); err != nil {
			return err
		}
		for i := range tasks {
			tasks[i].Node = tasks[i].Node.Sanitized()
		}
		responses = h.taskResponsesTx(ctx, tx, tasks)
		for i := range responses {
			redactTaskPreview(&responses[i], allowPreview)
		}
		return nil
	})
	if err != nil {
		respondInternalError(c, err)
		return
	}
	respondPaginated(c, responses, total, pg.Page, pg.PageSize)
}

// Get godoc
// @Summary      获取任务详情
// @Description  返回单个任务的详细信息。has_queued_execution 表示尚未生成运行的排队定时执行。has_active_run 包含当前节点的 pending、running 和 retrying 执行，progress 仅在 running 时提供（包括 0）。
// @Tags         tasks
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "任务 ID"
// @Success      200  {object}  handlers.Response{data=taskResponse}
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /tasks/{id} [get]
func (h *TaskHandler) Get(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	h.respondTaskSnapshot(c, id, "")
}

// A write response has the committed revision and omits read-only activity
// metadata, but must apply the same execution visibility as a fresh detail read.
func (h *TaskHandler) respondTaskSnapshot(c *gin.Context, id uint, committedRevision string) {
	ctx := c.Request.Context()
	allowPreview := h.canExposePreview(c)
	var response taskResponse
	notFound := false
	forbidden := false
	err := h.runTaskReadTx(ctx, func(tx *gorm.DB) error {
		nodeIDs, needFilter, err := ownershipNodeFilter(c, tx)
		if err != nil {
			if errors.Is(err, errUnknownRole) {
				forbidden = true
				return nil
			}
			return err
		}
		hasRuns, err := hasTaskRunTable(ctx, tx)
		if err != nil {
			return err
		}
		var row taskReadRow
		readQuery := taskReadQuery(tx.WithContext(ctx), hasRuns, needFilter, middleware.CurrentUserID(c)).Where("tasks.id = ?", id)
		if err := readQuery.First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				notFound = true
				return nil
			}
			return err
		}
		if needFilter && !taskNodesVisible(row.Task, ownedTaskNodeSet(nodeIDs)) {
			forbidden = true
			return nil
		}
		if committedRevision != "" && task.TaskRevision(row.Task) != committedRevision {
			return task.ErrTaskRevisionConflict
		}
		rows := []taskReadRow{row}
		if err := projectTaskActivity(ctx, tx, rows, hasRuns, needFilter, middleware.CurrentUserID(c)); err != nil {
			return err
		}
		if err := projectTaskDatabaseRepairs(ctx, tx, rows); err != nil {
			return err
		}
		row = rows[0]
		row.projectVerification()
		row.Node = row.Node.Sanitized()
		if committedRevision != "" {
			row.Progress = nil
			response = h.taskResponseWithMetaTx(ctx, tx, row.Task, nil)
		} else {
			response = h.taskResponseWithMetaTx(ctx, tx, row.Task, row.latestTerminalMeta())
			response.HasActiveRun = &row.HasActiveRun
			response.HasQueuedExecution = &row.HasQueuedExecution
			response.ActiveRunStatus = row.ActiveRunStatus
			response.ActiveStartedAt = row.ActiveStartedAt
			response.DatabaseRepair = row.DatabaseRepair
		}
		redactTaskPreview(&response, allowPreview)
		return nil
	})
	if errors.Is(err, task.ErrTaskRevisionConflict) {
		respondConflict(c, "任务已保存，随后发生变更，请刷新查看")
		return
	}
	if err != nil {
		respondInternalError(c, err)
		return
	}
	if forbidden {
		respondForbidden(c, "权限不足")
		return
	}
	if notFound {
		respondNotFound(c, "任务不存在")
		return
	}
	respondOK(c, response)
}

// Create godoc
// @Summary      创建任务
// @Description  创建新的运维任务
// @Tags         tasks
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        body  body      taskRequest  true  "创建任务请求"
// @Success      201   {object}  handlers.Response{data=taskResponse}
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      403   {object}  handlers.Response
// @Router       /tasks [post]
func (h *TaskHandler) Create(c *gin.Context) {
	var req taskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	if (strings.EqualFold(strings.TrimSpace(req.ExecutorType), backupsource.ExecutorType) || len(req.BackupSources) > 0) && middleware.CurrentRole(c) != "admin" {
		respondForbidden(c, "仅管理员可设置备份来源")
		return
	}
	var sourceJSON string
	if len(req.BackupSources) > 0 {
		cfg, err := backupsource.Decode(string(req.BackupSources))
		if err != nil {
			respondBadRequest(c, "无效的备份来源")
			return
		}
		sourceJSON, err = backupsource.Encode(cfg)
		if err != nil {
			respondBadRequest(c, "无效的备份来源")
			return
		}
	}

	if allowed, err := authorizeNodeOwnership(c, h.db, req.NodeID); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权访问该节点")
		return
	}

	var cronSpec string
	var cronSpecSet bool
	if req.CronSpec != nil {
		cronSpec = *req.CronSpec
		cronSpecSet = true
	}

	taskEntity, err := h.service().CreateTask(c.Request.Context(), task.CreateTaskInput{
		AutoLinkGrant:     taskAutoLinkGrant(c),
		Name:              req.Name,
		NodeID:            req.NodeID,
		PolicyID:          req.PolicyID,
		DependsOnTaskID:   req.DependsOnTaskID,
		Command:           req.Command,
		RsyncSource:       req.RsyncSource,
		RsyncTarget:       req.RsyncTarget,
		ExecutorType:      req.ExecutorType,
		ExecutorConfig:    req.ExecutorConfig,
		BackupSourcesJSON: sourceJSON,
		Enabled:           req.Enabled,
		CronSpec:          cronSpec,
		CronSpecSet:       cronSpecSet,
	})
	if err != nil {
		if task.IsTaskValidationError(err) {
			respondBadRequest(c, err.Error())
		} else {
			respondInternalError(c, err)
		}
		return
	}
	response := h.taskResponse(c.Request.Context(), taskEntity)
	redactTaskPreview(&response, h.canExposePreview(c))
	respondCreated(c, response)
}

// Update godoc
// @Summary      更新任务
// @Description  更新任务配置
// @Tags         tasks
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id    path      int          true  "任务 ID"
// @Param        body  body      TaskUpdateRequestSchema  true  "更新任务请求"
// @Success      200   {object}  handlers.Response{data=taskResponse}
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      403   {object}  handlers.Response
// @Failure      404   {object}  handlers.Response
// @Failure      409   {object}  handlers.Response
// @Failure      503   {object}  handlers.Response
// @Router       /tasks/{id} [put]
func (h *TaskHandler) Update(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var req taskUpdateRequest
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	input, err := parseTaskUpdateRequest(req)
	if err != nil {
		respondBadRequest(c, err.Error())
		return
	}
	if (input.BackupSourcesJSON != nil || input.ExecutorType != nil && strings.EqualFold(strings.TrimSpace(*input.ExecutorType), backupsource.ExecutorType)) && middleware.CurrentRole(c) != "admin" {
		respondForbidden(c, "仅管理员可设置备份来源")
		return
	}

	// An omitted node_id retains the locked task's current node. Authorization
	// still runs before the mutation, while the service revalidates all
	// references against its transaction snapshot.
	nodeID := uint(0)
	if input.NodeID != nil {
		nodeID = *input.NodeID
	} else {
		var current struct {
			NodeID uint `gorm:"column:node_id"`
		}
		if result := h.db.Model(&model.Task{}).Select("node_id").Where("id = ?", id).Limit(1).Find(&current); result.Error != nil {
			respondInternalError(c, result.Error)
			return
		} else if result.RowsAffected != 1 {
			respondNotFound(c, "任务不存在")
			return
		}
		nodeID = current.NodeID
	}
	if allowed, err := authorizeNodeOwnership(c, h.db, nodeID); err != nil {
		respondInternalError(c, err)
		return
	} else if !allowed {
		respondForbidden(c, "无权访问该节点")
		return
	}

	input.AutoLinkGrant = taskAutoLinkGrant(c)
	if middleware.CurrentRole(c) == "operator" {
		userID := middleware.CurrentUserID(c)
		input.AuthorizeNodes = func(ctx context.Context, repo repository.TaskRepository, previous, candidate model.Task) error {
			transaction, ok := repo.(interface{ TransactionDB() *gorm.DB })
			if !ok {
				return fmt.Errorf("task transaction authorization unavailable")
			}
			for _, entity := range []model.Task{previous, candidate} {
				allowed, err := model.TaskNodesOwned(transaction.TransactionDB().WithContext(ctx), entity, userID, true)
				if err != nil {
					return err
				}
				if !allowed {
					return task.ErrTaskNodeAccessDenied
				}
			}
			return nil
		}
	}
	taskEntity, err := h.service().UpdateTask(c.Request.Context(), id, input)
	if err != nil {
		if errors.Is(err, task.ErrTaskNodeAccessDenied) {
			respondForbidden(c, "无权访问该任务")
			return
		}
		if errors.Is(err, task.ErrTaskArchived) {
			respondConflict(c, "任务已归档，无法修改")
			return
		}
		if errors.Is(err, task.ErrTaskRevisionConflict) {
			respondConflict(c, "任务已被其他请求修改，请刷新后重试")
			return
		}
		if errors.Is(err, task.ErrTaskScheduleSyncUnavailable) {
			respondServiceUnavailable(c, "任务配置已保存，但定时调度暂不可用；服务恢复后将自动对账恢复，无需重复编辑")
			return
		}
		if task.IsTaskValidationError(err) {
			respondBadRequest(c, err.Error())
		} else {
			respondInternalError(c, err)
		}
		return
	}
	if middleware.CurrentRole(c) == "operator" {
		h.respondTaskSnapshot(c, id, task.TaskRevision(taskEntity))
		return
	}
	response := h.taskResponse(c.Request.Context(), taskEntity)
	redactTaskPreview(&response, h.canExposePreview(c))
	respondOK(c, response)
}

func taskAutoLinkGrant(c *gin.Context) func(context.Context, repository.TaskRepository, uint) error {
	actorID := uint(0)
	if middleware.CurrentRole(c) == "admin" {
		actorID = middleware.CurrentUserID(c)
	}
	return func(ctx context.Context, repo repository.TaskRepository, taskID uint) error {
		transaction, ok := repo.(interface{ TransactionDB() *gorm.DB })
		if !ok {
			return fmt.Errorf("task transaction authorization unavailable")
		}
		return backuprepository.SetAutoLinkGrantTx(ctx, transaction.TransactionDB(), taskID, actorID)
	}
}

// Delete godoc
// @Summary      归档任务
// @Description  归档指定任务并解除仓库链接（有活依赖或共享 Restic 仓库绑定依赖时拒绝）；不删除 Provider 字节
// @Tags         tasks
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "任务 ID"
// @Success      200  {object}  handlers.Response
// @Failure      400  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Failure      409  {object}  handlers.Response
// @Router       /tasks/{id} [delete]
func (h *TaskHandler) Delete(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	result, err := h.archiveService().Archive(archiveRequestContext(c), id)
	if err != nil {
		if errors.Is(err, task.ErrManualBackupForbidden) {
			respondForbidden(c, "无权访问该任务")
			return
		}
		if errors.Is(err, task.ErrTaskArchiveNotFound) {
			respondNotFound(c, "任务不存在")
			return
		}
		if errors.Is(err, task.ErrTaskArchiveHasDependents) {
			respondConflict(c, "该任务被其他任务依赖，请先解除依赖关系再删除")
			return
		}
		if errors.Is(err, task.ErrTaskArchiveSharedBinding) {
			respondConflict(c, "其他活动任务仍通过此任务访问共享 Restic 仓库，暂不能归档。只需停止定时备份时，请暂停此任务。")
			return
		}
		respondInternalError(c, err)
		return
	}
	respondOK(c, result)
}

// ValidateTaskTriggerQuery rejects malformed and ambiguous conditional requests
// before any trigger admission middleware can select an execution lane.
func ValidateTaskTriggerQuery() gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, err := parseTaskTriggerQuery(c.Request.URL.RawQuery); err != nil {
			respondBadRequest(c, "请求参数不合法")
			c.Abort()
			return
		}
		c.Next()
	}
}

func parseTaskTriggerQuery(raw string) (url.Values, error) {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return nil, err
	}
	linked, hasLinked := query["expected_linked_revision"]
	protected, hasProtected := query["expected_revision"]
	policyRevision, hasPolicyRevision := query["expected_policy_revision"]
	modes, hasMode := query["mode"]
	if hasLinked && (hasProtected || hasPolicyRevision || len(modes) != 1 || modes[0] != "backup") || hasProtected && (hasMode || hasLinked) || hasPolicyRevision && (!hasProtected || hasMode || hasLinked) {
		return nil, fmt.Errorf("incompatible trigger parameters")
	}
	for _, values := range [][]string{linked, protected, policyRevision} {
		if values == nil {
			continue
		}
		if len(values) != 1 {
			return nil, fmt.Errorf("invalid revision")
		}
		revision, err := task.ParseTaskRevision(values[0])
		if err != nil || revision.UnixNano() <= 0 {
			return nil, fmt.Errorf("invalid revision")
		}
	}
	return query, nil
}

// IsManualBackupTrigger also routes conditional requests to the handler for
// validation, so a malformed continuation cannot enter the protected trigger.
func IsManualBackupTrigger(c *gin.Context) bool {
	_, conditional := c.GetQuery("expected_linked_revision")
	return c.Query("mode") == "backup" || conditional
}

// Trigger godoc
// @Summary      手动触发任务
// @Description  立即手动触发任务执行，返回新创建的 run_id。mode=backup 尝试普通备份；需要保护的任务返回 STEP_UP_REQUIRED，客户端应通过默认模式完成二次验证和授权后重试。
// @Description  管理员可在 mode=backup 时传入关联后的任务版本，要求任务仍为已启用、空闲、无策略的普通旧版 Rsync 且存在活动仓库关联；版本或关联不再符合要求时返回 409。
// @Description  受保护流程可传 expected_revision；任务关联策略时必须同时传 expected_policy_revision，任务及策略版本未改变且策略启用时才触发。保留二次验证和凭据授权，不可与 mode 或 expected_linked_revision 同时使用。
// @Tags         tasks
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "任务 ID"
// @Param        mode query string false "使用 backup 尝试普通备份；省略或其他值使用受保护的触发流程"
// @Param        expected_linked_revision query string false "仅 mode=backup：关联后任务的规范十进制 revision，仅管理员可用"
// @Param        expected_revision query string false "仅受保护触发流程：任务的规范十进制 revision"
// @Param        expected_policy_revision query string false "仅与 expected_revision 同时使用：关联策略的规范十进制 policy_revision"
// @Success      202  {object}  handlers.Response
// @Failure      400  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      403  {object}  handlers.Response  "权限拒绝，或 data.error_code=STEP_UP_REQUIRED 的条件验证挑战"
// @Failure      409  {object}  handlers.Response  "任务版本、关联或状态已变化"
// @Router       /tasks/{id}/trigger [post]
func (h *TaskHandler) Trigger(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	query, queryErr := parseTaskTriggerQuery(c.Request.URL.RawQuery)
	if queryErr != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	revisions, conditional := query["expected_linked_revision"]
	protectedRevisions, protectedConditional := query["expected_revision"]
	if conditional && (middleware.CurrentRole(c) != "admin" || middleware.CurrentUserID(c) == 0) {
		respondForbidden(c, "仅管理员可继续执行关联任务")
		return
	}
	auditTask, hasAuditTask := h.loadTaskCredentialAuditContext(id)
	auditPurpose := taskCredentialAuditPurpose(auditTask, hasAuditTask)
	auditMetadata := taskCredentialAuditMetadata("manual", auditTask, hasAuditTask)
	nodeID := taskCredentialAuditNodeID(auditTask, hasAuditTask)

	var runID uint
	var err error
	if conditional {
		runID, err = h.service().TriggerLinkedManualBackup(c.Request.Context(), id, middleware.CurrentUserID(c), middleware.CurrentRole(c), revisions[0])
	} else if IsManualBackupTrigger(c) {
		runID, err = h.service().TriggerManualBackup(c.Request.Context(), id, middleware.CurrentUserID(c), middleware.CurrentRole(c))
	} else {
		policyRevision := ""
		revision := ""
		if protectedConditional {
			revision = protectedRevisions[0]
			if values := query["expected_policy_revision"]; len(values) != 0 {
				policyRevision = values[0]
			}
		}
		if middleware.CurrentRole(c) == "operator" {
			runID, err = h.service().TriggerTaskForActor(c.Request.Context(), id, middleware.CurrentUserID(c), middleware.CurrentRole(c), revision, policyRevision)
		} else if protectedConditional {
			runID, err = h.service().TriggerTaskAtRevision(c.Request.Context(), id, revision, policyRevision)
		} else {
			runID, err = h.service().TriggerTask(id)
		}
	}
	if err != nil {
		auditError := err.Error()
		if errors.Is(err, task.ErrManualBackupAdmissionUnavailable) {
			auditError = task.ErrManualBackupAdmissionUnavailable.Error()
		}
		writeCredentialAuditFromGin(c, h.db, credentialaudit.Event{
			Action:       "task.manual_trigger",
			Purpose:      auditPurpose,
			NodeID:       nodeID,
			TaskID:       credentialaudit.PtrUint(id),
			Outcome:      credentialaudit.OutcomeFailure,
			ErrorMessage: auditError,
			Metadata:     auditMetadata,
		})
		switch {
		case errors.Is(err, task.ErrManualBackupAdmissionUnavailable):
			respondInternalError(c, task.ErrManualBackupAdmissionUnavailable)
		case errors.Is(err, task.ErrManualBackupStepUpRequired):
			respondStepUpRequired(c, auth.StepUpActionTaskManualTrigger)
		case errors.Is(err, task.ErrManualBackupForbidden):
			respondForbidden(c, "无权触发任务")
		case errors.Is(err, task.ErrManualBackupLinkedConflict):
			respondConflict(c, "关联任务版本或状态已变化，请刷新后重试")
		case errors.Is(err, task.ErrTaskRevisionConflict):
			respondConflict(c, "任务版本已变化，请刷新后重试")
		default:
			respondBadRequest(c, err.Error())
		}
		return
	}
	writeCredentialAuditFromGin(c, h.db, credentialaudit.Event{
		Action:    "task.manual_trigger",
		Purpose:   auditPurpose,
		NodeID:    nodeID,
		TaskID:    credentialaudit.PtrUint(id),
		TaskRunID: credentialaudit.PtrUint(runID),
		Outcome:   credentialaudit.OutcomeSuccess,
		Metadata:  auditMetadata,
	})
	respondAccepted(c, gin.H{"message": "triggered", "run_id": runID})
}

// Cancel godoc
// @Summary      取消任务
// @Description  按任务 ID 取消当前活动执行和已排队的定时执行，保留后续定时计划。
// @Tags         tasks
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "任务 ID"
// @Success      200  {object}  handlers.Response
// @Failure      400  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Router       /tasks/{id}/cancel [post]
func (h *TaskHandler) Cancel(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var err error
	if middleware.CurrentRole(c) == "operator" {
		runner, ok := h.runner.(interface{ CancelForActor(uint, uint) error })
		if !ok {
			respondInternalError(c, fmt.Errorf("任务执行器不支持节点权限校验"))
			return
		}
		err = runner.CancelForActor(id, middleware.CurrentUserID(c))
	} else {
		err = h.runner.Cancel(id)
	}
	if errors.Is(err, task.ErrManualBackupForbidden) {
		respondForbidden(c, "无权访问该任务")
		return
	}
	if errors.Is(err, task.ErrManualBackupAdmissionUnavailable) {
		respondServiceUnavailable(c, "暂时无法确认任务权限")
		return
	}
	if err != nil {
		respondBadRequest(c, err.Error())
		return
	}
	respondMessage(c, "canceled")
}

// ReconcileLegacyRcloneWriteRequest records an explicit operator confirmation;
// identity and authorization are taken only from the authenticated request.
type ReconcileLegacyRcloneWriteRequest struct {
	TaskRunID     uint   `json:"task_run_id" binding:"required"`
	RemoteStopped bool   `json:"remote_stopped" binding:"required"`
	Reason        string `json:"reason" binding:"required,max=1024"`
}

// ReconcileLegacyRcloneWrite acknowledges remote quiescence, not backup validity.
// @Summary      协调旧版 Rclone 未知写入
// @Description  管理员确认远端已停止后，将暂停任务的指定 writing/unknown 代次标记为 dirty；不恢复调度、不执行备份、不放行旧代次恢复。
// @Tags         tasks
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id    path  int  true  "任务 ID"
// @Param        body  body  handlers.ReconcileLegacyRcloneWriteRequest  true  "明确的远端停止确认与原因"
// @Success      200   {object} handlers.Response
// @Failure      400   {object} handlers.Response
// @Failure      401   {object} handlers.Response
// @Failure      403   {object} handlers.Response
// @Failure      404   {object} handlers.Response
// @Failure      409   {object} handlers.Response
// @Failure      500   {object} handlers.Response
// @Router       /tasks/{id}/reconcile-legacy-rclone [post]
func (h *TaskHandler) ReconcileLegacyRcloneWrite(c *gin.Context) {
	if middleware.CurrentRole(c) != "admin" || middleware.CurrentUserID(c) == 0 {
		respondForbidden(c, "仅管理员可确认远端写入已停止")
		return
	}
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var req ReconcileLegacyRcloneWriteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "需提供执行记录 ID、明确的远端停止确认和不超过 1024 字符的原因")
		return
	}
	err := task.ReconcileLegacyRcloneWrite(c.Request.Context(), h.db, task.LegacyRcloneReconcileRequest{
		TaskID: id, TaskRunID: req.TaskRunID, RemoteStopped: req.RemoteStopped, Reason: req.Reason,
		Actor: credentialaudit.FromGin(c, credentialaudit.Event{}),
	})
	if err != nil {
		switch {
		case errors.Is(err, apperr.ErrValidation):
			respondBadRequest(c, err.Error())
		case errors.Is(err, apperr.ErrNotFound):
			respondNotFound(c, "任务或执行记录不存在")
		case errors.Is(err, apperr.ErrConflict):
			respondConflict(c, err.Error())
		default:
			respondInternalError(c, err)
		}
		return
	}
	respondMessage(c, "已确认远端停止；任务保持暂停，需完成新备份后才能恢复")
}

type TaskPauseRequest struct {
	CancelRunning bool `json:"cancel_running"`
}

// Pause 暂停任务调度。
// @Summary      暂停任务
// @Description  暂停任务的定时调度，可选是否取消当前运行
// @Tags         tasks
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id    path      int  true  "任务 ID"
// @Param        body  body      TaskPauseRequest  false  "可选：cancel_running=true 取消当前运行"
// @Success      200   {object}  handlers.Response
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      404   {object}  handlers.Response
// @Failure      409   {object}  handlers.Response  "已暂停，取消运行发生冲突"
// @Failure      500   {object}  handlers.Response
// @Failure      503   {object}  handlers.Response  "已暂停，取消运行暂不可用"
// @Router       /tasks/{id}/pause [post]
func (h *TaskHandler) Pause(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var req TaskPauseRequest
	_ = c.ShouldBindJSON(&req) // optional body
	var err error
	if middleware.CurrentRole(c) == "operator" {
		runner, ok := h.runner.(interface{ PauseForActor(uint, bool, uint) error })
		if !ok {
			respondInternalError(c, fmt.Errorf("任务执行器不支持节点权限校验"))
			return
		}
		err = runner.PauseForActor(id, req.CancelRunning, middleware.CurrentUserID(c))
	} else {
		err = h.runner.Pause(id, req.CancelRunning)
	}
	if err != nil {
		switch {
		case errors.Is(err, task.ErrManualBackupForbidden):
			respondForbidden(c, "无权访问该任务")
		case errors.Is(err, task.ErrPauseCancellationConflict):
			respondConflict(c, "任务已暂停，但取消当前运行发生冲突")
		case errors.Is(err, task.ErrPauseCancellationUnavailable):
			respondServiceUnavailable(c, "任务已暂停，但取消当前运行暂不可用")
		case errors.Is(err, gorm.ErrRecordNotFound):
			respondNotFound(c, "任务不存在")
		default:
			respondInternalError(c, err)
		}
		return
	}
	respondMessage(c, "paused")
}

// Resume 恢复任务调度。
// @Summary      恢复任务
// @Description  恢复已暂停任务的定时调度
// @Tags         tasks
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "任务 ID"
// @Success      200  {object}  handlers.Response
// @Failure      400  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Failure      409  {object}  handlers.Response
// @Router       /tasks/{id}/resume [post]
func (h *TaskHandler) Resume(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var err error
	if middleware.CurrentRole(c) == "operator" {
		runner, ok := h.runner.(interface{ ResumeForActor(uint, uint) error })
		if !ok {
			respondInternalError(c, fmt.Errorf("任务执行器不支持节点权限校验"))
			return
		}
		err = runner.ResumeForActor(id, middleware.CurrentUserID(c))
	} else {
		err = h.runner.Resume(id)
	}
	if err != nil {
		if errors.Is(err, task.ErrManualBackupForbidden) {
			respondForbidden(c, "无权访问该任务")
			return
		}
		if errors.Is(err, task.ErrTaskRevisionConflict) {
			respondConflict(c, "任务已被其他请求修改，请刷新后重试")
			return
		}
		if errors.Is(err, task.ErrTaskArchived) {
			respondConflict(c, "任务已归档，无法恢复")
			return
		}
		respondBadRequest(c, err.Error())
		return
	}
	respondMessage(c, "resumed")
}

// SkipNext 跳过 cron 任务的下一次执行。
// @Summary      跳过下次执行
// @Description  标记跳过 cron 任务的下一次定时执行
// @Tags         tasks
// @Security     Bearer
// @Produce      json
// @Param        id   path      int  true  "任务 ID"
// @Success      200  {object}  handlers.Response
// @Failure      400  {object}  handlers.Response
// @Failure      401  {object}  handlers.Response
// @Router       /tasks/{id}/skip-next [post]
func (h *TaskHandler) SkipNext(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var err error
	if middleware.CurrentRole(c) == "operator" {
		runner, ok := h.runner.(interface{ SetSkipNextForActor(uint, uint) error })
		if !ok {
			respondInternalError(c, fmt.Errorf("任务执行器不支持节点权限校验"))
			return
		}
		err = runner.SetSkipNextForActor(id, middleware.CurrentUserID(c))
	} else {
		err = h.runner.SetSkipNext(id)
	}
	if err != nil {
		if errors.Is(err, task.ErrManualBackupForbidden) {
			respondForbidden(c, "无权访问该任务")
			return
		}
		respondBadRequest(c, err.Error())
		return
	}
	respondMessage(c, "skip_next set")
}

// RestoreTaskRequest is the optional restore body; an empty target selects the default.
type RestoreTaskRequest struct {
	TargetPath string `json:"target_path"`
}

// validJSONUnicode rejects invalid UTF-8 and unpaired JSON surrogate escapes,
// which encoding/json would otherwise silently replace with U+FFFD.
func validJSONUnicode(raw []byte) bool {
	if !utf8.Valid(raw) {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			continue
		}
		i++
		if raw[i] != 'u' || i+4 >= len(raw) {
			continue
		}
		code, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if code >= 0xdc00 && code <= 0xdfff {
			return false
		}
		if code >= 0xd800 && code <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

func parseRestoreTargetPath(body []byte) (string, bool) {
	if !validJSONUnicode(body) {
		return "", false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return "", false
	}
	delim, ok := token.(json.Delim)
	if !ok || delim != '{' {
		return "", false
	}
	targetPath := ""
	seenTargetPath := false
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return "", false
		}
		key, ok := keyToken.(string)
		if !ok || key != "target_path" || seenTargetPath {
			return "", false
		}
		seenTargetPath = true
		valToken, err := decoder.Token()
		if err != nil {
			return "", false
		}
		val, ok := valToken.(string)
		if !ok {
			return "", false
		}
		targetPath = val
	}
	endToken, err := decoder.Token()
	if err != nil {
		return "", false
	}
	if endDelim, ok := endToken.(json.Delim); !ok || endDelim != '}' {
		return "", false
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return "", false
	}
	return targetPath, true
}

// Restore 触发备份恢复，将备份数据反向同步回源路径或指定的自定义路径。
// @Summary      触发备份恢复
// @Description  将备份数据反向同步回源路径或指定的自定义路径；请求体为空或仅含 target_path 字符串，最大 1 MiB。
// @Tags         tasks
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id    path      int     true   "任务 ID"
// @Param        body  body      RestoreTaskRequest  false  "可选：target_path 自定义恢复路径"
// @Success      200   {object}  handlers.Response
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Failure      409   {object}  handlers.Response
// @Router       /tasks/{id}/restore [post]
func (h *TaskHandler) Restore(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}

	targetPath := ""
	// 允许空 body（使用默认恢复路径），但拒绝非法 JSON、非字符串字段值、重复键或大小写变体键
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		const maxRestoreBodyBytes = 1 << 20
		bodyBytes, readErr := io.ReadAll(io.LimitReader(c.Request.Body, maxRestoreBodyBytes+1))
		if readErr != nil || len(bodyBytes) > maxRestoreBodyBytes {
			respondBadRequest(c, "请求参数不合法")
			return
		}
		trimmed := bytes.Trim(bodyBytes, " \t\r\n")
		if len(trimmed) > 0 {
			parsedTargetPath, valid := parseRestoreTargetPath(trimmed)
			if !valid {
				respondBadRequest(c, "请求参数不合法")
				return
			}
			targetPath = parsedTargetPath
		}
	}

	runID, err := h.runner.TriggerRestore(id, targetPath)
	if err != nil {
		writeCredentialAuditFromGin(c, h.db, credentialaudit.Event{
			Action:       "task.restore_trigger",
			Purpose:      sshutil.PurposeTaskRestore,
			TaskID:       credentialaudit.PtrUint(id),
			Outcome:      credentialaudit.OutcomeFailure,
			ErrorMessage: err.Error(),
			Metadata: map[string]any{
				"custom_target": strings.TrimSpace(targetPath) != "",
			},
		})
		if errors.Is(err, task.ErrTaskArchived) {
			respondConflict(c, "任务已归档，无法恢复")
			return
		}
		respondBadRequest(c, err.Error())
		return
	}

	writeCredentialAuditFromGin(c, h.db, credentialaudit.Event{
		Action:    "task.restore_trigger",
		Purpose:   sshutil.PurposeTaskRestore,
		TaskID:    credentialaudit.PtrUint(id),
		TaskRunID: credentialaudit.PtrUint(runID),
		Outcome:   credentialaudit.OutcomeSuccess,
		Metadata: map[string]any{
			"custom_target": strings.TrimSpace(targetPath) != "",
		},
	})

	respondOK(c, gin.H{
		"message": "restore triggered",
		"run_id":  runID,
	})
}

// BatchTriggerRevision specifies the confirmed task and optional policy revision.
type BatchTriggerRevision struct {
	TaskID                 uint   `json:"task_id" binding:"required"`
	ExpectedRevision       string `json:"expected_revision" binding:"required"`
	ExpectedPolicyRevision string `json:"expected_policy_revision,omitempty"`
}

// BatchTriggerRequest preserves the legacy ID-only request; revisions, when supplied,
// must describe exactly the same IDs and fence each reservation.
type BatchTriggerRequest struct {
	TaskIDs   []uint                 `json:"task_ids" binding:"required,min=1"`
	Revisions []BatchTriggerRevision `json:"revisions,omitempty"`
}

// BatchTrigger 批量触发任务执行。
// @Summary      批量触发任务
// @Description  批量手动触发多个任务执行。可选 revisions 为每个 task_id 提供 expected_revision 和关联策略的 expected_policy_revision；每项在运行预留时检查版本。省略 revisions 保留旧行为。
// @Tags         tasks
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        body  body      BatchTriggerRequest  true  "任务 ID 与可选版本数组"
// @Success      200   {object}  handlers.Response
// @Failure      400   {object}  handlers.Response
// @Failure      401   {object}  handlers.Response
// @Router       /tasks/batch-trigger [post]
func (h *TaskHandler) BatchTrigger(c *gin.Context) {
	var req struct {
		TaskIDs   []uint          `json:"task_ids" binding:"required,min=1"`
		Revisions json.RawMessage `json:"revisions"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	var revisions map[uint]task.BatchTriggerRevision
	if len(req.Revisions) != 0 {
		var items []BatchTriggerRevision
		if json.Unmarshal(req.Revisions, &items) != nil || len(items) != len(req.TaskIDs) {
			respondBadRequest(c, "请求参数不合法")
			return
		}
		revisions = make(map[uint]task.BatchTriggerRevision, len(items))
		for _, item := range items {
			revision, err := task.ParseTaskRevision(item.ExpectedRevision)
			if item.TaskID == 0 || err != nil || revision.UnixNano() <= 0 {
				respondBadRequest(c, "请求参数不合法")
				return
			}
			if item.ExpectedPolicyRevision != "" {
				policyRevision, err := task.ParseTaskRevision(item.ExpectedPolicyRevision)
				if err != nil || policyRevision.UnixNano() <= 0 {
					respondBadRequest(c, "请求参数不合法")
					return
				}
			}
			if _, exists := revisions[item.TaskID]; exists {
				respondBadRequest(c, "请求参数不合法")
				return
			}
			revisions[item.TaskID] = task.BatchTriggerRevision{ExpectedRevision: item.ExpectedRevision, ExpectedPolicyRevision: item.ExpectedPolicyRevision}
		}
		seen := make(map[uint]struct{}, len(req.TaskIDs))
		for _, id := range req.TaskIDs {
			if _, exists := revisions[id]; !exists {
				respondBadRequest(c, "请求参数不合法")
				return
			}
			if _, exists := seen[id]; exists {
				respondBadRequest(c, "请求参数不合法")
				return
			}
			seen[id] = struct{}{}
		}
	}

	// ownership 校验：operator 仅允许触发自己拥有的节点上的任务
	nodeIDs, needFilter, err := ownershipNodeFilter(c, h.db)
	if err != nil {
		respondInternalError(c, err)
		return
	}
	var allowedNodeIDSet map[uint]struct{}
	if needFilter {
		allowedNodeIDSet = make(map[uint]struct{}, len(nodeIDs))
		for _, nid := range nodeIDs {
			allowedNodeIDSet[nid] = struct{}{}
		}
	}

	results := make([]task.BulkTriggerResult, 0, len(req.TaskIDs))
	tasksToTrigger := make([]uint, 0, len(req.TaskIDs))
	successCount := 0
	failureCount := 0
	blockedCount := 0

	// Batch query to avoid N+1
	var tasks []model.Task
	if lookupErr := h.db.WithContext(c.Request.Context()).Select("id", "node_id", "executor_type", "backup_sources_json").Where("id IN ?", req.TaskIDs).Find(&tasks).Error; lookupErr != nil {
		respondInternalError(c, lookupErr)
		return
	}
	taskMap := make(map[uint]model.Task, len(tasks))
	for _, t := range tasks {
		taskMap[t.ID] = t
	}
	for _, tid := range req.TaskIDs {
		t, found := taskMap[tid]
		if !found {
			failureCount++
			results = append(results, task.BulkTriggerResult{TaskID: tid, Error: "任务不存在"})
			continue
		}
		if needFilter && !taskNodesVisible(t, allowedNodeIDSet) {
			blockedCount++
			results = append(results, task.BulkTriggerResult{TaskID: tid, Error: "无权操作该任务"})
			continue
		}
		tasksToTrigger = append(tasksToTrigger, tid)
	}

	if len(tasksToTrigger) > 0 && !EnforceStepUp(c, h.db, h.jwtManager, auth.StepUpActionTaskBatchTrigger, sshutil.PurposeTaskCommand, "task_bulk_run") {
		return
	}
	if len(tasksToTrigger) > 0 && !EnforceTaskBatchTriggerCredentialGrants(c, h.db, tasksToTrigger) {
		return
	}

	if len(tasksToTrigger) > 0 {
		svcResults := h.service().BulkTriggerTasksForActor(c.Request.Context(), tasksToTrigger, revisions, middleware.CurrentUserID(c), middleware.CurrentRole(c))
		for _, r := range svcResults {
			if r.Error != "" {
				failureCount++
			} else {
				successCount++
			}
			results = append(results, r)
		}
	}

	if len(tasksToTrigger) == 0 {
		writeCredentialAuditFromGin(c, h.db, credentialaudit.Event{
			Action:  "task.batch_trigger",
			Purpose: sshutil.PurposeTaskCommand,
			Outcome: credentialAuditNoExecutionOutcome(failureCount, blockedCount),
			Metadata: map[string]any{
				"stage":           "no_op",
				"requested_count": len(req.TaskIDs),
				"eligible_count":  0,
				"executed_count":  0,
				"failure_count":   failureCount,
				"blocked_count":   blockedCount,
				"no_op":           true,
			},
		})
		respondOK(c, gin.H{
			"results":       results,
			"total":         len(req.TaskIDs),
			"success_count": successCount,
		})
		return
	}

	writeCredentialAuditFromGin(c, h.db, credentialaudit.Event{
		Action:  "task.batch_trigger",
		Purpose: sshutil.PurposeTaskCommand,
		Outcome: credentialAuditOutcome(successCount, failureCount, blockedCount),
		Metadata: map[string]any{
			"task_count":    len(req.TaskIDs),
			"success_count": successCount,
			"failure_count": failureCount,
			"blocked_count": blockedCount,
			"purpose":       "mixed_task_trigger",
		},
	})

	respondOK(c, gin.H{
		"results":       results,
		"total":         len(req.TaskIDs),
		"success_count": successCount,
	})
}

// Logs godoc
// @Summary      获取任务日志
// @Description  返回任务的执行日志列表
// @Tags         tasks
// @Security     Bearer
// @Produce      json
// @Param        id        path      int     true   "任务 ID"
// @Param        level     query     string  false  "日志级别过滤"
// @Param        before_id query     int     false  "游标：返回此 ID 之前的日志"
// @Param        limit     query     int     false  "返回条数（默认 200，最大 500）"
// @Success      200  {object}  handlers.Response{data=[]model.TaskLog}
// @Failure      401  {object}  handlers.Response
// @Failure      404  {object}  handlers.Response
// @Router       /tasks/{id}/logs [get]
func (h *TaskHandler) Logs(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	var logs []model.TaskLog
	forbidden := false
	err := h.runTaskReadTx(ctx, func(tx *gorm.DB) error {
		query := tx.WithContext(ctx).Where("task_id = ?", id)
		if middleware.CurrentRole(c) == "operator" {
			var entity model.Task
			result := tx.WithContext(ctx).Select("id", "node_id", "executor_type", "backup_sources_json").Where("id = ?", id).Limit(1).Find(&entity)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 0 {
				forbidden = true
				return nil
			}
			allowed, err := model.TaskNodesOwned(tx.WithContext(ctx), entity, middleware.CurrentUserID(c), false)
			if err != nil {
				return err
			}
			if !allowed {
				forbidden = true
				return nil
			}
			liveCondition, liveArgs := model.TaskSourceOwnership("tasks.id", "", middleware.CurrentUserID(c))
			var visibleTaskCount int64
			if err := tx.WithContext(ctx).Model(&model.Task{}).Where("tasks.id = ?", id).Where(liveCondition, liveArgs...).Count(&visibleTaskCount).Error; err != nil {
				return err
			}
			if visibleTaskCount == 0 {
				forbidden = true
				return nil
			}
			condition, args := model.TaskSourceOwnership("task_runs.task_id", "task_runs.id", middleware.CurrentUserID(c))
			visibleRuns := tx.WithContext(ctx).Model(&model.TaskRun{}).Select("task_runs.id").Where("task_runs.task_id = ?", id).Where(condition, args...)
			visibleRuns = middleware.DrillRunVisibility(visibleRuns, "task_runs", middleware.CurrentUserID(c))
			query = query.Where("task_run_id IS NULL OR task_run_id IN (?)", visibleRuns)
		}
		if level := strings.TrimSpace(c.Query("level")); level != "" {
			query = query.Where("LOWER(level) = LOWER(?)", level)
		}
		if rawBeforeID := strings.TrimSpace(c.Query("before_id")); rawBeforeID != "" {
			if parsed, err := strconv.ParseUint(rawBeforeID, 10, 64); err == nil && parsed > 0 {
				query = query.Where("id < ?", parsed)
			}
		}
		limit := 200
		if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
			if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 && parsed <= 500 {
				limit = parsed
			}
		}
		return query.Order("id desc").Limit(limit).Find(&logs).Error
	})
	if err != nil {
		respondInternalError(c, err)
		return
	}
	if forbidden {
		respondForbidden(c, "无权访问该任务")
		return
	}
	respondOK(c, sanitizeTaskLogsForResponse(logs))
}

func (h *TaskHandler) loadTaskCredentialAuditContext(taskID uint) (model.Task, bool) {
	if h == nil || h.db == nil || taskID == 0 {
		return model.Task{}, false
	}
	var task model.Task
	if err := h.db.Select("id", "node_id", "policy_id", "executor_type", "source").First(&task, taskID).Error; err != nil {
		return model.Task{}, false
	}
	return task, true
}

func taskCredentialAuditNodeID(task model.Task, ok bool) *uint {
	if !ok {
		return nil
	}
	return credentialaudit.PtrUint(task.NodeID)
}

func taskCredentialAuditPurpose(task model.Task, ok bool) string {
	if !ok {
		return sshutil.PurposeTaskCommand
	}
	switch strings.TrimSpace(strings.ToLower(task.ExecutorType)) {
	case "command":
		if strings.TrimSpace(task.Source) == "batch" {
			return sshutil.PurposeBatchCommand
		}
		return sshutil.PurposeTaskCommand
	case "rsync", "restic", "rclone", backupsource.ExecutorType:
		return sshutil.PurposeTaskBackup
	default:
		return sshutil.PurposeTaskCommand
	}
}

func taskCredentialAuditMetadata(triggerType string, task model.Task, ok bool) map[string]any {
	metadata := map[string]any{
		"trigger_type": triggerType,
	}
	if !ok {
		return metadata
	}
	metadata["executor_type"] = strings.TrimSpace(strings.ToLower(task.ExecutorType))
	if strings.TrimSpace(task.Source) != "" {
		metadata["source"] = strings.TrimSpace(task.Source)
	}
	if task.PolicyID != nil && *task.PolicyID != 0 {
		metadata["policy_id"] = *task.PolicyID
	}
	return metadata
}

func resolveTaskListSort(c *gin.Context, hasTaskRunTable, sqlite bool) string {
	if rawSort := strings.TrimSpace(c.Query("sort")); rawSort != "" {
		field, direction, ok := parseTaskSortFieldAndDirection(rawSort)
		if !ok {
			return "tasks.created_at desc, tasks.id desc"
		}
		return buildTaskSortSQL(field, direction, hasTaskRunTable, sqlite)
	}
	rawSortBy := strings.ToLower(strings.TrimSpace(c.Query("sort_by")))
	rawSortOrder := strings.TrimSpace(c.Query("sort_order"))
	if rawSortBy != "" || rawSortOrder != "" {
		field := rawSortBy
		if field == "" {
			field = "created_at"
		}
		direction := normalizeSortDirection(rawSortOrder, "desc")
		orderClause := buildTaskSortSQL(field, direction, hasTaskRunTable, sqlite)
		if orderClause == "tasks.created_at desc, tasks.id desc" && direction == "asc" {
			return "tasks.created_at asc, tasks.id desc"
		}
		return orderClause
	}
	return "tasks.created_at desc, tasks.id desc"
}

func parseTaskSortFieldAndDirection(raw string) (string, string, bool) {
	field := strings.ToLower(strings.TrimSpace(raw))
	if field == "" {
		return "", "", false
	}

	direction := "asc"
	if strings.HasPrefix(field, "-") {
		direction = "desc"
		field = strings.TrimPrefix(field, "-")
	}

	switch {
	case strings.Contains(field, ":"):
		parts := strings.SplitN(field, ":", 2)
		field = strings.TrimSpace(parts[0])
		direction = normalizeSortDirection(parts[1], direction)
	case strings.Contains(field, " "):
		parts := strings.Fields(field)
		if len(parts) > 0 {
			field = parts[0]
		}
		if len(parts) > 1 {
			direction = normalizeSortDirection(parts[1], direction)
		}
	case strings.HasSuffix(field, "_desc"):
		field = strings.TrimSuffix(field, "_desc")
		direction = "desc"
	case strings.HasSuffix(field, "_asc"):
		field = strings.TrimSuffix(field, "_asc")
		direction = "asc"
	}

	if direction != "desc" {
		direction = "asc"
	}
	return field, direction, true
}

func buildTaskSortSQL(field, direction string, hasTaskRunTable, sqlite bool) string {
	const defaultOrder = "tasks.created_at desc, tasks.id desc"
	if direction != "desc" {
		direction = "asc"
	}
	switch field {
	case "id":
		return fmt.Sprintf("tasks.id %s", direction)
	case "name", "status", "node_id", "policy_id", "created_at", "updated_at":
		return fmt.Sprintf("tasks.%s %s, tasks.id desc", field, direction)
	case "last_run_at", "next_run_at":
		return fmt.Sprintf(
			"CASE WHEN tasks.%s IS NULL THEN 1 ELSE 0 END ASC, tasks.%s %s, tasks.created_at DESC, tasks.id DESC",
			field, field, direction,
		)
	case "last_finished_at", "recent_activity":
		finished := "latest_finished_runs.finished_at"
		lastRun := "tasks.last_run_at"
		if sqlite {
			finished = model.SQLiteTaskTimeOrder(finished)
			lastRun = model.SQLiteTaskTimeOrder(lastRun)
		}
		if !hasTaskRunTable {
			return fmt.Sprintf(
				"CASE WHEN tasks.last_run_at IS NULL THEN 1 ELSE 0 END ASC, %s %s, tasks.created_at DESC, tasks.id DESC",
				lastRun, direction,
			)
		}
		if field == "last_finished_at" {
			return fmt.Sprintf(
				"CASE WHEN latest_finished_runs.finished_at IS NULL THEN 1 ELSE 0 END ASC, %s %s, CASE WHEN tasks.last_run_at IS NULL THEN 1 ELSE 0 END ASC, %s DESC, tasks.created_at DESC, tasks.id DESC",
				finished, direction, lastRun,
			)
		}
		activityExpr := fmt.Sprintf("CASE WHEN latest_finished_runs.finished_at IS NOT NULL AND (tasks.last_run_at IS NULL OR %s >= %s) THEN %s ELSE %s END", finished, lastRun, finished, lastRun)
		return fmt.Sprintf(
			"CASE WHEN latest_finished_runs.finished_at IS NULL AND tasks.last_run_at IS NULL THEN 1 ELSE 0 END ASC, (%s) %s, tasks.created_at DESC, tasks.id DESC",
			activityExpr, direction,
		)
	default:
		return defaultOrder
	}
}

func normalizeSortDirection(raw string, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "asc", "ascending":
		return "asc"
	case "desc", "descending":
		return "desc"
	default:
		return fallback
	}
}
