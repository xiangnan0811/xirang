package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	backupruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/middleware"

	"github.com/gin-gonic/gin"
)

// GuidedRecoveryHandlerService supplies owner-scoped reads and the existing
// Recovery authorization boundary. PlanLaunchDigest must re-read the exact
// frozen selection for the owned guided plan, and return a digest only when
// that selection is currently recognized as supported for automatic launch.
type GuidedRecoveryHandlerService interface {
	ResolveGuidedWholePointEntryIDs(context.Context, catalog.AuthorizationScope, string, string, string) ([]string, error)
	DetectGuidedRecoveryLaunch(context.Context, content.DeliveryActor, content.DeliverySession, string, string, string, []string) (backupruntime.GuidedRecoveryLaunchDetection, error)
	PlanLaunchDigest(context.Context, content.DeliveryActor, content.DeliverySession, string, bool) (string, error)
	GuidedStartIntentDigest(context.Context, recovery.GuidedStartRequest) (string, error)
	LookupGuidedStartReplay(context.Context, recovery.GuidedStartRequest, bool) (recovery.GuidedStartResult, bool, error)
	StartGuidedRecovery(context.Context, recovery.GuidedStartRequest) (recovery.GuidedStartResult, error)
	GetGuidedJob(context.Context, uint, string) (*string, error)
	GetControlledJob(context.Context, uint, string) (*string, error)
	GetGuidedDelivery(context.Context, uint, string) (backupruntime.GuidedRecoveryDeliveryView, error)
}

type GuidedRecoveryHandler struct {
	operations RecoveryOperationsHandlerService
	lifecycle  RecoveryLifecycleHandlerService
	jwtManager *auth.JWTManager
	service    GuidedRecoveryHandlerService
}

func NewGuidedRecoveryHandler(operations RecoveryOperationsHandlerService, lifecycle RecoveryLifecycleHandlerService, jwtManager *auth.JWTManager, service GuidedRecoveryHandlerService) *GuidedRecoveryHandler {
	return &GuidedRecoveryHandler{operations: operations, lifecycle: lifecycle, jwtManager: jwtManager, service: service}
}

// A nil slice means the field was omitted; explicit null is not omission.
type guidedEntryIDs []string

func (ids *guidedEntryIDs) UnmarshalJSON(data []byte) error {
	var value []string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value == nil {
		return errors.New("null selection")
	}
	*ids = value
	return nil
}

type guidedRecoverySourcePayload struct {
	SchemaVersion       int            `json:"schema_version" binding:"required" minimum:"1" maximum:"1"`
	RepositoryID        string         `json:"repository_id" binding:"required"`
	RecoveryPointID     string         `json:"recovery_point_id" binding:"required"`
	CatalogGenerationID string         `json:"catalog_generation_id" binding:"required"`
	EntryIDs            guidedEntryIDs `json:"entry_ids,omitempty" swaggertype:"array,string"`
}

type guidedDatabaseTarget struct {
	TargetNodeID        uint   `json:"target_node_id"`
	AbsoluteDestination string `json:"absolute_destination"`
	present             bool
}

func (target *guidedDatabaseTarget) UnmarshalJSON(data []byte) error {
	type raw guidedDatabaseTarget
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*raw)(target)); err != nil {
		return err
	}
	target.present = true
	return nil
}

type guidedRecoveryCreatePayload struct {
	DatabaseTarget guidedDatabaseTarget `json:"database_target,omitempty"`
	guidedRecoverySourcePayload
	TargetNodeID        uint   `json:"target_node_id" binding:"required"`
	TargetRootID        string `json:"target_root_id,omitempty"`
	AbsoluteDestination string `json:"absolute_destination,omitempty"`
}

type guidedRecoveryManagement string

func (management *guidedRecoveryManagement) UnmarshalJSON(data []byte) error {
	var value *string
	if err := json.Unmarshal(data, &value); err != nil || value == nil {
		return errors.New("invalid management")
	}
	*management = guidedRecoveryManagement(*value)
	return nil
}

type guidedDatabaseScope string

func (scope *guidedDatabaseScope) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil || (value != "database" && value != "cluster") {
		return errors.New("invalid database scope")
	}
	*scope = guidedDatabaseScope(value)
	return nil
}

type guidedRecoveryStartPayload struct {
	SchemaVersion        int                      `json:"schema_version" binding:"required" minimum:"1" maximum:"1"`
	ExpectedPlanRevision string                   `json:"expected_plan_revision" binding:"required"`
	PreflightID          string                   `json:"preflight_id" binding:"required"`
	Destination          string                   `json:"destination" binding:"required"`
	StartAfterRestore    *bool                    `json:"start_after_restore" binding:"required"`
	Management           guidedRecoveryManagement `json:"management,omitempty" enums:"engine,compose" swaggertype:"string"`
	DatabaseScope        guidedDatabaseScope      `json:"database_scope,omitempty" enums:"database,cluster" swaggertype:"string"`
}

type guidedRecoveryLaunchOptionsResponse struct {
	SchemaVersion int                   `json:"schema_version"`
	Status        recoverylaunch.Status `json:"status" enums:"supported,unrecognized,unsupported"`
	Method        string                `json:"method,omitempty" enums:"docker_compose,postgres_cluster"`
}

type guidedRecoveryScanPendingResponse struct {
	SchemaVersion    int    `json:"schema_version" binding:"required" minimum:"1" maximum:"1"`
	Status           string `json:"status" binding:"required" enums:"scan_pending"`
	PollAfterSeconds int    `json:"poll_after_seconds" binding:"required" minimum:"1" maximum:"30"`
}

type guidedRecoveryIntentResponse struct {
	SchemaVersion int    `json:"schema_version"`
	IntentDigest  string `json:"intent_digest"`
}

type guidedRecoveryStartResponse struct {
	SchemaVersion int    `json:"schema_version"`
	PlanID        string `json:"plan_id"`
	JobID         string `json:"job_id"`
	Replay        bool   `json:"replay"`
}

type guidedRecoveryJobResponse struct {
	SchemaVersion int     `json:"schema_version"`
	PlanID        string  `json:"plan_id"`
	JobID         *string `json:"job_id"`
}

type guidedRecoveryAuthority struct {
	actor   content.DeliveryActor
	session content.DeliverySession
}

func guidedRecoveryRequest(c *gin.Context, method, template string, jsonBody bool) bool {
	if c == nil || c.Request == nil || c.Request.URL == nil || c.Request.Method != method ||
		c.FullPath() != template || c.Request.URL.RawQuery != "" ||
		(jsonBody && !backupRecoveryAuthorizationJSONContentType(c.Request)) {
		if c != nil {
			respondBadRequest(c, "请求参数不合法")
		}
		return false
	}
	return true
}

func guidedRecoveryCurrentAuthority(c *gin.Context) (guidedRecoveryAuthority, bool) {
	requesterID, role := middleware.CurrentUserID(c), middleware.CurrentRole(c)
	binding, ok := middleware.CurrentSessionBinding(c)
	if !ok || !backupRecoveryAuthorizationSession(binding, requesterID, role, time.Now().UTC()) ||
		!backupRecoveryAuthorizationOpaqueID(binding.JTI) {
		respondForbidden(c, "权限不足")
		return guidedRecoveryAuthority{}, false
	}
	return guidedRecoveryAuthority{
		actor: content.DeliveryActor{UserID: requesterID, Username: c.GetString(middleware.CtxUsername), Role: role},
		session: content.DeliverySession{JTI: binding.JTI, UserID: binding.UserID, Role: binding.Role,
			TokenVersion: binding.TokenVersion, ExpiresAt: binding.ExpiresAt.UTC()},
	}, true
}

func guidedRecoveryDecode(c *gin.Context, target any, limit int64) bool {
	if err := decodeStrictBackupRecoveryJSON(c, target, limit); err != nil {
		if errors.Is(err, errBackupRecoveryBodyTooLarge) {
			respondPayloadTooLarge(c, "恢复请求超过允许范围")
		} else {
			respondBadRequest(c, "请求参数不合法")
		}
		return false
	}
	return true
}

func validGuidedSource(source guidedRecoverySourcePayload) bool {
	if source.SchemaVersion != 1 || !backupRecoveryAuthorizationOpaqueID(source.RepositoryID) ||
		!backupRecoveryAuthorizationOpaqueID(source.RecoveryPointID) || !backupRecoveryAuthorizationOpaqueID(source.CatalogGenerationID) ||
		(source.EntryIDs != nil && (len(source.EntryIDs) == 0 || len(source.EntryIDs) > recovery.MaxRecoverySelectionItems)) {
		return false
	}
	seen := make(map[string]struct{}, len(source.EntryIDs))
	for _, id := range source.EntryIDs {
		if backupasset.ValidateAssetRef(backupasset.AssetRef{RecoveryPointID: source.RecoveryPointID, EntryID: id}) != nil {
			return false
		}
		if _, exists := seen[id]; exists {
			return false
		}
		seen[id] = struct{}{}
	}
	return true
}

func (handler *GuidedRecoveryHandler) selection(c *gin.Context, authority guidedRecoveryAuthority, source guidedRecoverySourcePayload) ([]string, bool) {
	if source.EntryIDs != nil {
		return source.EntryIDs, true
	}
	ids, err := handler.service.ResolveGuidedWholePointEntryIDs(c.Request.Context(), catalog.AuthorizationScope{Role: authority.actor.Role, UserID: authority.actor.UserID}, source.RepositoryID, source.RecoveryPointID, source.CatalogGenerationID)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return nil, false
	}
	if len(ids) > recovery.MaxRecoverySelectionItems {
		respondPayloadTooLarge(c, "恢复请求超过允许范围")
		return nil, false
	}
	if len(ids) > 0 {
		resolved := source
		resolved.EntryIDs = ids
		if !validGuidedSource(resolved) {
			respondBackupRecoverySanitizedInternalError(c)
			return nil, false
		}
	}
	return ids, true
}

// LaunchOptions reports whether automatic start is recognized for the selected data.
// @Summary      检查恢复数据的启动选项
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        body body guidedRecoverySourcePayload true "recovery source"
// @Success      200 {object} handlers.Response{data=guidedRecoveryLaunchOptionsResponse}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      409 {object} handlers.Response
// @Failure      413 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      500 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-plans/guided/launch-options [post]
func (handler *GuidedRecoveryHandler) LaunchOptions(c *gin.Context) {
	if !guidedRecoveryRequest(c, http.MethodPost, "/api/v1/recovery-plans/guided/launch-options", true) {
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
	var source guidedRecoverySourcePayload
	if !guidedRecoveryDecode(c, &source, maxBackupRecoveryCreatePlanBodyBytes) {
		return
	}
	if len(source.EntryIDs) > recovery.MaxRecoverySelectionItems {
		respondPayloadTooLarge(c, "恢复请求超过允许范围")
		return
	}
	if !validGuidedSource(source) {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	ids, ok := handler.selection(c, authority, source)
	if !ok {
		return
	}
	if len(ids) == 0 {
		respondOK(c, guidedRecoveryLaunchOptionsResponse{SchemaVersion: 1, Status: recoverylaunch.Unrecognized})
		return
	}
	result, err := handler.service.DetectGuidedRecoveryLaunch(c.Request.Context(), authority.actor, authority.session, source.RepositoryID, source.RecoveryPointID, source.CatalogGenerationID, ids)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	response := guidedRecoveryLaunchOptionsResponse{SchemaVersion: 1, Status: result.Status}
	switch result.Status {
	case recoverylaunch.Supported:
		if (result.Method != recoverylaunch.DockerCompose && result.Method != "postgres_cluster") || !guidedRecoveryDigest(result.ManifestDigest) {
			respondBackupRecoverySanitizedInternalError(c)
			return
		}
		response.Method = result.Method
	case recoverylaunch.Unrecognized, recoverylaunch.Unsupported:
		if result.Method != "" {
			respondBackupRecoverySanitizedInternalError(c)
			return
		}
	default:
		respondBackupRecoverySanitizedInternalError(c)
		return
	}
	respondOK(c, response)
}

// CreatePlan creates an isolated, conflict-failing guided plan.
// @Summary      创建引导恢复计划
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        Idempotency-Key header string true "idempotency key"
// @Param        body body guidedRecoveryCreatePayload true "Provide either target_root_id or absolute_destination. An absolute destination requires a node with no registered restore locations."
// @Success      201 {object} handlers.Response{data=recovery.RecoveryPlanView}
// @Success      202 {object} handlers.Response{data=guidedRecoveryScanPendingResponse}
// @Header       202 {integer} Retry-After "Seconds before retrying the same plan request"
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      409 {object} handlers.Response
// @Failure      413 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      500 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-plans/guided [post]
func (handler *GuidedRecoveryHandler) CreatePlan(c *gin.Context) {
	if !guidedRecoveryRequest(c, http.MethodPost, recovery.GuidedPlanEndpoint, true) {
		return
	}
	if handler == nil || handler.service == nil || handler.operations == nil || handler.lifecycle == nil {
		respondServiceUnavailable(c, "恢复服务暂不可用")
		return
	}
	authority, ok := guidedRecoveryCurrentAuthority(c)
	if !ok {
		return
	}
	key, ok := backupRecoveryAuthorizationIdempotencyKey(c.Request)
	if !ok {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	var payload guidedRecoveryCreatePayload
	if !guidedRecoveryDecode(c, &payload, maxBackupRecoveryCreatePlanBodyBytes) {
		return
	}
	if len(payload.EntryIDs) > recovery.MaxRecoverySelectionItems {
		respondPayloadTooLarge(c, "恢复请求超过允许范围")
		return
	}
	if !validGuidedSource(payload.guidedRecoverySourcePayload) || payload.TargetNodeID == 0 ||
		(payload.TargetRootID == "") == (payload.AbsoluteDestination == "") ||
		(payload.TargetRootID != "" && (len(payload.TargetRootID) > 128 || strings.TrimSpace(payload.TargetRootID) != payload.TargetRootID)) ||
		(payload.AbsoluteDestination != "" && !recovery.ValidGuidedAbsoluteDestination(payload.AbsoluteDestination)) {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	y := payload.DatabaseTarget
	if y.present && (payload.EntryIDs != nil || payload.AbsoluteDestination == "" || y.TargetNodeID == 0 || y.TargetNodeID == payload.TargetNodeID || !recovery.ValidGuidedAbsoluteDestination(y.AbsoluteDestination)) {
		respondBadRequest(c, "数据库目标必须是另一台节点上的新目录，并选择完整恢复点")
		return
	}
	ids, ok := handler.selection(c, authority, payload.guidedRecoverySourcePayload)
	if !ok {
		return
	}
	if len(ids) == 0 {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	created, err := handler.operations.CreatePlan(c.Request.Context(), recovery.CreatePlanIntentRequest{
		DatabaseTarget: guidedDatabaseIntent(handler, authority, payload, ids),
		RequesterID:    authority.actor.UserID, Endpoint: recovery.GuidedPlanEndpoint, IdempotencyKey: key,
		RepositoryID: payload.RepositoryID, RecoveryPointID: payload.RecoveryPointID, CatalogGenerationID: payload.CatalogGenerationID,
		EntryIDs: ids, TargetMode: recovery.TargetModeIsolated, TargetNodeID: payload.TargetNodeID,
		TargetRootID: payload.TargetRootID, AbsoluteDestination: payload.AbsoluteDestination, ConflictPolicy: recovery.ConflictFailOnConflict,
	})
	if errors.Is(err, recovery.ErrGuidedScanPending) {
		c.Header("Retry-After", "5")
		respondAccepted(c, guidedRecoveryScanPendingResponse{SchemaVersion: 1, Status: "scan_pending", PollAfterSeconds: 5})
		return
	}
	if err != nil {
		// Only disclose closed target checks during authorized plan creation.
		_, reason := recovery.PreflightFailureDetail(err)
		if errors.Is(err, recovery.ErrRecoveryTargetUnavailable) && (reason == "target_permission" || reason == "target_protected") {
			respondConflictData(c, "目标目录不符合恢复条件", map[string]any{
				"reason": map[string]any{"code": reason, "params": map[string]string{}},
			})
			return
		}
		respondGuidedRecoveryError(c, err)
		return
	}
	if !backupRecoveryAuthorizationOpaqueID(created.PlanID) || !created.State.Valid() {
		respondBackupRecoverySanitizedInternalError(c)
		return
	}
	view, err := handler.lifecycle.GetPlan(c.Request.Context(), authority.actor.UserID, created.PlanID)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	if view.SchemaVersion != 1 || view.ID != created.PlanID || !view.State.Valid() {
		respondBackupRecoverySanitizedInternalError(c)
		return
	}
	respondCreated(c, view)
}

func guidedDatabaseIntent(handler *GuidedRecoveryHandler, authority guidedRecoveryAuthority, payload guidedRecoveryCreatePayload, ids []string) *recovery.GuidedDatabaseTarget {
	y := payload.DatabaseTarget
	if !y.present {
		return nil
	}
	return &recovery.GuidedDatabaseTarget{NodeID: y.TargetNodeID, Directory: y.AbsoluteDestination, Resolve: func(ctx context.Context) (recovery.GuidedSplitSource, error) {
		detection, err := handler.service.DetectGuidedRecoveryLaunch(ctx, authority.actor, authority.session, payload.RepositoryID, payload.RecoveryPointID, payload.CatalogGenerationID, ids)
		if err != nil {
			return recovery.GuidedSplitSource{}, err
		}
		if detection.Status != recoverylaunch.Supported || detection.Method != recoverylaunch.DockerCompose || detection.SplitPlan == nil {
			return recovery.GuidedSplitSource{}, recovery.ErrSplitTargetUnavailable
		}
		return recovery.GuidedSplitSource{Plan: *detection.SplitPlan, Clients: detection.SplitClients, Entries: detection.SplitEntries, ManifestDigest: detection.ManifestDigest}, nil
	}}
}

func (handler *GuidedRecoveryHandler) startRequest(c *gin.Context, template string, startAfterRestore *bool) (recovery.GuidedStartRequest, bool) {
	if !guidedRecoveryRequest(c, http.MethodPost, template, true) {
		return recovery.GuidedStartRequest{}, false
	}
	if handler == nil || handler.service == nil || handler.jwtManager == nil {
		respondServiceUnavailable(c, "恢复服务暂不可用")
		return recovery.GuidedStartRequest{}, false
	}
	authority, ok := guidedRecoveryCurrentAuthority(c)
	if !ok {
		return recovery.GuidedStartRequest{}, false
	}
	planID, idOK := backupAssetOpaqueParam(c, "id")
	key, keyOK := backupRecoveryAuthorizationIdempotencyKey(c.Request)
	if !idOK || !keyOK {
		respondBadRequest(c, "请求参数不合法")
		return recovery.GuidedStartRequest{}, false
	}
	var payload guidedRecoveryStartPayload
	if !guidedRecoveryDecode(c, &payload, maxBackupRecoveryAuthorizationBodyBytes) {
		return recovery.GuidedStartRequest{}, false
	}
	revision, revisionOK := backupRecoveryAuthorizationRevision(payload.ExpectedPlanRevision)
	if payload.SchemaVersion != 1 || !revisionOK || !backupRecoveryAuthorizationOpaqueID(payload.PreflightID) || payload.StartAfterRestore == nil || !recovery.ValidGuidedRecoveryDestination(payload.Destination) || (payload.Management != "" && payload.Management != "engine" && payload.Management != "compose") {
		respondBadRequest(c, "请求参数不合法")
		return recovery.GuidedStartRequest{}, false
	}
	clusterOnly := payload.DatabaseScope == "cluster" && !*payload.StartAfterRestore && payload.Management == ""
	if !clusterOnly && payload.DatabaseScope != "" && (!*payload.StartAfterRestore || payload.Management != "compose") {
		respondBadRequest(c, "数据库恢复范围不合法")
		return recovery.GuidedStartRequest{}, false
	}
	request := recovery.GuidedStartRequest{
		RequesterID: authority.actor.UserID, JWTManager: handler.jwtManager, PlanID: planID,
		DatabaseScope:        string(payload.DatabaseScope),
		Session:              recovery.RecoveryAuthorizationSession{JTI: authority.session.JTI, UserID: authority.session.UserID, Role: authority.session.Role, TokenVersion: authority.session.TokenVersion, ExpiresAt: authority.session.ExpiresAt},
		ExpectedPlanRevision: revision, PreflightID: payload.PreflightID, IdempotencyKey: key, Destination: payload.Destination, Management: string(payload.Management),
	}
	if clusterOnly {
		request.Management = "postgres_cluster"
	}
	*startAfterRestore = *payload.StartAfterRestore
	return request, true
}

func (handler *GuidedRecoveryHandler) resolveStartLaunch(c *gin.Context, request *recovery.GuidedStartRequest, startAfterRestore bool) bool {
	clusterOnly := request.Management == "postgres_cluster"
	if startAfterRestore || clusterOnly {
		authority, ok := guidedRecoveryCurrentAuthority(c)
		if !ok {
			return false
		}
		digest, err := handler.service.PlanLaunchDigest(c.Request.Context(), authority.actor, authority.session, request.PlanID, clusterOnly)
		if err != nil {
			respondGuidedRecoveryError(c, err)
			return false
		}
		if !guidedRecoveryDigest(digest) {
			respondBackupRecoverySanitizedInternalError(c)
			return false
		}
		request.LaunchManifestDigest = digest
	}
	return true
}

// GuidedIntent computes the exact intent to bind to the guided step-up challenge.
// @Summary      获取引导恢复验证意图
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id path string true "plan ID"
// @Param        Idempotency-Key header string true "idempotency key"
// @Param        body body guidedRecoveryStartPayload true "guided start intent"
// @Success      200 {object} handlers.Response{data=guidedRecoveryIntentResponse}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      409 {object} handlers.Response
// @Failure      413 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      500 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-plans/{id}/guided-intent [post]
func (handler *GuidedRecoveryHandler) GuidedIntent(c *gin.Context) {
	var startAfterRestore bool
	request, ok := handler.startRequest(c, "/api/v1/recovery-plans/:id/guided-intent", &startAfterRestore)
	if !ok {
		return
	}
	if request.Session.ExpiresAt.UTC().Before(time.Now().UTC().Add(auth.StepUpProofTTLForAction(auth.StepUpActionAssetGuidedRecover))) {
		respondUnauthorized(c, "登录会话即将过期，请重新登录后再试")
		return
	}
	if !handler.resolveStartLaunch(c, &request, startAfterRestore) {
		return
	}
	digest, err := handler.service.GuidedStartIntentDigest(c.Request.Context(), request)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	if !guidedRecoveryDigest(digest) {
		respondBackupRecoverySanitizedInternalError(c)
		return
	}
	respondOK(c, guidedRecoveryIntentResponse{SchemaVersion: 1, IntentDigest: digest})
}

// GuidedStart consumes the exact intent-bound recovery proof.
// @Summary      启动引导恢复
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Accept       json
// @Produce      json
// @Param        id path string true "plan ID"
// @Param        Idempotency-Key header string true "idempotency key"
// @Param        X-Xirang-Step-Up header string true "asset.guided_recover proof"
// @Param        body body guidedRecoveryStartPayload true "guided start intent"
// @Success      202 {object} handlers.Response{data=guidedRecoveryStartResponse}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      409 {object} handlers.Response
// @Failure      413 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      500 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-plans/{id}/guided-start [post]
func (handler *GuidedRecoveryHandler) GuidedStart(c *gin.Context) {
	var startAfterRestore bool
	request, ok := handler.startRequest(c, "/api/v1/recovery-plans/:id/guided-start", &startAfterRestore)
	if !ok {
		return
	}
	proof, ok := backupRecoveryAuthorizationStepUpProof(c.Request)
	if !ok {
		respondStepUpRequired(c, auth.StepUpActionAssetGuidedRecover)
		return
	}
	request.Proof = proof
	result, found, err := handler.service.LookupGuidedStartReplay(c.Request.Context(), request, startAfterRestore)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	if found {
		if result.PlanID != request.PlanID || !backupRecoveryAuthorizationOpaqueID(result.JobID) {
			respondBackupRecoverySanitizedInternalError(c)
			return
		}
		respondAccepted(c, guidedRecoveryStartResponse{SchemaVersion: 1, PlanID: result.PlanID, JobID: result.JobID, Replay: result.Replay})
		return
	}
	if !handler.resolveStartLaunch(c, &request, startAfterRestore) {
		return
	}
	result, err = handler.service.StartGuidedRecovery(c.Request.Context(), request)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	if result.PlanID != request.PlanID || !backupRecoveryAuthorizationOpaqueID(result.JobID) {
		respondBackupRecoverySanitizedInternalError(c)
		return
	}
	respondAccepted(c, guidedRecoveryStartResponse{SchemaVersion: 1, PlanID: result.PlanID, JobID: result.JobID, Replay: result.Replay})
}

// GuidedJob returns the owner's current guided job without reading the source.
// @Summary      查询引导恢复作业
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Produce      json
// @Param        id path string true "plan ID"
// @Success      200 {object} handlers.Response{data=guidedRecoveryJobResponse}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      500 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-plans/{id}/guided-job [get]
func (handler *GuidedRecoveryHandler) GuidedJob(c *gin.Context) {
	handler.recoveryPlanJob(c, "/api/v1/recovery-plans/:id/guided-job", false)
}

// ControlledJob returns the owner's current controlled job without reading the source.
// @Summary      查询受控恢复作业
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Produce      json
// @Param        id path string true "plan ID"
// @Success      200 {object} handlers.Response{data=guidedRecoveryJobResponse}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      500 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-plans/{id}/controlled-job [get]
func (handler *GuidedRecoveryHandler) ControlledJob(c *gin.Context) {
	handler.recoveryPlanJob(c, "/api/v1/recovery-plans/:id/controlled-job", true)
}

func (handler *GuidedRecoveryHandler) recoveryPlanJob(c *gin.Context, template string, controlled bool) {
	if !guidedRecoveryRequest(c, http.MethodGet, template, false) {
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
	id, ok := backupAssetOpaqueParam(c, "id")
	if !ok {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	lookup := handler.service.GetGuidedJob
	if controlled {
		lookup = handler.service.GetControlledJob
	}
	jobID, err := lookup(c.Request.Context(), authority.actor.UserID, id)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	if jobID != nil && !backupRecoveryAuthorizationOpaqueID(*jobID) {
		respondBackupRecoverySanitizedInternalError(c)
		return
	}
	respondOK(c, guidedRecoveryJobResponse{SchemaVersion: 1, PlanID: id, JobID: jobID})
}

// Delivery returns only the owner's safe delivery status.
// @Summary      查询引导恢复交付状态
// @Tags         backup-assets-recovery
// @Security     Bearer
// @Produce      json
// @Param        id path string true "job ID"
// @Success      200 {object} handlers.Response{data=backupruntime.GuidedRecoveryDeliveryView}
// @Failure      400 {object} handlers.Response
// @Failure      401 {object} handlers.Response
// @Failure      403 {object} handlers.Response
// @Failure      404 {object} handlers.Response
// @Failure      429 {object} handlers.Response
// @Failure      500 {object} handlers.Response
// @Failure      503 {object} handlers.Response
// @Router       /recovery-jobs/{id}/delivery [get]
func (handler *GuidedRecoveryHandler) Delivery(c *gin.Context) {
	if !guidedRecoveryRequest(c, http.MethodGet, "/api/v1/recovery-jobs/:id/delivery", false) {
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
	id, ok := backupAssetOpaqueParam(c, "id")
	if !ok {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	result, err := handler.service.GetGuidedDelivery(c.Request.Context(), authority.actor.UserID, id)
	if err != nil {
		respondGuidedRecoveryError(c, err)
		return
	}
	if result.SchemaVersion != 1 || result.JobID != id || !recovery.ValidGuidedRecoveryDestination(result.Destination) ||
		!guidedRecoveryDeliveryPhase(result.Phase) || !guidedRecoveryFailure(result.FailureCode) ||
		!guidedDatabaseStatusValid(result.DatabaseStatus) || (result.DatabaseReason != "" && result.DatabaseReason != "pg_role_blocked") ||
		(result.BusinessStatus != "" && result.BusinessStatus != "unverified") {
		respondBackupRecoverySanitizedInternalError(c)
		return
	}
	for _, id := range result.DatabaseContainerIDs {
		if result.DatabaseStatus != "imported" || !guidedRecoveryDigest(id) {
			respondBackupRecoverySanitizedInternalError(c)
			return
		}
	}
	respondOK(c, result)
}

func guidedDatabaseStatusValid(value string) bool {
	switch value {
	case "", "not_requested", "pending", "imported", "failed", "unknown":
		return true
	}
	return false
}

func guidedRecoveryDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func guidedRecoveryDeliveryPhase(phase string) bool {
	switch phase {
	case "awaiting_files", "publishing", "published", "starting", "checking", "succeeded", "failed", "unknown":
		return true
	}
	return false
}

func guidedRecoveryFailure(code string) bool {
	switch code {
	case "", "conflict", "source_drift", "unavailable", "invalid_request", "launch_failed", "dispatch_unknown", "insufficient_space", "execution_timeout", "readiness_timeout", "readiness_failed":
		return true
	}
	return false
}

func respondGuidedRecoveryError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, recovery.ErrSplitTargetUnavailable):
		respondConflictData(c, "无法验证应用与数据库目标的隔离恢复条件", map[string]any{"reason": map[string]any{"code": "split_target_unavailable", "params": map[string]string{}}})
	case errors.Is(err, recovery.ErrEmptyRecoveryTree):
		respondConflictData(c, "此目录只有空目录，没有可恢复的文件，无法迁移备份计划。", map[string]any{
			"reason": map[string]any{"code": "empty_recovery_tree", "params": map[string]string{}},
		})
	case errors.Is(err, recovery.ErrGuidedPGRoleBlocked):
		respondConflictData(c, "无法安全恢复 PostgreSQL 角色或授权依赖。", map[string]any{
			"reason": map[string]any{"code": "pg_role_blocked", "params": map[string]string{}},
		})
	case errors.Is(err, recovery.ErrGuidedScanLimit):
		respondConflictData(c, "文件超过内置安全扫描上限，请调整选择。", map[string]any{
			"reason": map[string]any{"code": "guided_scan_limit", "params": map[string]string{}},
		})
	case errors.Is(err, recovery.ErrGuidedScanFailed):
		respondConflictData(c, "安全扫描未完成。请检查扫描服务和文件大小，超限时缩小范围。", map[string]any{
			"reason": map[string]any{"code": "guided_scan_failed", "params": map[string]string{}},
		})
	case errors.Is(err, catalog.ErrCatalogSourceChanged):
		respondConflict(c, "恢复状态冲突")
	case errors.Is(err, recovery.ErrAuthorizationProofLifetime):
		respondUnauthorized(c, "登录会话即将过期，请重新登录后再试")
	case errors.Is(err, recovery.ErrInvalidRecoveryAuthorization), errors.Is(err, recovery.ErrAuthorizationIdempotencyConflict),
		errors.Is(err, recovery.ErrAuthorizationProofUsed), errors.Is(err, recovery.ErrAuthorizationSessionMismatch),
		errors.Is(err, recovery.ErrAuthorizationDenied), errors.Is(err, recovery.ErrAuthorizationUnavailable):
		respondBackupRecoveryAuthorizationError(c, err)
	default:
		respondBackupRecoveryLifecycleError(c, err)
	}
}
