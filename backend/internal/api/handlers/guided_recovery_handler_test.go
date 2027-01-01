package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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

type guidedHandlerFake struct {
	resolved        []string
	resolveCalls    int
	detectCalls     int
	launchCalls     int
	intentCalls     int
	startCalls      int
	lookupCalls     int
	lookupFound     bool
	lookupErr       error
	launchErr       error
	readCalls       int
	controlledCalls int
	controlledOwner uint
	controlledPlan  string
	scope           catalog.AuthorizationScope
	actor           content.DeliveryActor
	session         content.DeliverySession
	selection       []string
	detection       backupruntime.GuidedRecoveryLaunchDetection
	launchDigest    string
	lastRequest     recovery.GuidedStartRequest
	startResult     recovery.GuidedStartResult
	jobID           *string
	delivery        backupruntime.GuidedRecoveryDeliveryView
	err             error
	historyCalls    int
	historyOwner    uint
	historyFilter   backupruntime.GuidedJobFilter
	probeCalls      int
	probeOwner      uint
	probeID         string
}

func (f *guidedHandlerFake) RecheckGuidedRecovery(_ context.Context, owner uint, id string) (backupruntime.GuidedRecoveryCheckView, error) {
	f.probeCalls++
	f.probeOwner, f.probeID = owner, id
	return backupruntime.GuidedRecoveryCheckView{SchemaVersion: 1, CheckedAt: time.Now().UTC(), Status: "ready"}, f.err
}

func (f *guidedHandlerFake) PreviewGuidedLaunch(_ context.Context, actor content.DeliveryActor, session content.DeliverySession, id string) (backupruntime.GuidedLaunchPreviewView, error) {
	f.probeCalls++
	f.probeOwner, f.probeID = actor.UserID, id
	if actor.UserID != session.UserID {
		return backupruntime.GuidedLaunchPreviewView{}, backupasset.ErrForbidden
	}
	return backupruntime.GuidedLaunchPreviewView{SchemaVersion: 1, ComposeAvailable: true}, f.err
}

func (f *guidedHandlerFake) ListGuidedJobs(_ context.Context, owner uint, filter backupruntime.GuidedJobFilter) (backupruntime.GuidedJobList, error) {
	f.historyCalls++
	f.historyOwner, f.historyFilter = owner, filter
	return backupruntime.GuidedJobList{SchemaVersion: 1, Items: []backupruntime.GuidedJobSummary{}}, f.err
}

func (f *guidedHandlerFake) ResolveGuidedWholePointEntryIDs(_ context.Context, scope catalog.AuthorizationScope, _, _, _ string) ([]string, error) {
	f.resolveCalls++
	f.scope = scope
	return f.resolved, f.err
}
func (f *guidedHandlerFake) DetectGuidedRecoveryLaunch(_ context.Context, actor content.DeliveryActor, session content.DeliverySession, _, _, _ string, entries []string) (backupruntime.GuidedRecoveryLaunchDetection, error) {
	f.detectCalls++
	f.actor, f.session, f.selection = actor, session, entries
	return f.detection, f.err
}
func (f *guidedHandlerFake) PlanLaunchDigest(_ context.Context, actor content.DeliveryActor, session content.DeliverySession, _ string, clusterOnly bool) (string, error) {
	if clusterOnly != (f.detection.Method == "postgres_cluster") {
		return "", backupasset.ErrConflict
	}
	f.launchCalls++
	f.actor, f.session = actor, session
	if f.launchErr != nil {
		return "", f.launchErr
	}
	return f.launchDigest, f.err
}
func (f *guidedHandlerFake) GuidedStartIntentDigest(_ context.Context, request recovery.GuidedStartRequest) (string, error) {
	f.intentCalls++
	f.lastRequest = request
	return strings.Repeat("a", 64), f.err
}
func (f *guidedHandlerFake) LookupGuidedStartReplay(_ context.Context, request recovery.GuidedStartRequest, startAfterRestore bool) (recovery.GuidedStartResult, bool, error) {
	f.lookupCalls++
	f.lastRequest = request
	return f.startResult, f.lookupFound, f.lookupErr
}
func (f *guidedHandlerFake) StartGuidedRecovery(_ context.Context, request recovery.GuidedStartRequest) (recovery.GuidedStartResult, error) {
	f.startCalls++
	f.lastRequest = request
	return f.startResult, f.err
}
func (f *guidedHandlerFake) GetGuidedJob(_ context.Context, requesterID uint, _ string) (*string, error) {
	f.readCalls++
	if requesterID != 7 {
		return nil, backupasset.ErrNotFound
	}
	return f.jobID, f.err
}
func (f *guidedHandlerFake) GetControlledJob(_ context.Context, requesterID uint, planID string) (*string, error) {
	f.controlledCalls++
	f.controlledOwner, f.controlledPlan = requesterID, planID
	return f.jobID, f.err
}

func (f *guidedHandlerFake) GetGuidedDelivery(_ context.Context, requesterID uint, _ string) (backupruntime.GuidedRecoveryDeliveryView, error) {
	f.readCalls++
	if requesterID != 7 {
		return backupruntime.GuidedRecoveryDeliveryView{}, backupasset.ErrNotFound
	}
	return f.delivery, f.err
}

type guidedCreateErrorFake struct {
	*backupRecoveryLifecycleServiceFake
	err error
}

func (f *guidedCreateErrorFake) CreatePlan(_ context.Context, request recovery.CreatePlanIntentRequest) (recovery.CreatePlanResult, error) {
	f.planCreates = append(f.planCreates, request)
	return recovery.CreatePlanResult{}, f.err
}

func guidedHandlerRouter(service *guidedHandlerFake, operations interface {
	RecoveryOperationsHandlerService
	RecoveryLifecycleHandlerService
}, role string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	handler := NewGuidedRecoveryHandler(operations, operations, &auth.JWTManager{}, service)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.CtxUserID, uint(7))
		c.Set(middleware.CtxUsername, "test-admin")
		c.Set(middleware.CtxRole, role)
		c.Set(middleware.CtxSessionBinding, middleware.SessionBinding{JTI: strings.Repeat("9", 32), UserID: 7, Role: role, TokenVersion: 1, ExpiresAt: time.Now().UTC().Add(time.Hour)})
		c.Next()
	})
	router.POST("/api/v1/recovery-plans/guided/launch-options", handler.LaunchOptions)
	router.POST("/api/v1/recovery-plans/guided", handler.CreatePlan)
	router.POST("/api/v1/recovery-plans/:id/guided-intent", handler.GuidedIntent)
	router.POST("/api/v1/recovery-plans/:id/guided-start", handler.GuidedStart)
	router.GET("/api/v1/recovery-plans/:id/guided-job", handler.GuidedJob)
	router.GET("/api/v1/recovery-plans/:id/controlled-job", handler.ControlledJob)
	router.GET("/api/v1/recovery-jobs/:id/delivery", handler.Delivery)
	router.GET("/api/v1/recovery-jobs", handler.ListJobs)
	router.POST("/api/v1/recovery-jobs/:id/recheck", handler.Recheck)
	router.POST("/api/v1/recovery-plans/:id/launch-preview", handler.LaunchPreview)
	return router
}

func guidedHandlerRequest(router http.Handler, method, path, body string, proof bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "guided-request-key-123")
	}
	if proof {
		req.Header.Set(StepUpHeaderName, "FAKE_GUIDED_PROOF_FOR_TEST_ONLY")
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	return response
}

func guidedHandlerSource(fields string) string {
	return `{"schema_version":1,"repository_id":"` + strings.Repeat("b", 32) + `","recovery_point_id":"` + strings.Repeat("c", 32) + `","catalog_generation_id":"` + strings.Repeat("d", 32) + `"` + fields + `}`
}

func TestGuidedLaunchOptionsSelectionAndClosedResponse(t *testing.T) {
	entry := strings.Repeat("e", 64)
	service := &guidedHandlerFake{resolved: []string{entry}, detection: backupruntime.GuidedRecoveryLaunchDetection{
		Status: recoverylaunch.Supported, Method: recoverylaunch.DockerCompose, ManifestDigest: strings.Repeat("a", 64),
		ProjectRoot: "FAKE_PRIVATE_PATH_FOR_TEST_ONLY", Reason: "FAKE_PRIVATE_REASON_FOR_TEST_ONLY",
	}}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	path := "/api/v1/recovery-plans/guided/launch-options"
	response := guidedHandlerRequest(router, http.MethodPost, path, guidedHandlerSource(""), false)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status":"supported"`) || !strings.Contains(response.Body.String(), `"method":"docker_compose"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "FAKE_PRIVATE") || strings.Contains(response.Body.String(), strings.Repeat("a", 64)) {
		t.Fatalf("private discovery data leaked: %s", response.Body.String())
	}
	if service.resolveCalls != 1 || service.detectCalls != 1 || service.scope.UserID != 7 || service.scope.Role != "admin" || service.session.UserID != 7 || len(service.selection) != 1 || service.selection[0] != entry {
		t.Fatal("whole-point selection was not resolved under the authenticated scope")
	}
	for _, suffix := range []string{`,"entry_ids":[]`, `,"entry_ids":null`, `,"entry_ids":["bad"]`, `,"entry_ids":["` + entry + `","` + entry + `"]`, `,"unexpected":true`} {
		response = guidedHandlerRequest(router, http.MethodPost, path, guidedHandlerSource(suffix), false)
		if response.Code != http.StatusBadRequest {
			t.Errorf("selection %s status=%d", suffix, response.Code)
		}
	}
	if service.resolveCalls != 1 || service.detectCalls != 1 {
		t.Fatal("invalid selection reached source service")
	}
	service.detection.Status = "FAKE_UNSAFE_STATUS_FOR_TEST_ONLY"
	response = guidedHandlerRequest(router, http.MethodPost, path, guidedHandlerSource(`,"entry_ids":["`+entry+`"]`), false)
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "FAKE_UNSAFE") {
		t.Fatal("unknown status was exposed")
	}
}

func TestGuidedCreateUsesIsolatedPolicyAndOwnedPlanRead(t *testing.T) {
	planID, entry := strings.Repeat("a", 32), strings.Repeat("e", 64)
	service := &guidedHandlerFake{resolved: []string{entry}}
	operations := &backupRecoveryLifecycleServiceFake{
		planCreate: recovery.CreatePlanResult{PlanID: planID, State: recovery.PlanStateDraft},
		plan:       recovery.RecoveryPlanView{SchemaVersion: 1, ID: planID, State: recovery.PlanStateDraft, Revision: "1"},
	}
	router := guidedHandlerRouter(service, operations, "admin")
	path := "/api/v1/recovery-plans/guided"
	body := guidedHandlerSource(`,"target_node_id":3,"target_root_id":"root"`)
	response := guidedHandlerRequest(router, http.MethodPost, path, body, false)
	if response.Code != http.StatusCreated || len(operations.planCreates) != 1 || len(operations.planReads) != 1 {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	created := operations.planCreates[0]
	if created.Endpoint != recovery.GuidedPlanEndpoint || created.RequesterID != 7 || created.TargetMode != recovery.TargetModeIsolated || created.ConflictPolicy != recovery.ConflictFailOnConflict || len(created.EntryIDs) != 1 || created.EntryIDs[0] != entry || operations.planReads[0].RequesterID != 7 || operations.planReads[0].ID != planID {
		t.Fatal("plan was not created and read with guided ownership and policy")
	}
	for _, suffix := range []string{`,"entry_ids":[],"target_node_id":3,"target_root_id":"root"`, `,"target_node_id":3,"target_root_id":"root","target_mode":"in_place"`} {
		response = guidedHandlerRequest(router, http.MethodPost, path, guidedHandlerSource(suffix), false)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid create status=%d", response.Code)
		}
	}
	if len(operations.planCreates) != 1 {
		t.Fatal("invalid request created a plan")
	}
}

func TestGuidedCreateScanPending(t *testing.T) {
	service := &guidedHandlerFake{resolved: []string{strings.Repeat("e", 64)}}
	operations := &guidedCreateErrorFake{
		backupRecoveryLifecycleServiceFake: &backupRecoveryLifecycleServiceFake{},
		err:                                errors.Join(errors.New("wrapped pending"), recovery.ErrGuidedScanPending),
	}
	router := guidedHandlerRouter(service, operations, "admin")
	response := guidedHandlerRequest(router, http.MethodPost, "/api/v1/recovery-plans/guided", guidedHandlerSource(`,"target_node_id":3,"target_root_id":"root"`), false)
	if response.Code != http.StatusAccepted || response.Header().Get("Retry-After") != "5" {
		t.Fatalf("status=%d retry-after=%q body=%s", response.Code, response.Header().Get("Retry-After"), response.Body.String())
	}
	const expected = `{"code":202,"message":"ok","data":{"schema_version":1,"status":"scan_pending","poll_after_seconds":5}}`
	if response.Body.String() != expected || response.Header().Get("Location") != "" {
		t.Fatalf("unexpected pending response: headers=%v body=%s", response.Header(), response.Body.String())
	}
	if len(operations.planCreates) != 1 || operations.planCreates[0].Endpoint != recovery.GuidedPlanEndpoint || len(operations.planReads) != 0 {
		t.Fatalf("pending create calls=%d plan reads=%d", len(operations.planCreates), len(operations.planReads))
	}
}

func TestGuidedCreateMissingComposedNamespace(t *testing.T) {
	service := &guidedHandlerFake{resolved: []string{strings.Repeat("e", 64)}}
	operations := &guidedCreateErrorFake{backupRecoveryLifecycleServiceFake: &backupRecoveryLifecycleServiceFake{},
		err: errors.Join(errors.New("private"), recovery.ErrComposedSourceNamespaceMissing)}
	router := guidedHandlerRouter(service, operations, "admin")
	response := guidedHandlerRequest(router, http.MethodPost, "/api/v1/recovery-plans/guided", guidedHandlerSource(`,"target_node_id":3,"target_root_id":"root"`), false)
	const expected = `{"code":409,"message":"此备份缺少恢复所需的来源信息，无法执行引导恢复","data":{"reason":{"code":"composed_source_namespace_missing","params":{}}}}`
	if response.Code != http.StatusConflict || response.Body.String() != expected || len(operations.planReads) != 0 {
		t.Fatalf("status=%d body=%s reads=%d", response.Code, response.Body.String(), len(operations.planReads))
	}
}

func TestGuidedCreateMissingRsyncNamespace(t *testing.T) {
	service := &guidedHandlerFake{resolved: []string{strings.Repeat("e", 64)}}
	operations := &guidedCreateErrorFake{backupRecoveryLifecycleServiceFake: &backupRecoveryLifecycleServiceFake{},
		err: errors.Join(errors.New("private"), recovery.ErrRsyncSourceNamespaceMissing)}
	router := guidedHandlerRouter(service, operations, "admin")
	response := guidedHandlerRequest(router, http.MethodPost, "/api/v1/recovery-plans/guided", guidedHandlerSource(`,"target_node_id":3,"target_root_id":"root"`), false)
	const expected = `{"code":409,"message":"此备份缺少恢复所需的来源信息，无法向其他节点执行引导恢复","data":{"reason":{"code":"rsync_source_namespace_missing","params":{}}}}`
	if response.Code != http.StatusConflict || response.Body.String() != expected || len(operations.planReads) != 0 {
		t.Fatalf("status=%d body=%s reads=%d", response.Code, response.Body.String(), len(operations.planReads))
	}
}

func TestGuidedCreateScanFailedIsSanitized(t *testing.T) {
	service := &guidedHandlerFake{resolved: []string{strings.Repeat("e", 64)}}
	operations := &guidedCreateErrorFake{backupRecoveryLifecycleServiceFake: &backupRecoveryLifecycleServiceFake{},
		err: errors.Join(errors.New("PRIVATE_FILENAME_TOOL_OUTPUT_SECRET"), recovery.ErrGuidedScanFailed)}
	router := guidedHandlerRouter(service, operations, "admin")
	response := guidedHandlerRequest(router, http.MethodPost, "/api/v1/recovery-plans/guided", guidedHandlerSource(`,"target_node_id":3,"target_root_id":"root"`), false)
	const expected = `{"code":409,"message":"安全扫描未完成。请检查扫描服务和文件大小，超限时缩小范围。","data":{"reason":{"code":"guided_scan_failed","params":{}}}}`
	if response.Code != http.StatusConflict || response.Body.String() != expected || response.Header().Get("Retry-After") != "" || len(operations.planReads) != 0 {
		t.Fatalf("status=%d body=%s reads=%d", response.Code, response.Body.String(), len(operations.planReads))
	}
}

func TestGuidedScanPendingOnlyAppliesToPlanCreation(t *testing.T) {
	service := &guidedHandlerFake{err: recovery.ErrGuidedScanPending}
	operations := &backupRecoveryLifecycleServiceFake{}
	router := guidedHandlerRouter(service, operations, "admin")
	response := guidedHandlerRequest(router, http.MethodPost, "/api/v1/recovery-plans/guided", guidedHandlerSource(`,"target_node_id":3,"target_root_id":"root"`), false)
	if response.Code != http.StatusInternalServerError || response.Header().Get("Retry-After") != "" || len(operations.planCreates) != 0 {
		t.Fatalf("status=%d retry-after=%q creates=%d body=%s", response.Code, response.Header().Get("Retry-After"), len(operations.planCreates), response.Body.String())
	}
}

func TestGuidedSplitConflictAcrossHTTPBoundaries(t *testing.T) {
	for _, respond := range []func(*gin.Context, error){respondGuidedRecoveryError, respondBackupRecoveryAuthorizationError, respondBackupRecoveryLifecycleError} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		respond(c, errors.Join(recovery.ErrSplitTargetUnavailable, errors.New("private registry path")))
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"split_target_unavailable"`) || strings.Contains(w.Body.String(), "private registry") {
			t.Fatalf("conflict: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestGuidedSplitHTTPRequiresExplicitWholePoint(t *testing.T) {
	planID := strings.Repeat("a", 32)
	entry := strings.Repeat("e", 64)
	service := &guidedHandlerFake{resolved: []string{entry}}
	operations := &backupRecoveryLifecycleServiceFake{planCreate: recovery.CreatePlanResult{PlanID: planID, State: recovery.PlanStateDraft}, plan: recovery.RecoveryPlanView{SchemaVersion: 1, ID: planID, State: recovery.PlanStateDraft, Revision: "1", DatabaseTargetNodeID: 4, DatabaseAbsoluteDestination: "/data/new"}}
	router := guidedHandlerRouter(service, operations, "admin")
	post := func(s string) *httptest.ResponseRecorder {
		return guidedHandlerRequest(router, http.MethodPost, recovery.GuidedPlanEndpoint, guidedHandlerSource(`,"target_node_id":3,"absolute_destination":"/srv/new","database_target":`+s), false)
	}
	valid := `{"target_node_id":4,"absolute_destination":"/data/new"}`
	for _, bad := range []string{"null", "{}", strings.Replace(valid, "4", "3", 1), strings.Replace(valid, "/data/new", "/data/../old", 1), valid + `,"entry_ids":["` + entry + `"]`, strings.Replace(valid, "}", `,"network":"public"}`, 1)} {
		if res := post(bad); res.Code != http.StatusBadRequest {
			t.Fatalf("invalid target %s status=%d", bad, res.Code)
		}
	}
	if len(operations.planCreates) != 0 {
		t.Fatal("invalid split silently became single destination")
	}
	res := post(valid)
	if res.Code != http.StatusCreated || len(operations.planCreates) != 1 || !strings.Contains(res.Body.String(), `"database_target_node_id":4`) {
		t.Fatalf("create: %s", res.Body.String())
	}
	intent := operations.planCreates[0]
	if intent.DatabaseTarget == nil || intent.DatabaseTarget.NodeID != 4 || intent.DatabaseTarget.Directory != "/data/new" || intent.TargetNodeID != 3 || len(intent.EntryIDs) != 1 || intent.EntryIDs[0] != entry {
		t.Fatal("split plan not tied to resolved point")
	}
	if _, err := intent.DatabaseTarget.Resolve(context.Background()); !errors.Is(err, recovery.ErrSplitTargetUnavailable) {
		t.Fatalf("unrecognized application allowed: %v", err)
	}
	denied := &guidedCreateErrorFake{backupRecoveryLifecycleServiceFake: operations, err: errors.Join(recovery.ErrSplitTargetUnavailable, errors.New("private overlay token"))}
	router = guidedHandlerRouter(service, denied, "admin")
	if res := post(valid); res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), `"code":"split_target_unavailable"`) || strings.Contains(res.Body.String(), "private overlay") {
		t.Fatalf("unsafe rejection %d %s", res.Code, res.Body.String())
	}
}

func TestGuidedSplitDeliveryProjectsIndependentResults(t *testing.T) {
	jobID := strings.Repeat("c", 32)
	view := backupruntime.GuidedRecoveryDeliveryView{SchemaVersion: 1, JobID: jobID, Destination: "app", Phase: "failed", FailureCode: "launch_failed", StartRequested: true, FilesPublished: true, DatabaseTargetNodeID: 4, DatabaseAbsoluteDestination: "/data/new", DatabasePhase: "succeeded", DatabaseFilesPublished: new(true), DatabaseConnectionVerified: new(false), DatabaseStatus: "imported", BusinessStatus: "unverified"}
	service := &guidedHandlerFake{delivery: view}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	res := guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs/"+jobID+"/delivery", "", false)
	for _, want := range []string{`"database_phase":"succeeded"`, `"database_files_published":true`, `"database_connection_verified":false`, `"database_status":"imported"`, `"phase":"failed"`} {
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), want) {
			t.Fatalf("delivery: %s", res.Body.String())
		}
	}
	start := `{"schema_version":1,"expected_plan_revision":"12","preflight_id":"` + strings.Repeat("b", 32) + `","destination":"app","start_after_restore":true,"management":"compose","database_scope":"database","database_target":{"target_node_id":9,"absolute_destination":"/other/db"}}`
	if res := guidedHandlerRequest(router, http.MethodPost, "/api/v1/recovery-plans/"+strings.Repeat("a", 32)+"/guided-start", start, true); res.Code != http.StatusBadRequest {
		t.Fatal("start allowed a second destination selection")
	}
}

func TestGuidedCreateAcceptsOnlyOneDestination(t *testing.T) {
	planID, entry := strings.Repeat("a", 32), strings.Repeat("e", 64)
	service := &guidedHandlerFake{resolved: []string{entry}}
	operations := &backupRecoveryLifecycleServiceFake{
		planCreate: recovery.CreatePlanResult{PlanID: planID, State: recovery.PlanStateDraft},
		plan:       recovery.RecoveryPlanView{SchemaVersion: 1, ID: planID, State: recovery.PlanStateDraft, Revision: "1"},
	}
	router := guidedHandlerRouter(service, operations, "admin")
	path := "/api/v1/recovery-plans/guided"
	response := guidedHandlerRequest(router, http.MethodPost, path, guidedHandlerSource(`,"target_node_id":3,"absolute_destination":"/srv/restore"`), false)
	if response.Code != http.StatusCreated || len(operations.planCreates) != 1 ||
		operations.planCreates[0].AbsoluteDestination != "/srv/restore" || operations.planCreates[0].TargetRootID != "" {
		t.Fatalf("direct create status=%d body=%s", response.Code, response.Body.String())
	}
	for _, suffix := range []string{
		`,"target_node_id":3`,
		`,"target_node_id":3,"target_root_id":"root","absolute_destination":"/srv/restore"`,
		`,"target_node_id":3,"absolute_destination":"/restore"`,
		`,"target_node_id":3,"absolute_destination":"/srv/../restore"`,
		`,"target_node_id":3,"absolute_destination":"/srv/jobs"`,
	} {
		response = guidedHandlerRequest(router, http.MethodPost, path, guidedHandlerSource(suffix), false)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid destination status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if len(operations.planCreates) != 1 {
		t.Fatal("invalid destination reached plan creation")
	}
}

func TestGuidedIntentAndStartBindTrustedSelectionAndExactRequest(t *testing.T) {
	planID, preflightID, jobID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	service := &guidedHandlerFake{launchDigest: strings.Repeat("d", 64), startResult: recovery.GuidedStartResult{PlanID: planID, JobID: jobID}}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	body := `{"schema_version":1,"expected_plan_revision":"12","preflight_id":"` + preflightID + `","destination":"restores/new-project","start_after_restore":true}`
	base := "/api/v1/recovery-plans/" + planID
	response := guidedHandlerRequest(router, http.MethodPost, base+"/guided-intent", body, false)
	if response.Code != http.StatusOK || service.intentCalls != 1 || service.launchCalls != 1 {
		t.Fatalf("intent status=%d body=%s", response.Code, response.Body.String())
	}
	request := service.lastRequest
	if request.RequesterID != 7 || request.Session.UserID != 7 || request.Session.Role != "admin" || request.PlanID != planID || request.ExpectedPlanRevision != 12 || request.PreflightID != preflightID || request.Destination != "restores/new-project" || request.LaunchManifestDigest != service.launchDigest || request.Proof != "" {
		t.Fatal("intent did not use the exact trusted request")
	}
	response = guidedHandlerRequest(router, http.MethodPost, base+"/guided-start", body, true)
	if response.Code != http.StatusAccepted || service.startCalls != 1 || service.launchCalls != 2 || service.lastRequest.Proof != "FAKE_GUIDED_PROOF_FOR_TEST_ONLY" || service.lastRequest.LaunchManifestDigest != service.launchDigest {
		t.Fatalf("start status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "FAKE_GUIDED_PROOF") || strings.Contains(response.Body.String(), service.launchDigest) {
		t.Fatal("private proof or manifest digest leaked")
	}
	for _, bad := range []string{
		strings.Replace(body, `"start_after_restore":true`, `"start_after_restore":null`, 1),
		strings.Replace(body, `"expected_plan_revision":"12"`, `"expected_plan_revision":"012"`, 1),
		strings.Replace(body, `"restores/new-project"`, `"../outside"`, 1),
		strings.TrimSuffix(body, "}") + `,"launch_manifest_digest":"` + service.launchDigest + `"}`,
		strings.TrimSuffix(body, "}") + `,"start_after_restore":true}`,
	} {
		response = guidedHandlerRequest(router, http.MethodPost, base+"/guided-start", bad, true)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid start status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if service.startCalls != 1 {
		t.Fatal("invalid start caused an operation")
	}
	response = guidedHandlerRequest(router, http.MethodPost, base+"/guided-start", body, false)
	if response.Code != http.StatusForbidden || service.startCalls != 1 {
		t.Fatal("missing proof reached start service")
	}
	filesOnly := strings.Replace(body, `"start_after_restore":true`, `"start_after_restore":false`, 1)
	before := service.launchCalls
	response = guidedHandlerRequest(router, http.MethodPost, base+"/guided-intent", filesOnly, false)
	if response.Code != http.StatusOK || service.launchCalls != before || service.lastRequest.LaunchManifestDigest != "" {
		t.Fatal("files-only intent used launch authority")
	}
}

func TestGuidedLegacyClusterRequiresExplicitImport(t *testing.T) {
	plan := strings.Repeat("a", 32)
	digest := strings.Repeat("b", 64)
	service := &guidedHandlerFake{resolved: []string{strings.Repeat("d", 64)}, launchDigest: digest, detection: backupruntime.GuidedRecoveryLaunchDetection{Status: recoverylaunch.Supported, Method: "postgres_cluster", ManifestDigest: digest}, startResult: recovery.GuidedStartResult{PlanID: plan, JobID: strings.Repeat("c", 32)}}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	result := guidedHandlerRequest(router, http.MethodPost, "/api/v1/recovery-plans/guided/launch-options", guidedHandlerSource(""), false)
	if result.Code != http.StatusOK || !strings.Contains(result.Body.String(), `"method":"postgres_cluster"`) || strings.Contains(result.Body.String(), digest) {
		t.Fatalf("options: %s", result.Body.String())
	}
	base := "/api/v1/recovery-plans/" + plan
	body := `{"schema_version":1,"expected_plan_revision":"12","preflight_id":"` + strings.Repeat("b", 32) + `","destination":"restore","start_after_restore":false,"database_scope":"cluster"}`
	for _, endpoint := range []string{"/guided-intent", "/guided-start"} {
		res := guidedHandlerRequest(router, http.MethodPost, base+endpoint, body, true)
		if res.Code >= 300 || service.lastRequest.Management != "postgres_cluster" || service.lastRequest.LaunchManifestDigest != digest || service.lastRequest.DatabaseScope != "cluster" {
			t.Fatalf("%s: %d", endpoint, res.Code)
		}
	}
	for _, invalid := range []string{strings.Replace(body, "false", "true", 1), strings.Replace(body, "cluster", "database", 1), strings.Replace(body, `"cluster"`, `"cluster","management":"compose"`, 1)} {
		if res := guidedHandlerRequest(router, http.MethodPost, base+"/guided-start", invalid, true); res.Code != http.StatusBadRequest {
			t.Fatalf("invalid request: %d", res.Code)
		}
	}
	filesOnly := strings.Replace(body, `,"database_scope":"cluster"`, "", 1)
	if res := guidedHandlerRequest(router, http.MethodPost, base+"/guided-intent", filesOnly, false); res.Code != http.StatusOK || service.lastRequest.DatabaseScope != "" || service.lastRequest.LaunchManifestDigest != "" {
		t.Fatal("implicit database import")
	}
}

func TestGuidedRoleBlockIsSanitized(t *testing.T) {
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	respondGuidedRecoveryError(ctx, errors.Join(recovery.ErrGuidedPGRoleBlocked, errors.New("private role detail")))
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), `"code":"pg_role_blocked"`) || strings.Contains(recorder.Body.String(), "private role detail") {
		t.Fatalf("unexpected conflict: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestGuidedDatabaseScopeRequiresExplicitComposeStart(t *testing.T) {
	planID, preflightID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	service := &guidedHandlerFake{launchDigest: strings.Repeat("d", 64), startResult: recovery.GuidedStartResult{PlanID: planID, JobID: strings.Repeat("c", 32)}}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	base := "/api/v1/recovery-plans/" + planID
	body := `{"schema_version":1,"expected_plan_revision":"12","preflight_id":"` + preflightID + `","destination":"restore","start_after_restore":true,"management":"compose","database_scope":"database"}`
	for _, bad := range []string{strings.Replace(body, "true", "false", 1), strings.Replace(body, "compose", "engine", 1), strings.Replace(body, `"database"`, `null`, 1), strings.Replace(body, `"database"`, `"all"`, 1)} {
		if res := guidedHandlerRequest(router, http.MethodPost, base+"/guided-intent", bad, false); res.Code != http.StatusBadRequest {
			t.Fatalf("invalid scope status %d", res.Code)
		}
	}
	if service.launchCalls != 0 {
		t.Fatal("invalid request inspected source")
	}
	for _, endpoint := range []string{"/guided-intent", "/guided-start"} {
		res := guidedHandlerRequest(router, http.MethodPost, base+endpoint, body, true)
		if res.Code >= 300 || service.lastRequest.DatabaseScope != "database" {
			t.Fatalf("%s: status %d", endpoint, res.Code)
		}
	}
}

func TestGuidedStartReplayDoesNotReadUnavailableComposeSource(t *testing.T) {
	planID, preflightID, jobID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	service := &guidedHandlerFake{
		launchErr: errors.New("source offline"), lookupFound: true,
		startResult: recovery.GuidedStartResult{PlanID: planID, JobID: jobID, Replay: true},
	}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	body := `{"schema_version":1,"expected_plan_revision":"12","preflight_id":"` + preflightID + `","destination":"restores/new-project","start_after_restore":true}`
	path := "/api/v1/recovery-plans/" + planID + "/guided-start"
	response := guidedHandlerRequest(router, http.MethodPost, path, body, true)
	if response.Code != http.StatusAccepted || service.lookupCalls != 1 || service.launchCalls != 0 || service.startCalls != 0 || !strings.Contains(response.Body.String(), `"replay":true`) {
		t.Fatalf("replay status=%d body=%s lookup=%d launch=%d start=%d", response.Code, response.Body.String(), service.lookupCalls, service.launchCalls, service.startCalls)
	}
	service.lookupErr = recovery.ErrAuthorizationIdempotencyConflict
	response = guidedHandlerRequest(router, http.MethodPost, path, body, true)
	if response.Code != http.StatusConflict || service.launchCalls != 0 {
		t.Fatalf("conflicting replay status=%d launch=%d", response.Code, service.launchCalls)
	}
	service.lookupFound, service.lookupErr = false, nil
	response = guidedHandlerRequest(router, http.MethodPost, path, body, true)
	if response.Code == http.StatusAccepted || service.launchCalls != 1 || service.startCalls != 0 {
		t.Fatalf("fresh start did not check source: status=%d launch=%d", response.Code, service.launchCalls)
	}
}

func TestGuidedIntentRejectsShortSessionBeforeSourceRead(t *testing.T) {
	gin.SetMode(gin.TestMode)
	service := &guidedHandlerFake{launchDigest: strings.Repeat("d", 64)}
	handler := NewGuidedRecoveryHandler(&backupRecoveryLifecycleServiceFake{}, &backupRecoveryLifecycleServiceFake{}, &auth.JWTManager{}, service)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.CtxUserID, uint(7))
		c.Set(middleware.CtxUsername, "test-admin")
		c.Set(middleware.CtxRole, "admin")
		c.Set(middleware.CtxSessionBinding, middleware.SessionBinding{JTI: strings.Repeat("9", 32), UserID: 7, Role: "admin", TokenVersion: 1, ExpiresAt: time.Now().UTC().Add(4 * time.Minute)})
		c.Next()
	})
	router.POST("/api/v1/recovery-plans/:id/guided-intent", handler.GuidedIntent)
	path := "/api/v1/recovery-plans/" + strings.Repeat("a", 32) + "/guided-intent"
	body := `{"schema_version":1,"expected_plan_revision":"12","preflight_id":"` + strings.Repeat("b", 32) + `","destination":"restores/new-project","start_after_restore":true}`
	response := guidedHandlerRequest(router, http.MethodPost, path, body, false)
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "重新登录") || service.launchCalls != 0 || service.intentCalls != 0 {
		t.Fatalf("short session status=%d body=%s launch=%d intent=%d", response.Code, response.Body.String(), service.launchCalls, service.intentCalls)
	}
}

func TestGuidedDestinationComponentBoundsBeforeAuthorization(t *testing.T) {
	planID := strings.Repeat("a", 32)
	service := &guidedHandlerFake{launchDigest: strings.Repeat("d", 64)}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	base := "/api/v1/recovery-plans/" + planID
	body := `{"schema_version":1,"expected_plan_revision":"1","preflight_id":"` + strings.Repeat("b", 32) + `","destination":"restores/DESTINATION","start_after_restore":true}`
	for _, destination := range []string{
		`bad\u001f`, `bad\u007f`, `bad\u0085`, strings.Repeat("a", 256), strings.Repeat("界", 86),
	} {
		for _, route := range []string{"/guided-intent", "/guided-start"} {
			response := guidedHandlerRequest(router, http.MethodPost, base+route, strings.Replace(body, "DESTINATION", destination, 1), true)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("destination %q route %s status=%d", destination, route, response.Code)
			}
		}
	}
	if service.launchCalls != 0 || service.intentCalls != 0 || service.startCalls != 0 {
		t.Fatal("invalid destination reached authorization")
	}
	valid := strings.Replace(body, "DESTINATION", strings.Repeat("界", 85), 1)
	response := guidedHandlerRequest(router, http.MethodPost, base+"/guided-intent", valid, false)
	if response.Code != http.StatusOK || service.intentCalls != 1 {
		t.Fatalf("255-byte destination status=%d", response.Code)
	}
}

func TestControlledJobLookup(t *testing.T) {
	planID, jobID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	path := "/api/v1/recovery-plans/" + planID + "/controlled-job"
	service := &guidedHandlerFake{}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	for _, expected := range []*string{nil, &jobID} {
		service.jobID = expected
		response := guidedHandlerRequest(router, http.MethodGet, path, "", false)
		var envelope struct {
			Data struct {
				SchemaVersion int     `json:"schema_version"`
				PlanID        string  `json:"plan_id"`
				JobID         *string `json:"job_id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != http.StatusOK || envelope.Data.SchemaVersion != 1 || envelope.Data.PlanID != planID || (expected == nil) != (envelope.Data.JobID == nil) || (expected != nil && (envelope.Data.JobID == nil || *envelope.Data.JobID != *expected)) {
			t.Fatalf("status=%d body=%s err=%v", response.Code, response.Body.String(), err)
		}
		if expected == nil && !strings.Contains(response.Body.String(), `"job_id":null`) {
			t.Fatalf("missing null job_id: %s", response.Body.String())
		}
	}
	if service.controlledCalls != 2 || service.controlledOwner != 7 || service.controlledPlan != planID || service.readCalls != 0 {
		t.Fatalf("incorrect service dispatch: %+v", service)
	}
	service.err = backupasset.ErrNotFound
	response := guidedHandlerRequest(router, http.MethodGet, path, "", false)
	if response.Code != http.StatusNotFound {
		t.Fatalf("foreign plan status=%d", response.Code)
	}
	service.err = nil
	invalid := "invalid"
	service.jobID = &invalid
	response = guidedHandlerRequest(router, http.MethodGet, path, "", false)
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), invalid) {
		t.Fatalf("invalid job exposed status=%d body=%s", response.Code, response.Body.String())
	}
	calls := service.controlledCalls
	for _, badPath := range []string{path + "?unexpected=1", "/api/v1/recovery-plans/invalid/controlled-job"} {
		response = guidedHandlerRequest(router, http.MethodGet, badPath, "", false)
		if response.Code != http.StatusBadRequest || service.controlledCalls != calls {
			t.Fatalf("invalid request status=%d", response.Code)
		}
	}
	operator := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "operator")
	response = guidedHandlerRequest(operator, http.MethodGet, path, "", false)
	if response.Code != http.StatusForbidden || service.controlledCalls != calls {
		t.Fatalf("operator reached lookup status=%d", response.Code)
	}
}

func TestGuidedManagementRequiresConfirmedDatabaseIDs(t *testing.T) {
	jobID, id := strings.Repeat("a", 32), strings.Repeat("c", 64)
	service := &guidedHandlerFake{delivery: backupruntime.GuidedRecoveryDeliveryView{SchemaVersion: 1, JobID: jobID, Phase: "failed", FailureCode: "conflict", Destination: "app", FilesPublished: true, DatabaseStatus: "imported", DatabaseContainerIDs: []string{id}}}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	read := func() *httptest.ResponseRecorder {
		return guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs/"+jobID+"/delivery", "", false)
	}
	if res := read(); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"database_container_ids":["`+id+`"]`) {
		t.Fatalf("missing confirmed instance: %s", res.Body.String())
	}
	for _, tc := range []struct{ status, id string }{{"unknown", id}, {"imported", "untrusted-container"}} {
		service.delivery.DatabaseStatus, service.delivery.DatabaseContainerIDs = tc.status, []string{tc.id}
		if res := read(); res.Code != http.StatusInternalServerError || strings.Contains(res.Body.String(), tc.id) {
			t.Fatal("exposed invalid management identity")
		}
	}
}

func TestGuidedReadsAreScopedAndSanitizeUnknownValues(t *testing.T) {
	planID, jobID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	service := &guidedHandlerFake{delivery: backupruntime.GuidedRecoveryDeliveryView{SchemaVersion: 1, JobID: jobID, Phase: "succeeded", Destination: "restores/new-project", FilesPublished: true}}
	router := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "admin")
	response := guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-plans/"+planID+"/guided-job", "", false)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"job_id":null`) {
		t.Fatalf("missing job status=%d body=%s", response.Code, response.Body.String())
	}
	response = guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs/"+jobID+"/delivery", "", false)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"destination":"restores/new-project"`) {
		t.Fatalf("delivery status=%d body=%s", response.Code, response.Body.String())
	}
	service.delivery.Phase, service.delivery.FailureCode = "failed", "insufficient_space"
	response = guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs/"+jobID+"/delivery", "", false)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"failure_code":"insufficient_space"`) {
		t.Fatalf("capacity failure status=%d body=%s", response.Code, response.Body.String())
	}
	service.delivery.FailureCode = "execution_timeout"
	response = guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs/"+jobID+"/delivery", "", false)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"failure_code":"execution_timeout"`) {
		t.Fatalf("timeout status=%d body=%s", response.Code, response.Body.String())
	}
	for _, code := range []string{"readiness_timeout", "readiness_failed"} {
		service.delivery.FailureCode = code
		response = guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs/"+jobID+"/delivery", "", false)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"failure_code":"`+code+`"`) {
			t.Fatalf("readiness failure %s status=%d body=%s", code, response.Code, response.Body.String())
		}
	}
	service.delivery.FailureCode = "FAKE_INTERNAL_FAILURE_FOR_TEST_ONLY"
	response = guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs/"+jobID+"/delivery", "", false)
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "FAKE_INTERNAL") {
		t.Fatal("unsafe failure code exposed")
	}
	service.err = backupasset.ErrNotFound
	response = guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-plans/"+planID+"/guided-job", "", false)
	if response.Code != http.StatusNotFound {
		t.Fatalf("hidden object status=%d", response.Code)
	}
	service.err = errors.New("FAKE_INTERNAL_DETAIL_FOR_TEST_ONLY")
	response = guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs/"+jobID+"/delivery", "", false)
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "FAKE_INTERNAL") {
		t.Fatal("internal error exposed")
	}
	calls := service.readCalls
	operator := guidedHandlerRouter(service, &backupRecoveryLifecycleServiceFake{}, "operator")
	response = guidedHandlerRequest(operator, http.MethodGet, "/api/v1/recovery-plans/"+planID+"/guided-job", "", false)
	if response.Code != http.StatusForbidden || service.readCalls != calls {
		t.Fatal("non-admin reached owned guided read")
	}
}
