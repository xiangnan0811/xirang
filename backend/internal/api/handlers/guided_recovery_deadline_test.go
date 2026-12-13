package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xirang/backend/internal/backupasset/content"
	backupruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/middleware"
)

type guidedDeadlineService struct {
	*guidedHandlerFake
	run func(context.Context) error
}

func (service *guidedDeadlineService) RecheckGuidedRecovery(ctx context.Context, _ uint, _ string) (backupruntime.GuidedRecoveryCheckView, error) {
	return backupruntime.GuidedRecoveryCheckView{SchemaVersion: 1, CheckedAt: time.Now().UTC(), Status: "ready"}, service.run(ctx)
}

func (service *guidedDeadlineService) PreviewGuidedLaunch(ctx context.Context, _ content.DeliveryActor, _ content.DeliverySession, _ string) (backupruntime.GuidedLaunchPreviewView, error) {
	return backupruntime.GuidedLaunchPreviewView{SchemaVersion: 1, ComposeAvailable: true}, service.run(ctx)
}

func guidedDeadlineRouter(service *guidedDeadlineService, work, grace time.Duration, writeErr error) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.CtxUserID, uint(7))
		c.Set(middleware.CtxRole, "admin")
		c.Set(middleware.CtxSessionBinding, middleware.SessionBinding{JTI: strings.Repeat("9", 32), UserID: 7, Role: "admin", TokenVersion: 1, ExpiresAt: time.Now().Add(time.Hour)})
		if writeErr != nil {
			c.Writer = failedDeadlineWriter{ResponseWriter: c.Writer, err: writeErr}
		}
		c.Next()
	})
	handler := NewGuidedRecoveryHandler(nil, nil, nil, service)
	router.POST("/api/v1/recovery-jobs/:id/recheck", func(c *gin.Context) { handler.recheck(c, work, grace) })
	router.POST("/api/v1/recovery-plans/:id/launch-preview", func(c *gin.Context) { handler.launchPreview(c, work, grace) })
	return router
}

func guidedDeadlineRequest(ctx context.Context, base, path string) *http.Request {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, strings.NewReader(`{}`))
	if err != nil {
		panic(err)
	}
	request.Header.Set("Content-Type", "application/json")
	return request
}

func TestGuidedObservationDeadlineAndWriteGrace(t *testing.T) {
	id := strings.Repeat("a", 32)
	for _, path := range []string{"/api/v1/recovery-jobs/" + id + "/recheck", "/api/v1/recovery-plans/" + id + "/launch-preview"} {
		t.Run(path, func(t *testing.T) {
			observed := make(chan error, 1)
			service := &guidedDeadlineService{guidedHandlerFake: &guidedHandlerFake{}, run: func(ctx context.Context) error {
				if _, ok := ctx.Deadline(); !ok {
					observed <- errors.New("missing deadline")
					return context.DeadlineExceeded
				}
				<-ctx.Done()
				observed <- ctx.Err()
				return ctx.Err()
			}}
			server := httptest.NewUnstartedServer(guidedDeadlineRouter(service, 120*time.Millisecond, time.Second, nil))
			server.Config.WriteTimeout = 20 * time.Millisecond
			server.Start()
			defer server.Close()
			response, err := server.Client().Do(guidedDeadlineRequest(context.Background(), server.URL, path))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			var envelope Response
			if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil || response.StatusCode != http.StatusServiceUnavailable || envelope.Code != http.StatusServiceUnavailable {
				t.Fatalf("status=%d response=%+v err=%v", response.StatusCode, envelope, err)
			}
			if err := <-observed; !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("service deadline: %v", err)
			}
		})
	}
}

func TestGuidedObservationClientCancellation(t *testing.T) {
	id := strings.Repeat("a", 32)
	for _, path := range []string{"/api/v1/recovery-jobs/" + id + "/recheck", "/api/v1/recovery-plans/" + id + "/launch-preview"} {
		t.Run(path, func(t *testing.T) {
			started, stopped := make(chan struct{}), make(chan error, 1)
			service := &guidedDeadlineService{guidedHandlerFake: &guidedHandlerFake{}, run: func(ctx context.Context) error { close(started); <-ctx.Done(); stopped <- ctx.Err(); return ctx.Err() }}
			server := httptest.NewServer(guidedDeadlineRouter(service, time.Second, time.Second, nil))
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				response, err := server.Client().Do(guidedDeadlineRequest(ctx, server.URL, path))
				if response != nil {
					_ = response.Body.Close()
				}
				done <- err
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("observation did not start")
			}
			cancel()
			select {
			case err := <-stopped:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("service cancellation: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("service did not stop")
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("client cancellation: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("client did not stop")
			}
		})
	}
}

func TestGuidedObservationWriteDeadlineFailureStopsWork(t *testing.T) {
	id := strings.Repeat("a", 32)
	for _, path := range []string{"/api/v1/recovery-jobs/" + id + "/recheck", "/api/v1/recovery-plans/" + id + "/launch-preview"} {
		for _, failure := range []error{http.ErrNotSupported, errors.New("private transport detail")} {
			t.Run(path+"/"+failure.Error(), func(t *testing.T) {
				var called atomic.Bool
				service := &guidedDeadlineService{guidedHandlerFake: &guidedHandlerFake{}, run: func(context.Context) error { called.Store(true); return nil }}
				server := httptest.NewServer(guidedDeadlineRouter(service, time.Second, time.Second, failure))
				defer server.Close()
				response, err := server.Client().Do(guidedDeadlineRequest(context.Background(), server.URL, path))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = response.Body.Close() }()
				var envelope Response
				if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil || response.StatusCode != http.StatusServiceUnavailable || called.Load() || strings.Contains(envelope.Message, "private transport detail") {
					t.Fatalf("status=%d called=%t err=%v", response.StatusCode, called.Load(), err)
				}
			})
		}
	}
}
