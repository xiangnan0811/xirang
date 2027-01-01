package task_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"gorm.io/gorm"
	"xirang/backend/internal/api/handlers"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
	"xirang/backend/internal/ws"
)

func TestActualTaskCacheWriterSQLite(t *testing.T) { exerciseWriterConsumers(t, "") }
func TestActualTaskCacheWriterPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN not configured")
	}
	exerciseWriterConsumers(t, dsn)
}
func exerciseWriterConsumers(t *testing.T, dsn string) {
	for _, trigger := range []string{"manual", "auto", "retry"} {
		t.Run(trigger, func(t *testing.T) {
			var cursor, visible model.TaskLog
			task.ExerciseTaskCacheWriter(t, dsn, trigger, func(db *gorm.DB, raw model.Task, secondary uint, stage string) {
				t.Helper()
				if cursor.ID == 0 {
					cursor = model.TaskLog{TaskID: raw.ID, Level: "info", Message: "cursor"}
					visible = model.TaskLog{TaskID: raw.ID, Level: "info", Message: "visible"}
					for _, item := range []*model.TaskLog{&cursor, &visible} {
						if err := db.Create(item).Error; err != nil {
							t.Fatal(err)
						}
					}
				}
				for _, userID := range []uint{1, 2} {
					full := userID == 2
					router := gin.New()
					router.Use(func(c *gin.Context) {
						c.Set(middleware.CtxRole, "operator")
						c.Set(middleware.CtxUserID, userID)
						c.Next()
					})
					h := handlers.NewTaskHandler(db, nil)
					router.PUT("/tasks/:id", h.Update)
					router.GET("/tasks/:id", h.Get)
					router.GET("/tasks", h.List)
					request := func(method, url, body string) []model.Task {
						t.Helper()
						w := httptest.NewRecorder()
						router.ServeHTTP(w, httptest.NewRequest(method, url, strings.NewReader(body)))
						var reply struct {
							Data json.RawMessage `json:"data"`
						}
						if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
							t.Fatalf("%s %s %s: %d %s", stage, method, url, w.Code, w.Body.String())
						}
						var rows []model.Task
						if strings.HasPrefix(url, "/tasks?") {
							if err := json.Unmarshal(reply.Data, &rows); err != nil {
								t.Fatal(err)
							}
						} else {
							var item model.Task
							if err := json.Unmarshal(reply.Data, &item); err != nil {
								t.Fatal(err)
							}
							rows = []model.Task{item}
						}
						return rows
					}
					path := fmt.Sprintf("/tasks/%d", raw.ID)
					var current model.Task
					if err := db.First(&current, raw.ID).Error; err != nil {
						t.Fatal(err)
					}
					name := fmt.Sprintf("edit-%s-%d", strings.ReplaceAll(stage, " ", "-"), userID)
					edited := request(http.MethodPut, path, fmt.Sprintf(`{"name":%q,"expected_revision":%q}`, name, task.TaskRevision(current)))[0]
					got := request(http.MethodGet, path, "")[0]
					rows := request(http.MethodGet, "/tasks?keyword="+name, "")
					if len(rows) != 1 {
						t.Fatalf("%s missing task", stage)
					}
					for _, item := range []model.Task{edited, got, rows[0]} {
						if item.Name != name || item.Status != got.Status {
							t.Fatalf("%s inconsistent task projection", stage)
						}
						if full || trigger == "retry" {
							if item.LastError != raw.LastError || item.RetryCount != raw.RetryCount || item.Status != raw.Status {
								t.Fatalf("%s actor=%d latest value mismatch: status=%q error=%q retries=%d", stage, userID, item.Status, item.LastError, item.RetryCount)
							}
						} else if item.LastError != "" || item.RetryCount != 0 {
							t.Fatalf("%s previous private cache visible", stage)
						}
						if full != (item.LastRunAt != nil) {
							t.Fatalf("%s actor=%d wrong start attribution", stage, userID)
						}
						if !full && stage == "both pruned" && trigger != "retry" && item.Status != "pending" {
							t.Fatalf("expired status visible: %s", item.Status)
						}
					}
					filtered := request(http.MethodGet, "/tasks?status=failed&keyword="+name, "")
					if (len(filtered) == 1) != (got.Status == "failed") {
						t.Fatalf("%s filter disagreed with response", stage)
					}
					scope := ws.AccessScope{UserID: userID, Role: "operator", AllowedNodeIDs: map[uint]struct{}{raw.NodeID: {}}}
					if full {
						scope.AllowedNodeIDs[secondary] = struct{}{}
					}
					assertCacheReplay(t, db, scope, raw.ID, cursor.ID, visible.ID, got.Status)
				}
			})
		})
	}
}
func assertCacheReplay(t *testing.T, db *gorm.DB, access ws.AccessScope, taskID, cursor, logID uint, status string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub := ws.NewHub(db, nil, true)
	go hub.Run(ctx)
	r := gin.New()
	r.GET("/logs", func(c *gin.Context) { hub.ServeWS(c, func(string) (ws.AccessScope, error) { return access, nil }) })
	server := httptest.NewServer(r)
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws%s/logs?task_id=%d&since_id=%d", strings.TrimPrefix(server.URL, "http"), taskID, cursor), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close websocket: %v", err)
		}
	}()
	if err := conn.WriteJSON(map[string]string{"type": "auth", "token": "fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for {
		var event ws.LogEvent
		if err := conn.ReadJSON(&event); err != nil {
			t.Fatal(err)
		}
		if event.LogID == logID {
			if event.Status != status {
				t.Fatalf("replay=%q wanted %q", event.Status, status)
			}
			return
		}
	}
}
