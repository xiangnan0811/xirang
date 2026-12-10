package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"xirang/backend/internal/backupasset/recovery"
	applogger "xirang/backend/internal/logger"
	"xirang/backend/internal/middleware"
)

type preflightDiagnosticFixture struct{ err error }

func (fixture *preflightDiagnosticFixture) MaterializeCreatePlan(context.Context, recovery.CreatePlanIntentRequest) (recovery.CreatePlanRequest, error) {
	return recovery.CreatePlanRequest{}, fixture.err
}
func (fixture *preflightDiagnosticFixture) MaterializePreflight(context.Context, recovery.RecoveryPreflightRequest) (recovery.PreflightPersistenceRequest, error) {
	return recovery.PreflightPersistenceRequest{}, fixture.err
}
func (fixture *preflightDiagnosticFixture) CreatePlan(context.Context, recovery.CreatePlanRequest) (recovery.CreatePlanResult, error) {
	return recovery.CreatePlanResult{}, fixture.err
}
func (fixture *preflightDiagnosticFixture) EvaluateAndPersist(context.Context, recovery.PreflightPersistenceRequest) (recovery.PreflightPersistenceResult, error) {
	return recovery.PreflightPersistenceResult{}, fixture.err
}

type preflightDiagnosticOperations struct {
	*backupRecoveryLifecycleServiceFake
	application *recovery.ApplicationService
}

func (operations *preflightDiagnosticOperations) Preflight(ctx context.Context, request recovery.RecoveryPreflightRequest) (recovery.RecoveryPreflightView, error) {
	return operations.application.Preflight(ctx, request)
}

func TestRecoveryPreflightFailureLogsRequestIDWithoutPrivateCause(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const canary = "SECRET_CANARY_PRIVATE_PATH_AND_CREDENTIAL"
	fixture := &preflightDiagnosticFixture{err: errors.Join(recovery.ErrTargetPreflightUnavailable, errors.New(canary))}
	application, err := recovery.NewApplicationService(recovery.RecoveryApplicationServiceDependencies{
		Materializer: fixture, Plans: fixture, Preflights: fixture,
	})
	if err != nil {
		t.Fatal(err)
	}
	operations := &preflightDiagnosticOperations{backupRecoveryLifecycleServiceFake: &backupRecoveryLifecycleServiceFake{}, application: application}
	handler := NewBackupRecoveryHandler(nil, nil, nil).WithRecoveryOperations(operations)
	var capture bytes.Buffer
	previousLogger := applogger.Log
	applogger.Log = zerolog.New(&capture)
	t.Cleanup(func() { applogger.Log = previousLogger })
	router := gin.New()
	router.Use(middleware.RequestID(), func(c *gin.Context) {
		c.Set(middleware.CtxUserID, uint(1))
		c.Next()
	})
	router.POST("/api/v1/recovery-plans/:id/preflights", handler.Preflight)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/recovery-plans/"+strings.Repeat("a", 32)+"/preflights", strings.NewReader(`{"schema_version":1,"expected_revision":"1"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var envelope Response
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != http.StatusServiceUnavailable || envelope.Code != http.StatusServiceUnavailable || envelope.Data != nil {
		t.Fatalf("status=%d body=%s err=%v", response.Code, response.Body.String(), err)
	}
	var event map[string]any
	if err := json.Unmarshal(capture.Bytes(), &event); err != nil {
		t.Fatalf("log=%q err=%v", capture.String(), err)
	}
	requestID := response.Header().Get("X-Request-ID")
	if requestID == "" || event["request_id"] != requestID || event["status"] != float64(http.StatusServiceUnavailable) || event["stage"] != "materialization" || event["reason"] != "unavailable" || strings.Contains(capture.String(), canary) || strings.Contains(response.Body.String(), canary) {
		t.Fatalf("requestID=%q log=%s body=%s", requestID, capture.String(), response.Body.String())
	}
}

func TestRecoveryPreflightMissingComposedNamespace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := &preflightDiagnosticFixture{err: errors.Join(recovery.ErrComposedSourceNamespaceMissing, errors.New("private"))}
	application, err := recovery.NewApplicationService(recovery.RecoveryApplicationServiceDependencies{
		Materializer: fixture, Plans: fixture, Preflights: fixture,
	})
	if err != nil {
		t.Fatal(err)
	}
	operations := &preflightDiagnosticOperations{backupRecoveryLifecycleServiceFake: &backupRecoveryLifecycleServiceFake{}, application: application}
	handler := NewBackupRecoveryHandler(nil, nil, nil).WithRecoveryOperations(operations)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(middleware.CtxUserID, uint(1)); c.Next() })
	router.POST("/api/v1/recovery-plans/:id/preflights", handler.Preflight)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/recovery-plans/"+strings.Repeat("a", 32)+"/preflights", strings.NewReader(`{"schema_version":1,"expected_revision":"1"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	const expected = `{"code":409,"message":"此备份缺少恢复所需的来源信息，无法执行引导恢复","data":{"reason":{"code":"composed_source_namespace_missing","params":{}}}}`
	if response.Code != http.StatusConflict || response.Body.String() != expected {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

type deadlinePreflightOperations struct {
	*backupRecoveryLifecycleServiceFake
	run func(context.Context) (recovery.RecoveryPreflightView, error)
}

func (operations *deadlinePreflightOperations) Preflight(ctx context.Context, _ recovery.RecoveryPreflightRequest) (recovery.RecoveryPreflightView, error) {
	return operations.run(ctx)
}

func preflightDeadlineTestRouter(operations *deadlinePreflightOperations, work, grace time.Duration) *gin.Engine {
	router := gin.New()
	router.Use(middleware.RequestID(), func(c *gin.Context) {
		c.Set(middleware.CtxUserID, uint(1))
		c.Next()
	})
	handler := NewBackupRecoveryHandler(nil, nil, nil).WithRecoveryOperations(operations)
	router.POST("/api/v1/recovery-plans/:id/preflights", func(c *gin.Context) { handler.preflight(c, work, grace) })
	router.GET("/unrelated", func(c *gin.Context) {
		time.Sleep(160 * time.Millisecond)
		c.String(http.StatusOK, "late")
	})
	return router
}

func preflightDeadlineTestRequest(ctx context.Context, baseURL string) *http.Request {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/recovery-plans/"+strings.Repeat("a", 32)+"/preflights", strings.NewReader(`{"schema_version":1,"expected_revision":"1"}`))
	if err != nil {
		panic(err)
	}
	request.Header.Set("Content-Type", "application/json")
	return request
}

func TestRecoveryPreflightWriteDeadlineThroughProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var capture bytes.Buffer
	previousLogger := applogger.Log
	applogger.Log = zerolog.New(&capture)
	t.Cleanup(func() { applogger.Log = previousLogger })
	operations := &deadlinePreflightOperations{backupRecoveryLifecycleServiceFake: &backupRecoveryLifecycleServiceFake{}}
	operations.run = func(ctx context.Context) (recovery.RecoveryPreflightView, error) {
		select {
		case <-time.After(160 * time.Millisecond):
			return recovery.RecoveryPreflightView{}, errors.Join(recovery.ErrComposedSourceNamespaceMissing, errors.New("PRIVATE_CANARY"))
		case <-ctx.Done():
			return recovery.RecoveryPreflightView{}, ctx.Err()
		}
	}
	backend := httptest.NewUnstartedServer(preflightDeadlineTestRouter(operations, 2*time.Second, time.Second))
	backend.Config.WriteTimeout = 50 * time.Millisecond
	backend.Start()
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(httputil.NewSingleHostReverseProxy(target))
	defer proxy.Close()
	response, err := proxy.Client().Do(preflightDeadlineTestRequest(context.Background(), proxy.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var envelope Response
	if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	data, ok := envelope.Data.(map[string]any)
	if !ok {
		t.Fatalf("unexpected data: %#v", envelope.Data)
	}
	reason, ok := data["reason"].(map[string]any)
	if !ok || reason["code"] != "composed_source_namespace_missing" || len(reason["params"].(map[string]any)) != 0 || response.StatusCode != http.StatusConflict || envelope.Code != http.StatusConflict || envelope.Message != "此备份缺少恢复所需的来源信息，无法执行引导恢复" {
		t.Fatalf("status=%d envelope=%+v", response.StatusCode, envelope)
	}
	requestID := response.Header.Get("X-Request-ID")
	var event map[string]any
	if err := json.Unmarshal(capture.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if requestID == "" || event["request_id"] != requestID || event["status"] != float64(http.StatusConflict) || event["reason"] != "composed_source_namespace_missing" || event["stage"] == "" || strings.Contains(capture.String(), "PRIVATE_CANARY") {
		t.Fatalf("request_id=%q log=%s", requestID, capture.String())
	}
	other, err := proxy.Client().Get(proxy.URL + "/unrelated")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Body.Close() }()
	if other.StatusCode != http.StatusBadGateway {
		t.Fatalf("unrelated status=%d", other.StatusCode)
	}
}

func TestRecoveryPreflightDeadlineSuccessAndCancellation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	started, canceled := make(chan struct{}), make(chan error, 1)
	operations := &deadlinePreflightOperations{backupRecoveryLifecycleServiceFake: &backupRecoveryLifecycleServiceFake{}}
	operations.run = func(ctx context.Context) (recovery.RecoveryPreflightView, error) {
		close(started)
		<-ctx.Done()
		canceled <- ctx.Err()
		return recovery.RecoveryPreflightView{}, ctx.Err()
	}
	backend := httptest.NewUnstartedServer(preflightDeadlineTestRouter(operations, 2*time.Second, time.Second))
	backend.Config.WriteTimeout = 50 * time.Millisecond
	backend.Start()
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(httputil.NewSingleHostReverseProxy(target))
	defer proxy.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		response, err := proxy.Client().Do(preflightDeadlineTestRequest(ctx, proxy.URL))
		if response != nil {
			_ = response.Body.Close()
		}
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("preflight did not start")
	}
	cancel()
	select {
	case err := <-canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("context error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("client cancellation did not reach service")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("client error: %v", err)
	}

	operations.run = func(ctx context.Context) (recovery.RecoveryPreflightView, error) {
		select {
		case <-time.After(160 * time.Millisecond):
			return recovery.RecoveryPreflightView{}, nil
		case <-ctx.Done():
			return recovery.RecoveryPreflightView{}, ctx.Err()
		}
	}
	response, err := proxy.Client().Do(preflightDeadlineTestRequest(context.Background(), proxy.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var envelope Response
	if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil || response.StatusCode != http.StatusOK || envelope.Code != http.StatusOK || envelope.Message != "ok" || response.Header.Get("X-Request-ID") == "" {
		t.Fatalf("status=%d envelope=%+v error=%v", response.StatusCode, envelope, err)
	}
}

type failedDeadlineWriter struct {
	gin.ResponseWriter
	err error
}

func (writer failedDeadlineWriter) SetWriteDeadline(time.Time) error { return writer.err }

func TestRecoveryPreflightDeadlineFailureStopsWork(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, failure := range []error{http.ErrNotSupported, errors.New("PRIVATE_CANARY")} {
		t.Run(failure.Error(), func(t *testing.T) {
			var capture bytes.Buffer
			previousLogger := applogger.Log
			applogger.Log = zerolog.New(&capture)
			defer func() { applogger.Log = previousLogger }()
			called := false
			operations := &deadlinePreflightOperations{backupRecoveryLifecycleServiceFake: &backupRecoveryLifecycleServiceFake{}, run: func(context.Context) (recovery.RecoveryPreflightView, error) {
				called = true
				return recovery.RecoveryPreflightView{}, nil
			}}
			router := gin.New()
			router.Use(middleware.RequestID(), func(c *gin.Context) {
				c.Set(middleware.CtxUserID, uint(1))
				c.Writer = failedDeadlineWriter{ResponseWriter: c.Writer, err: failure}
				c.Next()
			})
			handler := NewBackupRecoveryHandler(nil, nil, nil).WithRecoveryOperations(operations)
			router.POST("/api/v1/recovery-plans/:id/preflights", handler.Preflight)
			request := preflightDeadlineTestRequest(context.WithValue(context.Background(), http.ServerContextKey, &http.Server{}), "http://example.test")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var event map[string]any
			if err := json.Unmarshal(capture.Bytes(), &event); err != nil {
				t.Fatal(err)
			}
			if called || response.Code != http.StatusServiceUnavailable || event["status"] != float64(http.StatusServiceUnavailable) || event["stage"] != "transport" || event["reason"] != "write_deadline_unavailable" || event["request_id"] != response.Header().Get("X-Request-ID") || strings.Contains(capture.String(), "PRIVATE_CANARY") || strings.Contains(response.Body.String(), "PRIVATE_CANARY") {
				t.Fatalf("called=%v status=%d body=%s log=%s", called, response.Code, response.Body.String(), capture.String())
			}
		})
	}
}

func TestRecoveryPreflightWorkDeadlineAllowsResponseGrace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	operations := &deadlinePreflightOperations{
		backupRecoveryLifecycleServiceFake: &backupRecoveryLifecycleServiceFake{},
		run: func(ctx context.Context) (recovery.RecoveryPreflightView, error) {
			<-ctx.Done()
			time.Sleep(50 * time.Millisecond)
			return recovery.RecoveryPreflightView{}, ctx.Err()
		},
	}
	backend := httptest.NewUnstartedServer(preflightDeadlineTestRouter(operations, 150*time.Millisecond, 500*time.Millisecond))
	backend.Config.WriteTimeout = 50 * time.Millisecond
	backend.Start()
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(httputil.NewSingleHostReverseProxy(target))
	defer proxy.Close()
	response, err := proxy.Client().Do(preflightDeadlineTestRequest(context.Background(), proxy.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var envelope Response
	if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil || response.StatusCode != http.StatusServiceUnavailable || envelope.Code != http.StatusServiceUnavailable || response.Header.Get("X-Request-ID") == "" {
		t.Fatalf("status=%d envelope=%+v error=%v", response.StatusCode, envelope, err)
	}
}
