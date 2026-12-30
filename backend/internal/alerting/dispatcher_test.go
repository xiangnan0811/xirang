package alerting

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/slo"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestRaiseTaskFailureDedupWindow(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "15m")

	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}, &model.AlertDelivery{}, &model.Integration{}); err != nil {
		t.Fatalf("初始化告警表失败: %v", err)
	}

	task := model.Task{
		ID:     1,
		NodeID: 2,
		Node: model.Node{
			Name: "node-a",
		},
	}

	if err := RaiseTaskFailure(db, task, nil, "执行失败"); err != nil {
		t.Fatalf("首次创建告警失败: %v", err)
	}
	if err := RaiseTaskFailure(db, task, nil, "执行失败-重复"); err != nil {
		t.Fatalf("重复创建告警失败: %v", err)
	}

	var count int64
	if err := db.Model(&model.Alert{}).Count(&count).Error; err != nil {
		t.Fatalf("统计告警数量失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("去重窗口内应仅保留1条告警，实际: %d", count)
	}
}

func TestSendProbeTelegramNormalizesEndpointAndUsesChatID(t *testing.T) {
	var called bool
	var gotPath string
	var gotChatID string
	var gotText string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		gotPath = r.URL.Path
		if err := r.ParseForm(); err != nil {
			t.Fatalf("解析表单失败: %v", err)
		}
		gotChatID = r.Form.Get("chat_id")
		gotText = r.Form.Get("text")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	channel := model.Integration{
		Type:     "telegram",
		Endpoint: server.URL + "/bot123456:ABC/getUpdates?chat_id=-100100",
	}
	if err := SendProbe(channel); err != nil {
		t.Fatalf("期望测试发送成功，实际错误: %v", err)
	}
	if !called {
		t.Fatalf("期望触发 Telegram 请求")
	}
	if gotPath != "/bot123456:ABC/sendMessage" {
		t.Fatalf("期望自动归一化到 sendMessage，实际路径: %s", gotPath)
	}
	if gotChatID != "-100100" {
		t.Fatalf("期望携带 chat_id，实际: %s", gotChatID)
	}
	if !strings.Contains(gotText, "XiRang") {
		t.Fatalf("期望消息正文包含 XiRang，实际: %s", gotText)
	}
}

func TestSendProbeTelegramRequiresChatID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	channel := model.Integration{
		Type:     "telegram",
		Endpoint: server.URL + "/bot123456:ABC/sendMessage",
	}
	err := SendProbe(channel)
	if err == nil {
		t.Fatalf("期望缺少 chat_id 时返回错误")
	}
	if !strings.Contains(err.Error(), "chat_id") {
		t.Fatalf("期望错误提示包含 chat_id，实际: %v", err)
	}
}

func TestSendProbeTelegramReturnsDescriptionOnHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"ok":false,"description":"Not Found"}`))
	}))
	defer server.Close()

	channel := model.Integration{
		Type:     "telegram",
		Endpoint: server.URL + "/bot123456:ABC/sendMessage?chat_id=123",
	}
	err := SendProbe(channel)
	if err == nil {
		t.Fatalf("期望 HTTP 404 时返回错误")
	}
	if !strings.Contains(err.Error(), "http 404") {
		t.Fatalf("期望错误提示包含 http 状态码，实际: %v", err)
	}
	if !strings.Contains(err.Error(), "Not Found") {
		t.Fatalf("期望错误提示包含响应描述，实际: %v", err)
	}
}

func TestSendProbeTelegramForwardsOptionalParams(t *testing.T) {
	var gotParseMode string
	var gotDisablePreview string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("解析表单失败: %v", err)
		}
		gotParseMode = r.Form.Get("parse_mode")
		gotDisablePreview = r.Form.Get("disable_web_page_preview")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	channel := model.Integration{
		Type:     "telegram",
		Endpoint: server.URL + "/bot123456:ABC/sendMessage?chat_id=-100&parse_mode=HTML&disable_web_page_preview=true",
	}
	if err := SendProbe(channel); err != nil {
		t.Fatalf("期望发送成功，实际错误: %v", err)
	}
	if gotParseMode != "HTML" {
		t.Fatalf("期望 parse_mode=HTML，实际: %s", gotParseMode)
	}
	if gotDisablePreview != "true" {
		t.Fatalf("期望 disable_web_page_preview=true，实际: %s", gotDisablePreview)
	}
}

func TestCooldownPreventsRedelivery(t *testing.T) {
	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}, &model.AlertDelivery{}, &model.Integration{}); err != nil {
		t.Fatalf("初始化告警表失败: %v", err)
	}

	// 创建通道（cooldown 5 分钟）
	channel := model.Integration{
		Type:            "webhook",
		Name:            "test-cooldown",
		Endpoint:        "http://localhost:9999/webhook",
		Enabled:         true,
		FailThreshold:   1,
		CooldownMinutes: 5,
	}
	db.Create(&channel)

	// 模拟最近一次成功投递；只有 provider-success 时间才参与冷却。
	sentAt := time.Now().UTC()
	delivery := model.AlertDelivery{
		AlertID:       1,
		IntegrationID: channel.ID,
		Status:        "sent",
		SentAt:        &sentAt,
		CreatedAt:     sentAt.Add(-time.Hour),
	}
	db.Create(&delivery)

	// 验证冷却期内
	now := time.Now()
	if !inCooldown(db, channel.ID, channel.CooldownMinutes, now) {
		t.Fatalf("刚投递后应处于冷却期")
	}

	// 冷却期过后
	later := now.Add(6 * time.Minute)
	if inCooldown(db, channel.ID, channel.CooldownMinutes, later) {
		t.Fatalf("冷却期过后不应拦截")
	}
}
func TestCooldownUsesProviderSuccessTimeline(t *testing.T) {
	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}, &model.AlertDelivery{}, &model.Integration{}); err != nil {
		t.Fatalf("初始化告警表失败: %v", err)
	}
	channel := model.Integration{
		Type:            "webhook",
		Name:            "test-cooldown-timeline",
		Endpoint:        "http://localhost:9999/webhook",
		Enabled:         true,
		FailThreshold:   1,
		CooldownMinutes: 5,
	}
	if err := db.Create(&channel).Error; err != nil {
		t.Fatalf("create channel: %v", err)
	}

	now := time.Now()
	olderCreatedAt := now.Add(-20 * time.Minute)
	newerCreatedAt := now.Add(-10 * time.Minute)
	older := model.AlertDelivery{
		AlertID: 1, IntegrationID: channel.ID, Status: model.AlertDeliveryStatusFailed,
		CreatedAt: olderCreatedAt, UpdatedAt: olderCreatedAt,
	}
	newerSuccessAt := now.Add(-8 * time.Minute)
	newer := model.AlertDelivery{
		AlertID: 2, IntegrationID: channel.ID, Status: model.AlertDeliveryStatusSent,
		SentAt: &newerSuccessAt, CreatedAt: newerCreatedAt, UpdatedAt: newerCreatedAt,
	}
	historical := model.AlertDelivery{
		AlertID: 3, IntegrationID: channel.ID, Status: model.AlertDeliveryStatusSent,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.Create(&older).Error; err != nil {
		t.Fatalf("create older delivery: %v", err)
	}
	if err := db.Create(&newer).Error; err != nil {
		t.Fatalf("create newer delivery: %v", err)
	}
	if err := db.Create(&historical).Error; err != nil {
		t.Fatalf("create historical delivery: %v", err)
	}
	if inCooldown(db, channel.ID, channel.CooldownMinutes, now) {
		t.Fatal("historical sent row and older success must not enter cooldown")
	}

	olderSuccessAt := now.Add(-time.Minute)
	if err := db.Model(&model.AlertDelivery{}).Where("id = ?", older.ID).Updates(map[string]interface{}{
		"status": model.AlertDeliveryStatusSent, "sent_at": olderSuccessAt,
	}).Error; err != nil {
		t.Fatalf("record failure-to-success transition: %v", err)
	}
	if !inCooldown(db, channel.ID, channel.CooldownMinutes, now) {
		t.Fatal("a later provider success from an older intent must enter cooldown")
	}
}

func TestRaiseTaskFailureStoresRunID(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")

	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}, &model.AlertDelivery{}, &model.Integration{}); err != nil {
		t.Fatalf("初始化告警表失败: %v", err)
	}

	task := model.Task{
		ID:     10,
		NodeID: 1,
		Node:   model.Node{Name: "node-run-id"},
	}
	runID := uint(42)

	if err := RaiseTaskFailure(db, task, &runID, "测试关联 run_id"); err != nil {
		t.Fatalf("创建告警失败: %v", err)
	}

	var alert model.Alert
	if err := db.First(&alert).Error; err != nil {
		t.Fatalf("查询告警失败: %v", err)
	}
	if alert.TaskRunID == nil || *alert.TaskRunID != runID {
		t.Fatalf("Alert.TaskRunID 期望 %d，实际 %v", runID, alert.TaskRunID)
	}
}

func TestResolveTaskAlertsOnlyAffectsOpenAndAcked(t *testing.T) {
	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}, &model.AlertDelivery{}, &model.Integration{}); err != nil {
		t.Fatalf("初始化告警表失败: %v", err)
	}

	taskID := uint(5)
	// open 状态
	openAlert := model.Alert{NodeID: 1, NodeName: "n", TaskID: &taskID, Severity: "critical", Status: "open", ErrorCode: "XR-1", Message: "open", TriggeredAt: time.Now()}
	db.Create(&openAlert)
	// acked 状态
	ackedAlert := model.Alert{NodeID: 1, NodeName: "n", TaskID: &taskID, Severity: "critical", Status: "acked", ErrorCode: "XR-2", Message: "acked", TriggeredAt: time.Now()}
	db.Create(&ackedAlert)
	// resolved 状态（不应被修改）
	resolvedAlert := model.Alert{NodeID: 1, NodeName: "n", TaskID: &taskID, Severity: "critical", Status: "resolved", ErrorCode: "XR-3", Message: "already-resolved", TriggeredAt: time.Now()}
	db.Create(&resolvedAlert)

	if err := ResolveTaskAlerts(db, taskID, "已恢复"); err != nil {
		t.Fatalf("ResolveTaskAlerts 失败: %v", err)
	}

	var alerts []model.Alert
	db.Order("id asc").Find(&alerts)

	if alerts[0].Status != "resolved" {
		t.Fatalf("open 告警应变为 resolved，实际 %s", alerts[0].Status)
	}
	if alerts[1].Status != "resolved" {
		t.Fatalf("acked 告警应变为 resolved，实际 %s", alerts[1].Status)
	}
	if alerts[2].Message != "already-resolved" {
		t.Fatalf("已 resolved 的告警 message 不应被修改，实际 %s", alerts[2].Message)
	}
}

func TestRaiseVerificationFailureStoresRunID(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")

	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(&model.Alert{}, &model.AlertDelivery{}, &model.Integration{}); err != nil {
		t.Fatalf("初始化告警表失败: %v", err)
	}

	task := model.Task{
		ID:     20,
		NodeID: 1,
		Node:   model.Node{Name: "node-verify"},
	}
	runID := uint(99)

	if err := RaiseVerificationFailure(db, task, &runID, "校验失败"); err != nil {
		t.Fatalf("创建校验告警失败: %v", err)
	}

	var alert model.Alert
	db.First(&alert)
	if alert.Severity != "warning" {
		t.Fatalf("校验告警 severity 期望 warning，实际 %s", alert.Severity)
	}
	if alert.TaskRunID == nil || *alert.TaskRunID != runID {
		t.Fatalf("Alert.TaskRunID 期望 %d，实际 %v", runID, alert.TaskRunID)
	}
}

func TestDispatch_FailedSendIsMarkedRetrying(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")
	db := setupTestDB(t)

	// FailThreshold=1: 至少 1 个 open 告警才触发投递；Status 明确设为 "open"
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: "http://127.0.0.1:1", FailThreshold: 1})

	alert := &model.Alert{
		NodeID:      1,
		NodeName:    "node-a",
		ErrorCode:   "probe_down",
		Severity:    "warn",
		Status:      "open",
		Message:     "probe failed",
		TriggeredAt: time.Now(),
	}
	if err := raiseAndDispatch(db, alert); err != nil {
		t.Fatal(err)
	}

	// The fast path waits for the delivery attempt, but the final notification update remains asynchronous.

	var d model.AlertDelivery
	if err := db.Where("alert_id = ?", alert.ID).First(&d).Error; err != nil {
		t.Fatalf("delivery row not found (alert_id=%d): %v", alert.ID, err)
	}
	if d.Status != "retrying" {
		t.Fatalf("expected retrying, got %q (last_error=%q)", d.Status, d.LastError)
	}
	if d.AttemptCount != 1 {
		t.Fatalf("expected attempts=1, got %d", d.AttemptCount)
	}
	if d.NextRetryAt == nil {
		t.Fatal("expected NextRetryAt set")
	}
}

func openAlertingTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	secure.ResetForTesting()
	t.Setenv("DATA_ENCRYPTION_KEY", "dGVzdC1rZXktZGF0YS1lbmNyeXB0aW9uLWtleS0zMmIh")
	dsn := fmt.Sprintf("file:%s/alerting.db?_journal_mode=WAL&_busy_timeout=5000&_txlock=immediate&_loc=UTC", t.TempDir())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("获取测试数据库连接失败: %v", err)
	}
	t.Cleanup(func() {
		// Close prevents new work, but an in-flight connection can still own
		// SQLite WAL files until its last query returns, even for failed sends.
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close alert database: %v", err)
		}
		waitForDispatchDB(t, "connection drain", func() bool {
			return sqlDB.Stats().OpenConnections == 0
		})
	})
	if err := db.AutoMigrate(&model.AlertEscalationEvent{}); err != nil {
		t.Fatalf("初始化告警升级事件表失败: %v", err)
	}
	return db
}

// setupTestDB 初始化包含静默规则所需全部表的测试数据库
func setupTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(
		&model.Alert{},
		&model.AlertDelivery{},
		&model.Integration{},
		&model.Node{},
		&model.Silence{},
	); err != nil {
		t.Fatalf("初始化测试表失败: %v", err)
	}
	return db
}

// waitForLastNotification waits for the dispatcher's final asynchronous DB write.
// A delivery row alone is not sufficient: its intent is committed before sending.
func waitForLastNotification(t *testing.T, db *gorm.DB, alertID uint) {
	t.Helper()
	waitForDispatchDB(t, fmt.Sprintf("alert %d notification update", alertID), func() bool {
		var alert model.Alert
		if err := db.First(&alert, alertID).Error; err != nil {
			t.Fatalf("load alert %d: %v", alertID, err)
		}
		return alert.LastNotifiedAt != nil
	})
}

func waitForDispatchDB(t *testing.T, operation string, done func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !done() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", operation)
		case <-ticker.C:
		}
	}
}

func TestDispatch_SilencedAlertIsNotDelivered(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")
	db := setupTestDB(t)
	now := time.Now()

	// 创建节点
	node := model.Node{ID: 1, Name: "node-a", Host: "1.2.3.4", Port: 22, Tags: "prod"}
	db.Create(&node)

	// 创建匹配 node 1 + error_code "probe_down" 的静默规则
	nodeID := uint(1)
	db.Create(&model.Silence{
		Name:          "maint",
		MatchNodeID:   &nodeID,
		MatchCategory: "probe_down",
		StartsAt:      now.Add(-time.Hour),
		EndsAt:        now.Add(time.Hour),
		CreatedBy:     1,
	})

	// 创建通道（使用本地 httptest server，快速响应）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: srv.URL})

	// 直接调用内部函数（同包内测试可访问），不预先创建 alert
	alert := model.Alert{
		NodeID:      1,
		NodeName:    "node-a",
		ErrorCode:   "probe_down",
		Severity:    "warn",
		Status:      "open",
		Message:     "probe failed",
		TriggeredAt: now,
	}
	_ = raiseAndDispatch(db, &alert)

	// alert 由 raiseAndDispatch 写入，ID 已被填充
	var count int64
	db.Model(&model.AlertDelivery{}).Count(&count)
	if count != 0 {
		t.Fatalf("期望 0 条投递记录（已静默），实际 %d", count)
	}
}

func TestDispatch_SecondAlertInGroupWindowIsSuppressed(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")
	db := setupTestDB(t)
	db.Create(&model.Node{ID: 1, Name: "node-a"})
	// FailThreshold=1：openCount 需 >= 1 才触发投递（与其他 dispatcher 测试保持一致）
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: "http://127.0.0.1:1", FailThreshold: 1})

	// 重置包级分组状态，确保测试幂等
	SetSharedGroupingForTest(NewGrouping(5 * time.Minute))
	t.Cleanup(func() { SetSharedGroupingForTest(NewGrouping(5 * time.Minute)) })

	// Status 必须为 "open"，openCount 查询才能命中并满足 FailThreshold>=1
	alert1 := &model.Alert{NodeID: 1, NodeName: "node-a", ErrorCode: "probe_down", Severity: "warn", Status: "open", Message: "first", TriggeredAt: time.Now()}
	if err := raiseAndDispatch(db, alert1); err != nil {
		t.Fatal(err)
	}

	alert2 := &model.Alert{NodeID: 1, NodeName: "node-a", ErrorCode: "probe_down", Severity: "warn", Status: "open", Message: "second", TriggeredAt: time.Now()}
	if err := raiseAndDispatch(db, alert2); err != nil {
		t.Fatal(err)
	}

	var deliveries int64
	db.Model(&model.AlertDelivery{}).Count(&deliveries)
	if deliveries != 1 {
		t.Fatalf("expected 1 delivery (second grouped-out), got %d", deliveries)
	}
}

func TestDispatch_SLOBreachUsesXRSLOPrefix(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")
	db := setupTestDB(t)
	sloDef := &model.SLODefinition{ID: 1, Name: "test slo", MetricType: "success_rate", Threshold: 0.973, WindowDays: 28, Enabled: true, CreatedBy: 1}
	// Two failures in 37 recent runs, with 98 successes across the full 100.
	// Two decimal places alone would claim that 2.00 exceeds 2.00.
	rate := (2.0 / 37) / (1 - sloDef.Threshold)
	c := &slo.Compliance{SLOID: 1, Observed: 0.98, Threshold: sloDef.Threshold, BurnRate1h: &rate, ErrorBudgetRemainingPct: 26}
	if err := RaiseSLOBreach(db, sloDef, c); err != nil {
		t.Fatal(err)
	}
	var a model.Alert
	if err := db.Order("id DESC").First(&a).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.Message, "1h burn rate ~2.002 (alert threshold 2.00)") ||
		!strings.Contains(a.Message, "28d observed 98.00%, target 97.30%") || strings.Contains(a.Message, "<") {
		t.Fatalf("unexpected burn alert for a healthy long window: %q", a.Message)
	}
	if a.ErrorCode != "XR-SLO-1" {
		t.Fatalf("expected ErrorCode=XR-SLO-1, got %q", a.ErrorCode)
	}
	if a.NodeID != 0 {
		t.Fatalf("expected NodeID=0 (platform), got %d", a.NodeID)
	}
	if a.Severity == "" {
		t.Fatalf("expected severity set, got empty")
	}
	if a.SLOID == nil {
		t.Fatalf("expected Alert.SLOID populated, got nil")
	}
	if *a.SLOID != sloDef.ID {
		t.Fatalf("expected Alert.SLOID == %d, got %d", sloDef.ID, *a.SLOID)
	}
}

// openDispatcherDBForEscalation opens an in-memory SQLite DB with tables needed for
// escalation-split tests (superset of setupTestDB, adds model.Policy).
func openDispatcherDBForEscalation(t *testing.T) *gorm.DB {
	t.Helper()
	db := openAlertingTestDB(t)
	if err := db.AutoMigrate(
		&model.Alert{},
		&model.AlertDelivery{},
		&model.Integration{},
		&model.Node{},
		&model.Policy{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func TestRaiseAndDispatch_WithEscalation_SkipsImmediateDispatch(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")
	db := openDispatcherDBForEscalation(t)

	// Seed an enabled integration so legacy dispatch would create a delivery row.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: srv.URL, FailThreshold: 1})
	db.Create(&model.Node{ID: 10, Name: "node-esc"})

	// Install resolver: enabled policy, min_severity=warning; alert is critical → qualifies.
	SetDispatcher(NewDispatcher(db, nil, func(alert model.Alert) (*EscalationPolicySummary, error) {
		return &EscalationPolicySummary{Enabled: true, MinSeverity: "warning"}, nil
	}))
	t.Cleanup(func() { SetDispatcher(nil) })

	alert := &model.Alert{
		NodeID:      10,
		NodeName:    "node-esc",
		ErrorCode:   "XR-ESC-1",
		Severity:    "critical",
		Status:      "open",
		Message:     "escalated alert",
		TriggeredAt: time.Now(),
	}
	if err := raiseAndDispatch(db, alert); err != nil {
		t.Fatalf("raiseAndDispatch failed: %v", err)
	}

	var count int64
	db.Model(&model.AlertDelivery{}).Count(&count)
	if count != 0 {
		t.Fatalf("expected 0 deliveries (deferred to escalation engine), got %d", count)
	}
}

func TestRaiseAndDispatch_BelowMinSeverity_UsesLegacyPath(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")
	db := openDispatcherDBForEscalation(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: srv.URL, FailThreshold: 1})
	db.Create(&model.Node{ID: 11, Name: "node-low"})

	// Resolver: enabled policy requires critical; alert is only warning → below threshold.
	SetDispatcher(NewDispatcher(db, nil, func(alert model.Alert) (*EscalationPolicySummary, error) {
		return &EscalationPolicySummary{Enabled: true, MinSeverity: "critical"}, nil
	}))
	t.Cleanup(func() { SetDispatcher(nil) })

	alert := &model.Alert{
		NodeID:      11,
		NodeName:    "node-low",
		ErrorCode:   "XR-ESC-2",
		Severity:    "warning",
		Status:      "open",
		Message:     "low severity alert",
		TriggeredAt: time.Now(),
	}
	if err := raiseAndDispatch(db, alert); err != nil {
		t.Fatalf("raiseAndDispatch failed: %v", err)
	}
	waitForLastNotification(t, db, alert.ID)

	var count int64
	db.Model(&model.AlertDelivery{}).Count(&count)
	if count == 0 {
		t.Fatalf("expected >0 deliveries (below min_severity, legacy path), got 0")
	}
}

func TestRaiseAndDispatch_DisabledPolicy_UsesLegacyPath(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")
	db := openDispatcherDBForEscalation(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: srv.URL, FailThreshold: 1})
	db.Create(&model.Node{ID: 12, Name: "node-disabled"})

	// Resolver: policy is disabled → legacy path.
	SetDispatcher(NewDispatcher(db, nil, func(alert model.Alert) (*EscalationPolicySummary, error) {
		return &EscalationPolicySummary{Enabled: false, MinSeverity: "warning"}, nil
	}))
	t.Cleanup(func() { SetDispatcher(nil) })

	alert := &model.Alert{
		NodeID:      12,
		NodeName:    "node-disabled",
		ErrorCode:   "XR-ESC-3",
		Severity:    "critical",
		Status:      "open",
		Message:     "disabled policy alert",
		TriggeredAt: time.Now(),
	}
	if err := raiseAndDispatch(db, alert); err != nil {
		t.Fatalf("raiseAndDispatch failed: %v", err)
	}
	waitForLastNotification(t, db, alert.ID)

	var count int64
	db.Model(&model.AlertDelivery{}).Count(&count)
	if count == 0 {
		t.Fatalf("expected >0 deliveries (disabled policy, legacy path), got 0")
	}
}

func TestRaiseAndDispatch_ResolverError_LeavesDecisionPending(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")
	db := openDispatcherDBForEscalation(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: srv.URL, FailThreshold: 1})
	db.Create(&model.Node{ID: 13, Name: "node-err"})

	// A resolver error is transient: preserve pending so the retry worker can
	// reevaluate policy, rather than mis-recording it as a direct handoff.
	SetDispatcher(NewDispatcher(db, nil, func(alert model.Alert) (*EscalationPolicySummary, error) {
		return nil, fmt.Errorf("resolver temporarily unavailable")
	}))
	t.Cleanup(func() { SetDispatcher(nil) })

	alert := &model.Alert{
		NodeID:      13,
		NodeName:    "node-err",
		ErrorCode:   "XR-ESC-4",
		Severity:    "critical",
		Status:      "open",
		Message:     "resolver error alert",
		TriggeredAt: time.Now(),
	}
	if err := raiseAndDispatch(db, alert); err == nil {
		t.Fatal("expected resolver error")
	}

	var persisted model.Alert
	if err := db.First(&persisted, alert.ID).Error; err != nil {
		t.Fatalf("load persisted alert: %v", err)
	}
	if persisted.DeliveryDecision != model.AlertDeliveryDecisionPending {
		t.Fatalf("expected pending delivery decision, got %q", persisted.DeliveryDecision)
	}
	var count int64
	db.Model(&model.AlertDelivery{}).Count(&count)
	if count != 0 {
		t.Fatalf("resolver error must not create delivery intents, got %d", count)
	}
}

func seedIntegrationAndNode(t *testing.T, db *gorm.DB) {
	t.Helper()
	db.Exec("INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (1, 'n1', 'h1', 'u', '/b1')")
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: "http://127.0.0.1:1", FailThreshold: 1})
}

func TestRaiseAnomalyAlert_NewAlert(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "10m")
	db := openDispatcherDBForEscalation(t)
	seedIntegrationAndNode(t, db)
	SetDispatcher(nil)
	t.Cleanup(func() { SetDispatcher(nil) })

	id, raised, err := RaiseAnomalyAlert(db, AnomalyAlertInput{
		NodeID: 1, Severity: "warning", ErrorCode: "XR-ANOMALY-CPU-1", Message: "test",
	})
	if err != nil {
		t.Fatalf("raise: %v", err)
	}
	if !raised || id == 0 {
		t.Fatalf("expected raised=true, got id=%d raised=%v", id, raised)
	}
}

func TestRaiseAnomalyAlert_DedupReturnsExistingID(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "10m")
	db := openDispatcherDBForEscalation(t)
	seedIntegrationAndNode(t, db)
	SetDispatcher(nil)
	t.Cleanup(func() { SetDispatcher(nil) })

	id1, raised1, _ := RaiseAnomalyAlert(db, AnomalyAlertInput{
		NodeID: 1, Severity: "warning", ErrorCode: "XR-ANOMALY-CPU-1", Message: "first",
	})
	id2, raised2, err := RaiseAnomalyAlert(db, AnomalyAlertInput{
		NodeID: 1, Severity: "warning", ErrorCode: "XR-ANOMALY-CPU-1", Message: "second",
	})
	if err != nil {
		t.Fatalf("second raise: %v", err)
	}
	if !raised1 || raised2 {
		t.Fatalf("expected raised=(true,false), got (%v,%v)", raised1, raised2)
	}
	if id1 != id2 {
		t.Fatalf("expected same id, got %d != %d", id1, id2)
	}
}

func TestRaiseAnomalyAlert_DifferentNodeDifferentAlert(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "10m")
	db := openDispatcherDBForEscalation(t)
	seedIntegrationAndNode(t, db)
	db.Exec("INSERT INTO nodes (id, name, host, username, backup_dir) VALUES (2, 'n2', 'h2', 'u', '/b2')")
	SetDispatcher(nil)
	t.Cleanup(func() { SetDispatcher(nil) })

	id1, r1, _ := RaiseAnomalyAlert(db, AnomalyAlertInput{NodeID: 1, Severity: "warning", ErrorCode: "XR-ANOMALY-CPU-1", Message: "n1"})
	id2, r2, _ := RaiseAnomalyAlert(db, AnomalyAlertInput{NodeID: 2, Severity: "warning", ErrorCode: "XR-ANOMALY-CPU-2", Message: "n2"})
	if !r1 || !r2 {
		t.Fatalf("both should be new: %v / %v", r1, r2)
	}
	if id1 == id2 {
		t.Fatalf("different nodes must produce different alerts")
	}
}

func TestDispatch_NonMatchingSilenceDoesNotBlock(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")
	db := setupTestDB(t)
	now := time.Now()

	// 静默规则指向另一个节点（999），不应匹配 node 1
	otherNode := uint(999)
	db.Create(&model.Silence{
		Name:        "other",
		MatchNodeID: &otherNode,
		StartsAt:    now.Add(-time.Hour),
		EndsAt:      now.Add(time.Hour),
		CreatedBy:   1,
	})

	node := model.Node{ID: 1, Name: "node-a", Host: "1.2.3.4", Port: 22}
	db.Create(&node)

	// 使用本地 httptest server，确保 webhook 调用能快速完成
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	db.Create(&model.Integration{Name: "wh", Type: "webhook", Enabled: true, Endpoint: srv.URL})

	alert := model.Alert{
		NodeID:      1,
		ErrorCode:   "probe_down",
		Severity:    "warn",
		Status:      "open",
		TriggeredAt: now,
	}
	if err := raiseAndDispatch(db, &alert); err != nil {
		t.Fatalf("raiseAndDispatch failed: %v", err)
	}
	waitForLastNotification(t, db, alert.ID)

	var count int64
	db.Model(&model.AlertDelivery{}).Count(&count)
	if count == 0 {
		t.Fatal("期望至少 1 条投递记录（静默未命中，不应拦截）")
	}
}

// TestDispatch_SlowChannelDoesNotBlockMainPath 验证 Wave 2 (PR-C C5) 修复：
// 慢通道（模拟 30s 延迟）不应阻塞 raiseAndDispatch 主路径，task runner 等
// 调用方应在 fastWaitTimeout 内拿到返回，慢通道在后台跑。
//
// 旧行为：raiseAndDispatch 末尾 wg.Wait() 同步等所有通道完成 → 一个慢通道
// 把 RaiseTaskFailure 的整条链路阻塞 30s。
// 新行为：fastWaitTimeout 内未完成的慢通道转后台投递；调用方立即返回。
func TestDispatch_SlowChannelDoesNotBlockMainPath(t *testing.T) {
	t.Setenv("ALERT_DEDUP_WINDOW", "0")
	db := setupTestDB(t)

	// 临时缩短 fastWaitTimeout 让测试稳定（默认 500ms 太接近测试节奏）
	prevTimeout := fastWaitTimeout
	fastWaitTimeout = 100 * time.Millisecond
	t.Cleanup(func() { fastWaitTimeout = prevTimeout })

	// 慢通道：response 阻塞 1s（远大于 fastWaitTimeout），模拟代理超时场景
	// 该 time.Sleep 在 httptest.Server handler goroutine 内执行，是模拟网络延迟
	// 的必要手段，不可用 channel 替代——测试目标是验证 slow channel 不阻塞主路径。
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1 * time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	defer slowSrv.Close()

	db.Create(&model.Node{ID: 1, Name: "node-a"})
	db.Create(&model.Integration{
		Name: "slow", Type: "webhook", Enabled: true,
		Endpoint: slowSrv.URL, FailThreshold: 1,
	})

	SetSharedGroupingForTest(NewGrouping(5 * time.Minute))
	t.Cleanup(func() { SetSharedGroupingForTest(NewGrouping(5 * time.Minute)) })

	alert := &model.Alert{
		NodeID: 1, NodeName: "node-a",
		ErrorCode: "XR-SLOW-1", Severity: "warn", Status: "open",
		Message: "slow channel test", TriggeredAt: time.Now(),
	}

	start := time.Now()
	if err := raiseAndDispatch(db, alert); err != nil {
		t.Fatalf("raiseAndDispatch error: %v", err)
	}
	elapsed := time.Since(start)

	// Wait before assertions so the background updater finishes even if timing fails.
	waitForLastNotification(t, db, alert.ID)

	// 主路径不应等满慢通道的 1s；上限 = fastWaitTimeout + 调度开销
	if elapsed > 600*time.Millisecond {
		t.Fatalf("raiseAndDispatch 被慢通道阻塞，耗时 %v（应 < 600ms）", elapsed)
	}
	if elapsed < 50*time.Millisecond {
		// 太快说明 fastWaitTimeout 不生效（或者通道 send 立即完成—但 1s sleep 不可能）
		t.Logf("warn: 调度耗时 %v 异常快，请检查测试 fixture", elapsed)
	}

	var count int64
	db.Model(&model.AlertDelivery{}).Where("alert_id = ?", alert.ID).Count(&count)
	if count != 1 {
		t.Fatalf("后台投递应有 1 条 delivery 记录，实际 %d", count)
	}
}
