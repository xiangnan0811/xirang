package ws

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestLoadBackfillEventsBySinceIDAndTaskID(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskLog{}); err != nil {
		t.Fatalf("初始化任务/任务日志表失败: %v", err)
	}

	task1 := model.Task{Name: "task-1", NodeID: 1, ExecutorType: "rsync", Status: "success"}
	task2 := model.Task{Name: "task-2", NodeID: 1, ExecutorType: "rsync", Status: "failed"}
	if err := db.Create(&task1).Error; err != nil {
		t.Fatalf("创建任务 1 失败: %v", err)
	}
	if err := db.Create(&task2).Error; err != nil {
		t.Fatalf("创建任务 2 失败: %v", err)
	}

	logs := []model.TaskLog{
		{TaskID: task1.ID, Level: "info", Message: "task1-log1"},
		{TaskID: task1.ID, Level: "warn", Message: "task1-log2"},
		{TaskID: task2.ID, Level: "error", Message: "task2-log1"},
	}
	for _, one := range logs {
		if err := db.Create(&one).Error; err != nil {
			t.Fatalf("创建任务日志失败: %v", err)
		}
	}

	hub := NewHub(db, nil, false)

	events, err := hub.loadBackfillEvents(1, nil, AccessScope{})
	if err != nil {
		t.Fatalf("加载补日志失败: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("since_id=1 期望返回2条，实际: %d", len(events))
	}
	if events[0].LogID != 2 || events[1].LogID != 3 {
		t.Fatalf("补日志游标顺序错误，实际: %d, %d", events[0].LogID, events[1].LogID)
	}
	if events[0].Status != "success" || events[1].Status != "failed" {
		t.Fatalf("补日志状态映射不符合预期，实际: %q, %q", events[0].Status, events[1].Status)
	}

	taskID := task1.ID
	events, err = hub.loadBackfillEvents(0, &taskID, AccessScope{})
	if err != nil {
		t.Fatalf("按 task_id 加载补日志失败: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("task_id=1 期望返回2条，实际: %d", len(events))
	}
	if events[0].TaskID != task1.ID || events[1].TaskID != task1.ID {
		t.Fatalf("task_id 过滤不符合预期")
	}
	if events[0].Status != "success" || events[1].Status != "success" {
		t.Fatalf("按 task_id 加载补日志时应带当前任务状态，实际: %q, %q", events[0].Status, events[1].Status)
	}
}

func TestLoadBackfillEventsSanitizesLegacyMessagesWithoutMutatingRows(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskLog{}); err != nil {
		t.Fatalf("初始化任务/任务日志表失败: %v", err)
	}

	task := model.Task{Name: "legacy-task", NodeID: 1, ExecutorType: "rsync", Status: "running"}
	otherTask := model.Task{Name: "other-task", NodeID: 1, ExecutorType: "rsync", Status: "failed"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatalf("创建目标任务失败: %v", err)
	}
	if err := db.Create(&otherTask).Error; err != nil {
		t.Fatalf("创建其他任务失败: %v", err)
	}

	createdAt := time.Date(2026, 5, 24, 10, 30, 0, 123456000, time.UTC)
	cursor := model.TaskLog{TaskID: task.ID, Level: "info", Message: "cursor-log", CreatedAt: createdAt.Add(-2 * time.Minute)}
	if err := db.Create(&cursor).Error; err != nil {
		t.Fatalf("创建游标日志失败: %v", err)
	}

	rawMessage := `proxy=https://proxy.internal.example/tunnel?token=FAKE_PROXY_TOKEN_FOR_TEST_ONLY private=FAKE_PRIVATE_VALUE_FOR_TEST_ONLY path=/srv/private/source host=prod-db.internal.example command: mysqldump -h prod-db.internal.example -pFAKE_PASSWORD_FOR_TEST_ONLY; stdout: root@backup.internal.example:/backup/tenant-a token=FAKE_OUTPUT_TOKEN_FOR_TEST_ONLY`
	legacyLog := model.TaskLog{TaskID: task.ID, Level: "error", Message: rawMessage, CreatedAt: createdAt}
	if err := db.Create(&legacyLog).Error; err != nil {
		t.Fatalf("创建遗留原始日志失败: %v", err)
	}
	otherLog := model.TaskLog{TaskID: otherTask.ID, Level: "error", Message: "other-task-log", CreatedAt: createdAt.Add(time.Second)}
	if err := db.Create(&otherLog).Error; err != nil {
		t.Fatalf("创建其他任务日志失败: %v", err)
	}
	targetSafeLog := model.TaskLog{TaskID: task.ID, Level: "info", Message: "target-safe-log", CreatedAt: createdAt.Add(2 * time.Second)}
	if err := db.Create(&targetSafeLog).Error; err != nil {
		t.Fatalf("创建目标安全日志失败: %v", err)
	}

	hub := NewHub(db, nil, false)
	taskID := task.ID
	events, err := hub.loadBackfillEvents(cursor.ID, &taskID, AccessScope{})
	if err != nil {
		t.Fatalf("加载带过滤的补日志失败: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("期望返回 2 条目标任务补日志，实际: %d", len(events))
	}
	if events[0].LogID != legacyLog.ID || events[1].LogID != targetSafeLog.ID {
		t.Fatalf("补日志顺序/过滤不符合预期，实际 log_id: %d, %d", events[0].LogID, events[1].LogID)
	}
	if events[0].TaskID != task.ID || events[0].Level != "error" || events[0].Status != "running" {
		t.Fatalf("补日志元数据不符合预期: task_id=%d level=%q status=%q", events[0].TaskID, events[0].Level, events[0].Status)
	}
	if !events[0].Timestamp.Equal(createdAt) {
		t.Fatalf("补日志时间戳不符合预期，期望 %s，实际 %s", createdAt, events[0].Timestamp)
	}

	forbidden := []string{
		"proxy.internal.example",
		"FAKE_PROXY_TOKEN_FOR_TEST_ONLY",
		"FAKE_PRIVATE_VALUE_FOR_TEST_ONLY",
		"/srv/private/source",
		"prod-db.internal.example",
		"mysqldump",
		"FAKE_PASSWORD_FOR_TEST_ONLY",
		"root@backup.internal.example",
		"/backup/tenant-a",
		"FAKE_OUTPUT_TOKEN_FOR_TEST_ONLY",
	}
	for _, item := range forbidden {
		if strings.Contains(events[0].Message, item) {
			t.Fatalf("补日志消息泄露敏感片段 %q: %s", item, events[0].Message)
		}
	}
	if !strings.Contains(events[0].Message, "[命令已隐藏]") {
		t.Fatalf("期望补日志消息包含命令隐藏占位符，实际: %q", events[0].Message)
	}

	var stored model.TaskLog
	if err := db.First(&stored, legacyLog.ID).Error; err != nil {
		t.Fatalf("读取遗留日志失败: %v", err)
	}
	if stored.Message != rawMessage {
		t.Fatalf("补日志读取不应修改存储行，期望 %q，实际 %q", rawMessage, stored.Message)
	}
}

func TestLoadBackfillEventsLeavesStatusEmptyWhenTaskMissing(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskLog{}); err != nil {
		t.Fatalf("初始化任务/任务日志表失败: %v", err)
	}

	if err := db.Create(&model.TaskLog{TaskID: 999, Level: "info", Message: "orphan-log"}).Error; err != nil {
		t.Fatalf("创建孤立任务日志失败: %v", err)
	}

	hub := NewHub(db, nil, false)
	events, err := hub.loadBackfillEvents(0, nil, AccessScope{})
	if err != nil {
		t.Fatalf("加载孤立补日志失败: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("期望返回1条补日志，实际: %d", len(events))
	}
	if events[0].Status != "" {
		t.Fatalf("缺失任务映射时 status 应为空，实际: %q", events[0].Status)
	}
}

func TestLoadBackfillEventsHidesMissingTaskLogsForViewer(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskLog{}); err != nil {
		t.Fatalf("初始化任务/任务日志表失败: %v", err)
	}

	if err := db.Create(&model.TaskLog{TaskID: 999, Level: "info", Message: "orphan-log"}).Error; err != nil {
		t.Fatalf("创建孤立任务日志失败: %v", err)
	}

	hub := NewHub(db, nil, false)
	events, err := hub.loadBackfillEvents(0, nil, AccessScope{Role: "viewer"})
	if err != nil {
		t.Fatalf("加载 viewer 补日志失败: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("viewer 不应看到孤立补日志，实际: %d", len(events))
	}
}

func TestLoadBackfillEventsAllowsViewerToSeeExistingTaskLogs(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskLog{}); err != nil {
		t.Fatalf("初始化任务/任务日志表失败: %v", err)
	}

	task := model.Task{Name: "visible-task", NodeID: 1, ExecutorType: "rsync", Status: "success"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	if err := db.Create(&model.TaskLog{TaskID: task.ID, Level: "info", Message: "visible-log"}).Error; err != nil {
		t.Fatalf("创建任务日志失败: %v", err)
	}
	// 孤立日志：不应出现在 viewer 结果中
	if err := db.Create(&model.TaskLog{TaskID: 9999, Level: "info", Message: "orphan-log"}).Error; err != nil {
		t.Fatalf("创建孤立日志失败: %v", err)
	}

	hub := NewHub(db, nil, false)
	events, err := hub.loadBackfillEvents(0, nil, AccessScope{Role: "viewer"})
	if err != nil {
		t.Fatalf("加载 viewer 补日志失败: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("viewer 应看到 1 条存活任务日志，实际: %d", len(events))
	}
	if events[0].TaskID != task.ID {
		t.Fatalf("viewer 日志 task_id 不符，期望 %d，实际 %d", task.ID, events[0].TaskID)
	}
}

func TestLoadBackfillEventsAppliesTaskAccessChecker(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskLog{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}, &model.NodeOwner{}); err != nil {
		t.Fatalf("初始化任务/任务日志表失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: 1, UserID: 77}).Error; err != nil {
		t.Fatal(err)
	}

	task1 := model.Task{Name: "task-1", NodeID: 1, ExecutorType: "rsync", Status: "success"}
	task2 := model.Task{Name: "task-2", NodeID: 2, ExecutorType: "rsync", Status: "failed"}
	if err := db.Create(&task1).Error; err != nil {
		t.Fatalf("创建任务 1 失败: %v", err)
	}
	if err := db.Create(&task2).Error; err != nil {
		t.Fatalf("创建任务 2 失败: %v", err)
	}

	for _, one := range []model.TaskLog{
		{TaskID: task1.ID, Level: "info", Message: "task1-log"},
		{TaskID: task2.ID, Level: "warn", Message: "task2-log"},
	} {
		if err := db.Create(&one).Error; err != nil {
			t.Fatalf("创建任务日志失败: %v", err)
		}
	}

	hub := NewHub(db, nil, false)
	events, err := hub.loadBackfillEvents(0, nil, AccessScope{
		Role: "operator", UserID: 77,
		AllowedNodeIDs: map[uint]struct{}{
			task1.NodeID: {},
		},
	})
	if err != nil {
		t.Fatalf("带权限检查器加载补日志失败: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("期望仅返回 1 条可访问日志，实际: %d", len(events))
	}
	if events[0].TaskID != task1.ID {
		t.Fatalf("补日志权限过滤失效，实际 task_id=%d", events[0].TaskID)
	}
}

func TestHubCheckOriginRejectsEmptyOriginByDefault(t *testing.T) {
	hub := NewHub(nil, []string{"https://xirang.example.com"}, false)
	upgrader := hub.newUpgrader()

	req := httptest.NewRequest("GET", "http://localhost/ws", nil)
	if upgrader.CheckOrigin(req) {
		t.Fatalf("默认配置下空 Origin 应被拒绝")
	}

	req = httptest.NewRequest("GET", "http://localhost/ws", nil)
	req.Header.Set("Origin", "https://xirang.example.com")
	if !upgrader.CheckOrigin(req) {
		t.Fatalf("匹配白名单 Origin 应允许")
	}
}

func TestLoadBackfillEventsFiltersOperatorScope(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskLog{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}, &model.NodeOwner{}); err != nil {
		t.Fatalf("初始化任务/任务日志表失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: 1, UserID: 77}).Error; err != nil {
		t.Fatal(err)
	}

	task1 := model.Task{Name: "task-1", NodeID: 1, ExecutorType: "rsync", Status: "running"}
	task2 := model.Task{Name: "task-2", NodeID: 2, ExecutorType: "rsync", Status: "running"}
	if err := db.Create(&task1).Error; err != nil {
		t.Fatalf("创建任务 1 失败: %v", err)
	}
	if err := db.Create(&task2).Error; err != nil {
		t.Fatalf("创建任务 2 失败: %v", err)
	}
	if err := db.Create(&model.TaskLog{TaskID: task1.ID, Level: "info", Message: "task1"}).Error; err != nil {
		t.Fatalf("创建 task1 日志失败: %v", err)
	}
	if err := db.Create(&model.TaskLog{TaskID: task2.ID, Level: "info", Message: "task2"}).Error; err != nil {
		t.Fatalf("创建 task2 日志失败: %v", err)
	}

	hub := NewHub(db, nil, false)
	events, err := hub.loadBackfillEvents(0, nil, AccessScope{
		Role: "operator", UserID: 77,
		AllowedNodeIDs: map[uint]struct{}{
			1: {},
		},
	})
	if err != nil {
		t.Fatalf("加载带 ownership 过滤的补日志失败: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("operator 仅应看到所属节点日志，实际返回 %d 条", len(events))
	}
	if events[0].TaskID != task1.ID {
		t.Fatalf("operator 不应看到未授权任务日志，实际 task_id=%d", events[0].TaskID)
	}
}

func TestClientCanAccessTaskUsesOperatorScope(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.NodeOwner{}); err != nil {
		t.Fatalf("初始化任务表失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: 1, UserID: 77}).Error; err != nil {
		t.Fatal(err)
	}

	task1 := model.Task{Name: "task-1", NodeID: 1, ExecutorType: "rsync", Status: "running"}
	task2 := model.Task{Name: "task-2", NodeID: 2, ExecutorType: "rsync", Status: "running"}
	if err := db.Create(&task1).Error; err != nil {
		t.Fatalf("创建任务 1 失败: %v", err)
	}
	if err := db.Create(&task2).Error; err != nil {
		t.Fatalf("创建任务 2 失败: %v", err)
	}

	hub := NewHub(db, nil, false)
	cl := &client{
		access: AccessScope{
			Role: "operator", UserID: 77,
			AllowedNodeIDs: map[uint]struct{}{
				1: {},
			},
		},
	}

	if !hub.canAccessTask(cl.access, task1.ID) {
		t.Fatalf("operator 应可访问所属节点任务")
	}
	if hub.canAccessTask(cl.access, task2.ID) {
		t.Fatalf("operator 不应可访问未授权节点任务")
	}
}

func TestServeWSFailsClosedWhenSourceQueryFails(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.TaskRun{}, &model.TaskLog{}, &model.RestoreDrillEvidence{}, &model.NodeOwner{}); err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "task", NodeID: 1, ExecutorType: "rsync"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: 1, UserID: 77}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().RenameTable("task_backup_source_nodes", "unavailable_source_nodes"); err != nil {
		t.Fatal(err)
	}
	hub := NewHub(db, nil, true)
	access := AccessScope{Role: "operator", UserID: 77, AllowedNodeIDs: map[uint]struct{}{1: {}}}
	server := newRawLogsServer(t, hub, func(string) (AccessScope, error) { return access, nil })
	for _, tc := range []struct {
		query string
		code  int
	}{
		{fmt.Sprintf("?task_id=%d", task.ID), websocket.ClosePolicyViolation},
		{"?since_id=1", websocket.CloseInternalServerErr},
	} {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/logs"+tc.query, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"auth","token":"test"}`)); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _, err = conn.ReadMessage()
		_ = conn.Close()
		var closeErr *websocket.CloseError
		if !errors.As(err, &closeErr) || closeErr.Code != tc.code {
			t.Fatalf("query %s: close=%v, want code %d", tc.query, err, tc.code)
		}
	}
}

func TestClientCanAccessTaskRechecksTaskNode(t *testing.T) {
	db := openHubTestDB(t)
	if err := db.AutoMigrate(&model.Task{}, &model.NodeOwner{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: 1, UserID: 77}).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "task-node", NodeID: 1, ExecutorType: "rsync"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	hub := NewHub(db, nil, false)
	access := AccessScope{Role: "operator", UserID: 77, AllowedNodeIDs: map[uint]struct{}{1: {}}}
	if !hub.canAccessTask(access, task.ID) {
		t.Fatal("initial task access denied")
	}
	if err := db.Model(&task).Update("node_id", 2).Error; err != nil {
		t.Fatal(err)
	}
	if hub.canAccessTask(access, task.ID) {
		t.Fatal("moved task still accessible")
	}
}

func TestHubCheckOriginAllowsEmptyOriginWhenEnabled(t *testing.T) {
	hub := NewHub(nil, []string{"https://xirang.example.com"}, true)
	upgrader := hub.newUpgrader()

	req := httptest.NewRequest("GET", "http://localhost/ws", nil)
	if !upgrader.CheckOrigin(req) {
		t.Fatalf("开启 WS_ALLOW_EMPTY_ORIGIN 后应允许空 Origin")
	}
}

func TestHubCheckOriginAllowsSameHostDifferentPort(t *testing.T) {
	hub := NewHub(nil, nil, false)
	upgrader := hub.newUpgrader()

	req := httptest.NewRequest("GET", "http://192.168.1.20:8080/ws", nil)
	req.Header.Set("Origin", "http://192.168.1.20:5173")
	if !upgrader.CheckOrigin(req) {
		t.Fatalf("同主机跨端口 Origin 应允许")
	}
}

func TestHubCheckOriginRejectsInvalidOrigin(t *testing.T) {
	hub := NewHub(nil, nil, false)
	upgrader := hub.newUpgrader()

	req := httptest.NewRequest("GET", "http://192.168.1.20:8080/ws", nil)
	req.Header.Set("Origin", "null")
	if upgrader.CheckOrigin(req) {
		t.Fatalf("非法 Origin 不应放行")
	}
}

func TestHubCheckOriginRejectsDifferentHost(t *testing.T) {
	hub := NewHub(nil, nil, false)
	upgrader := hub.newUpgrader()

	req := httptest.NewRequest("GET", "http://192.168.1.20:8080/ws", nil)
	req.Header.Set("Origin", "http://evil.com:5173")
	if upgrader.CheckOrigin(req) {
		t.Fatalf("不同主机 Origin 不应放行")
	}
}

var hubTestDBSequence atomic.Uint64

func openHubTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:%s_%d?mode=memory&cache=shared&_loc=UTC", strings.ReplaceAll(t.Name(), "/", "_"), hubTestDBSequence.Add(1))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.TaskBackupSourceNode{}, &model.TaskCacheSourceNode{}, &model.TaskRunSourceNode{}); err != nil {
		t.Fatalf("初始化来源节点表失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("获取测试数据库连接池失败: %v", err)
	}
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭测试数据库连接池失败: %v", err)
		}
	})
	return db
}
func newRawLogsServer(t *testing.T, hub *Hub, authorize func(string) (AccessScope, error)) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	runnerCtx, runnerCancel := context.WithCancel(context.Background())
	go hub.Run(runnerCtx)
	router := gin.New()
	router.GET("/ws/logs", func(c *gin.Context) {
		hub.ServeWS(c, authorize)
	})
	server := httptest.NewServer(router)
	t.Cleanup(func() {
		runnerCancel()
		server.Close()
	})
	return server
}
func dialRawLogs(t *testing.T, server *httptest.Server) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/logs"
	conn, response, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		if response != nil {
			t.Fatalf("logs websocket 握手失败: %v (status=%s)", err, response.Status)
		}
		t.Fatalf("logs websocket 握手失败: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func pendingLogsConnections(hub *Hub) int {
	hub.mu.RLock()
	defer hub.mu.RUnlock()
	return hub.pendingClients
}

func waitForPendingLogsConnections(t *testing.T, hub *Hub, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := pendingLogsConnections(hub); got == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("pending logs websocket 数量未达到 %d，实际 %d", want, pendingLogsConnections(hub))
}

func readRawLogsClose(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("期望 logs websocket 在握手失败后关闭")
	}
}

func TestServeWSRejectsOversizedAuthenticationFrame(t *testing.T) {
	hub := NewHub(nil, nil, true)
	server := newRawLogsServer(t, hub, func(string) (AccessScope, error) {
		return AccessScope{}, nil
	})
	conn := dialRawLogs(t, server)

	authFrame := `{"type":"auth","token":"` + strings.Repeat("a", maxWSAuthMessageBytes) + `"}`
	if err := conn.WriteMessage(websocket.TextMessage, []byte(authFrame)); err != nil {
		t.Fatalf("发送 oversized logs auth frame 失败: %v", err)
	}
	readRawLogsClose(t, conn)
	waitForPendingLogsConnections(t, hub, 0)
	if got := hub.ClientCount(); got != 0 {
		t.Fatalf("oversized auth frame 后不应保留活跃 logs 客户端，实际 %d", got)
	}
}

func TestServeWSRejectsCapPlusOnePendingUnauthenticatedConnections(t *testing.T) {
	hub := NewHub(nil, nil, true)
	hub.maxClients = 2
	server := newRawLogsServer(t, hub, func(string) (AccessScope, error) {
		return AccessScope{}, nil
	})

	first := dialRawLogs(t, server)
	second := dialRawLogs(t, server)
	waitForPendingLogsConnections(t, hub, hub.maxClients)

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/logs"
	third, response, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err == nil {
		_ = third.Close()
		t.Fatal("cap+1 unauthenticated logs connection 应在 HTTP 升级前被拒绝")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("cap+1 logs connection 应返回 503，response=%v err=%v", response, err)
	}

	_ = first.Close()
	_ = second.Close()
	waitForPendingLogsConnections(t, hub, 0)
	if got := hub.ClientCount(); got != 0 {
		t.Fatalf("未认证 logs sockets 关闭后不应保留客户端，实际 %d", got)
	}
}

func TestServeWSReleasesCapacityAfterFailedAuthentication(t *testing.T) {
	hub := NewHub(nil, nil, true)
	server := newRawLogsServer(t, hub, func(string) (AccessScope, error) {
		return AccessScope{}, errors.New("invalid token")
	})
	conn := dialRawLogs(t, server)
	if err := conn.WriteJSON(map[string]string{"type": "auth", "token": "invalid"}); err != nil {
		t.Fatalf("发送 logs auth frame 失败: %v", err)
	}
	readRawLogsClose(t, conn)
	waitForPendingLogsConnections(t, hub, 0)

	// A released reservation must be immediately reusable by another handshake.
	second := dialRawLogs(t, server)
	if err := second.WriteJSON(map[string]string{"type": "auth", "token": "invalid"}); err != nil {
		t.Fatalf("复用释放后的 logs capacity 失败: %v", err)
	}
	readRawLogsClose(t, second)
	waitForPendingLogsConnections(t, hub, 0)
}

func TestServeWSDisconnectReconnectReleasesClients(t *testing.T) {
	hub := NewHub(nil, nil, true)
	hub.maxClients = 1
	server := newRawLogsServer(t, hub, func(string) (AccessScope, error) { return AccessScope{Role: "admin"}, nil })
	waitCount := func(want int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if hub.ClientCount() == want && pendingLogsConnections(hub) == 0 {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("clients=%d pending=%d, want %d", hub.ClientCount(), pendingLogsConnections(hub), want)
	}
	for i := range 10 {
		conn := dialRawLogs(t, server)
		if err := conn.WriteJSON(map[string]string{"type": "auth", "token": "valid"}); err != nil {
			t.Fatal(err)
		}
		waitCount(1)
		hub.Publish(LogEvent{LogID: uint(i + 1)})
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var event LogEvent
		if err := conn.ReadJSON(&event); err != nil || event.LogID != uint(i+1) {
			t.Fatalf("event=%+v err=%v", event, err)
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		waitCount(0)
	}
}

func TestServeWSAuthenticatedFrameLimitIsApplied(t *testing.T) {
	hub := NewHub(nil, nil, true)
	server := newRawLogsServer(t, hub, func(string) (AccessScope, error) {
		return AccessScope{Role: "admin"}, nil
	})
	conn := dialRawLogs(t, server)
	if err := conn.WriteJSON(map[string]string{"type": "auth", "token": "valid"}); err != nil {
		t.Fatalf("发送 logs auth frame 失败: %v", err)
	}
	// The handler does not send an application-level auth acknowledgement. A
	// ping confirms that the authenticated client was admitted before the
	// oversized control frame is sent.
	if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
		t.Fatalf("发送 logs ping 失败: %v", err)
	}
	waitForPendingLogsConnections(t, hub, 0)
	if err := conn.WriteMessage(websocket.TextMessage, []byte(strings.Repeat("x", maxWSLogMessageBytes+1))); err != nil {
		t.Fatalf("发送 oversized authenticated logs frame 失败: %v", err)
	}
	readRawLogsClose(t, conn)
}
