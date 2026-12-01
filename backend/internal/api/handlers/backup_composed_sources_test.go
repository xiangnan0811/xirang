package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/middleware"

	"github.com/gin-gonic/gin"
)

type composedSourcesReaderFunc func(context.Context, content.DeliveryActor, content.DeliverySession, string, string) (repository.ComposedSourcesResponse, error)

func (f composedSourcesReaderFunc) ComposedSources(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, point, generation string) (repository.ComposedSourcesResponse, error) {
	return f(ctx, actor, session, point, generation)
}

func TestComposedSourcesHTTPGates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	point, generation := strings.Repeat("a", 32), strings.Repeat("b", 32)
	valid := `{"schema_version":1,"catalog_generation_id":"` + generation + `"}`
	for _, tc := range []struct {
		name, url, body string
		session         bool
		want            int
		calls           int
	}{
		{"valid", "https://example.test", valid, true, 200, 1},
		{"drift", "https://example.test", valid, true, 409, 1},
		{"unknown", "https://example.test", `{"schema_version":1,"catalog_generation_id":"` + generation + `","path":"secret"}`, true, 400, 0},
		{"duplicate", "https://example.test", `{"schema_version":1,"schema_version":1,"catalog_generation_id":"` + generation + `"}`, true, 400, 0},
		{"uppercase schema", "https://example.test", `{"SCHEMA_VERSION":1,"catalog_generation_id":"` + generation + `"}`, true, 400, 0},
		{"uppercase generation", "https://example.test", `{"schema_version":1,"CATALOG_GENERATION_ID":"` + generation + `"}`, true, 400, 0},
		{"case alias", "https://example.test", `{"schema_version":1,"SCHEMA_VERSION":1,"catalog_generation_id":"` + generation + `"}`, true, 400, 0},
		{"missing schema", "https://example.test", `{"catalog_generation_id":"` + generation + `"}`, true, 400, 0},
		{"missing generation", "https://example.test", `{"schema_version":1}`, true, 400, 0},
		{"trailing", "https://example.test", valid + `{}`, true, 400, 0},
		{"query", "https://example.test?x=y", valid, true, 400, 0},
		{"no session", "https://example.test", valid, false, 401, 0},
		{"transport", "http://example.test", valid, true, 503, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			reader := composedSourcesReaderFunc(func(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, gotPoint, gotGeneration string) (repository.ComposedSourcesResponse, error) {
				calls++
				if _, ok := ctx.Deadline(); !ok || actor.UserID != 42 || actor.Role != "operator" || session.UserID != actor.UserID || session.Role != actor.Role || session.JTI != strings.Repeat("f", 32) || session.TokenVersion != 7 || session.ExpiresAt.IsZero() || gotPoint != point || gotGeneration != generation {
					t.Fatal("wrong request binding")
				}
				if tc.name == "drift" {
					return repository.ComposedSourcesResponse{}, fmt.Errorf("%w: changed", catalog.ErrCatalogSourceChanged)
				}
				return repository.ComposedSourcesResponse{SchemaVersion: 1, RecoveryPointID: point, CatalogGenerationID: generation, Sources: []repository.ComposedSourceView{}}, nil
			})
			handler := NewBackupContentHandler(nil, nil, nil, func(context.Context) (BackupContentHandlerConfig, error) {
				return BackupContentHandlerConfig{TicketTimeout: time.Second}, nil
			}).WithComposedSourcesReader(reader)
			router := gin.New()
			router.POST("/api/v1/recovery-points/:id/composed-sources", func(c *gin.Context) {
				c.Set(middleware.CtxUserID, uint(42))
				c.Set(middleware.CtxRole, "operator")
				if tc.session {
					c.Set(middleware.CtxSessionBinding, middleware.SessionBinding{JTI: strings.Repeat("f", 32), UserID: 42, Role: "operator", TokenVersion: 7, ExpiresAt: time.Now().Add(time.Hour)})
				}
				c.Next()
			}, handler.ComposedSources)
			url := strings.Replace(tc.url, "example.test", "example.test/api/v1/recovery-points/"+point+"/composed-sources", 1)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, url, strings.NewReader(tc.body)))
			if response.Code != tc.want || calls != tc.calls || response.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("status=%d calls=%d headers=%v body=%s", response.Code, calls, response.Header(), response.Body.String())
			}
		})
	}
}
