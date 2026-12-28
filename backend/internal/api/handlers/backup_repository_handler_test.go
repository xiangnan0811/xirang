package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/api/docs"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/ga"
	backuprepository "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/middleware"

	"github.com/gin-gonic/gin"
)

type fakeBackupRepositoryService struct {
	connectRequest     backuprepository.ConnectRequest
	listRequest        backuprepository.RepositoryListRequest
	detailID           string
	reconcileID        string
	disconnectID       string
	importScanID       string
	importScanRequest  backuprepository.ImportDiscoveryRequest
	importListID       string
	importListRequest  backuprepository.ImportCandidateListRequest
	reviewRepositoryID string
	reviewCandidateID  string
	reviewRequest      backuprepository.ImportReviewRequest
	rebuildID          string
	rebuildRequest     backuprepository.RebuildRequest
	scope              backuprepository.VisibilityScope
	requestContext     backuprepository.RequestContext
	calls              int
	connectResult      backuprepository.ConnectResult
	listResult         backuprepository.RepositoryPage
	detailResult       backuprepository.RepositoryView
	reconcileResult    backuprepository.ConnectResult
	disconnectResult   backuprepository.ConnectResult
	importScanResult   backuprepository.ImportDiscoveryResult
	importListResult   backuprepository.ImportCandidatePage
	reviewResult       backuprepository.ImportCandidateView
	rebuildResult      backuprepository.RebuildResult
	err                error
}

func (service *fakeBackupRepositoryService) Connect(_ context.Context, request backuprepository.ConnectRequest, requestContext backuprepository.RequestContext) (backuprepository.ConnectResult, error) {
	service.calls++
	service.connectRequest, service.requestContext = request, requestContext
	return service.connectResult, service.err
}
func (service *fakeBackupRepositoryService) List(_ context.Context, request backuprepository.RepositoryListRequest, scope backuprepository.VisibilityScope, requestContext backuprepository.RequestContext) (backuprepository.RepositoryPage, error) {
	service.calls++
	service.listRequest, service.scope, service.requestContext = request, scope, requestContext
	return service.listResult, service.err
}
func (service *fakeBackupRepositoryService) Detail(_ context.Context, id string, scope backuprepository.VisibilityScope, requestContext backuprepository.RequestContext) (backuprepository.RepositoryView, error) {
	service.calls++
	service.detailID, service.scope, service.requestContext = id, scope, requestContext
	return service.detailResult, service.err
}
func (service *fakeBackupRepositoryService) Reconcile(_ context.Context, id string, requestContext backuprepository.RequestContext) (backuprepository.ConnectResult, error) {
	service.calls++
	service.reconcileID, service.requestContext = id, requestContext
	return service.reconcileResult, service.err
}
func (service *fakeBackupRepositoryService) Disconnect(_ context.Context, id string, requestContext backuprepository.RequestContext) (backuprepository.ConnectResult, error) {
	service.calls++
	service.disconnectID, service.requestContext = id, requestContext
	return service.disconnectResult, service.err
}
func (service *fakeBackupRepositoryService) DiscoverImportCandidates(_ context.Context, id string, request backuprepository.ImportDiscoveryRequest, requestContext backuprepository.RequestContext) (backuprepository.ImportDiscoveryResult, error) {
	service.calls++
	service.importScanID, service.importScanRequest, service.requestContext = id, request, requestContext
	return service.importScanResult, service.err
}
func (service *fakeBackupRepositoryService) ListImportCandidates(_ context.Context, id string, request backuprepository.ImportCandidateListRequest, scope backuprepository.VisibilityScope, requestContext backuprepository.RequestContext) (backuprepository.ImportCandidatePage, error) {
	service.calls++
	service.importListID, service.importListRequest, service.scope, service.requestContext = id, request, scope, requestContext
	return service.importListResult, service.err
}
func (service *fakeBackupRepositoryService) ReviewImportCandidate(_ context.Context, repositoryID, candidateID string, request backuprepository.ImportReviewRequest, requestContext backuprepository.RequestContext) (backuprepository.ImportCandidateView, error) {
	service.calls++
	service.reviewRepositoryID, service.reviewCandidateID, service.reviewRequest, service.requestContext = repositoryID, candidateID, request, requestContext
	return service.reviewResult, service.err
}
func (service *fakeBackupRepositoryService) RebuildAcceptedImports(_ context.Context, id string, request backuprepository.RebuildRequest, requestContext backuprepository.RequestContext) (backuprepository.RebuildResult, error) {
	service.calls++
	service.rebuildID, service.rebuildRequest, service.requestContext = id, request, requestContext
	return service.rebuildResult, service.err
}

func TestBackupRepositoryConnectClosedDuringPreparation(t *testing.T) {
	for _, err := range []error{ga.ErrEnablementBlocked, errors.Join(errors.New("private probe detail"), ga.ErrEnablementBlocked)} {
		service := &fakeBackupRepositoryService{err: err}
		response := performBackupRepositoryHandlerRequest(t, newBackupRepositoryHandlerTestRouter(service), http.MethodPost, "/backup-repositories/connect", `{"task_id":42}`)
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"feature_disabled"`) || strings.Contains(response.Body.String(), "private probe detail") {
			t.Fatalf("closed connect: %d %s", response.Code, response.Body.String())
		}
	}
}

func TestBackupRepositoryConnectReviewedRsyncRevision(t *testing.T) {
	service := &fakeBackupRepositoryService{}
	router := newBackupRepositoryHandlerTestRouter(service)
	for _, input := range []string{`null`, `""`, `"0"`, `42`, `"-1"`, `"01"`, `"9223372036854775808"`, `"42","replace_access":true`} {
		response := performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/connect", `{"task_id":42,"expected_revision":`+input+`}`)
		if response.Code != http.StatusBadRequest || service.calls != 0 {
			t.Fatalf("invalid revision %s: status=%d calls=%d", input, response.Code, service.calls)
		}
	}
	service.err = backupasset.ErrConflict
	response := performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/connect", `{"task_id":42,"expected_revision":"1789344404185193005"}`)
	if response.Code != http.StatusConflict || service.connectRequest.ExpectedRevision != 1789344404185193005 {
		t.Fatalf("stale revision: status=%d revision=%d", response.Code, service.connectRequest.ExpectedRevision)
	}
}

func TestBackupRepositoryConnectStrictlyAcceptsOnlyTaskDerivedInput(t *testing.T) {
	service := &fakeBackupRepositoryService{}
	router := newBackupRepositoryHandlerTestRouter(service)
	valid := `{"task_id":42,"repository_id":"` + strings.Repeat("a", 32) + `","display_name":"archive","description":"safe","replace_access":true}`
	response := performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/connect", valid)
	if response.Code != http.StatusOK || service.calls != 1 || service.connectRequest.TaskID != 42 || service.connectRequest.RepositoryID != strings.Repeat("a", 32) || !service.connectRequest.ReplaceAccess {
		t.Fatalf("status=%d request=%+v calls=%d body=%s", response.Code, service.connectRequest, service.calls, response.Body.String())
	}
	if service.requestContext.CorrelationID != "corr-handler" || service.requestContext.Actor.UserID != 7 || service.requestContext.Actor.Username != "admin-user" || service.requestContext.Actor.Role != "admin" {
		t.Fatalf("request context=%+v", service.requestContext)
	}

	for _, field := range []string{"provider", "path", "remote", "config", "password", "command"} {
		service.calls = 0
		body := `{"task_id":42,"` + field + `":"forbidden"}`
		response := performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/connect", body)
		if response.Code != http.StatusBadRequest || service.calls != 0 {
			t.Fatalf("field=%s status=%d calls=%d body=%s", field, response.Code, service.calls, response.Body.String())
		}
	}
	service.calls = 0
	oversized := `{"task_id":42}` + strings.Repeat(" ", maxBackupRepositoryRequestBytes)
	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/connect", oversized)
	if response.Code != http.StatusBadRequest || service.calls != 0 {
		t.Fatalf("oversized request status=%d calls=%d", response.Code, service.calls)
	}
}

func TestBackupRepositoryConnectSingleFileOutcome(t *testing.T) {
	service := &fakeBackupRepositoryService{err: backuprepository.ErrRsyncSingleFileTarget}
	router := newBackupRepositoryHandlerTestRouter(service)
	response := performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/connect", `{"task_id":42}`)
	if response.Code != http.StatusOK || response.Body.String() != `{"code":200,"message":"ok","data":{"unavailable_reason":{"code":"rsync_single_file_target_unsupported","params":{}}}}` {
		t.Fatalf("single-file response status=%d body=%s", response.Code, response.Body.String())
	}
	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/connect", `{"task_id":42,"repository_id":"`+strings.Repeat("a", 32)+`"}`)
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), `"unavailable_reason"`) {
		t.Fatalf("repository-specific single-file response status=%d body=%s", response.Code, response.Body.String())
	}

	service.err = &backuprepository.CapabilityError{Reason: backupasset.CapabilityReason{Code: backupasset.CapabilityRepositoryOffline}}
	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/connect", `{"task_id":42}`)
	if response.Code == http.StatusOK {
		t.Fatalf("offline response unexpectedly succeeded: %s", response.Body.String())
	}

	service.err = nil
	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/connect", `{"task_id":42}`)
	var envelope struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || len(envelope.Data) != 2 || envelope.Data["Repository"] == nil || string(envelope.Data["MutablePoint"]) != "null" {
		t.Fatalf("normal response status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestBackupRepositoryConnectSwaggerOutcomes(t *testing.T) {
	var document generatedSwaggerContractDocument
	if err := json.Unmarshal([]byte(docs.SwaggerInfo.ReadDoc()), &document); err != nil {
		t.Fatal(err)
	}
	const prefix = "internal_api_handlers."
	response := document.Paths["/backup-repositories/connect"]["post"].Responses["200"].Schema
	var dataRef string
	for _, part := range response.AllOf {
		if data, ok := part.Properties["data"]; ok {
			dataRef = data.Ref
		}
	}
	if dataRef != "#/definitions/"+prefix+"backupRepositoryConnectResponse" {
		t.Fatalf("Connect response data ref=%q", dataRef)
	}
	schema, ok := document.Definitions[prefix+"backupRepositoryConnectResponse"]
	if !ok || len(schema.Required) != 0 || len(schema.Properties) != 3 {
		t.Fatalf("Connect outcome definition=%+v", schema)
	}
	for _, name := range []string{"Repository", "MutablePoint", "unavailable_reason"} {
		if _, ok := schema.Properties[name]; !ok {
			t.Errorf("Connect outcome missing property %q: %+v", name, schema.Properties)
		}
	}
	if schema.Properties["Repository"].Ref != "#/definitions/xirang_backend_internal_backupasset.RepositoryDTO" ||
		schema.Properties["unavailable_reason"].Ref != "#/definitions/"+prefix+"backupRepositoryUnavailableReason" {
		t.Fatalf("Connect outcome property references=%+v", schema.Properties)
	}
	point := schema.Properties["MutablePoint"]
	if len(point.AllOf) != 1 || point.AllOf[0].Ref != "#/definitions/xirang_backend_internal_backupasset.RecoveryPointDTO" {
		t.Fatalf("MutablePoint schema=%+v", point)
	}
	if !schema.Properties["MutablePoint"].Nullable {
		t.Error("MutablePoint must permit explicit null")
	}
	reason := document.Definitions[prefix+"backupRepositoryUnavailableReason"]
	if len(reason.Properties) != 2 || len(reason.Required) != 2 || reason.Properties["params"].Type != "object" {
		t.Fatalf("unavailable reason definition=%+v", reason)
	}
	for _, name := range []string{"code", "params"} {
		if !slices.Contains(reason.Required, name) {
			t.Errorf("unavailable reason missing required %q: %v", name, reason.Required)
		}
	}
	code := reason.Properties["code"]
	if len(code.Enum) != 1 || code.Enum[0] != string(backupRepositoryRsyncSingleFileUnsupported) {
		t.Errorf("unavailable reason code enum=%v", code.Enum)
	}
}

func TestBackupRepositoryListDetailAndEmptyBodyOperations(t *testing.T) {
	service := &fakeBackupRepositoryService{}
	router := newBackupRepositoryHandlerTestRouter(service)
	id := strings.Repeat("b", 32)
	response := performBackupRepositoryHandlerRequest(t, router, http.MethodGet, "/backup-repositories?limit=25&cursor=opaque-cursor", "")
	if response.Code != http.StatusOK || service.listRequest.Limit != 25 || service.listRequest.Cursor != "opaque-cursor" || service.scope.Role != "admin" || service.scope.UserID != 7 {
		t.Fatalf("list status=%d request=%+v scope=%+v", response.Code, service.listRequest, service.scope)
	}
	response = performBackupRepositoryHandlerRequest(t, router, http.MethodGet, "/backup-repositories/"+id, "")
	if response.Code != http.StatusOK || service.detailID != id {
		t.Fatalf("detail status=%d id=%q", response.Code, service.detailID)
	}
	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/"+id+"/reconcile", "{}")
	if response.Code != http.StatusBadRequest || service.reconcileID != "" {
		t.Fatalf("non-empty reconcile status=%d id=%q", response.Code, service.reconcileID)
	}
	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/"+id+"/reconcile", " \n\t")
	if response.Code != http.StatusOK || service.reconcileID != id {
		t.Fatalf("empty reconcile status=%d id=%q body=%s", response.Code, service.reconcileID, response.Body.String())
	}
	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/"+id+"/disconnect", `{"delete":true}`)
	if response.Code != http.StatusBadRequest || service.disconnectID != "" {
		t.Fatalf("non-empty disconnect status=%d id=%q", response.Code, service.disconnectID)
	}
}

func TestBackupRepositoryHandlerMapsTypedErrorsWithoutRawDetails(t *testing.T) {
	service := &fakeBackupRepositoryService{}
	router := newBackupRepositoryHandlerTestRouter(service)
	tests := []struct {
		err    error
		status int
	}{
		{backupasset.ErrInvalidState, http.StatusBadRequest},
		{backupasset.ErrNotFound, http.StatusNotFound},
		{backupasset.ErrConflict, http.StatusConflict},
		{&backuprepository.CapabilityError{Reason: backupasset.CapabilityReason{Code: backupasset.CapabilityProviderProtocolIncompatible}, CorrelationID: "corr-safe"}, http.StatusNotImplemented},
		{&backuprepository.CapabilityError{Reason: backupasset.CapabilityReason{Code: backupasset.CapabilityProviderOperationTimeout}, CorrelationID: "corr-safe"}, http.StatusServiceUnavailable},
		{errors.New("FAKE_DATABASE_PASSWORD_FOR_TEST_ONLY raw SQL failure"), http.StatusInternalServerError},
	}
	for _, test := range tests {
		service.err = test.err
		response := performBackupRepositoryHandlerRequest(t, router, http.MethodGet, "/backup-repositories", "")
		if response.Code != test.status {
			t.Fatalf("error=%v status=%d want=%d body=%s", test.err, response.Code, test.status, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "FAKE_DATABASE_PASSWORD_FOR_TEST_ONLY") || strings.Contains(response.Body.String(), "raw SQL") {
			t.Fatalf("raw error leaked: %s", response.Body.String())
		}
		if test.status == http.StatusNotImplemented || test.status == http.StatusServiceUnavailable {
			var envelope Response
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			data, ok := envelope.Data.(map[string]any)
			if !ok || data["correlation_id"] != "corr-safe" {
				t.Fatalf("typed error data=%#v", envelope.Data)
			}
		}
	}
}

func TestBackupRepositoryHandlerNilServiceFailsClosedForEveryRoute(t *testing.T) {
	router := newBackupRepositoryHandlerTestRouter(nil)
	id := strings.Repeat("b", 32)
	requests := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/backup-repositories/connect", `{"task_id":42}`},
		{http.MethodGet, "/backup-repositories", ""},
		{http.MethodGet, "/backup-repositories/" + id, ""},
		{http.MethodPost, "/backup-repositories/" + id + "/reconcile", ""},
		{http.MethodPost, "/backup-repositories/" + id + "/disconnect", ""},
		{http.MethodPost, "/backup-repositories/" + id + "/import-scans", `{"limit":1}`},
		{http.MethodGet, "/backup-repositories/" + id + "/import-candidates", ""},
		{http.MethodPost, "/backup-repositories/" + id + "/import-candidates/" + id + "/reviews", `{"decision":"rejected"}`},
		{http.MethodPost, "/backup-repositories/" + id + "/rebuilds", `{"limit":1}`},
	}
	for _, request := range requests {
		response := performBackupRepositoryHandlerRequest(t, router, request.method, request.path, request.body)
		if response.Code != http.StatusInternalServerError {
			t.Fatalf("%s %s status=%d body=%s", request.method, request.path, response.Code, response.Body.String())
		}
	}
}

func TestBackupRepositoryLifecycleHandlerImportRebuildAndEmptyBodies(t *testing.T) {
	service := &fakeBackupRepositoryService{}
	router := newBackupRepositoryHandlerTestRouter(service)
	id := strings.Repeat("b", 32)
	candidateID := strings.Repeat("c", 32)

	response := performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/"+id+"/import-scans", `{"limit":25,"cursor":"opaque-cursor"}`)
	if response.Code != http.StatusOK || service.importScanID != id || service.importScanRequest.Limit != 25 || service.importScanRequest.Cursor != "opaque-cursor" {
		t.Fatalf("import scan status=%d id=%q request=%+v body=%s", response.Code, service.importScanID, service.importScanRequest, response.Body.String())
	}

	response = performBackupRepositoryHandlerRequest(t, router, http.MethodGet, "/backup-repositories/"+id+"/import-candidates?limit=10&cursor=opaque-cursor", "")
	if response.Code != http.StatusOK || service.importListID != id || service.importListRequest.Limit != 10 || service.importListRequest.Cursor != "opaque-cursor" {
		t.Fatalf("import list status=%d request=%+v", response.Code, service.importListRequest)
	}

	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/"+id+"/import-candidates/"+candidateID+"/reviews", `{"decision":"accepted","accept_as":"imported_baseline"}`)
	if response.Code != http.StatusOK || service.reviewRepositoryID != id || service.reviewCandidateID != candidateID ||
		service.reviewRequest.Decision != backupasset.ImportReviewAccepted || service.reviewRequest.AcceptAs != backupasset.ImportCandidateImportedBaseline {
		t.Fatalf("review status=%d repo=%q candidate=%q request=%+v body=%s", response.Code, service.reviewRepositoryID, service.reviewCandidateID, service.reviewRequest, response.Body.String())
	}

	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/"+id+"/rebuilds", `{"limit":5}`)
	if response.Code != http.StatusOK || service.rebuildID != id || service.rebuildRequest.Limit != 5 {
		t.Fatalf("rebuild status=%d request=%+v body=%s", response.Code, service.rebuildRequest, response.Body.String())
	}

	before := service.calls
	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/"+id+"/import-scans", `{"limit":1,"path":"/secret"}`)
	if response.Code != http.StatusBadRequest || service.calls != before {
		t.Fatalf("unknown import field status=%d calls=%d body=%s", response.Code, service.calls, response.Body.String())
	}
}

func TestBackupRepositoryLifecycleHandlerMapsFeatureAndConflictErrors(t *testing.T) {
	service := &fakeBackupRepositoryService{err: &backuprepository.CapabilityError{Reason: backupasset.CapabilityReason{Code: backupasset.CapabilityFeatureDisabled}, CorrelationID: "corr-safe"}}
	router := newBackupRepositoryHandlerTestRouter(service)
	id := strings.Repeat("b", 32)
	response := performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/"+id+"/rebuilds", `{"limit":1}`)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "feature_disabled") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	service.err = backupasset.ErrConflict
	response = performBackupRepositoryHandlerRequest(t, router, http.MethodPost, "/backup-repositories/"+id+"/import-scans", `{"limit":1}`)
	if response.Code != http.StatusConflict {
		t.Fatalf("conflict status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestBackupRepositoryHandlerStaysThinAndCommandFree(t *testing.T) {
	content, err := os.ReadFile("backup_repository_handler.go")
	if err != nil {
		t.Fatal(err)
	}
	source := string(content)
	for _, forbidden := range []string{
		"gorm.io/gorm",
		"/backupasset/provider",
		"/task/executor",
		"exec.Command",
		"CombinedOutput",
	} {
		if strings.Contains(source, forbidden) {
			t.Fatalf("backup repository handler contains forbidden dependency or command primitive %q", forbidden)
		}
	}
}

func newBackupRepositoryHandlerTestRouter(service BackupRepositoryService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.CtxUserID, uint(7))
		c.Set(middleware.CtxUsername, "admin-user")
		c.Set(middleware.CtxRole, "admin")
		c.Set(middleware.RequestIDKey, "corr-handler")
		c.Next()
	})
	handler := NewBackupRepositoryHandler(service)
	router.POST("/backup-repositories/connect", handler.Connect)
	router.GET("/backup-repositories", handler.List)
	router.GET("/backup-repositories/:id", handler.Detail)
	router.POST("/backup-repositories/:id/reconcile", handler.Reconcile)
	router.POST("/backup-repositories/:id/disconnect", handler.Disconnect)
	router.POST("/backup-repositories/:id/import-scans", handler.ImportScan)
	router.GET("/backup-repositories/:id/import-candidates", handler.ListImportCandidates)
	router.POST("/backup-repositories/:id/import-candidates/:candidateId/reviews", handler.ReviewImportCandidate)
	router.POST("/backup-repositories/:id/rebuilds", handler.Rebuild)
	return router
}

func performBackupRepositoryHandlerRequest(t *testing.T, router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}
