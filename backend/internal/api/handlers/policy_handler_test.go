package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"xirang/backend/internal/config"
	"xirang/backend/internal/model"
	policyPkg "xirang/backend/internal/policy"
	"xirang/backend/internal/secure"
)

func openPolicyHandlerTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", handlerTestDBName(t))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Policy{}, &model.Node{}, &model.PolicyNode{}, &model.NodeOwner{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	if err := db.Create(&model.User{ID: 1, Username: "fixture-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS backup_asset_auto_links (task_id BIGINT PRIMARY KEY, fingerprint VARCHAR(64) NOT NULL, actor_id BIGINT NOT NULL, target_identity TEXT NOT NULL DEFAULT '')`).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

type policySQLRecorder struct {
	statements []string
}

func (r *policySQLRecorder) LogMode(gormlogger.LogLevel) gormlogger.Interface {
	return r
}

func (r *policySQLRecorder) Info(context.Context, string, ...any)  {}
func (r *policySQLRecorder) Warn(context.Context, string, ...any)  {}
func (r *policySQLRecorder) Error(context.Context, string, ...any) {}

func (r *policySQLRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	if sql != "" {
		r.statements = append(r.statements, sql)
	}
}

func (r *policySQLRecorder) containsFullNodeSelect() bool {
	for _, statement := range r.statements {
		normalized := strings.ToLower(statement)
		if strings.Contains(normalized, "from `nodes`") ||
			strings.Contains(normalized, `from "nodes"`) ||
			strings.Contains(normalized, "from nodes ") {
			return true
		}
	}
	return false
}

func (r *policySQLRecorder) containsPolicyNodeSelect() bool {
	for _, statement := range r.statements {
		normalized := strings.ToLower(statement)
		if strings.Contains(normalized, "from `policy_nodes`") ||
			strings.Contains(normalized, `from "policy_nodes"`) ||
			strings.Contains(normalized, "from policy_nodes ") {
			return true
		}
	}
	return false
}

func newPolicyHandlerWithSQLRecorder(db *gorm.DB) (*PolicyHandler, *policySQLRecorder) {
	recorder := &policySQLRecorder{}
	return NewPolicyHandler(db.Session(&gorm.Session{Logger: recorder}), nil), recorder
}

func equalUintSlices(a, b []uint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPolicyListNodeIDsUseJoinTableWithoutLoadingNodes(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	nodeA := model.Node{Name: "node-a", Host: "10.10.0.1", BackupDir: "/backup/node-a"}
	nodeB := model.Node{Name: "node-b", Host: "10.10.0.2", BackupDir: "/backup/node-b"}
	nodeC := model.Node{Name: "node-c", Host: "10.10.0.3", BackupDir: "/backup/node-c"}
	for _, node := range []*model.Node{&nodeA, &nodeB, &nodeC} {
		if err := db.Create(node).Error; err != nil {
			t.Fatalf("创建测试节点失败: %v", err)
		}
	}

	noNodes := model.Policy{Name: "policy-no-nodes", SourcePath: "/data/none", TargetPath: config.BackupRoot, CronSpec: "0 1 * * *"}
	oneNode := model.Policy{Name: "policy-one-node", SourcePath: "/data/one", TargetPath: config.BackupRoot, CronSpec: "0 2 * * *"}
	multipleNodes := model.Policy{Name: "policy-multiple-nodes", SourcePath: "/data/multiple", TargetPath: config.BackupRoot, CronSpec: "0 3 * * *"}
	for _, policyEntity := range []*model.Policy{&noNodes, &oneNode, &multipleNodes} {
		if err := db.Create(policyEntity).Error; err != nil {
			t.Fatalf("创建测试策略失败: %v", err)
		}
	}
	for _, link := range []model.PolicyNode{
		{PolicyID: oneNode.ID, NodeID: nodeA.ID},
		{PolicyID: multipleNodes.ID, NodeID: nodeB.ID},
		{PolicyID: multipleNodes.ID, NodeID: nodeC.ID},
	} {
		if err := db.Create(&link).Error; err != nil {
			t.Fatalf("创建策略节点关联失败: %v", err)
		}
	}

	handler, recorder := newPolicyHandlerWithSQLRecorder(db)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	r.GET("/policies", handler.List)

	req := httptest.NewRequest(http.MethodGet, "/policies", nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d, body=%s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Data []struct {
			ID      uint   `json:"id"`
			NodeIDs []uint `json:"node_ids"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("解析响应失败: %v, body=%s", err, resp.Body.String())
	}
	if len(envelope.Data) != 3 {
		t.Fatalf("期望 3 条策略，实际: %d", len(envelope.Data))
	}

	wantNodeIDs := map[uint][]uint{
		noNodes.ID:       {},
		oneNode.ID:       {nodeA.ID},
		multipleNodes.ID: {nodeB.ID, nodeC.ID},
	}
	for _, item := range envelope.Data {
		if !equalUintSlices(item.NodeIDs, wantNodeIDs[item.ID]) {
			t.Fatalf("policy %d node_ids 期望 %v，实际 %v", item.ID, wantNodeIDs[item.ID], item.NodeIDs)
		}
	}
	if !recorder.containsPolicyNodeSelect() {
		t.Fatalf("期望通过 policy_nodes 查询 node_ids，实际 SQL: %#v", recorder.statements)
	}
	if recorder.containsFullNodeSelect() {
		t.Fatalf("列表响应不应加载完整 nodes 记录，实际 SQL: %#v", recorder.statements)
	}
}

func TestPolicyGetNodeIDsUseJoinTableWithoutLoadingNodes(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	nodeA := model.Node{Name: "detail-node-a", Host: "10.20.0.1", BackupDir: "/backup/detail-a"}
	nodeB := model.Node{Name: "detail-node-b", Host: "10.20.0.2", BackupDir: "/backup/detail-b"}
	for _, node := range []*model.Node{&nodeA, &nodeB} {
		if err := db.Create(node).Error; err != nil {
			t.Fatalf("创建测试节点失败: %v", err)
		}
	}
	policyEntity := model.Policy{Name: "policy-detail-node-ids", SourcePath: "/data/detail", TargetPath: config.BackupRoot, CronSpec: "0 4 * * *"}
	if err := db.Create(&policyEntity).Error; err != nil {
		t.Fatalf("创建测试策略失败: %v", err)
	}
	for _, link := range []model.PolicyNode{
		{PolicyID: policyEntity.ID, NodeID: nodeA.ID},
		{PolicyID: policyEntity.ID, NodeID: nodeB.ID},
	} {
		if err := db.Create(&link).Error; err != nil {
			t.Fatalf("创建策略节点关联失败: %v", err)
		}
	}

	handler, recorder := newPolicyHandlerWithSQLRecorder(db)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	r.GET("/policies/:id", handler.Get)

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/policies/%d", policyEntity.ID), nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d, body=%s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Data struct {
			ID      uint   `json:"id"`
			NodeIDs []uint `json:"node_ids"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("解析响应失败: %v, body=%s", err, resp.Body.String())
	}
	if envelope.Data.ID != policyEntity.ID {
		t.Fatalf("期望 policy id=%d，实际=%d", policyEntity.ID, envelope.Data.ID)
	}
	wantNodeIDs := []uint{nodeA.ID, nodeB.ID}
	if !equalUintSlices(envelope.Data.NodeIDs, wantNodeIDs) {
		t.Fatalf("详情 node_ids 期望 %v，实际 %v", wantNodeIDs, envelope.Data.NodeIDs)
	}
	if !recorder.containsPolicyNodeSelect() {
		t.Fatalf("期望通过 policy_nodes 查询 node_ids，实际 SQL: %#v", recorder.statements)
	}
	if recorder.containsFullNodeSelect() {
		t.Fatalf("详情响应不应加载完整 nodes 记录，实际 SQL: %#v", recorder.statements)
	}
}

// Policy updates keep historical targets and use the standard response envelope.
func TestPolicyUpdatePreservesTargetAndUsesEnvelope(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	legacy := model.Policy{
		Name:       "legacy-policy",
		SourcePath: "/srv/data",
		TargetPath: "/legacy/backup",
		CronSpec:   "0 */2 * * *",
		Enabled:    true,
	}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatalf("创建测试策略失败: %v", err)
	}

	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	handler := NewPolicyHandler(db, nil)
	r.PUT("/policies/:id", handler.Update)

	body := map[string]any{
		"name":        legacy.Name,
		"source_path": legacy.SourcePath,
		"cron_spec":   legacy.CronSpec,
		"enabled":     false,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("编码请求体失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", legacy.ID), bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d, body=%s", resp.Code, resp.Body.String())
	}

	// 顶层结构必须遵循统一信封 {code, message, data}；前端 request() 依赖顶层
	// code 字段决定是否自动解包。任何顶层 warning 字段都意味着旧的非信封格式。
	var top map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body.Bytes(), &top); err != nil {
		t.Fatalf("解析顶层响应失败: %v, body=%s", err, resp.Body.String())
	}
	if _, ok := top["code"]; !ok {
		t.Fatalf("响应缺少顶层 'code' 字段，违反统一信封约定，body=%s", resp.Body.String())
	}
	if _, ok := top["warning"]; ok {
		t.Fatalf("响应不应在顶层暴露 'warning'，应该放进 envelope.message，body=%s", resp.Body.String())
	}

	var envelope struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("解析响应失败: %v, body=%s", err, resp.Body.String())
	}

	if envelope.Code != http.StatusOK {
		t.Fatalf("期望 envelope code=200，实际: %d", envelope.Code)
	}
	if envelope.Data == nil {
		t.Fatalf("envelope.data 不应为空，body=%s", resp.Body.String())
	}
	if cron, ok := envelope.Data["cron_spec"].(string); !ok || cron != legacy.CronSpec {
		t.Fatalf("期望 data.cron_spec=%q，实际: %v", legacy.CronSpec, envelope.Data["cron_spec"])
	}
	if target, ok := envelope.Data["target_path"].(string); !ok || target != legacy.TargetPath {
		t.Fatalf("期望保留 data.target_path=%q，实际: %v", legacy.TargetPath, envelope.Data["target_path"])
	}
}
func TestPolicyUpdatePersistsTaskScheduleTransitionsWithoutRunner(t *testing.T) {
	db := openPolicyHandlerTestDB(t)
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "/data")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "/backup")

	nodes := []model.Node{
		{Name: "handler-cron-manual-node", Host: "127.0.0.1", Port: 22, Username: "root", AuthType: "key", BackupDir: "handler-cron-manual-node"},
		{Name: "handler-cron-inherited-node", Host: "127.0.0.1", Port: 23, Username: "root", AuthType: "key", BackupDir: "handler-cron-inherited-node"},
	}
	for i := range nodes {
		if err := db.Create(&nodes[i]).Error; err != nil {
			t.Fatalf("create node %d: %v", i, err)
		}
	}
	policyEntity := model.Policy{
		Name: "handler-cron-policy", SourcePath: "/data/source",
		TargetPath: config.BackupRoot, CronSpec: "0 * * * *", Enabled: true,
	}
	if err := db.Create(&policyEntity).Error; err != nil {
		t.Fatalf("create policy: %v", err)
	}
	for i := range nodes {
		if err := db.Create(&model.PolicyNode{PolicyID: policyEntity.ID, NodeID: nodes[i].ID}).Error; err != nil {
			t.Fatalf("create policy node %d: %v", i, err)
		}
	}
	policyID := policyEntity.ID
	manual := model.Task{
		Name: "handler-cron-manual", NodeID: nodes[0].ID, PolicyID: &policyID,
		RsyncSource: "/data/source", RsyncTarget: policyPkg.PolicyNodeTargetPath(policyEntity.TargetPath, policyID, nodes[0].ID),
		ExecutorType: "rsync", CronSpec: "", CronOverride: true,
		Status: model.TaskRunStatusPending, Enabled: true, Source: "policy",
	}
	next := time.Now().UTC().Add(time.Hour)
	inherited := model.Task{
		Name: "handler-cron-inherited", NodeID: nodes[1].ID, PolicyID: &policyID,
		RsyncSource: "/data/source", RsyncTarget: policyPkg.PolicyNodeTargetPath(policyEntity.TargetPath, policyID, nodes[1].ID),
		ExecutorType: "rsync", CronSpec: "0 * * * *", NextRunAt: &next,
		Status: model.TaskRunStatusPending, Enabled: true, Source: "policy",
	}
	if err := db.Create(&manual).Error; err != nil {
		t.Fatalf("create manual task: %v", err)
	}
	if err := db.Create(&inherited).Error; err != nil {
		t.Fatalf("create inherited task: %v", err)
	}

	handler := NewPolicyHandler(db, nil)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	router.PUT("/policies/:id", handler.Update)
	update := func(enabled bool) {
		raw, err := json.Marshal(map[string]any{
			"name": policyEntity.Name, "source_path": policyEntity.SourcePath,
			"cron_spec": policyEntity.CronSpec, "enabled": enabled,
			"node_ids": []uint{nodes[0].ID, nodes[1].ID},
		})
		if err != nil {
			t.Fatalf("encode policy update: %v", err)
		}
		req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", policyEntity.ID), bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("policy update enabled=%v status=%d body=%s", enabled, resp.Code, resp.Body.String())
		}
	}

	update(false)
	var pausedManual, pausedInherited model.Task
	if err := db.First(&pausedManual, manual.ID).Error; err != nil {
		t.Fatalf("reload paused manual task: %v", err)
	}
	if err := db.First(&pausedInherited, inherited.ID).Error; err != nil {
		t.Fatalf("reload paused inherited task: %v", err)
	}
	if pausedManual.CronSpec != "" || pausedManual.NextRunAt != nil || !pausedManual.CronOverride ||
		pausedInherited.CronSpec != "" || pausedInherited.NextRunAt != nil || pausedInherited.CronOverride {
		t.Fatalf("runner-less disable lost durable schedule state: manual=%+v inherited=%+v", pausedManual, pausedInherited)
	}

	update(true)
	var resumedManual, resumedInherited model.Task
	if err := db.First(&resumedManual, manual.ID).Error; err != nil {
		t.Fatalf("reload resumed manual task: %v", err)
	}
	if err := db.First(&resumedInherited, inherited.ID).Error; err != nil {
		t.Fatalf("reload resumed inherited task: %v", err)
	}
	if resumedManual.CronSpec != "" || resumedManual.NextRunAt != nil || !resumedManual.CronOverride ||
		resumedInherited.CronSpec != "0 * * * *" || resumedInherited.NextRunAt == nil || resumedInherited.CronOverride {
		t.Fatalf("runner-less enable lost durable schedule state: manual=%+v inherited=%+v", resumedManual, resumedInherited)
	}
}

func TestPolicyHooksHiddenFromNonAdminResponses(t *testing.T) {
	db := openPolicyHandlerTestDB(t)
	policyWithHook := model.Policy{
		Name:       "hooked-policy",
		SourcePath: "/srv/data",
		TargetPath: config.BackupRoot,
		CronSpec:   "0 2 * * *",
		PreHook:    "echo FAKE_HOOK_SECRET_FOR_TEST_ONLY",
		PostHook:   "echo cleanup",
	}
	if err := db.Create(&policyWithHook).Error; err != nil {
		t.Fatalf("创建带 hook 的策略失败: %v", err)
	}

	handler := NewPolicyHandler(db, nil)
	makeRouter := func(role string) *gin.Engine {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("role", role); c.Next() })
		r.GET("/policies/:id", handler.Get)
		return r
	}

	viewerReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/policies/%d", policyWithHook.ID), nil)
	viewerResp := httptest.NewRecorder()
	makeRouter("viewer").ServeHTTP(viewerResp, viewerReq)
	if viewerResp.Code != http.StatusOK {
		t.Fatalf("viewer 读取策略应成功，实际: %d %s", viewerResp.Code, viewerResp.Body.String())
	}
	var viewerEnvelope struct {
		Data struct {
			PreHook  string `json:"pre_hook"`
			PostHook string `json:"post_hook"`
		} `json:"data"`
	}
	if err := json.Unmarshal(viewerResp.Body.Bytes(), &viewerEnvelope); err != nil {
		t.Fatalf("解析 viewer 响应失败: %v", err)
	}
	if viewerEnvelope.Data.PreHook != "" || viewerEnvelope.Data.PostHook != "" {
		t.Fatalf("非 admin 响应不应暴露 hook，data=%+v", viewerEnvelope.Data)
	}

	adminReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/policies/%d", policyWithHook.ID), nil)
	adminResp := httptest.NewRecorder()
	makeRouter("admin").ServeHTTP(adminResp, adminReq)
	if adminResp.Code != http.StatusOK {
		t.Fatalf("admin 读取策略应成功，实际: %d %s", adminResp.Code, adminResp.Body.String())
	}
	var adminEnvelope struct {
		Data struct {
			PreHook string `json:"pre_hook"`
		} `json:"data"`
	}
	if err := json.Unmarshal(adminResp.Body.Bytes(), &adminEnvelope); err != nil {
		t.Fatalf("解析 admin 响应失败: %v", err)
	}
	if adminEnvelope.Data.PreHook != "echo FAKE_HOOK_SECRET_FOR_TEST_ONLY" {
		t.Fatalf("admin 响应应保留 hook，data=%+v", adminEnvelope.Data)
	}
}

func TestPolicyUpdateByNonAdminDoesNotClearHiddenHooks(t *testing.T) {
	db := openPolicyHandlerTestDB(t)
	preHook := "echo FAKE_OPERATOR_HIDDEN_PRE_HOOK_FOR_TEST_ONLY"
	postHook := "echo FAKE_OPERATOR_HIDDEN_POST_HOOK_FOR_TEST_ONLY"
	policyWithHook := model.Policy{
		Name:       "operator-edit-policy",
		SourcePath: "/srv/data",
		TargetPath: config.BackupRoot,
		CronSpec:   "0 2 * * *",
		Enabled:    true,
		PreHook:    preHook,
		PostHook:   postHook,
	}
	if err := db.Create(&policyWithHook).Error; err != nil {
		t.Fatalf("创建带 hook 的策略失败: %v", err)
	}

	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "operator"); c.Next() })
	r.PUT("/policies/:id", NewPolicyHandler(db, nil).Update)

	body := map[string]any{
		"name":        "operator-edited-policy",
		"source_path": policyWithHook.SourcePath,
		"cron_spec":   policyWithHook.CronSpec,
		"enabled":     false,
		"pre_hook":    "",
		"post_hook":   "",
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", policyWithHook.ID), bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("operator 更新策略应成功，实际: %d %s", resp.Code, resp.Body.String())
	}

	var updated model.Policy
	if err := db.First(&updated, policyWithHook.ID).Error; err != nil {
		t.Fatalf("重新读取策略失败: %v", err)
	}
	if updated.PreHook != preHook || updated.PostHook != postHook {
		t.Fatalf("非 admin 更新不应清空隐藏 hook，pre=%q post=%q", updated.PreHook, updated.PostHook)
	}
}

// DrillConfig 测试辅助函数：创建 Gin 路由并设置 admin 角色
func setupDrillTestRouter(handler *PolicyHandler) *gin.Engine {
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	r.POST("/policies", handler.Create)
	r.GET("/policies/:id", handler.Get)
	r.PUT("/policies/:id", handler.Update)
	return r
}

// TestDrillCreateValid 测试创建启用 drill 的有效策略
func TestPolicyCreatePersistsEscalationPolicy(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))
	escalationPolicyID := uint(42)
	body := map[string]any{
		"name":                 "policy-escalation",
		"source_path":          "/data",
		"cron_spec":            "0 2 * * *",
		"escalation_policy_id": escalationPolicyID,
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Code int `json:"code"`
		Data struct {
			ID                 uint  `json:"id"`
			EscalationPolicyID *uint `json:"escalation_policy_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if envelope.Data.EscalationPolicyID == nil || *envelope.Data.EscalationPolicyID != escalationPolicyID {
		t.Fatalf("期望响应包含 escalation_policy_id=%d，实际: %#v", escalationPolicyID, envelope.Data.EscalationPolicyID)
	}
	var policyEntity model.Policy
	if err := db.First(&policyEntity, envelope.Data.ID).Error; err != nil {
		t.Fatalf("查询策略失败: %v", err)
	}
	if policyEntity.EscalationPolicyID == nil || *policyEntity.EscalationPolicyID != escalationPolicyID {
		t.Fatalf("期望持久化 escalation_policy_id=%d，实际: %#v", escalationPolicyID, policyEntity.EscalationPolicyID)
	}
}

func TestPolicyRejectsInvalidRetryConfig(t *testing.T) {
	db := openPolicyHandlerTestDB(t)
	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	cases := []struct {
		name string
		body map[string]any
	}{
		{
			name: "negative max retries",
			body: map[string]any{"name": "bad-retry-count", "source_path": "/data", "cron_spec": "0 2 * * *", "max_retries": -1},
		},
		{
			name: "zero retry base",
			body: map[string]any{"name": "bad-retry-base", "source_path": "/data", "cron_spec": "0 2 * * *", "retry_base_seconds": 0},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.body)
			req := httptest.NewRequest(http.MethodPost, "/policies", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			resp := httptest.NewRecorder()
			r.ServeHTTP(resp, req)
			if resp.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", resp.Code, resp.Body.String())
			}
		})
	}
}

func TestDrillCreateValid(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	sandbox := model.Node{Name: "sandbox-node", Host: "10.0.0.100", BackupDir: "/backup/sandbox-node"}
	db.Create(&sandbox)
	source := model.Node{Name: "source-node", Host: "10.0.0.1", BackupDir: "/backup/source-node"}
	db.Create(&source)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	body := map[string]any{
		"name":                 "drill-policy-valid",
		"source_path":          "/data",
		"cron_spec":            "0 2 * * *",
		"drill_enabled":        true,
		"drill_cron":           "0 3 * * *",
		"drill_target_node_id": sandbox.ID,
		"drill_restore_path":   "/tmp/drill-test",
		"drill_verify":         "echo ok",
		"node_ids":             []uint{source.ID},
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	_ = json.Unmarshal(resp.Body.Bytes(), &envelope)
	if envelope.Data["drill_enabled"] != true {
		t.Error("expected drill_enabled=true")
	}
	if envelope.Data["drill_cron"] != "0 3 * * *" {
		t.Errorf("expected drill_cron='0 3 * * *', got %v", envelope.Data["drill_cron"])
	}
	if envelope.Data["drill_target_node_id"] != float64(sandbox.ID) {
		t.Errorf("expected drill_target_node_id=%d", sandbox.ID)
	}
}

// TestDrillCreateMissingCron 测试启用 drill 但未设置 cron 时报错
func TestDrillCreateMissingCron(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	sandbox := model.Node{Name: "sandbox-node", Host: "10.0.0.100", BackupDir: "/backup/sandbox-cron"}
	db.Create(&sandbox)
	source := model.Node{Name: "source-node", Host: "10.0.0.1", BackupDir: "/backup/source-cron"}
	db.Create(&source)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	body := map[string]any{
		"name":                 "drill-no-cron",
		"source_path":          "/data",
		"cron_spec":            "0 2 * * *",
		"drill_enabled":        true,
		"drill_target_node_id": sandbox.ID,
		"drill_restore_path":   "/tmp/drill-test",
		"node_ids":             []uint{source.ID},
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", resp.Code, resp.Body.String())
	}
}

// TestDrillCreateSandboxEqualsSource 测试沙箱节点与源节点相同时报错
func TestDrillCreateSandboxEqualsSource(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	node := model.Node{Name: "dual-role-node", Host: "10.0.0.1", BackupDir: "/backup/dual-role"}
	db.Create(&node)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	body := map[string]any{
		"name":                 "drill-same-node",
		"source_path":          "/data",
		"cron_spec":            "0 2 * * *",
		"drill_enabled":        true,
		"drill_cron":           "0 3 * * *",
		"drill_target_node_id": node.ID,
		"drill_restore_path":   "/tmp/drill-test",
		"node_ids":             []uint{node.ID},
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", resp.Code, resp.Body.String())
	}
}

// TestDrillCreateRejectsForbiddenSystemSubpaths 测试恢复演练禁止写入系统目录及其子路径。
func TestDrillCreateRejectsForbiddenSystemSubpaths(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	sandbox := model.Node{Name: "sandbox-forbidden-path", Host: "10.0.0.100", BackupDir: "/backup/sandbox-forbidden"}
	if err := db.Create(&sandbox).Error; err != nil {
		t.Fatalf("创建沙箱节点失败: %v", err)
	}
	source := model.Node{Name: "source-forbidden-path", Host: "10.0.0.1", BackupDir: "/backup/source-forbidden"}
	if err := db.Create(&source).Error; err != nil {
		t.Fatalf("创建源节点失败: %v", err)
	}

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))
	for _, restorePath := range []string{"/dev", "/dev/xirang", "/proc/self", "/sys/fs", "/run/xirang", "/var/run/xirang"} {
		t.Run(restorePath, func(t *testing.T) {
			body := map[string]any{
				"name":                 "drill-forbidden-path",
				"source_path":          "/data",
				"cron_spec":            "0 2 * * *",
				"drill_enabled":        true,
				"drill_cron":           "0 3 * * *",
				"drill_target_node_id": sandbox.ID,
				"drill_restore_path":   restorePath,
				"node_ids":             []uint{source.ID},
			}
			raw, _ := json.Marshal(body)
			req := httptest.NewRequest(http.MethodPost, "/policies", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			resp := httptest.NewRecorder()
			r.ServeHTTP(resp, req)

			if resp.Code != http.StatusBadRequest {
				t.Fatalf("期望禁止路径 %s 返回 400，实际: %d, body=%s", restorePath, resp.Code, resp.Body.String())
			}
		})
	}
}

func TestDrillCreateDisabled(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	// drill_enabled=false, drill_cron 留空 → 应该成功
	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	body := map[string]any{
		"name":          "drill-disabled",
		"source_path":   "/data",
		"cron_spec":     "0 2 * * *",
		"drill_enabled": false,
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", resp.Code, resp.Body.String())
	}
}

// TestDrillUpdateAddConfig 测试更新策略添加 drill 配置
func TestDrillUpdateAddConfig(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	sandbox := model.Node{Name: "sandbox-node", Host: "10.0.0.100", BackupDir: "/backup/sandbox-update"}
	db.Create(&sandbox)
	source := model.Node{Name: "source-node", Host: "10.0.0.1", BackupDir: "/backup/source-update"}
	db.Create(&source)

	// 先创建一个不含 drill 的策略
	p := model.Policy{
		Name:       "no-drill-initially",
		SourcePath: "/data",
		CronSpec:   "0 2 * * *",
		Enabled:    true,
	}
	db.Create(&p)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	// 更新策略添加 drill 配置
	body := map[string]any{
		"name":                 "no-drill-initially",
		"source_path":          "/data",
		"cron_spec":            "0 2 * * *",
		"drill_enabled":        true,
		"drill_cron":           "0 4 * * *",
		"drill_target_node_id": sandbox.ID,
		"drill_restore_path":   "/tmp/drill-update",
		"drill_verify":         "echo updated",
		"drill_auto_cleanup":   false,
		"node_ids":             []uint{source.ID},
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("PUT", fmt.Sprintf("/policies/%d", p.ID), bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	_ = json.Unmarshal(resp.Body.Bytes(), &envelope)
	if envelope.Data["drill_enabled"] != true {
		t.Error("expected drill_enabled=true after update")
	}
	if envelope.Data["drill_auto_cleanup"] != false {
		t.Error("expected drill_auto_cleanup=false after update")
	}
}

// TestDrillUpdateWithoutDrillFieldsPreservesExistingConfig 测试局部更新不会清空既有 drill 配置。
func TestDrillUpdateWithoutDrillFieldsPreservesExistingConfig(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	sandboxID := uint(42)
	// Plaintext expected values (BeforeSave encrypts in-place on Create; do not
	// compare against the mutated policyEntity fields).
	const (
		wantDrillCron       = "0 4 * * *"
		wantDrillPath       = "/tmp/drill-preserve"
		wantDrillPreVerify  = "test -d /tmp/drill-preserve"
		wantDrillVerify     = "test -f /tmp/drill-preserve/ok"
		wantDrillPostVerify = "true"
	)
	policyEntity := model.Policy{
		Name:              "preserve-drill-config",
		SourcePath:        "/data",
		TargetPath:        config.BackupRoot,
		CronSpec:          "0 2 * * *",
		Enabled:           true,
		DrillEnabled:      true,
		DrillCron:         wantDrillCron,
		DrillTargetNodeID: &sandboxID,
		DrillRestorePath:  wantDrillPath,
		DrillPreVerify:    wantDrillPreVerify,
		DrillVerify:       wantDrillVerify,
		DrillPostVerify:   wantDrillPostVerify,
		// GORM default:true on bool zero-value stores true on Create; use true for seed.
		DrillAutoCleanup:    true,
		MaxConcurrent:       1,
		RetentionDays:       7,
		VerifyEnabled:       true,
		VerifySampleRate:    0,
		HookTimeoutSeconds:  300,
		MaxExecutionSeconds: 0,
		RetentionMode:       "simple",
	}
	if err := db.Create(&policyEntity).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))
	body := map[string]any{
		"name":        "preserve-drill-config-renamed",
		"source_path": "/data-renamed",
		"cron_spec":   "0 5 * * *",
		"enabled":     true,
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", policyEntity.ID), bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d, body=%s", resp.Code, resp.Body.String())
	}

	var updated model.Policy
	if err := db.First(&updated, policyEntity.ID).Error; err != nil {
		t.Fatalf("查询更新后策略失败: %v", err)
	}
	if !updated.DrillEnabled || updated.DrillCron != wantDrillCron || updated.DrillRestorePath != wantDrillPath {
		t.Fatalf("drill 基础配置未保留: %+v", updated)
	}
	if updated.DrillTargetNodeID == nil || *updated.DrillTargetNodeID != sandboxID {
		t.Fatalf("drill_target_node_id 未保留: %#v", updated.DrillTargetNodeID)
	}
	if updated.DrillPreVerify != wantDrillPreVerify || updated.DrillVerify != wantDrillVerify || updated.DrillPostVerify != wantDrillPostVerify {
		t.Fatalf("drill 校验脚本未保留: %+v", updated)
	}
	if !updated.DrillAutoCleanup {
		t.Fatalf("drill_auto_cleanup 未保留为 true: %v", updated.DrillAutoCleanup)
	}
}

// TestDrillGetIncludesFields 测试获取策略时响应包含 drill 字段
func TestDrillGetIncludesFields(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	p := model.Policy{
		Name:             "drill-inspect",
		SourcePath:       "/data",
		CronSpec:         "0 2 * * *",
		Enabled:          true,
		DrillEnabled:     true,
		DrillCron:        "0 5 * * *",
		DrillRestorePath: "/tmp/drill-inspect",
		DrillVerify:      "echo inspect",
	}
	db.Create(&p)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	req := httptest.NewRequest("GET", fmt.Sprintf("/policies/%d", p.ID), nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	_ = json.Unmarshal(resp.Body.Bytes(), &envelope)

	// 检查 drill 字段存在
	if _, ok := envelope.Data["drill_enabled"]; !ok {
		t.Error("response missing drill_enabled")
	}
	if _, ok := envelope.Data["drill_cron"]; !ok {
		t.Error("response missing drill_cron")
	}
	if _, ok := envelope.Data["drill_target_node_id"]; !ok {
		t.Error("response missing drill_target_node_id")
	}
	if _, ok := envelope.Data["drill_restore_path"]; !ok {
		t.Error("response missing drill_restore_path")
	}
	if _, ok := envelope.Data["drill_pre_verify"]; !ok {
		t.Error("response missing drill_pre_verify")
	}
	if _, ok := envelope.Data["drill_verify"]; !ok {
		t.Error("response missing drill_verify")
	}
	if _, ok := envelope.Data["drill_post_verify"]; !ok {
		t.Error("response missing drill_post_verify")
	}
	if _, ok := envelope.Data["drill_auto_cleanup"]; !ok {
		t.Error("response missing drill_auto_cleanup")
	}
}

// TestGFSCreateValid 测试创建 GFS 保留模式的策略
func TestPolicyListIncludesLatestDrillSummary(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	policyEntity := model.Policy{Name: "drill-summary", SourcePath: "/data", TargetPath: config.BackupRoot, CronSpec: "0 2 * * *", Enabled: true}
	if err := db.Create(&policyEntity).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}
	taskEntity := model.Task{Name: "task-drill-summary", PolicyID: &policyEntity.ID, NodeID: 1, ExecutorType: "rsync", Status: "success"}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	oldRun := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "drill", Status: "success"}
	if err := db.Create(&oldRun).Error; err != nil {
		t.Fatalf("创建旧演练记录失败: %v", err)
	}
	oldStartedAt := time.Now().Add(-2 * time.Hour).UTC()
	if err := db.Create(&model.RestoreDrillEvidence{
		PolicyID:           policyEntity.ID,
		TaskID:             taskEntity.ID,
		TaskRunID:          oldRun.ID,
		SandboxNodeID:      2,
		SandboxNodeName:    "sandbox-old",
		SandboxPath:        "/tmp/drill-old",
		Status:             "success",
		ConfidenceEligible: true,
		StartedAt:          &oldStartedAt,
		FinishedAt:         &oldStartedAt,
		DurationMs:         1000,
	}).Error; err != nil {
		t.Fatalf("创建旧演练证据失败: %v", err)
	}
	newRun := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "drill", Status: "failed"}
	if err := db.Create(&newRun).Error; err != nil {
		t.Fatalf("创建新演练记录失败: %v", err)
	}
	newStartedAt := time.Now().Add(-time.Hour).UTC()
	newFinishedAt := newStartedAt.Add(5 * time.Second)
	if err := db.Create(&model.RestoreDrillEvidence{
		PolicyID:           policyEntity.ID,
		TaskID:             taskEntity.ID,
		TaskRunID:          newRun.ID,
		SandboxNodeID:      2,
		SandboxNodeName:    "sandbox-new",
		SandboxPath:        "/tmp/drill-new",
		Status:             "failed",
		FailedStep:         "verify",
		ConfidenceEligible: false,
		StartedAt:          &newStartedAt,
		FinishedAt:         &newFinishedAt,
		DurationMs:         5000,
	}).Error; err != nil {
		t.Fatalf("创建新演练证据失败: %v", err)
	}

	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	r.GET("/policies", NewPolicyHandler(db, nil).List)

	req := httptest.NewRequest(http.MethodGet, "/policies", nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d, body=%s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Code int              `json:"code"`
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if len(envelope.Data) != 1 {
		t.Fatalf("期望 1 条策略，实际: %d", len(envelope.Data))
	}
	latest, ok := envelope.Data[0]["latest_drill"].(map[string]any)
	if !ok || latest == nil {
		t.Fatalf("期望 latest_drill 对象，实际: %#v", envelope.Data[0]["latest_drill"])
	}
	if latest["task_run_id"] != float64(newRun.ID) {
		t.Fatalf("期望返回最新演练 run #%d，实际: %v", newRun.ID, latest["task_run_id"])
	}
	if latest["status"] != "failed" {
		t.Fatalf("期望 latest_drill.status=failed，实际: %v", latest["status"])
	}
	if latest["failed_step"] != "verify" {
		t.Fatalf("期望 latest_drill.failed_step=verify，实际: %v", latest["failed_step"])
	}
	if latest["confidence_eligible"] != false {
		t.Fatalf("失败演练不应作为正向可信证据，实际: %v", latest["confidence_eligible"])
	}
	if latest["duration_ms"] != float64(5000) {
		t.Fatalf("期望 latest_drill.duration_ms=5000，实际: %v", latest["duration_ms"])
	}
}

func TestGFSCreateValid(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	body := map[string]any{
		"name":           "gfs-policy-valid",
		"source_path":    "/data",
		"cron_spec":      "0 2 * * *",
		"retention_mode": "gfs",
		"keep_daily":     7,
		"keep_weekly":    4,
		"keep_monthly":   12,
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	_ = json.Unmarshal(resp.Body.Bytes(), &envelope)
	if envelope.Data["retention_mode"] != "gfs" {
		t.Errorf("expected retention_mode='gfs', got %v", envelope.Data["retention_mode"])
	}
	if envelope.Data["keep_daily"] != float64(7) {
		t.Errorf("expected keep_daily=7, got %v", envelope.Data["keep_daily"])
	}
	if envelope.Data["keep_weekly"] != float64(4) {
		t.Errorf("expected keep_weekly=4, got %v", envelope.Data["keep_weekly"])
	}
}

// TestGFSCreateNoKeepValues 测试 GFS 模式但未设置任何 keep 值 → 400
func TestGFSCreateNoKeepValues(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	body := map[string]any{
		"name":           "gfs-no-keep",
		"source_path":    "/data",
		"cron_spec":      "0 2 * * *",
		"retention_mode": "gfs",
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for GFS without keep values, got %d: %s", resp.Code, resp.Body.String())
	}
}

// TestRPORTOFieldsInResponse 测试创建带 RPO/RTO 目标的策略 → 响应包含这些字段
func TestRPORTOFieldsInResponse(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	body := map[string]any{
		"name":        "rpo-rto-policy",
		"source_path": "/data",
		"cron_spec":   "0 2 * * *",
		"rpo_minutes": 60,
		"rto_minutes": 120,
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	_ = json.Unmarshal(resp.Body.Bytes(), &envelope)
	if envelope.Data["rpo_minutes"] != float64(60) {
		t.Errorf("expected rpo_minutes=60, got %v", envelope.Data["rpo_minutes"])
	}
	if envelope.Data["rto_minutes"] != float64(120) {
		t.Errorf("expected rto_minutes=120, got %v", envelope.Data["rto_minutes"])
	}
	if envelope.Data["retention_mode"] != "simple" {
		t.Errorf("expected default retention_mode='simple', got %v", envelope.Data["retention_mode"])
	}
}

// TestGFSUpdateAddKeepValues 测试更新策略添加 GFS 保留配置
func TestGFSUpdateAddKeepValues(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	p := model.Policy{
		Name:       "gfs-update-test",
		SourcePath: "/data",
		CronSpec:   "0 2 * * *",
		Enabled:    true,
	}
	db.Create(&p)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	body := map[string]any{
		"name":           "gfs-update-test",
		"source_path":    "/data",
		"cron_spec":      "0 2 * * *",
		"retention_mode": "gfs",
		"keep_daily":     14,
		"keep_weekly":    8,
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("PUT", fmt.Sprintf("/policies/%d", p.ID), bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	_ = json.Unmarshal(resp.Body.Bytes(), &envelope)
	if envelope.Data["retention_mode"] != "gfs" {
		t.Errorf("expected retention_mode='gfs' after update, got %v", envelope.Data["retention_mode"])
	}
	if envelope.Data["keep_daily"] != float64(14) {
		t.Errorf("expected keep_daily=14, got %v", envelope.Data["keep_daily"])
	}
}

// TestInvalidRetentionMode 测试非法 retention_mode → 400
func TestInvalidRetentionMode(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	r := setupDrillTestRouter(NewPolicyHandler(db, nil))

	body := map[string]any{
		"name":           "invalid-mode",
		"source_path":    "/data",
		"cron_spec":      "0 2 * * *",
		"retention_mode": "invalid",
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid retention_mode, got %d: %s", resp.Code, resp.Body.String())
	}
}

// TestPolicyListGetOperatorFiltersUnownedNodesAndDrillSummary ensures shared
// policies only expose node_ids and latest_drill the operator is authorized to see.
func TestPolicyListGetOperatorFiltersUnownedNodesAndDrillSummary(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	owned := model.Node{Name: "op-owned", Host: "10.1.0.1", BackupDir: "/backup/op-owned"}
	unowned := model.Node{Name: "op-unowned", Host: "10.1.0.2", BackupDir: "/backup/op-unowned"}
	for _, n := range []*model.Node{&owned, &unowned} {
		if err := db.Create(n).Error; err != nil {
			t.Fatalf("创建节点失败: %v", err)
		}
	}
	policyEntity := model.Policy{Name: "shared-policy-leak", SourcePath: "/data", TargetPath: config.BackupRoot, CronSpec: "0 2 * * *", Enabled: true}
	if err := db.Create(&policyEntity).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}
	for _, link := range []model.PolicyNode{
		{PolicyID: policyEntity.ID, NodeID: owned.ID},
		{PolicyID: policyEntity.ID, NodeID: unowned.ID},
	} {
		if err := db.Create(&link).Error; err != nil {
			t.Fatalf("创建策略节点关联失败: %v", err)
		}
	}

	ownedTask := model.Task{Name: "owned-task", PolicyID: &policyEntity.ID, NodeID: owned.ID, ExecutorType: "rsync", Status: "success"}
	unownedTask := model.Task{Name: "unowned-task", PolicyID: &policyEntity.ID, NodeID: unowned.ID, ExecutorType: "rsync", Status: "success"}
	if err := db.Create(&ownedTask).Error; err != nil {
		t.Fatalf("创建 owned task 失败: %v", err)
	}
	if err := db.Create(&unownedTask).Error; err != nil {
		t.Fatalf("创建 unowned task 失败: %v", err)
	}

	// Only unowned task has drill evidence — must not appear for operator.
	unownedRun := model.TaskRun{TaskID: unownedTask.ID, TriggerType: "drill", Status: "success"}
	if err := db.Create(&unownedRun).Error; err != nil {
		t.Fatalf("创建 unowned drill run 失败: %v", err)
	}
	started := time.Now().UTC()
	if err := db.Create(&model.RestoreDrillEvidence{
		PolicyID:           policyEntity.ID,
		TaskID:             unownedTask.ID,
		TaskRunID:          unownedRun.ID,
		SandboxNodeID:      unowned.ID,
		SandboxNodeName:    "sandbox-unowned",
		SandboxPath:        "/tmp/drill-unowned",
		Status:             "success",
		ConfidenceEligible: true,
		StartedAt:          &started,
		FinishedAt:         &started,
		DurationMs:         1000,
	}).Error; err != nil {
		t.Fatalf("创建 unowned drill evidence 失败: %v", err)
	}

	const operatorID = uint(42)
	if err := db.Create(&model.NodeOwner{NodeID: owned.ID, UserID: operatorID}).Error; err != nil {
		t.Fatalf("创建 ownership 失败: %v", err)
	}

	handler := NewPolicyHandler(db, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("role", "operator")
		c.Set("userID", operatorID)
		c.Next()
	})
	r.GET("/policies", handler.List)
	r.GET("/policies/:id", handler.Get)

	// List
	listReq := httptest.NewRequest(http.MethodGet, "/policies", nil)
	listResp := httptest.NewRecorder()
	r.ServeHTTP(listResp, listReq)
	if listResp.Code != http.StatusOK {
		t.Fatalf("List 期望 200，实际: %d body=%s", listResp.Code, listResp.Body.String())
	}
	var listEnvelope struct {
		Data []struct {
			ID          uint           `json:"id"`
			NodeIDs     []uint         `json:"node_ids"`
			LatestDrill map[string]any `json:"latest_drill"`
		} `json:"data"`
	}
	if err := json.Unmarshal(listResp.Body.Bytes(), &listEnvelope); err != nil {
		t.Fatalf("解析 List 失败: %v", err)
	}
	if len(listEnvelope.Data) != 1 {
		t.Fatalf("List 期望 1 条策略，实际: %d", len(listEnvelope.Data))
	}
	if !equalUintSlices(listEnvelope.Data[0].NodeIDs, []uint{owned.ID}) {
		t.Fatalf("List node_ids 应仅含 owned=%d，实际: %v", owned.ID, listEnvelope.Data[0].NodeIDs)
	}
	if listEnvelope.Data[0].LatestDrill != nil {
		t.Fatalf("List 不应泄露 unowned latest_drill: %#v", listEnvelope.Data[0].LatestDrill)
	}

	// Get
	getReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/policies/%d", policyEntity.ID), nil)
	getResp := httptest.NewRecorder()
	r.ServeHTTP(getResp, getReq)
	if getResp.Code != http.StatusOK {
		t.Fatalf("Get 期望 200，实际: %d body=%s", getResp.Code, getResp.Body.String())
	}
	var getEnvelope struct {
		Data struct {
			NodeIDs     []uint         `json:"node_ids"`
			LatestDrill map[string]any `json:"latest_drill"`
		} `json:"data"`
	}
	if err := json.Unmarshal(getResp.Body.Bytes(), &getEnvelope); err != nil {
		t.Fatalf("解析 Get 失败: %v", err)
	}
	if !equalUintSlices(getEnvelope.Data.NodeIDs, []uint{owned.ID}) {
		t.Fatalf("Get node_ids 应仅含 owned=%d，实际: %v", owned.ID, getEnvelope.Data.NodeIDs)
	}
	if getEnvelope.Data.LatestDrill != nil {
		t.Fatalf("Get 不应泄露 unowned latest_drill: %#v", getEnvelope.Data.LatestDrill)
	}
}

// TestPolicyLatestDrillRequiresBothSourceAndSandboxOwnership: owning only the
// source task node or only the sandbox must not reveal latest_drill metadata.
func TestPolicyLatestDrillRequiresBothSourceAndSandboxOwnership(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	source := model.Node{Name: "drill-src", Host: "10.3.0.1", BackupDir: "/backup/drill-src"}
	sandbox := model.Node{Name: "drill-sbx", Host: "10.3.0.2", BackupDir: "/backup/drill-sbx"}
	for _, n := range []*model.Node{&source, &sandbox} {
		if err := db.Create(n).Error; err != nil {
			t.Fatalf("创建节点失败: %v", err)
		}
	}
	policyEntity := model.Policy{Name: "both-ends-policy", SourcePath: "/data", TargetPath: config.BackupRoot, CronSpec: "0 2 * * *", Enabled: true}
	if err := db.Create(&policyEntity).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policyEntity.ID, NodeID: source.ID}).Error; err != nil {
		t.Fatalf("创建策略节点关联失败: %v", err)
	}
	taskEntity := model.Task{Name: "both-ends-task", PolicyID: &policyEntity.ID, NodeID: source.ID, ExecutorType: "rsync", Status: "success"}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	run := model.TaskRun{TaskID: taskEntity.ID, NodeIDSnapshot: source.ID, TriggerType: "drill", Status: "failed"}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("创建 drill run 失败: %v", err)
	}
	started := time.Now().UTC()
	if err := db.Create(&model.RestoreDrillEvidence{
		PolicyID:           policyEntity.ID,
		TaskID:             taskEntity.ID,
		TaskRunID:          run.ID,
		SandboxNodeID:      sandbox.ID,
		SandboxNodeName:    "drill-sbx",
		SandboxPath:        "/tmp/drill-both",
		CreatedAt:          started,
		Status:             "failed",
		FailedStep:         "verify",
		ConfidenceEligible: false,
		StartedAt:          &started,
		FinishedAt:         &started,
		DurationMs:         2500,
	}).Error; err != nil {
		t.Fatalf("创建演练证据失败: %v", err)
	}

	const sourceOnlyOp = uint(51)
	const bothOp = uint(53)
	if err := db.Create(&model.NodeOwner{NodeID: source.ID, UserID: sourceOnlyOp}).Error; err != nil {
		t.Fatalf("source-only ownership: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: source.ID, UserID: bothOp}).Error; err != nil {
		t.Fatalf("both source ownership: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: sandbox.ID, UserID: bothOp}).Error; err != nil {
		t.Fatalf("both sandbox ownership: %v", err)
	}

	handler := NewPolicyHandler(db, nil)
	getLatest := func(userID uint) map[string]any {
		t.Helper()
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set("role", "operator")
			c.Set("userID", userID)
			c.Next()
		})
		r.GET("/policies/:id", handler.Get)
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/policies/%d", policyEntity.ID), nil)
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("user %d 期望 200，实际 %d body=%s", userID, resp.Code, resp.Body.String())
		}
		var envelope struct {
			Data struct {
				LatestDrill map[string]any `json:"latest_drill"`
			} `json:"data"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("解析失败: %v", err)
		}
		return envelope.Data.LatestDrill
	}

	// Source-only: can see policy (union ownership) but must not see drill summary.
	if drill := getLatest(sourceOnlyOp); drill != nil {
		t.Fatalf("仅拥有源节点不应看到 latest_drill: %#v", drill)
	}
	// Sandbox-only cannot access policy at all — covered by
	// TestPolicyGetSandboxOnlyCannotAccessPolicy.
	both := getLatest(bothOp)
	if both == nil {
		t.Fatal("同时拥有源节点与沙箱应看到 latest_drill")
	}
	if both["task_run_id"] != float64(run.ID) || both["status"] != "failed" || both["failed_step"] != "verify" {
		t.Fatalf("双端归属应返回完整摘要，实际: %#v", both)
	}

	// The task was moved to the owned node after a drill on an unowned source.
	formerSource := model.Node{Name: "former-source", Host: "10.3.0.3", BackupDir: "/backup/former-source"}
	if err := db.Create(&formerSource).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&taskEntity).Update("node_id", formerSource.ID).Error; err != nil {
		t.Fatal(err)
	}
	migratedRun := model.TaskRun{TaskID: taskEntity.ID, NodeIDSnapshot: formerSource.ID, TriggerType: "drill", Status: "failed"}
	if err := db.Create(&migratedRun).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&taskEntity).Update("node_id", source.ID).Error; err != nil {
		t.Fatal(err)
	}
	newer := started.Add(time.Hour)
	if err := db.Create(&model.RestoreDrillEvidence{PolicyID: policyEntity.ID, TaskID: taskEntity.ID, TaskRunID: migratedRun.ID, SandboxNodeID: sandbox.ID, SandboxPath: "/tmp/drill-migrated", Status: "failed", CreatedAt: newer}).Error; err != nil {
		t.Fatal(err)
	}
	if visible := getLatest(bothOp); visible == nil || visible["task_run_id"] != float64(run.ID) {
		t.Fatalf("unowned former source must not replace visible evidence: %#v", visible)
	}
	listRouter := gin.New()
	listRouter.Use(func(c *gin.Context) { c.Set("role", "operator"); c.Set("userID", bothOp); c.Next() })
	listRouter.GET("/policies", handler.List)
	listResponse := httptest.NewRecorder()
	listRouter.ServeHTTP(listResponse, httptest.NewRequest(http.MethodGet, "/policies", nil))
	var listEnvelope struct {
		Data []struct {
			LatestDrill map[string]any `json:"latest_drill"`
		} `json:"data"`
	}
	if err := json.Unmarshal(listResponse.Body.Bytes(), &listEnvelope); err != nil || listResponse.Code != http.StatusOK || len(listEnvelope.Data) != 1 || listEnvelope.Data[0].LatestDrill["task_run_id"] != float64(run.ID) {
		t.Fatalf("policy list exposed former source: %d %s err=%v", listResponse.Code, listResponse.Body.String(), err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: formerSource.ID, UserID: bothOp}).Error; err != nil {
		t.Fatal(err)
	}
	if visible := getLatest(bothOp); visible == nil || visible["task_run_id"] != float64(migratedRun.ID) {
		t.Fatalf("owned historical source must expose its drill: %#v", visible)
	}

	// A missing source snapshot and mismatched evidence/run task identity
	// must not expose a newer summary or hide the authorized older one.
	otherTask := model.Task{Name: "other-task", PolicyID: &policyEntity.ID, NodeID: source.ID, ExecutorType: "rsync"}
	if err := db.Create(&otherTask).Error; err != nil {
		t.Fatal(err)
	}
	for i, candidate := range []model.TaskRun{
		{TaskID: taskEntity.ID, TriggerType: "drill", Status: "failed"},
		{TaskID: otherTask.ID, NodeIDSnapshot: source.ID, TriggerType: "drill", Status: "failed"},
	} {
		// Historical rows predate the current mandatory BeforeCreate snapshot.
		if err := db.Session(&gorm.Session{SkipHooks: i == 0}).Create(&candidate).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.RestoreDrillEvidence{PolicyID: policyEntity.ID, TaskID: taskEntity.ID, TaskRunID: candidate.ID, SandboxNodeID: sandbox.ID, SandboxPath: "/tmp/drill-unproven", Status: "failed", CreatedAt: newer.Add(time.Duration(i+1) * time.Hour)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if visible := getLatest(bothOp); visible == nil || visible["task_run_id"] != float64(migratedRun.ID) {
		t.Fatalf("unproven evidence must not replace visible evidence: %#v", visible)
	}
}

// TestPolicyGetSandboxOnlyCannotAccessPolicy: operator owning only sandbox
// (no source node) must not access the policy at all.
func TestPolicyGetSandboxOnlyCannotAccessPolicy(t *testing.T) {
	db := openPolicyHandlerTestDB(t)

	source := model.Node{Name: "sbx-only-src", Host: "10.3.1.1", BackupDir: "/backup/sbx-only-src"}
	sandbox := model.Node{Name: "sbx-only-sbx", Host: "10.3.1.2", BackupDir: "/backup/sbx-only-sbx"}
	for _, n := range []*model.Node{&source, &sandbox} {
		if err := db.Create(n).Error; err != nil {
			t.Fatalf("创建节点失败: %v", err)
		}
	}
	policyEntity := model.Policy{Name: "sbx-only-policy", SourcePath: "/data", TargetPath: config.BackupRoot, CronSpec: "0 2 * * *", Enabled: true}
	if err := db.Create(&policyEntity).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policyEntity.ID, NodeID: source.ID}).Error; err != nil {
		t.Fatalf("创建策略节点关联失败: %v", err)
	}
	const sandboxOnlyOp = uint(61)
	if err := db.Create(&model.NodeOwner{NodeID: sandbox.ID, UserID: sandboxOnlyOp}).Error; err != nil {
		t.Fatalf("sandbox-only ownership: %v", err)
	}

	handler := NewPolicyHandler(db, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("role", "operator")
		c.Set("userID", sandboxOnlyOp)
		c.Next()
	})
	r.GET("/policies/:id", handler.Get)

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/policies/%d", policyEntity.ID), nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusForbidden {
		t.Fatalf("仅拥有沙箱应 403，实际 %d body=%s", resp.Code, resp.Body.String())
	}
}

func TestCloneFromTemplatePreservesFieldsAndEncryptsHooks(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			runCloneFromTemplatePreservesFieldsAndEncryptsHooks(t, engine)
		})
	}
}

func runCloneFromTemplatePreservesFieldsAndEncryptsHooks(t *testing.T, engine string) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_POLICY_CLONE_DATA_ENCRYPTION_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)

	db := openR306DB(t, engine, &model.Policy{}, &model.Node{}, &model.PolicyNode{})
	node := model.Node{Name: "clone-node", Host: "127.0.0.1", BackupDir: "/remote/clone"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}
	template := model.Policy{
		Name:                "clone-template",
		Description:         "template description",
		SourcePath:          "/srv/source",
		TargetPath:          "/srv/historical-target",
		CronSpec:            "17 3 * * *",
		ExcludeRules:        "*.tmp",
		BwLimit:             42,
		RetentionDays:       31,
		RPOMinutes:          12,
		RTOMinutes:          34,
		RetentionMode:       "gfs",
		KeepDaily:           3,
		KeepWeekly:          2,
		KeepMonthly:         1,
		KeepYearly:          1,
		MaxConcurrent:       4,
		Enabled:             true,
		VerifyEnabled:       false,
		VerifySampleRate:    67,
		IsTemplate:          true,
		PreHook:             "echo clone-pre-secret",
		PostHook:            "echo clone-post-secret",
		HookTimeoutSeconds:  91,
		MaxExecutionSeconds: 720,
		MaxRetries:          4,
		RetryBaseSeconds:    19,
		BandwidthSchedule:   "00:00-06:00=10M",
		DrillCron:           "0 4 * * 0",
		DrillRestorePath:    "/tmp/template-drill",
		DrillPreVerify:      "echo pre-verify-secret",
		DrillVerify:         "echo verify-secret",
		DrillPostVerify:     "echo post-verify-secret",
		DrillAutoCleanup:    false,
	}
	if err := model.CreatePolicyWithExplicitValues(db, &template, model.PolicyCreateExplicitColumns()...); err != nil {
		t.Fatalf("create template: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: template.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatalf("link template node: %v", err)
	}

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	router.POST("/policies/from-template/:id", NewPolicyHandler(db, nil).CloneFromTemplate)
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/policies/from-template/%d", template.ID), nil)
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	if resp.Code != http.StatusCreated {
		t.Fatalf("clone status=%d body=%s", resp.Code, resp.Body.String())
	}
	var envelope struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode clone response: %v", err)
	}
	var cloneID uint
	if err := json.Unmarshal(envelope.Data["id"], &cloneID); err != nil || cloneID == 0 {
		t.Fatalf("clone response id=%q err=%v", envelope.Data["id"], err)
	}
	var responsePreHook string
	if err := json.Unmarshal(envelope.Data["pre_hook"], &responsePreHook); err != nil || responsePreHook != template.PreHook {
		t.Fatalf("clone response pre_hook=%q template=%q err=%v", responsePreHook, template.PreHook, err)
	}

	var clone model.Policy
	if err := db.First(&clone, cloneID).Error; err != nil {
		t.Fatalf("load cloned policy: %v", err)
	}
	if clone.IsTemplate || clone.Enabled || clone.DrillEnabled || clone.TargetPath != config.BackupRoot ||
		clone.Description != template.Description || clone.SourcePath != template.SourcePath ||
		clone.RetentionMode != template.RetentionMode || clone.VerifyEnabled != template.VerifyEnabled ||
		clone.MaxRetries != template.MaxRetries || clone.DrillAutoCleanup != template.DrillAutoCleanup ||
		clone.DrillRestorePath != template.DrillRestorePath {
		t.Fatalf("cloned policy did not preserve/cut over fields: %+v", clone)
	}
	if clone.PreHook != template.PreHook || clone.PostHook != template.PostHook ||
		clone.DrillPreVerify != template.DrillPreVerify || clone.DrillVerify != template.DrillVerify ||
		clone.DrillPostVerify != template.DrillPostVerify {
		t.Fatalf("cloned encrypted fields mismatch: %+v", clone)
	}
	var raw struct {
		PreHook  string `gorm:"column:pre_hook"`
		PostHook string `gorm:"column:post_hook"`
		Drill    string `gorm:"column:drill_verify"`
	}
	if err := db.Session(&gorm.Session{SkipHooks: true}).Table("policies").
		Select("pre_hook, post_hook, drill_verify").Where("id = ?", cloneID).Scan(&raw).Error; err != nil {
		t.Fatalf("read raw cloned hooks: %v", err)
	}
	for _, stored := range []string{raw.PreHook, raw.PostHook, raw.Drill} {
		if !strings.HasPrefix(stored, "enc:") || strings.Contains(stored, "clone-secret") || strings.Contains(stored, "verify-secret") {
			t.Fatalf("hook not encrypted at rest: %q", stored)
		}
	}
	var linkCount int64
	if err := db.Model(&model.PolicyNode{}).Where("policy_id = ? AND node_id = ?", cloneID, node.ID).Count(&linkCount).Error; err != nil {
		t.Fatalf("count cloned node link: %v", err)
	}
	if linkCount != 1 {
		t.Fatalf("cloned policy node links=%d, want 1", linkCount)
	}
}

func TestPolicyHandlerCreateTemplateDefaultEnabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openPolicyHandlerTestDB(t)
	handler := NewPolicyHandler(db, nil)

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	router.POST("/policies", handler.Create)

	cases := []struct {
		name           string
		payload        string
		wantIsTemplate bool
		wantEnabled    bool
	}{
		{
			name:           "template with omitted enabled defaults to disabled",
			payload:        `{"name":"tmpl-default-off","source_path":"/var/www","target_path":"/backup/tmpl-off","cron_spec":"0 2 * * *","is_template":true}`,
			wantIsTemplate: true,
			wantEnabled:    false,
		},
		{
			name:           "regular policy with omitted enabled defaults to enabled",
			payload:        `{"name":"regular-default-on","source_path":"/var/www","target_path":"/backup/reg-on","cron_spec":"0 2 * * *","is_template":false}`,
			wantIsTemplate: false,
			wantEnabled:    true,
		},
		{
			name:           "template with explicit enabled true preserves explicit value",
			payload:        `{"name":"tmpl-explicit-on","source_path":"/var/www","target_path":"/backup/tmpl-on","cron_spec":"0 2 * * *","is_template":true,"enabled":true}`,
			wantIsTemplate: true,
			wantEnabled:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/policies", strings.NewReader(tc.payload))
			req.Header.Set("Content-Type", "application/json")
			resp := httptest.NewRecorder()
			router.ServeHTTP(resp, req)
			if resp.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}

			var envelope struct {
				Data struct {
					ID         uint `json:"id"`
					Enabled    bool `json:"enabled"`
					IsTemplate bool `json:"is_template"`
				} `json:"data"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if envelope.Data.ID == 0 {
				t.Fatalf("expected non-zero policy ID, body=%s", resp.Body.String())
			}
			if envelope.Data.IsTemplate != tc.wantIsTemplate || envelope.Data.Enabled != tc.wantEnabled {
				t.Fatalf("response got (is_template=%t, enabled=%t), want (%t, %t)",
					envelope.Data.IsTemplate, envelope.Data.Enabled, tc.wantIsTemplate, tc.wantEnabled)
			}

			var stored model.Policy
			if err := db.First(&stored, envelope.Data.ID).Error; err != nil {
				t.Fatalf("reload policy: %v", err)
			}
			if stored.IsTemplate != tc.wantIsTemplate || stored.Enabled != tc.wantEnabled {
				t.Fatalf("persisted got (is_template=%t, enabled=%t), want (%t, %t)",
					stored.IsTemplate, stored.Enabled, tc.wantIsTemplate, tc.wantEnabled)
			}
		})
	}
}

func TestPolicyTemplateConversionKeepsLinkedTasksAndSchedules(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openPolicyHandlerTestDB(t)
	node := model.Node{Name: "template-conversion-node", Host: "127.0.0.1", BackupDir: "/node"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	p := model.Policy{Name: "linked-policy", SourcePath: "/data", TargetPath: config.BackupRoot, CronSpec: "0 2 * * *", Enabled: true}
	if err := model.CreatePolicyWithExplicitValues(db, &p, model.PolicyCreateExplicitColumns()...); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: p.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	next := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	archived := time.Now().UTC().Truncate(time.Second)
	tasks := []model.Task{
		{Name: "policy-task", NodeID: node.ID, PolicyID: &p.ID, Source: "policy", ExecutorType: "command", Command: "true", CronSpec: p.CronSpec, Enabled: true, NextRunAt: &next},
		{Name: "archived-manual", NodeID: node.ID, PolicyID: &p.ID, Source: "manual", ExecutorType: "command", Command: "true", ArchivedAt: &archived},
	}
	for i := range tasks {
		if err := db.Create(&tasks[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	runner := &mockTaskRunner{}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	router.PUT("/policies/:id", NewPolicyHandler(db, runner).Update)
	request := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", p.ID), strings.NewReader(`{"name":"changed","source_path":"/data","cron_spec":"0 3 * * *","enabled":false,"is_template":true,"node_ids":[]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("conversion status=%d body=%s", response.Code, response.Body.String())
	}
	var stored model.Policy
	if err := db.First(&stored, p.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.IsTemplate || !stored.Enabled || stored.Name != p.Name || stored.CronSpec != p.CronSpec {
		t.Fatalf("policy changed after rejected conversion: %+v", stored)
	}
	for _, before := range tasks {
		var after model.Task
		if err := db.First(&after, before.ID).Error; err != nil {
			t.Fatal(err)
		}
		if after.PolicyID == nil || *after.PolicyID != p.ID || after.CronSpec != before.CronSpec || after.Enabled != before.Enabled || (before.NextRunAt != nil && (after.NextRunAt == nil || !after.NextRunAt.Equal(*before.NextRunAt))) || !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatalf("task changed after rejected conversion: before=%+v after=%+v", before, after)
		}
	}
	var count int64
	if err := db.Model(&model.PolicyNode{}).Where("policy_id = ?", p.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("policy node count=%d err=%v", count, err)
	}
	if len(runner.syncCalls) != 0 || len(runner.removeCalls) != 0 {
		t.Fatalf("rejected conversion changed schedules: sync=%v remove=%v", runner.syncCalls, runner.removeCalls)
	}
	if err := db.Delete(&model.Task{}, tasks[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", p.ID), strings.NewReader(`{"name":"linked-policy","source_path":"/data","cron_spec":"0 2 * * *","is_template":true}`))
	request.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("archived-only conversion status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestPolicyTemplateRoutineEditAndPromotion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openPolicyHandlerTestDB(t)
	p := model.Policy{Name: "legacy-template", SourcePath: "/data", TargetPath: config.BackupRoot, CronSpec: "0 2 * * *", IsTemplate: true, Enabled: true}
	if err := model.CreatePolicyWithExplicitValues(db, &p, model.PolicyCreateExplicitColumns()...); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "legacy-template-node", Host: "127.0.0.1", BackupDir: "/node"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	legacyTask := model.Task{Name: "legacy-template-linked", NodeID: node.ID, PolicyID: &p.ID, ExecutorType: "command", Command: "true"}
	if err := db.Create(&legacyTask).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	router.PUT("/policies/:id", NewPolicyHandler(db, nil).Update)
	for index, tc := range []struct {
		payload  string
		template bool
	}{
		{`{"name":"legacy-template","source_path":"/data","cron_spec":"0 2 * * *"}`, true},
		{`{"name":"legacy-template","source_path":"/data","cron_spec":"0 2 * * *","is_template":false}`, false},
		{`{"name":"legacy-template","source_path":"/data","cron_spec":"0 2 * * *","is_template":true}`, true},
	} {
		if index == 2 {
			if err := db.Delete(&legacyTask).Error; err != nil {
				t.Fatal(err)
			}
		}
		request := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/policies/%d", p.ID), strings.NewReader(tc.payload))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("edit status=%d body=%s", response.Code, response.Body.String())
		}
		if err := db.First(&p, p.ID).Error; err != nil {
			t.Fatal(err)
		}
		if p.IsTemplate != tc.template || !p.Enabled {
			t.Fatalf("unexpected policy flags: template=%v enabled=%v", p.IsTemplate, p.Enabled)
		}
	}
}
