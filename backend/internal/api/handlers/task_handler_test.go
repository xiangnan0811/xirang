package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/credentialaudit"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	taskPkg "xirang/backend/internal/task"
	"xirang/backend/internal/task/scheduler"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type mockTaskRunner struct {
	triggerManualRunID uint
	syncErrs           []error
	syncCalls          []model.Task
	removeCalls        []uint
}

func (m *mockTaskRunner) TriggerManual(taskID uint) (uint, error) {
	if m.triggerManualRunID != 0 {
		return m.triggerManualRunID, nil
	}
	return 0, nil
}

func (m *mockTaskRunner) TriggerRestore(taskID uint, targetPath string) (uint, error) {
	return 0, nil
}

func (m *mockTaskRunner) SyncSchedule(task model.Task) error {
	m.syncCalls = append(m.syncCalls, task)
	callIndex := len(m.syncCalls) - 1
	if callIndex < len(m.syncErrs) && m.syncErrs[callIndex] != nil {
		return m.syncErrs[callIndex]
	}
	return nil
}

func (m *mockTaskRunner) RemoveSchedule(taskID uint) {
	m.removeCalls = append(m.removeCalls, taskID)
}

func (m *mockTaskRunner) Cancel(taskID uint) error {
	return nil
}

func (m *mockTaskRunner) Pause(taskID uint, cancelRunning bool) error {
	return nil
}

func (m *mockTaskRunner) Resume(taskID uint) error {
	return nil
}

func (m *mockTaskRunner) SetSkipNext(taskID uint) error {
	return nil
}

func TestTaskTriggerReturnsAcceptedEnvelope(t *testing.T) {
	runner := &mockTaskRunner{triggerManualRunID: 42}
	handler := NewTaskHandler(openTaskHandlerTestDB(t), runner)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/tasks/:id/trigger", handler.Trigger)

	req := httptest.NewRequest(http.MethodPost, "/tasks/7/trigger", nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusAccepted {
		t.Fatalf("期望状态码 202，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	var envelope struct {
		Code int `json:"code"`
		Data struct {
			Message string `json:"message"`
			RunID   uint   `json:"run_id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if envelope.Code != http.StatusAccepted || envelope.Data.Message != "triggered" || envelope.Data.RunID != 42 {
		t.Fatalf("期望标准 202 信封响应，实际: %+v", envelope)
	}
}

func TestTaskListFilterPaginationSort(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.NodeOwner{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	node1 := model.Node{Name: "node-a", Host: "10.0.0.1", Username: "root", AuthType: "key", BackupDir: "node-a"}
	node2 := model.Node{Name: "node-b", Host: "10.0.0.2", Username: "root", AuthType: "key", BackupDir: "node-b"}
	if err := db.Create(&node1).Error; err != nil {
		t.Fatalf("创建 node1 失败: %v", err)
	}
	if err := db.Create(&node2).Error; err != nil {
		t.Fatalf("创建 node2 失败: %v", err)
	}

	policy := model.Policy{Name: "policy-a", SourcePath: "/src", TargetPath: "/dst", CronSpec: "*/5 * * * *"}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}

	policyID := policy.ID
	task1 := model.Task{Name: "alpha backup", NodeID: node1.ID, PolicyID: &policyID, Command: "echo alpha", ExecutorType: "local", Status: "pending"}
	task2 := model.Task{Name: "beta backup", NodeID: node1.ID, Command: "echo beta", ExecutorType: "local", Status: "running"}
	task3 := model.Task{Name: "gamma sync", NodeID: node2.ID, PolicyID: &policyID, Command: "rsync gamma", ExecutorType: "rsync", Status: "pending"}
	if err := db.Create(&task1).Error; err != nil {
		t.Fatalf("创建 task1 失败: %v", err)
	}
	if err := db.Create(&task2).Error; err != nil {
		t.Fatalf("创建 task2 失败: %v", err)
	}
	if err := db.Create(&task3).Error; err != nil {
		t.Fatalf("创建 task3 失败: %v", err)
	}

	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	handler := NewTaskHandler(db, nil)
	r.GET("/tasks", handler.List)

	url := fmt.Sprintf("/tasks?status=pending&node_id=%d&policy_id=%d&keyword=alpha&limit=1&offset=0&sort=-id", node1.ID, policy.ID)
	req := httptest.NewRequest(http.MethodGet, url, nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d", resp.Code)
	}

	var result struct {
		Data []model.Task `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if len(result.Data) != 1 || result.Data[0].ID != task1.ID {
		t.Fatalf("筛选结果不符合预期，实际: %+v", result.Data)
	}

	// 使用 page/page_size 分页：第 2 页，每页 2 条，sort=-id → [task1]
	req = httptest.NewRequest(http.MethodGet, "/tasks?sort=-id&page_size=2&page=2", nil)
	resp = httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("分页请求期望状态码 200，实际: %d", resp.Code)
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatalf("解析分页响应失败: %v", err)
	}
	if len(result.Data) != 1 {
		t.Fatalf("分页结果数量错误，期望 1，实际 %d", len(result.Data))
	}
	if result.Data[0].ID != task1.ID {
		t.Fatalf("排序或偏移不符合预期，实际 id: %d, 期望: %d", result.Data[0].ID, task1.ID)
	}
}

func TestTaskListResponseUsesSafePolicyProjectionWithoutMutatingRows(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.NodeOwner{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	node := model.Node{Name: "node-task-list-boundary", Host: "10.0.3.1", Username: "root", AuthType: "key", BackupDir: "node-task-list-boundary", Password: "FAKE_NODE_LIST_PASSWORD_FOR_TEST_ONLY", PrivateKey: "FAKE_NODE_LIST_PRIVATE_KEY_FOR_TEST_ONLY"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	rawPreHook := `mysqldump -h db.internal.example -u app -p'FAKE_POLICY_LIST_PASSWORD_FOR_TEST_ONLY' --all-databases > /tmp/xirang-mysql-backup.sql`
	rawPostHook := `curl https://hooks.internal.example/notify?token=FAKE_POLICY_LIST_HOOK_TOKEN_FOR_TEST_ONLY /tmp/xirang-mysql-backup.sql`
	rawDrillPreVerify := "echo FAKE_POLICY_LIST_DRILL_PRE_FOR_TEST_ONLY"
	rawDrillVerify := "echo FAKE_POLICY_LIST_DRILL_VERIFY_FOR_TEST_ONLY"
	rawDrillPostVerify := "echo FAKE_POLICY_LIST_DRILL_POST_FOR_TEST_ONLY"
	policy := model.Policy{
		Name:            "policy-task-list-boundary",
		SourcePath:      "/data/policy-list-source",
		TargetPath:      "/backup/policy-list-target",
		CronSpec:        "*/5 * * * *",
		PreHook:         rawPreHook,
		PostHook:        rawPostHook,
		DrillPreVerify:  rawDrillPreVerify,
		DrillVerify:     rawDrillVerify,
		DrillPostVerify: rawDrillPostVerify,
	}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}

	rawLastError := `执行命令: rsync /srv/private/source root@task-list.internal.example:/backup/private/target; stderr: token=FAKE_TASK_LIST_LAST_ERROR_TOKEN_FOR_TEST_ONLY from https://task-list.internal.example/api?token=FAKE_TASK_LIST_QUERY_TOKEN_FOR_TEST_ONLY`
	policyID := policy.ID
	taskEntity := model.Task{
		Name:         "task-list-boundary",
		NodeID:       node.ID,
		PolicyID:     &policyID,
		ExecutorType: "rsync",
		RsyncSource:  "/data/task-list-source",
		RsyncTarget:  "/backup/task-list-target",
		Status:       "running",
		LastError:    rawLastError,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	runningRun := model.TaskRun{TaskID: taskEntity.ID, Status: "running", TriggerType: "manual", Progress: 67}
	if err := db.Create(&runningRun).Error; err != nil {
		t.Fatalf("创建运行记录失败: %v", err)
	}
	nonAuthoritativeRun := model.TaskRun{TaskID: taskEntity.ID, Status: model.TaskRunStatusRunning, TriggerType: "manual", Progress: 99}
	if err := db.Create(&nonAuthoritativeRun).Error; err != nil {
		t.Fatalf("创建非权威运行记录失败: %v", err)
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", nonAuthoritativeRun.ID).
		UpdateColumn("node_id_snapshot", model.TaskRunNodeIDLegacyUnknown).Error; err != nil {
		t.Fatalf("伪造 legacy_unknown 运行记录失败: %v", err)
	}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "admin")
		c.Next()
	})
	handler := NewTaskHandler(db, nil)
	router.GET("/tasks", handler.List)

	req := httptest.NewRequest(http.MethodGet, "/tasks?status=running&page_size=10&page=1", nil)
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d，body=%s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	assertTaskReadResponseDoesNotLeak(t, body, []string{
		"rsync /srv/private/source", "/srv/private/source", "root@task-list.internal.example", "task-list.internal.example", "/backup/private/target", "FAKE_TASK_LIST_LAST_ERROR_TOKEN_FOR_TEST_ONLY", "FAKE_TASK_LIST_QUERY_TOKEN_FOR_TEST_ONLY",
		"mysqldump", "db.internal.example", "FAKE_POLICY_LIST_PASSWORD_FOR_TEST_ONLY", "FAKE_POLICY_LIST_HOOK_TOKEN_FOR_TEST_ONLY", "hooks.internal.example", "/tmp/xirang-mysql-backup.sql",
		rawDrillPreVerify, rawDrillVerify, rawDrillPostVerify,
		"FAKE_NODE_LIST_PASSWORD_FOR_TEST_ONLY", "FAKE_NODE_LIST_PRIVATE_KEY_FOR_TEST_ONLY",
	})

	var payload struct {
		Data  []model.Task `json:"data"`
		Total int64        `json:"total"`
		Page  int          `json:"page"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if payload.Total != 1 || payload.Page != 1 || len(payload.Data) != 1 {
		t.Fatalf("分页响应不符合预期: %+v", payload)
	}
	got := payload.Data[0]
	if got.ID != taskEntity.ID || got.Policy == nil || got.Policy.ID != policy.ID || got.Policy.Name != policy.Name || got.Progress == nil || *got.Progress != runningRun.Progress {
		t.Fatalf("任务列表响应应保留任务结构、策略关联和进度: %+v", got)
	}
	if got.LastError == rawLastError || !strings.Contains(got.LastError, "[命令已隐藏]") {
		t.Fatalf("任务列表 last_error 未按读边界脱敏: %q", got.LastError)
	}
	if got.Node.Password != "" || got.Node.PrivateKey != "" {
		t.Fatalf("任务列表响应应保留节点脱敏行为，实际: %+v", got.Node)
	}

	var storedTask model.Task
	if err := db.First(&storedTask, taskEntity.ID).Error; err != nil {
		t.Fatalf("重新读取任务失败: %v", err)
	}
	if storedTask.LastError != rawLastError {
		t.Fatalf("读边界脱敏不应改写 DB tasks.last_error，实际: %q", storedTask.LastError)
	}
	var storedPolicy model.Policy
	if err := db.First(&storedPolicy, policy.ID).Error; err != nil {
		t.Fatalf("重新读取策略失败: %v", err)
	}
	if storedPolicy.PreHook != rawPreHook || storedPolicy.PostHook != rawPostHook ||
		storedPolicy.DrillPreVerify != rawDrillPreVerify || storedPolicy.DrillVerify != rawDrillVerify ||
		storedPolicy.DrillPostVerify != rawDrillPostVerify {
		t.Fatalf("读边界脱敏不应改写 DB policy scripts: %+v", storedPolicy)
	}
}

func TestTaskGetResponseUsesSafePolicyProjectionWithoutMutatingRows(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	node := model.Node{Name: "node-task-detail-boundary", Host: "10.0.3.2", Username: "root", AuthType: "key", BackupDir: "node-task-detail-boundary", Password: "FAKE_NODE_DETAIL_PASSWORD_FOR_TEST_ONLY", PrivateKey: "FAKE_NODE_DETAIL_PRIVATE_KEY_FOR_TEST_ONLY"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	rawPreHook := `PGPASSWORD='FAKE_POLICY_DETAIL_PASSWORD_FOR_TEST_ONLY' pg_dumpall -h pg.internal.example > /tmp/xirang-pg-backup.sql`
	rawPostHook := `redis-cli -h redis.internal.example -a 'FAKE_POLICY_DETAIL_REDIS_PASSWORD_FOR_TEST_ONLY' BGSAVE`
	rawDrillPreVerify := "echo FAKE_POLICY_DETAIL_DRILL_PRE_FOR_TEST_ONLY"
	rawDrillVerify := "echo FAKE_POLICY_DETAIL_DRILL_VERIFY_FOR_TEST_ONLY"
	rawDrillPostVerify := "echo FAKE_POLICY_DETAIL_DRILL_POST_FOR_TEST_ONLY"
	policy := model.Policy{
		Name:            "policy-task-detail-boundary",
		SourcePath:      "/data/policy-detail-source",
		TargetPath:      "/backup/policy-detail-target",
		CronSpec:        "*/10 * * * *",
		PreHook:         rawPreHook,
		PostHook:        rawPostHook,
		DrillPreVerify:  rawDrillPreVerify,
		DrillVerify:     rawDrillVerify,
		DrillPostVerify: rawDrillPostVerify,
	}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}

	rawLastError := `output: curl https://task-detail.internal.example/hook?token=FAKE_TASK_DETAIL_QUERY_TOKEN_FOR_TEST_ONLY && cat /var/lib/postgresql/private.sql; stderr: bearer=FAKE_TASK_DETAIL_LAST_ERROR_TOKEN_FOR_TEST_ONLY root@task-detail.internal.example:/backup/postgresql`
	policyID := policy.ID
	taskEntity := model.Task{
		Name:         "task-detail-boundary",
		NodeID:       node.ID,
		PolicyID:     &policyID,
		ExecutorType: "restic",
		RsyncSource:  "/data/task-detail-source",
		RsyncTarget:  "/backup/task-detail-target",
		Status:       "running",
		LastError:    rawLastError,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	runningRun := model.TaskRun{TaskID: taskEntity.ID, Status: "running", TriggerType: "manual", Progress: 42}
	if err := db.Create(&runningRun).Error; err != nil {
		t.Fatalf("创建运行记录失败: %v", err)
	}
	nonAuthoritativeRun := model.TaskRun{TaskID: taskEntity.ID, Status: model.TaskRunStatusRunning, TriggerType: "manual", Progress: 99}
	if err := db.Create(&nonAuthoritativeRun).Error; err != nil {
		t.Fatalf("创建非权威运行记录失败: %v", err)
	}
	if err := db.Model(&model.TaskRun{}).Where("id = ?", nonAuthoritativeRun.ID).
		UpdateColumn("node_id_snapshot", taskEntity.NodeID+1).Error; err != nil {
		t.Fatalf("伪造错节点运行记录失败: %v", err)
	}

	router := withAdminRole(gin.New())
	handler := NewTaskHandler(db, nil)
	router.GET("/tasks/:id", handler.Get)

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", taskEntity.ID), nil)
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d，body=%s", resp.Code, resp.Body.String())
	}
	body := resp.Body.String()
	assertTaskReadResponseDoesNotLeak(t, body, []string{
		"curl https://task-detail.internal.example", "cat /var/lib/postgresql/private.sql", "/var/lib/postgresql/private.sql", "root@task-detail.internal.example", "task-detail.internal.example", "/backup/postgresql", "FAKE_TASK_DETAIL_QUERY_TOKEN_FOR_TEST_ONLY", "FAKE_TASK_DETAIL_LAST_ERROR_TOKEN_FOR_TEST_ONLY",
		"PGPASSWORD", "pg_dumpall", "pg.internal.example", "FAKE_POLICY_DETAIL_PASSWORD_FOR_TEST_ONLY", "redis-cli", "redis.internal.example", "FAKE_POLICY_DETAIL_REDIS_PASSWORD_FOR_TEST_ONLY", "/tmp/xirang-pg-backup.sql",
		rawDrillPreVerify, rawDrillVerify, rawDrillPostVerify,
		"FAKE_NODE_DETAIL_PASSWORD_FOR_TEST_ONLY", "FAKE_NODE_DETAIL_PRIVATE_KEY_FOR_TEST_ONLY",
	})

	var payload struct {
		Data struct {
			model.Task
			PolicyRevision string `json:"policy_revision"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	got := payload.Data
	if got.PolicyRevision != taskPkg.PolicyRevision(policy) {
		t.Fatalf("policy_revision=%q want=%q", got.PolicyRevision, taskPkg.PolicyRevision(policy))
	}
	if got.ID != taskEntity.ID || got.Policy == nil || got.Policy.ID != policy.ID || got.Policy.Name != policy.Name || got.Progress == nil || *got.Progress != runningRun.Progress {
		t.Fatalf("任务详情响应应保留任务结构、策略关联和进度: %+v", got)
	}
	if got.LastError == rawLastError || !strings.Contains(got.LastError, "[输出已隐藏]") {
		t.Fatalf("任务详情 last_error 未按读边界脱敏: %q", got.LastError)
	}
	if got.Node.Password != "" || got.Node.PrivateKey != "" {
		t.Fatalf("任务详情响应应保留节点脱敏行为，实际: %+v", got.Node)
	}

	var storedTask model.Task
	if err := db.First(&storedTask, taskEntity.ID).Error; err != nil {
		t.Fatalf("重新读取任务失败: %v", err)
	}
	if storedTask.LastError != rawLastError {
		t.Fatalf("读边界脱敏不应改写 DB tasks.last_error，实际: %q", storedTask.LastError)
	}
	var storedPolicy model.Policy
	if err := db.First(&storedPolicy, policy.ID).Error; err != nil {
		t.Fatalf("重新读取策略失败: %v", err)
	}
	if storedPolicy.PreHook != rawPreHook || storedPolicy.PostHook != rawPostHook ||
		storedPolicy.DrillPreVerify != rawDrillPreVerify || storedPolicy.DrillVerify != rawDrillVerify ||
		storedPolicy.DrillPostVerify != rawDrillPostVerify {
		t.Fatalf("读边界脱敏不应改写 DB policy scripts: %+v", storedPolicy)
	}
}

func assertTaskReadResponseDoesNotLeak(t *testing.T, body string, forbidden []string) {
	t.Helper()
	for _, fragment := range forbidden {
		if strings.Contains(body, fragment) {
			t.Fatalf("任务读响应泄漏原始敏感片段 %q: %s", fragment, body)
		}
	}
}

func TestTaskListPolicyProjectionIsSafeForEveryRole(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	user := model.User{ID: 42, Username: "task-policy-role-user", PasswordHash: "FAKE_TASK_POLICY_ROLE_PASSWORD_FOR_TEST_ONLY", Role: "operator"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("创建 operator 用户失败: %v", err)
	}
	node := model.Node{Name: "node-task-policy-role", Host: "10.0.3.3", Username: "root", AuthType: "key", BackupDir: "node-task-policy-role"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: node.ID, UserID: user.ID}).Error; err != nil {
		t.Fatalf("创建节点 ownership 失败: %v", err)
	}
	policy := model.Policy{
		Name:            "policy-task-policy-role",
		SourcePath:      "/data/policy-role-source",
		TargetPath:      "/backup/policy-role-target",
		CronSpec:        "*/15 * * * *",
		PreHook:         "echo FAKE_POLICY_ROLE_PRE_HOOK_FOR_TEST_ONLY",
		PostHook:        "echo FAKE_POLICY_ROLE_POST_HOOK_FOR_TEST_ONLY",
		DrillPreVerify:  "echo FAKE_POLICY_ROLE_DRILL_PRE_FOR_TEST_ONLY",
		DrillVerify:     "echo FAKE_POLICY_ROLE_DRILL_VERIFY_FOR_TEST_ONLY",
		DrillPostVerify: "echo FAKE_POLICY_ROLE_DRILL_POST_FOR_TEST_ONLY",
	}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}
	policyID := policy.ID
	taskEntity := model.Task{Name: "task-policy-role", NodeID: node.ID, PolicyID: &policyID, ExecutorType: "rsync", Status: "pending"}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	role := "admin"
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, role)
		c.Set(middleware.CtxUserID, user.ID)
		c.Next()
	})
	router.GET("/tasks", NewTaskHandler(db, nil).List)

	for _, currentRole := range []string{"admin", "operator", "viewer"} {
		currentRole := currentRole
		t.Run(currentRole, func(t *testing.T) {
			role = currentRole
			req := httptest.NewRequest(http.MethodGet, "/tasks?page_size=10&page=1", nil)
			resp := httptest.NewRecorder()
			router.ServeHTTP(resp, req)
			if resp.Code != http.StatusOK {
				t.Fatalf("%s list status=%d body=%s", currentRole, resp.Code, resp.Body.String())
			}
			body := resp.Body.String()
			for _, marker := range []string{
				"FAKE_POLICY_ROLE_PRE_HOOK_FOR_TEST_ONLY",
				"FAKE_POLICY_ROLE_POST_HOOK_FOR_TEST_ONLY",
				"FAKE_POLICY_ROLE_DRILL_PRE_FOR_TEST_ONLY",
				"FAKE_POLICY_ROLE_DRILL_VERIFY_FOR_TEST_ONLY",
				"FAKE_POLICY_ROLE_DRILL_POST_FOR_TEST_ONLY",
			} {
				if strings.Contains(body, marker) {
					t.Fatalf("%s list leaked policy script %q: %s", currentRole, marker, body)
				}
			}
			var payload struct {
				Data []struct {
					Policy *struct {
						ID   uint   `json:"id"`
						Name string `json:"name"`
					} `json:"policy"`
				} `json:"data"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
				t.Fatalf("%s decode list response: %v", currentRole, err)
			}
			if len(payload.Data) != 1 || payload.Data[0].Policy == nil ||
				payload.Data[0].Policy.ID != policy.ID || payload.Data[0].Policy.Name != policy.Name {
				t.Fatalf("%s list policy projection=%+v", currentRole, payload.Data)
			}
		})
	}
}

func TestTaskResponsesRedactExecutorConfig(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}
	node := model.Node{Name: "node-redact", Host: "10.0.0.8", Username: "root", AuthType: "key", BackupDir: "node-redact"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	secretConfig := `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY","append_only":true}`
	taskEntity := model.Task{
		Name:           "task-redact",
		NodeID:         node.ID,
		ExecutorType:   "restic",
		RsyncSource:    "/data/src",
		RsyncTarget:    "/backup/repo",
		ExecutorConfig: secretConfig,
		CronOverride:   true,
		Status:         "pending",
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
		t.Fatalf("重新加载任务版本失败: %v", err)
	}

	handler := NewTaskHandler(db, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	r.GET("/tasks", handler.List)
	r.GET("/tasks/:id", handler.Get)
	r.POST("/tasks", handler.Create)
	r.PUT("/tasks/:id", handler.Update)

	requests := []struct {
		method string
		path   string
		body   string
	}{
		{method: http.MethodGet, path: "/tasks"},
		{method: http.MethodGet, path: fmt.Sprintf("/tasks/%d", taskEntity.ID)},
		{method: http.MethodPost, path: "/tasks", body: fmt.Sprintf(`{"name":"task-create-redact","node_id":%d,"executor_type":"restic","rsync_source":"/data/src","rsync_target":"/backup/repo","executor_config":%q}`, node.ID, secretConfig)},
		{method: http.MethodPut, path: fmt.Sprintf("/tasks/%d", taskEntity.ID), body: fmt.Sprintf(`{"expected_revision":%q,"name":"task-update-redact","node_id":%d,"executor_type":"restic","rsync_source":"/data/src","rsync_target":"/backup/repo","executor_secrets":{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}}`, taskPkg.TaskRevision(taskEntity), node.ID)},
	}
	for _, tc := range requests {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, req)
		if resp.Code < 200 || resp.Code >= 300 {
			t.Fatalf("%s %s 期望成功，实际: %d body=%s", tc.method, tc.path, resp.Code, resp.Body.String())
		}
		body := resp.Body.String()
		if strings.Contains(body, "executor_config") || strings.Contains(body, "cron_override") ||
			strings.Contains(body, "FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY") {
			t.Fatalf("%s %s response leaked internal config/provenance or password: %s", tc.method, tc.path, body)
		}
	}
}

func TestTaskListDefaultsToLatestCreatedTasksFirst(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.NodeOwner{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	node := model.Node{Name: "node-recent", Host: "10.0.0.9", Username: "root", AuthType: "key", BackupDir: "node-recent"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	base := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	tasks := []model.Task{
		{Name: "oldest", NodeID: node.ID, ExecutorType: "local", Status: "pending", CreatedAt: base.Add(-2 * time.Hour), UpdatedAt: base.Add(-2 * time.Hour)},
		{Name: "middle", NodeID: node.ID, ExecutorType: "local", Status: "pending", CreatedAt: base.Add(-1 * time.Hour), UpdatedAt: base.Add(-1 * time.Hour)},
		{Name: "latest", NodeID: node.ID, ExecutorType: "local", Status: "pending", CreatedAt: base, UpdatedAt: base},
	}
	for i := range tasks {
		if err := db.Create(&tasks[i]).Error; err != nil {
			t.Fatalf("创建任务失败: %v", err)
		}
	}

	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	handler := NewTaskHandler(db, nil)
	r.GET("/tasks", handler.List)

	req := httptest.NewRequest(http.MethodGet, "/tasks", nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d", resp.Code)
	}

	var result struct {
		Data []model.Task `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if len(result.Data) != len(tasks) {
		t.Fatalf("返回任务数量不符合预期，期望 %d，实际 %d", len(tasks), len(result.Data))
	}

	gotNames := []string{result.Data[0].Name, result.Data[1].Name, result.Data[2].Name}
	wantNames := []string{"latest", "middle", "oldest"}
	for i := range wantNames {
		if gotNames[i] != wantNames[i] {
			t.Fatalf("默认排序不符合预期，实际顺序: %v", gotNames)
		}
	}
}

func TestBatchTriggerRejectsIncompleteRevisionSets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewTaskHandler(openTaskHandlerTestDB(t), &mockTaskRunner{})
	r := gin.New()
	r.POST("/tasks/batch-trigger", handler.BatchTrigger)
	for _, body := range []string{
		`{"task_ids":[1],"revisions":null}`,
		`{"task_ids":[1],"revisions":[]}`,
		`{"task_ids":[1],"revisions":[{"task_id":1}]}`,
		`{"task_ids":[1],"revisions":[{"task_id":1,"expected_revision":"0"}]}`,
		`{"task_ids":[1],"revisions":[{"task_id":1,"expected_revision":"1","expected_policy_revision":"invalid"}]}`,
		`{"task_ids":[1],"revisions":[{"task_id":2,"expected_revision":"1"}]}`,
		`{"task_ids":[1,1],"revisions":[{"task_id":1,"expected_revision":"1"},{"task_id":1,"expected_revision":"1"}]}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/tasks/batch-trigger", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, req)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("body=%s status=%d response=%s", body, resp.Code, resp.Body.String())
		}
	}
}

func TestBatchTriggerNoOpWritesCredentialAuditTelemetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Task{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	operator := model.User{Username: "batch-operator", Role: "operator", PasswordHash: "hash-redacted"}
	if err := db.Create(&operator).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	node := model.Node{Name: "batch-unowned-node", Host: "redacted", Username: "batch-user", AuthType: "key", BackupDir: "batch-unowned-node"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	taskEntity := model.Task{Name: "batch-unowned-task", NodeID: node.ID, ExecutorType: "rsync", RsyncSource: "redacted-source", RsyncTarget: "redacted-target", Status: "pending"}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	runner := &mockTaskRunner{triggerManualRunID: 99}
	handler := NewTaskHandler(db, runner)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxUserID, operator.ID)
		c.Set(middleware.CtxUsername, operator.Username)
		c.Set(middleware.CtxRole, operator.Role)
		c.Next()
	})
	r.POST("/tasks/batch-trigger", handler.BatchTrigger)

	req := httptest.NewRequest(http.MethodPost, "/tasks/batch-trigger", strings.NewReader(fmt.Sprintf(`{"task_ids":[%d]}`, taskEntity.ID)))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("全量过滤的 batch trigger 仍应返回 200，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	if len(runner.syncCalls) != 0 || len(runner.removeCalls) != 0 {
		t.Fatalf("batch trigger no-op 不应触发调度副作用，sync=%d remove=%d", len(runner.syncCalls), len(runner.removeCalls))
	}

	var payload struct {
		Data struct {
			Total        int `json:"total"`
			SuccessCount int `json:"success_count"`
			Results      []struct {
				TaskID uint   `json:"task_id"`
				Error  string `json:"error"`
			} `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析 batch trigger 响应失败: %v", err)
	}
	if payload.Data.Total != 1 || payload.Data.SuccessCount != 0 || len(payload.Data.Results) != 1 || payload.Data.Results[0].TaskID != taskEntity.ID || payload.Data.Results[0].Error == "" {
		t.Fatalf("batch trigger no-op 响应形状不符合预期: %+v", payload.Data)
	}

	events := loadCredentialAuditEvents(t, db, "task.batch_trigger")
	if len(events) != 1 {
		t.Fatalf("batch trigger no-op 应写 1 条凭据审计事件，实际: %+v", events)
	}
	event := events[0]
	if event.UserID != operator.ID || event.Username != operator.Username || event.Role != operator.Role || event.Outcome != credentialaudit.OutcomeBlocked {
		t.Fatalf("batch trigger no-op 审计 actor/outcome 不符合预期: %+v", event)
	}
	metadata := assertNoForbiddenAuditMetadata(t, event.Metadata)
	if metadata["stage"] != "no_op" || metadata["requested_count"].(float64) != 1 || metadata["eligible_count"].(float64) != 0 || metadata["executed_count"].(float64) != 0 || metadata["blocked_count"].(float64) != 1 || metadata["no_op"] != true {
		t.Fatalf("batch trigger no-op 审计 metadata 不符合预期: %#v", metadata)
	}
}

func TestTaskLogsFilterLevelLimitBeforeID(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.TaskLog{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	node := model.Node{Name: "node-log", Host: "10.0.1.1", Username: "root", AuthType: "key", BackupDir: "node-log"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	taskEntity := model.Task{Name: "task-log", NodeID: node.ID, ExecutorType: "local", Status: "running"}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	log1 := model.TaskLog{TaskID: taskEntity.ID, Level: "info", Message: "info message"}
	rawLegacyErrorLog := `执行命令: rclone sync /srv/private/task-log remote:backup/task-log --password FAKE_TASK_LOG_PASSWORD_FOR_TEST_ONLY`
	log2 := model.TaskLog{TaskID: taskEntity.ID, Level: "error", Message: rawLegacyErrorLog}
	log3 := model.TaskLog{TaskID: taskEntity.ID, Level: "error", Message: "error message 2"}
	if err := db.Create(&log1).Error; err != nil {
		t.Fatalf("创建日志1失败: %v", err)
	}
	if err := db.Create(&log2).Error; err != nil {
		t.Fatalf("创建日志2失败: %v", err)
	}
	if err := db.Create(&log3).Error; err != nil {
		t.Fatalf("创建日志3失败: %v", err)
	}

	r := gin.New()
	handler := NewTaskHandler(db, nil)
	r.GET("/tasks/:id/logs", handler.Logs)

	url := fmt.Sprintf("/tasks/%d/logs?level=error&before_id=%d&limit=10", taskEntity.ID, log3.ID)
	req := httptest.NewRequest(http.MethodGet, url, nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d", resp.Code)
	}

	var result struct {
		Data []model.TaskLog `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if len(result.Data) != 1 || result.Data[0].ID != log2.ID {
		t.Fatalf("日志过滤结果不符合预期，实际: %+v", result.Data)
	}
	body := resp.Body.String()
	for _, forbidden := range []string{"rclone", "/srv/private/task-log", "remote:backup/task-log", "FAKE_TASK_LOG_PASSWORD_FOR_TEST_ONLY"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("任务日志响应泄漏原始遗留证据片段 %q: %s", forbidden, body)
		}
	}
	if result.Data[0].Message == rawLegacyErrorLog || !strings.Contains(result.Data[0].Message, "[命令已隐藏]") {
		t.Fatalf("期望任务日志 message 在读边界脱敏，实际: %+v", result.Data[0])
	}
	var storedLog model.TaskLog
	if err := db.First(&storedLog, log2.ID).Error; err != nil {
		t.Fatalf("重新读取日志失败: %v", err)
	}
	if storedLog.Message != rawLegacyErrorLog {
		t.Fatalf("读边界脱敏不应改写 DB task_logs.message，实际: %q", storedLog.Message)
	}

	url = fmt.Sprintf("/tasks/%d/logs?level=error&limit=1", taskEntity.ID)
	req = httptest.NewRequest(http.MethodGet, url, nil)
	resp = httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("limit 场景期望状态码 200，实际: %d", resp.Code)
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatalf("解析 limit 响应失败: %v", err)
	}
	if len(result.Data) != 1 || !strings.EqualFold(result.Data[0].Level, "error") || result.Data[0].ID != log3.ID {
		t.Fatalf("日志 limit 结果不符合预期，实际: %+v", result.Data)
	}
}

func openTaskHandlerTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", handlerTestDBName(t))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{NowFunc: func() time.Time {
		return time.Now().UTC()
	}})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.TaskBackupSourceNode{}, &model.TaskCacheSourceNode{}, &model.TaskRunSourceNode{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: 1, Username: "fixture-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS backup_asset_auto_links (task_id BIGINT PRIMARY KEY, fingerprint VARCHAR(64) NOT NULL, actor_id BIGINT NOT NULL, target_identity TEXT NOT NULL DEFAULT '')`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS node_owners (node_id BIGINT NOT NULL, user_id BIGINT NOT NULL, created_at DATETIME, PRIMARY KEY (node_id, user_id))`).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func TestValidateTaskRequestRejectsInvalidCron(t *testing.T) {
	for _, spec := range []string{"invalid cron", "@every not-a-duration", "* * * * * *"} {
		t.Run(spec, func(t *testing.T) {
			req := taskPkg.CreateTaskInput{
				Name:         "task-a",
				NodeID:       1,
				ExecutorType: "rsync",
				RsyncSource:  "/data/src",
				RsyncTarget:  "/backup/dst",
				CronSpec:     spec,
			}
			if err := taskPkg.ValidateTaskInput(req); err == nil {
				t.Fatalf("期望非法 cron 返回错误: %q", spec)
			}
		})
	}
}

func TestValidateTaskRequestRejectsRsyncWithoutPath(t *testing.T) {
	req := taskPkg.CreateTaskInput{
		Name:         "task-rsync",
		NodeID:       1,
		ExecutorType: "rsync",
		RsyncSource:  "/data/src",
		RsyncTarget:  "",
	}
	if err := taskPkg.ValidateTaskInput(req); err == nil {
		t.Fatalf("期望 rsync 缺少目标路径时返回错误")
	}
}

func TestValidateTaskRequestChecksWhitelist(t *testing.T) {
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "/data")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "/backup")

	req := taskPkg.CreateTaskInput{
		Name:         "task-rsync",
		NodeID:       1,
		ExecutorType: "rsync",
		RsyncSource:  "/etc/passwd",
		RsyncTarget:  "/backup/node-a",
	}
	if err := taskPkg.ValidateTaskInput(req); err == nil {
		t.Fatalf("期望 source 路径不在白名单时返回错误")
	}

	req.RsyncSource = "/data/node-a"
	if err := taskPkg.ValidateTaskInput(req); err != nil {
		t.Fatalf("期望白名单内路径通过校验，实际错误: %v", err)
	}
}

func TestValidateTaskRequestRejectsNonRsyncExecutor(t *testing.T) {
	req := taskPkg.CreateTaskInput{
		Name:         "task-local",
		NodeID:       1,
		ExecutorType: "local",
	}
	if err := taskPkg.ValidateTaskInput(req); err == nil {
		t.Fatalf("期望 local 执行器被拒绝")
	}
}

func TestValidateTaskRequestRejectsCommandWithEmptyContent(t *testing.T) {
	// command 类型任务必须填写命令内容
	req := taskPkg.CreateTaskInput{
		Name:         "task-cmd",
		NodeID:       1,
		ExecutorType: "command",
		Command:      "   ", // 全空白，应被拒绝
	}
	if err := taskPkg.ValidateTaskInput(req); err == nil {
		t.Fatalf("期望 command 内容为空时被拒绝")
	}
}

func TestValidateTaskRequestRejectsCommandSafetyViolations(t *testing.T) {
	req := taskPkg.CreateTaskInput{
		Name:         "task-cmd",
		NodeID:       1,
		ExecutorType: "command",
		Command:      strings.Repeat("a", maxCommandLength+1),
	}
	if err := taskPkg.ValidateTaskInput(req); err == nil || !strings.Contains(err.Error(), "命令长度不能超过") {
		t.Fatalf("期望 command 长度超限被拒绝，实际: %v", err)
	}

	req.Command = "rm -rf /etc"
	if err := taskPkg.ValidateTaskInput(req); err == nil || !strings.Contains(err.Error(), "安全策略拦截") {
		t.Fatalf("期望危险 command 被拒绝，实际: %v", err)
	}
}

func TestInferTaskExecutorDefaultsToRsync(t *testing.T) {
	req := &taskPkg.CreateTaskInput{}
	taskPkg.InferTaskExecutor(req, "")
	if req.ExecutorType != "rsync" {
		t.Fatalf("期望默认推断 rsync，实际: %s", req.ExecutorType)
	}
}

func TestInferTaskExecutorKeepsExplicitValue(t *testing.T) {
	req := &taskPkg.CreateTaskInput{ExecutorType: "local"}
	taskPkg.InferTaskExecutor(req, "rsync")
	if req.ExecutorType != "local" {
		t.Fatalf("期望保留显式 executor_type 供校验拒绝，实际: %s", req.ExecutorType)
	}
}

func withAdminRole(r *gin.Engine) *gin.Engine {
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "admin")
		c.Set(middleware.CtxUserID, uint(1))
		c.Next()
	})
	return r
}

func TestTaskCreateRejectsLocalExecutorFromRequest(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	node := model.Node{Name: "node-a", Host: "10.0.0.1", Username: "root", AuthType: "key", BackupDir: "node-a"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	handler := NewTaskHandler(db, nil)
	r := withAdminRole(gin.New())
	r.POST("/tasks", handler.Create)

	body := fmt.Sprintf(`{"name":"task-local","node_id":%d,"executor_type":"local","rsync_source":"/data/src","rsync_target":"/backup/dst","cron_spec":"*/5 * * * *"}`, node.ID)
	req := httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusBadRequest {
		t.Fatalf("期望状态码 400，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "不支持的执行器类型") {
		t.Fatalf("期望返回 local 拒绝错误，实际: %s", resp.Body.String())
	}
}

func TestTaskCreateRejectsUnknownNodeReference(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	handler := NewTaskHandler(db, nil)
	r := withAdminRole(gin.New())
	r.POST("/tasks", handler.Create)

	req := httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(`{"name":"task-a","node_id":999,"rsync_source":"/data/src","rsync_target":"/backup/dst"}`))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusBadRequest {
		t.Fatalf("期望状态码 400，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "所选节点不存在，请重新选择") {
		t.Fatalf("期望返回节点不存在错误，实际: %s", resp.Body.String())
	}

	var count int64
	if err := db.Model(&model.Task{}).Count(&count).Error; err != nil {
		t.Fatalf("统计任务失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("非法节点引用不应写入任务记录，实际数量: %d", count)
	}
}

func TestTaskCreateRejectsUnownedNodeForOperator(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Task{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	operator := model.User{Username: "operator", Role: "operator", PasswordHash: "hashed"}
	if err := db.Create(&operator).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}

	ownedNode := model.Node{Name: "node-owned", Host: "10.0.0.1", Username: "root", AuthType: "key", BackupDir: "node-owned"}
	unownedNode := model.Node{Name: "node-unowned", Host: "10.0.0.2", Username: "root", AuthType: "key", BackupDir: "node-unowned"}
	if err := db.Create(&ownedNode).Error; err != nil {
		t.Fatalf("创建 owned 节点失败: %v", err)
	}
	if err := db.Create(&unownedNode).Error; err != nil {
		t.Fatalf("创建 unowned 节点失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: ownedNode.ID, UserID: operator.ID}).Error; err != nil {
		t.Fatalf("创建 ownership 失败: %v", err)
	}

	handler := NewTaskHandler(db, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "operator")
		c.Set(middleware.CtxUserID, operator.ID)
		c.Next()
	})
	r.POST("/tasks", handler.Create)

	body := fmt.Sprintf(`{"name":"task-unowned","node_id":%d,"rsync_source":"/data/src","rsync_target":"/backup/dst","cron_spec":"*/5 * * * *"}`, unownedNode.ID)
	req := httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusForbidden {
		t.Fatalf("operator 创建未授权节点任务期望状态码 403，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}

	var count int64
	if err := db.Model(&model.Task{}).Count(&count).Error; err != nil {
		t.Fatalf("统计任务失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("未授权节点不应创建任务，实际数量: %d", count)
	}
}

func TestTaskCreateReturnsInternalErrorWhenTaskRefValidationQueryFails(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	// 不执行 AutoMigrate，触发引用校验查询失败，验证返回 500 而非 400。

	handler := NewTaskHandler(db, nil)
	r := withAdminRole(gin.New())
	r.POST("/tasks", handler.Create)

	req := httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(`{"name":"task-a","node_id":1,"rsync_source":"/data/src","rsync_target":"/backup/dst"}`))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusInternalServerError {
		t.Fatalf("期望状态码 500，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "服务器内部错误") {
		t.Fatalf("期望返回内部错误提示，实际: %s", resp.Body.String())
	}
}

func TestTaskCreateSyncFailureCompensatesByDeletingTask(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	node := model.Node{Name: "node-a", Host: "10.0.0.1", Username: "root", AuthType: "key", BackupDir: "node-a"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	runner := &mockTaskRunner{
		syncErrs: []error{errors.New("sync failed")},
	}
	handler := NewTaskHandler(db, runner)
	r := withAdminRole(gin.New())
	r.POST("/tasks", handler.Create)

	body := fmt.Sprintf(`{"name":"task-a","node_id":%d,"rsync_source":"/data/src","rsync_target":"/backup/dst","cron_spec":"*/5 * * * *"}`, node.ID)
	req := httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusBadRequest {
		t.Fatalf("期望状态码 400，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}

	var count int64
	if err := db.Model(&model.Task{}).Count(&count).Error; err != nil {
		t.Fatalf("统计任务失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("期望补偿后不保留任务记录，实际数量: %d", count)
	}
	if err := db.Table("backup_asset_auto_links").Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("补偿后授权未清除: count=%d err=%v", count, err)
	}
	if len(runner.removeCalls) != 1 {
		t.Fatalf("期望同步失败后调用 RemoveSchedule 一次，实际: %d", len(runner.removeCalls))
	}
	if runner.removeCalls[0] == 0 {
		t.Fatalf("期望 RemoveSchedule 使用有效任务 ID，实际: %d", runner.removeCalls[0])
	}
}

func TestTaskUpdateSyncFailureKeepsCommittedTaskAndReportsUnavailable(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	node := model.Node{Name: "node-a", Host: "10.0.0.1", Username: "root", AuthType: "key", BackupDir: "node-a"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	taskEntity := model.Task{
		Name:         "task-old",
		NodeID:       node.ID,
		Command:      "",
		RsyncSource:  "/data/old",
		RsyncTarget:  "/backup/old",
		ExecutorType: "rsync",
		CronSpec:     "*/5 * * * *",
		Status:       "pending",
		Enabled:      true,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
		t.Fatalf("重新加载任务版本失败: %v", err)
	}

	runner := &mockTaskRunner{
		syncErrs: []error{errors.New("sync failed")},
	}
	handler := NewTaskHandler(db, runner)
	r := withAdminRole(gin.New())
	r.PUT("/tasks/:id", handler.Update)

	body := fmt.Sprintf(`{"expected_revision":%q,"name":"task-new","node_id":%d,"rsync_source":"/data/new","rsync_target":"/backup/new","cron_spec":"*/10 * * * *"}`, taskPkg.TaskRevision(taskEntity), node.ID)
	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/tasks/%d", taskEntity.ID), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("期望保存成功但调度不可用时返回 503，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	bodyText := resp.Body.String()
	if !strings.Contains(bodyText, "任务配置已保存") || !strings.Contains(bodyText, "自动对账恢复") {
		t.Fatalf("响应应明确配置已保存且会自动对账恢复，实际: %s", bodyText)
	}

	var persisted model.Task
	if err := db.First(&persisted, taskEntity.ID).Error; err != nil {
		t.Fatalf("读取已提交任务失败: %v", err)
	}
	if persisted.Name != "task-new" || persisted.RsyncSource != "/data/new" ||
		persisted.RsyncTarget != "/backup/new" || persisted.CronSpec != "*/10 * * * *" {
		t.Fatalf("调度同步失败不应回滚已提交配置，实际: %+v", persisted)
	}
	if len(runner.syncCalls) != 1 {
		t.Fatalf("调度同步失败应只尝试一次，实际调用: %d", len(runner.syncCalls))
	}
	if len(runner.removeCalls) != 0 {
		t.Fatalf("调度同步失败不应移除可能属于并发请求的新调度，实际调用: %+v", runner.removeCalls)
	}
}

func TestTaskUpdatePreservesOmittedCommand(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	node := model.Node{Name: "node-a", Host: "10.0.0.1", Username: "root", AuthType: "key", BackupDir: "node-a"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	taskEntity := model.Task{
		Name:         "task-old",
		NodeID:       node.ID,
		Command:      "echo legacy-command",
		RsyncSource:  "/data/src",
		RsyncTarget:  "/backup/dst",
		ExecutorType: "rsync",
		CronSpec:     "*/5 * * * *",
		Status:       "pending",
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	if err := db.First(&taskEntity, taskEntity.ID).Error; err != nil {
		t.Fatalf("重新加载任务版本失败: %v", err)
	}

	runner := &mockTaskRunner{}
	handler := NewTaskHandler(db, runner)
	r := withAdminRole(gin.New())
	r.PUT("/tasks/:id", handler.Update)

	body := fmt.Sprintf(`{"expected_revision":%q,"name":"task-new","node_id":%d,"rsync_source":"/data/src","rsync_target":"/backup/dst","cron_spec":"*/10 * * * *"}`, taskPkg.TaskRevision(taskEntity), node.ID)
	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/tasks/%d", taskEntity.ID), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	var responseEnvelope struct {
		Code int `json:"code"`
		Data struct {
			ID   uint   `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &responseEnvelope); err != nil {
		t.Fatalf("解析更新响应失败: %v; 响应: %s", err, resp.Body.String())
	}
	if responseEnvelope.Code != http.StatusOK || responseEnvelope.Data.ID != taskEntity.ID || responseEnvelope.Data.Name != "task-new" {
		t.Fatalf("期望更新响应返回重命名任务，实际: %+v", responseEnvelope)
	}

	var updated model.Task
	if err := db.First(&updated, taskEntity.ID).Error; err != nil {
		t.Fatalf("查询更新后任务失败: %v", err)
	}
	if updated.Name != "task-new" || updated.Command != "echo legacy-command" {
		t.Fatalf("omitted command must retain its durable value, actual: %+v", updated)
	}
}

func TestTaskUpdateRejectsUnknownPolicyReference(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	node := model.Node{Name: "node-a", Host: "10.0.0.1", Username: "root", AuthType: "key", BackupDir: "node-a"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	taskEntity := model.Task{
		Name:         "task-old",
		NodeID:       node.ID,
		Command:      "",
		RsyncSource:  "/data/src",
		RsyncTarget:  "/backup/dst",
		ExecutorType: "rsync",
		CronSpec:     "*/5 * * * *",
		Status:       "pending",
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	handler := NewTaskHandler(db, nil)
	r := withAdminRole(gin.New())
	r.PUT("/tasks/:id", handler.Update)

	req := httptest.NewRequest(
		http.MethodPut,
		fmt.Sprintf("/tasks/%d", taskEntity.ID),
		strings.NewReader(fmt.Sprintf(`{"expected_revision":%q,"name":"task-old","node_id":%d,"policy_id":999,"rsync_source":"/data/src","rsync_target":"/backup/dst","cron_spec":"*/5 * * * *"}`, taskPkg.TaskRevision(taskEntity), node.ID)),
	)
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusBadRequest {
		t.Fatalf("期望状态码 400，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "所选策略不存在，请重新选择") {
		t.Fatalf("期望返回策略不存在错误，实际: %s", resp.Body.String())
	}

	var updated model.Task
	if err := db.First(&updated, taskEntity.ID).Error; err != nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	if updated.PolicyID != nil {
		t.Fatalf("非法策略引用不应写入任务，实际 policy_id=%v", *updated.PolicyID)
	}
}

func TestTaskUpdateRejectsMovingTaskToUnownedNodeForOperator(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Task{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	operator := model.User{Username: "operator", Role: "operator", PasswordHash: "hashed"}
	if err := db.Create(&operator).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}

	ownedNode := model.Node{Name: "node-owned", Host: "10.0.0.1", Username: "root", AuthType: "key", BackupDir: "node-owned"}
	unownedNode := model.Node{Name: "node-unowned", Host: "10.0.0.2", Username: "root", AuthType: "key", BackupDir: "node-unowned"}
	if err := db.Create(&ownedNode).Error; err != nil {
		t.Fatalf("创建 owned 节点失败: %v", err)
	}
	if err := db.Create(&unownedNode).Error; err != nil {
		t.Fatalf("创建 unowned 节点失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: ownedNode.ID, UserID: operator.ID}).Error; err != nil {
		t.Fatalf("创建 ownership 失败: %v", err)
	}

	taskEntity := model.Task{
		Name:         "task-owned",
		NodeID:       ownedNode.ID,
		RsyncSource:  "/data/src",
		RsyncTarget:  "/backup/dst",
		ExecutorType: "rsync",
		CronSpec:     "*/5 * * * *",
		Status:       "pending",
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	handler := NewTaskHandler(db, &mockTaskRunner{})
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "operator")
		c.Set(middleware.CtxUserID, operator.ID)
		c.Next()
	})
	r.PUT("/tasks/:id", middleware.OwnershipTaskCheck(db), handler.Update)

	body := fmt.Sprintf(`{"expected_revision":%q,"name":"task-owned","node_id":%d,"rsync_source":"/data/src","rsync_target":"/backup/dst","cron_spec":"*/10 * * * *"}`, taskPkg.TaskRevision(taskEntity), unownedNode.ID)
	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/tasks/%d", taskEntity.ID), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusForbidden {
		t.Fatalf("operator 迁移任务到未授权节点期望状态码 403，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}

	var updated model.Task
	if err := db.First(&updated, taskEntity.ID).Error; err != nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	if updated.NodeID != ownedNode.ID {
		t.Fatalf("未授权迁移不应改写 node_id，实际: %d", updated.NodeID)
	}
}

func TestTaskDeleteDoesNotRemoveScheduleWhenDBDeleteFails(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	// 不执行 AutoMigrate，触发删除时数据库错误，验证不会提前移除调度

	runner := &mockTaskRunner{}
	handler := NewTaskHandler(db, runner)
	r := gin.New()
	r.DELETE("/tasks/:id", handler.Delete)

	req := httptest.NewRequest(http.MethodDelete, "/tasks/1", nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusInternalServerError {
		t.Fatalf("期望状态码 500，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	if len(runner.removeCalls) != 0 {
		t.Fatalf("数据库删除失败时不应先移除调度，实际 removeCalls=%+v", runner.removeCalls)
	}
}

// Empty query (no status/node/policy filters) must still scope operator lists to owned nodes.
func TestTaskListEmptyFiltersScopesToOwnedNodesForOperator(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.Task{}, &model.NodeOwner{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	operator := model.User{Username: "list-op", Role: "operator", PasswordHash: "hash"}
	if err := db.Create(&operator).Error; err != nil {
		t.Fatalf("创建 operator 失败: %v", err)
	}
	ownedNode := model.Node{Name: "owned", Host: "10.0.0.1", Username: "root", AuthType: "key", BackupDir: "owned"}
	otherNode := model.Node{Name: "other", Host: "10.0.0.2", Username: "root", AuthType: "key", BackupDir: "other"}
	if err := db.Create(&ownedNode).Error; err != nil {
		t.Fatalf("创建 owned 节点失败: %v", err)
	}
	if err := db.Create(&otherNode).Error; err != nil {
		t.Fatalf("创建 other 节点失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: ownedNode.ID, UserID: operator.ID}).Error; err != nil {
		t.Fatalf("创建 ownership 失败: %v", err)
	}
	ownedTask := model.Task{Name: "owned-task", NodeID: ownedNode.ID, ExecutorType: "rsync", Status: "pending", RsyncSource: "/a", RsyncTarget: "/b"}
	otherTask := model.Task{Name: "other-task", NodeID: otherNode.ID, ExecutorType: "rsync", Status: "running", RsyncSource: "/c", RsyncTarget: "/d"}
	if err := db.Create(&ownedTask).Error; err != nil {
		t.Fatalf("创建 owned 任务失败: %v", err)
	}
	if err := db.Create(&otherTask).Error; err != nil {
		t.Fatalf("创建 other 任务失败: %v", err)
	}

	handler := NewTaskHandler(db, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "operator")
		c.Set(middleware.CtxUserID, operator.ID)
		c.Next()
	})
	r.GET("/tasks", handler.List)

	// No status / node_id / policy_id / keyword — pure empty filter path.
	req := httptest.NewRequest(http.MethodGet, "/tasks", nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("期望 200，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}

	var result struct {
		Data []model.Task `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if len(result.Data) != 1 {
		t.Fatalf("空 filter 下 operator 应只见 owned 任务，实际 %d 条: %+v", len(result.Data), result.Data)
	}
	if result.Data[0].ID != ownedTask.ID {
		t.Fatalf("期望 owned task id=%d，实际 id=%d", ownedTask.ID, result.Data[0].ID)
	}
}

func TestTaskDeleteArchivesAndUnlinks(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(
		&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Task{}, &model.TaskRun{}, &model.TaskCronOccurrence{}, &model.TaskLog{},
		&model.BackupRepository{}, &model.TaskRepositoryLink{}, &model.BackupRetentionPolicy{},
		&model.RecoveryPoint{}, &model.CredentialAuditEvent{},
		&model.WrappedDomainKey{}, &model.BackupAssetAuditCheckpoint{}, &model.BackupAssetAuditEvent{},
	); err != nil {
		t.Fatalf("初始化归档测试表失败: %v", err)
	}

	admin := model.User{Username: "archive-admin", Role: "admin", PasswordHash: "hash"}
	operator := model.User{Username: "archive-operator", Role: "operator", PasswordHash: "hash"}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatalf("创建 admin 失败: %v", err)
	}
	if err := db.Create(&operator).Error; err != nil {
		t.Fatalf("创建 operator 失败: %v", err)
	}
	ownedNode := model.Node{Name: "archive-owned", Host: "10.0.14.1", Username: "root", AuthType: "key", BackupDir: "archive-owned"}
	unownedNode := model.Node{Name: "archive-unowned", Host: "10.0.14.2", Username: "root", AuthType: "key", BackupDir: "archive-unowned"}
	if err := db.Create(&ownedNode).Error; err != nil {
		t.Fatalf("创建 owned 节点失败: %v", err)
	}
	if err := db.Create(&unownedNode).Error; err != nil {
		t.Fatalf("创建 unowned 节点失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: ownedNode.ID, UserID: operator.ID}).Error; err != nil {
		t.Fatalf("创建 ownership 失败: %v", err)
	}

	unownedTask := model.Task{Name: "unowned-archive", NodeID: unownedNode.ID, ExecutorType: "command", Command: "true", Status: "pending", Enabled: true}
	if err := db.Create(&unownedTask).Error; err != nil {
		t.Fatalf("创建未授权任务失败: %v", err)
	}
	taskEntity := model.Task{
		Name: "http-archive-task", NodeID: ownedNode.ID, ExecutorType: "restic", Command: "restic backup /data",
		RsyncSource: "/data/src", RsyncTarget: "/backup/dst", ExecutorConfig: `{"repository_password":"FAKE_HTTP_ARCHIVE_PASSWORD_FOR_TEST_ONLY"}`,
		CronSpec: "*/5 * * * *", Status: "pending", Enabled: true,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	run := model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: "success"}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("创建 TaskRun 失败: %v", err)
	}
	if err := db.Create(&model.TaskLog{TaskID: taskEntity.ID, TaskRunID: &run.ID, Level: "info", Message: "http archive history"}).Error; err != nil {
		t.Fatalf("创建 TaskLog 失败: %v", err)
	}
	repositoryID := "dddddddddddddddddddddddddddddddd"
	if err := db.Create(&model.BackupRepository{
		ID: repositoryID, ProviderKind: "restic", DisplayName: "http-archive-repo",
		VersionMode: "native_snapshot", Status: "online", CapabilityRevision: 1, CapabilitiesJSON: `{}`,
		ImmutabilityLevel: "backend_versioned",
	}).Error; err != nil {
		t.Fatalf("创建仓库失败: %v", err)
	}
	now := time.Date(2026, 8, 18, 15, 0, 0, 0, time.UTC)
	legacyLocator := "sftp:http-archive@example.invalid:/protected/legacy"
	link := model.TaskRepositoryLink{
		ID: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", TaskID: &taskEntity.ID, RepositoryID: repositoryID,
		TaskNameSnapshot: "http-archive-task", NodeIDSnapshot: ownedNode.ID, NodeNameSnapshot: ownedNode.Name,
		PublicationMode: "native_snapshot", EncryptedLegacyLocator: legacyLocator, LinkedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.Create(&link).Error; err != nil {
		t.Fatalf("创建 TaskRepositoryLink 失败: %v", err)
	}
	captured := now.Add(-time.Hour)
	point := model.RecoveryPoint{
		ID: "ffffffffffffffffffffffffffffffff", RepositoryID: repositoryID, ProducingTaskID: &taskEntity.ID, ProducingTaskRunID: &run.ID,
		ProducingTaskNameSnapshot: "http-archive-task", LineageJSON: `{"version":1}`, EncryptedProviderLocator: `{"snapshot":"keep"}`,
		Semantics: "native_snapshot", State: "committed", CapturedAt: &captured, CommittedAt: &captured, PointRevision: 1,
		CapabilityRevision: 1, CapabilitiesJSON: `{}`, ImmutabilityLevel: "backend_versioned", PhysicalAvailability: "online", HoldState: "none",
	}
	if err := db.Create(&point).Error; err != nil {
		t.Fatalf("创建 RecoveryPoint 失败: %v", err)
	}
	if err := db.Create(&model.CredentialAuditEvent{
		Username: "admin", Action: "task.manual_trigger", Purpose: "task_run", CredentialKind: "ssh_key",
		CredentialSource: "node", TaskID: &taskEntity.ID, Outcome: "success", Metadata: "{}",
	}).Error; err != nil {
		t.Fatalf("创建审计失败: %v", err)
	}
	policyID := "12121212121212121212121212121212"
	if err := db.Create(&model.BackupRetentionPolicy{
		ID: policyID, ScopeKind: "task_link", ScopeID: link.ID, Revision: 1,
		RulesJSON: `{"version":1,"age":{"keep_days":7}}`, Status: "active",
		CreatedBy: admin.ID, UpdatedBy: admin.ID, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("创建 Task-link 保留策略失败: %v", err)
	}

	dependent := model.Task{Name: "http-dependent", NodeID: ownedNode.ID, DependsOnTaskID: &taskEntity.ID, ExecutorType: "command", Command: "true", Status: "pending", Enabled: true}
	if err := db.Create(&dependent).Error; err != nil {
		t.Fatalf("创建依赖任务失败: %v", err)
	}

	runner := &mockTaskRunner{}
	handler := NewTaskHandler(db, runner)
	owned := gin.New()
	owned.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "operator")
		c.Set(middleware.CtxUserID, operator.ID)
		c.Next()
	})
	owned.DELETE("/tasks/:id", middleware.OwnershipTaskCheck(db), handler.Delete)
	unownedReq := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/tasks/%d", unownedTask.ID), nil)
	unownedResp := httptest.NewRecorder()
	owned.ServeHTTP(unownedResp, unownedReq)
	if unownedResp.Code != http.StatusForbidden {
		t.Fatalf("operator 删除未授权任务期望 403，实际: %d，响应: %s", unownedResp.Code, unownedResp.Body.String())
	}

	adminRouter := withAdminRole(gin.New())
	adminRouter.Use(func(c *gin.Context) {
		c.Set(middleware.RequestIDKey, "archive-http-request-1")
		c.Next()
	})
	adminRouter.DELETE("/tasks/:id", middleware.OwnershipTaskCheck(db), handler.Delete)
	conflictReq := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/tasks/%d", taskEntity.ID), nil)
	conflictResp := httptest.NewRecorder()
	adminRouter.ServeHTTP(conflictResp, conflictReq)
	if conflictResp.Code != http.StatusConflict {
		t.Fatalf("存在活依赖时期望 409，实际: %d，响应: %s", conflictResp.Code, conflictResp.Body.String())
	}
	if len(runner.removeCalls) != 0 {
		t.Fatalf("依赖冲突不应移除调度，实际 removeCalls=%+v", runner.removeCalls)
	}
	if err := db.Delete(&dependent).Error; err != nil {
		t.Fatalf("解除测试依赖失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/tasks/%d", taskEntity.ID), nil)
	resp := httptest.NewRecorder()
	adminRouter.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("归档删除期望 200，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	var envelope struct {
		Code int `json:"code"`
		Data struct {
			Archived             bool `json:"archived"`
			Unlinked             bool `json:"unlinked"`
			ScheduleRemoved      bool `json:"schedule_removed"`
			ProviderBytesDeleted bool `json:"provider_bytes_deleted"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("解析归档响应失败: %v", err)
	}
	if envelope.Code != http.StatusOK || !envelope.Data.Archived || !envelope.Data.Unlinked || !envelope.Data.ScheduleRemoved || envelope.Data.ProviderBytesDeleted {
		t.Fatalf("期望标准归档结果，实际: %+v 原文=%s", envelope, resp.Body.String())
	}
	if len(runner.removeCalls) != 1 || runner.removeCalls[0] != taskEntity.ID {
		t.Fatalf("期望提交后移除调度一次，实际 removeCalls=%+v", runner.removeCalls)
	}

	var archived model.Task
	if err := db.First(&archived, taskEntity.ID).Error; err != nil {
		t.Fatalf("任务行应被归档保留: %v", err)
	}
	if archived.Enabled || archived.ArchivedAt == nil || archived.ExecutorConfig == "" {
		t.Fatalf("任务未按归档合同落库: enabled=%v archived_at=%v executor=%q", archived.Enabled, archived.ArchivedAt, archived.ExecutorConfig)
	}
	var storedLink model.TaskRepositoryLink
	if err := db.First(&storedLink, "id = ?", link.ID).Error; err != nil {
		t.Fatalf("链接行丢失: %v", err)
	}
	if storedLink.TaskID == nil || *storedLink.TaskID != taskEntity.ID ||
		storedLink.UnlinkedAt == nil || storedLink.EncryptedLegacyLocator != legacyLocator {
		t.Fatalf("链接未按 native Restic unlink 合同保留快照: %+v", storedLink)
	}
	if err := db.First(&model.BackupRepository{}, "id = ?", repositoryID).Error; err != nil {
		t.Fatalf("仓库被删除: %v", err)
	}
	if err := db.First(&model.RecoveryPoint{}, "id = ?", point.ID).Error; err != nil {
		t.Fatalf("RecoveryPoint 被删除: %v", err)
	}
	if err := db.First(&model.TaskRun{}, run.ID).Error; err != nil {
		t.Fatalf("TaskRun 被删除: %v", err)
	}
	var auditCount int64
	if err := db.Model(&model.CredentialAuditEvent{}).Where("task_id = ?", taskEntity.ID).Count(&auditCount).Error; err != nil || auditCount != 1 {
		t.Fatalf("审计应保留，count=%d err=%v", auditCount, err)
	}
	var storedPolicy model.BackupRetentionPolicy
	if err := db.First(&storedPolicy, "id = ?", policyID).Error; err != nil {
		t.Fatalf("保留策略应被软删除保留: %v", err)
	}
	if storedPolicy.Status != "deleted" || storedPolicy.DeletedAt == nil || storedPolicy.Revision != 2 {
		t.Fatalf("保留策略未按归档合同软删除: status=%q revision=%d deleted_at=%v", storedPolicy.Status, storedPolicy.Revision, storedPolicy.DeletedAt)
	}
	var deleteAudits []model.BackupAssetAuditEvent
	if err := db.Where("action = ? AND repository_id = ?", "retention_policy_delete", repositoryID).
		Find(&deleteAudits).Error; err != nil || len(deleteAudits) != 1 {
		t.Fatalf("归档应写入 retention_policy_delete 审计，count=%d err=%v", len(deleteAudits), err)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(deleteAudits[0].FieldsJSON), &fields); err != nil {
		t.Fatalf("parse retention_policy_delete fields: %v", err)
	}
	if fields["correlation_id"] != "archive-http-request-1" {
		t.Fatalf("retention_policy_delete correlation=%v fields=%s, want archive-http-request-1", fields["correlation_id"], deleteAudits[0].FieldsJSON)
	}
}

func TestTaskDeleteDoesNotRemoveScheduleWhenArchiveFails(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}
	node := model.Node{Name: "archive-fail-node", Host: "10.0.14.3", Username: "root", AuthType: "key", BackupDir: "archive-fail"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	taskEntity := model.Task{
		Name: "archive-fail-task", NodeID: node.ID, ExecutorType: "command", Command: "true",
		CronSpec: "*/5 * * * *", Status: "pending", Enabled: true,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	if err := db.Callback().Update().Before("gorm:update").Register("task_archive_fail_"+t.Name(), func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "tasks" {
			_ = tx.AddError(errors.New("forced archive update failure"))
		}
	}); err != nil {
		t.Fatalf("注册失败回调: %v", err)
	}

	runner := &mockTaskRunner{}
	handler := NewTaskHandler(db, runner)
	r := gin.New()
	r.DELETE("/tasks/:id", handler.Delete)
	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/tasks/%d", taskEntity.ID), nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusInternalServerError {
		t.Fatalf("归档失败期望 500，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	if len(runner.removeCalls) != 0 {
		t.Fatalf("归档失败时不应移除调度，实际 removeCalls=%+v", runner.removeCalls)
	}
	var stillLive model.Task
	if err := db.First(&stillLive, taskEntity.ID).Error; err != nil {
		t.Fatalf("归档失败后任务应仍存在: %v", err)
	}
	if !stillLive.Enabled || stillLive.ArchivedAt != nil {
		t.Fatalf("归档失败必须保留可调度任务，enabled=%v archived_at=%v", stillLive.Enabled, stillLive.ArchivedAt)
	}
}

func TestTaskResumeRejectsArchivedTask(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.Task{}); err != nil {
		t.Fatalf("migrate archived resume tables: %v", err)
	}
	node := model.Node{Name: "archived-resume-node", Host: "10.0.18.1", Username: "root", AuthType: "key", BackupDir: "archived-resume"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}
	archivedAt := time.Date(2026, 8, 18, 14, 0, 0, 0, time.UTC)
	taskEntity := model.Task{
		Name: "archived-resume-task", NodeID: node.ID, ExecutorType: "command", Command: "true",
		CronSpec: "*/5 * * * *", Status: "pending", Enabled: false, ArchivedAt: &archivedAt,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("create archived task: %v", err)
	}
	if err := db.Model(&taskEntity).Updates(map[string]any{
		"enabled":     false,
		"archived_at": archivedAt,
		"next_run_at": nil,
	}).Error; err != nil {
		t.Fatalf("persist archived disabled task: %v", err)
	}
	cron := scheduler.NewCronScheduler()
	manager := taskPkg.NewManager(db, nil, nil, cron, nil, nil, 8, 90)
	t.Cleanup(func() {
		_ = manager.Shutdown(context.Background())
		cron.Stop()
	})

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/tasks/:id/resume", NewTaskHandler(db, manager).Resume)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/tasks/%d/resume", taskEntity.ID), nil))
	if response.Code != http.StatusConflict {
		t.Fatalf("archived resume status=%d body=%s, want 409", response.Code, response.Body.String())
	}

	var reloaded model.Task
	if err := db.First(&reloaded, taskEntity.ID).Error; err != nil {
		t.Fatalf("reload archived resume task: %v", err)
	}
	if reloaded.Enabled || reloaded.ArchivedAt == nil || reloaded.NextRunAt != nil {
		t.Fatalf("archived HTTP resume rescheduled task: enabled=%v archived_at=%v next_run_at=%v", reloaded.Enabled, reloaded.ArchivedAt, reloaded.NextRunAt)
	}
}

func TestTaskRestoreRejectsArchivedTask(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.Task{}, &model.TaskRun{}); err != nil {
		t.Fatalf("migrate archived restore tables: %v", err)
	}
	node := model.Node{Name: "archived-restore-node", Host: "10.0.18.2", Username: "root", AuthType: "key", BackupDir: "archived-restore"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}
	archivedAt := time.Date(2026, 8, 18, 14, 0, 0, 0, time.UTC)
	taskEntity := model.Task{
		Name: "archived-restore-task", NodeID: node.ID, ExecutorType: "rsync",
		RsyncSource: "/tmp/src", RsyncTarget: "/tmp/dst", CronSpec: "*/5 * * * *",
		Status: "pending", Enabled: false, ArchivedAt: &archivedAt,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("create archived task: %v", err)
	}
	if err := db.Create(&model.TaskRun{TaskID: taskEntity.ID, TriggerType: "manual", Status: "success"}).Error; err != nil {
		t.Fatalf("create success run: %v", err)
	}
	cron := scheduler.NewCronScheduler()
	manager := taskPkg.NewManager(db, nil, nil, cron, nil, nil, 8, 90)
	t.Cleanup(func() {
		_ = manager.Shutdown(context.Background())
		cron.Stop()
	})

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/tasks/:id/restore", NewTaskHandler(db, manager).Restore)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/tasks/%d/restore", taskEntity.ID), nil))
	if response.Code != http.StatusConflict {
		t.Fatalf("archived restore status=%d body=%s, want 409", response.Code, response.Body.String())
	}
	var runs int64
	if err := db.Model(&model.TaskRun{}).Where("task_id = ? AND trigger_type = ?", taskEntity.ID, "restore").Count(&runs).Error; err != nil {
		t.Fatalf("count restore runs: %v", err)
	}
	if runs != 0 {
		t.Fatalf("archived restore launched %d run(s)", runs)
	}
}

func TestTaskRestoreComposedAndMissingTaskPreserveRouteContract(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.Task{}, &model.TaskRun{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "composed-restore-node", Host: "127.0.0.1", BackupDir: "composed-restore"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	taskEntity := model.Task{Name: "composed-restore", NodeID: node.ID, ExecutorType: backupsource.ExecutorType, Status: "pending"}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatal(err)
	}
	manager := taskPkg.NewManager(db, nil, nil, nil, nil, nil, 8, 90)
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	router := withAdminRole(gin.New())
	router.POST("/tasks/:id/restore", NewTaskHandler(db, manager).Restore)
	for _, tc := range []struct {
		name, path, body, message string
	}{
		{"malformed composed request", fmt.Sprintf("/tasks/%d/restore", taskEntity.ID), `{invalid`, "请求参数不合法"},
		{"composed request", fmt.Sprintf("/tasks/%d/restore", taskEntity.ID), `{}`, "组合备份仅支持受控恢复"},
		{"missing task", "/tasks/999999/restore", `{}`, "任务不存在"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)))
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), tc.message) {
				t.Fatalf("status=%d body=%s, want 400 and %q", response.Code, response.Body.String(), tc.message)
			}
		})
	}
	var runs int64
	if err := db.Model(&model.TaskRun{}).Where("task_id = ?", taskEntity.ID).Count(&runs).Error; err != nil {
		t.Fatal(err)
	}
	if runs != 0 {
		t.Fatalf("composed restore created %d runs", runs)
	}
}

func TestTaskUpdateRejectsArchivedTask(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.Task{}); err != nil {
		t.Fatalf("migrate archived update tables: %v", err)
	}
	node := model.Node{Name: "archived-update-node", Host: "10.0.18.3", Username: "root", AuthType: "key", BackupDir: "archived-update"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}
	archivedAt := time.Date(2026, 8, 18, 14, 0, 0, 0, time.UTC)
	taskEntity := model.Task{
		Name: "archived-update-task", NodeID: node.ID, ExecutorType: "rsync",
		RsyncSource: "/tmp/src", RsyncTarget: "/tmp/dst", CronSpec: "*/5 * * * *",
		Status: "pending", Enabled: false, ArchivedAt: &archivedAt,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatalf("create archived task: %v", err)
	}

	gin.SetMode(gin.TestMode)
	router := withAdminRole(gin.New())
	router.PUT("/tasks/:id", NewTaskHandler(db, nil).Update)
	body := fmt.Sprintf(`{"expected_revision":%q,"name":"mutated-archived-task","node_id":%d,"rsync_source":"/tmp/src","rsync_target":"/tmp/dst","cron_spec":"*/10 * * * *"}`, taskPkg.TaskRevision(taskEntity), node.ID)
	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/tasks/%d", taskEntity.ID), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != http.StatusConflict {
		t.Fatalf("archived update status=%d body=%s, want 409", response.Code, response.Body.String())
	}
	var reloaded model.Task
	if err := db.First(&reloaded, taskEntity.ID).Error; err != nil {
		t.Fatalf("reload archived update task: %v", err)
	}
	if reloaded.Name != "archived-update-task" || reloaded.CronSpec != "*/5 * * * *" || reloaded.ArchivedAt == nil {
		t.Fatalf("archived HTTP update mutated task: name=%q cron=%q archived_at=%v", reloaded.Name, reloaded.CronSpec, reloaded.ArchivedAt)
	}
}

func TestTaskListAndGetIncludeLatestTerminalRunMetadata(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Task{}, &model.TaskRun{}); err != nil {
		t.Fatalf("初始化测试表失败: %v", err)
	}

	node := model.Node{Name: "meta-node", Host: "10.0.20.1", Username: "root", AuthType: "key", BackupDir: "meta-node"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}

	base := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	taskWithHistory := model.Task{Name: "task-with-history", NodeID: node.ID, ExecutorType: "rsync", Status: "running", CreatedAt: base.Add(-2 * time.Hour), UpdatedAt: base}
	taskSkipped := model.Task{Name: "task-skipped", NodeID: node.ID, ExecutorType: "command", Status: "skipped", CreatedAt: base.Add(-1 * time.Hour), UpdatedAt: base}
	taskNeverFinished := model.Task{Name: "task-never-finished", NodeID: node.ID, ExecutorType: "rsync", Status: "pending", CreatedAt: base, UpdatedAt: base}
	for _, item := range []*model.Task{&taskWithHistory, &taskSkipped, &taskNeverFinished} {
		if err := db.Create(item).Error; err != nil {
			t.Fatalf("创建任务 %q 失败: %v", item.Name, err)
		}
	}

	oldSuccessFinish := base.Add(-90 * time.Minute)
	latestFailedFinish := base.Add(-15 * time.Minute)
	runningStart := base.Add(-2 * time.Minute)
	skippedFinish := base.Add(-5 * time.Minute)
	runs := []model.TaskRun{
		{TaskID: taskWithHistory.ID, Status: model.TaskRunStatusSuccess, TriggerType: "cron", FinishedAt: &oldSuccessFinish, DurationMs: 9000},
		{TaskID: taskWithHistory.ID, Status: model.TaskRunStatusFailed, TriggerType: "manual", FinishedAt: &latestFailedFinish, DurationMs: 1234},
		{TaskID: taskWithHistory.ID, Status: model.TaskRunStatusRunning, TriggerType: "manual", StartedAt: &runningStart, Progress: 50},
		{TaskID: taskSkipped.ID, Status: model.TaskRunStatusSkipped, TriggerType: "chain", FinishedAt: &skippedFinish, DurationMs: 0},
		{TaskID: taskNeverFinished.ID, Status: model.TaskRunStatusPending, TriggerType: "manual"},
	}
	for i := range runs {
		runs[i].NodeIDSnapshot = node.ID
		if err := db.Create(&runs[i]).Error; err != nil {
			t.Fatalf("创建 TaskRun[%d] 失败: %v", i, err)
		}
	}

	r := withAdminRole(gin.New())
	handler := NewTaskHandler(db, nil)
	r.GET("/tasks", handler.List)
	r.GET("/tasks/:id", handler.Get)

	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/tasks", nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("GET /tasks 期望 200，实际 %d body=%s", resp.Code, resp.Body.String())
	}

	var listPayload struct {
		Data []struct {
			ID             uint       `json:"id"`
			Name           string     `json:"name"`
			LastFinishedAt *time.Time `json:"last_finished_at"`
			LastDurationMs *int64     `json:"last_duration_ms"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &listPayload); err != nil {
		t.Fatalf("解析列表响应失败: %v", err)
	}
	byID := make(map[uint]struct {
		LastFinishedAt *time.Time
		LastDurationMs *int64
	}, len(listPayload.Data))
	for _, item := range listPayload.Data {
		byID[item.ID] = struct {
			LastFinishedAt *time.Time
			LastDurationMs *int64
		}{item.LastFinishedAt, item.LastDurationMs}
	}

	histMeta := byID[taskWithHistory.ID]
	if histMeta.LastFinishedAt == nil || !histMeta.LastFinishedAt.Equal(latestFailedFinish) {
		t.Fatalf("taskWithHistory last_finished_at=%v, want %v", histMeta.LastFinishedAt, latestFailedFinish)
	}
	if histMeta.LastDurationMs == nil || *histMeta.LastDurationMs != 1234 {
		t.Fatalf("taskWithHistory last_duration_ms=%v, want 1234", histMeta.LastDurationMs)
	}

	skippedMeta := byID[taskSkipped.ID]
	if skippedMeta.LastFinishedAt == nil || !skippedMeta.LastFinishedAt.Equal(skippedFinish) {
		t.Fatalf("taskSkipped last_finished_at=%v, want %v", skippedMeta.LastFinishedAt, skippedFinish)
	}
	if skippedMeta.LastDurationMs == nil || *skippedMeta.LastDurationMs != 0 {
		t.Fatalf("taskSkipped last_duration_ms=%v, want 0", skippedMeta.LastDurationMs)
	}

	neverMeta := byID[taskNeverFinished.ID]
	if neverMeta.LastFinishedAt != nil || neverMeta.LastDurationMs != nil {
		t.Fatalf("taskNeverFinished 不应返回完成元信息，实际: %+v", neverMeta)
	}

	// GET /tasks/:id 应返回一致的最新完成元信息。
	getResp := httptest.NewRecorder()
	r.ServeHTTP(getResp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", taskWithHistory.ID), nil))
	if getResp.Code != http.StatusOK {
		t.Fatalf("GET /tasks/:id 期望 200，实际 %d", getResp.Code)
	}
	var detailPayload struct {
		Data struct {
			LastFinishedAt *time.Time `json:"last_finished_at"`
			LastDurationMs *int64     `json:"last_duration_ms"`
		} `json:"data"`
	}
	if err := json.Unmarshal(getResp.Body.Bytes(), &detailPayload); err != nil {
		t.Fatalf("解析详情响应失败: %v", err)
	}
	if detailPayload.Data.LastFinishedAt == nil || !detailPayload.Data.LastFinishedAt.Equal(latestFailedFinish) ||
		detailPayload.Data.LastDurationMs == nil || *detailPayload.Data.LastDurationMs != 1234 {
		t.Fatalf("GET /tasks/:id 完成元信息不一致: %+v", detailPayload.Data)
	}
}

func TestTaskListSortByRecentActivityLastFinishedAtAndLastRunAt(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatalf("初始化测试表失败: %v", err)
	}

	ownedNode := model.Node{Name: "sort-owned", Host: "10.0.21.1", Username: "root", AuthType: "key", BackupDir: "sort-owned"}
	otherNode := model.Node{Name: "sort-other", Host: "10.0.21.2", Username: "root", AuthType: "key", BackupDir: "sort-other"}
	if err := db.Create(&ownedNode).Error; err != nil {
		t.Fatalf("创建 owned 节点失败: %v", err)
	}
	if err := db.Create(&otherNode).Error; err != nil {
		t.Fatalf("创建 other 节点失败: %v", err)
	}
	op := model.User{Username: "sort-op", Role: "operator", PasswordHash: "x"}
	if err := db.Create(&op).Error; err != nil {
		t.Fatalf("创建 operator 失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: ownedNode.ID, UserID: op.ID}).Error; err != nil {
		t.Fatalf("创建节点归属失败: %v", err)
	}

	now := time.Date(2026, 5, 10, 15, 0, 0, 0, time.UTC)
	runningStart := now.Add(-1 * time.Minute)
	otherStart := now.Add(-2 * time.Minute)
	runningPrevFinish := now.Add(-2 * time.Hour)
	oldTaskStart := now.Add(-6 * time.Minute)
	oldTaskFinish := now.Add(-5 * time.Minute)
	olderTaskStart := now.Add(-35 * time.Minute)
	olderTaskFinish := now.Add(-30 * time.Minute)

	// 1. 很久以前创建但刚刚失败完成的任务
	oldRecentlyFinished := model.Task{
		Name: "old-recently-finished", NodeID: ownedNode.ID, ExecutorType: "rsync",
		Status: "failed", LastRunAt: &oldTaskStart, CreatedAt: now.Add(-365 * 24 * time.Hour),
	}
	// 2. 刚刚开始运行、此前更早完成过一次的任务
	currentlyRunning := model.Task{
		Name: "currently-running", NodeID: ownedNode.ID, ExecutorType: "rsync",
		Status: "running", LastRunAt: &runningStart, CreatedAt: now.Add(-10 * 24 * time.Hour),
	}
	// 3. 30 分钟前完成的任务
	olderFinished := model.Task{
		Name: "older-finished", NodeID: ownedNode.ID, ExecutorType: "rsync",
		Status: "success", LastRunAt: &olderTaskStart, CreatedAt: now.Add(-5 * 24 * time.Hour),
	}
	// 4. 刚刚创建但从未运行过的任务
	neverRan := model.Task{
		Name: "newly-created-never-ran", NodeID: ownedNode.ID, ExecutorType: "rsync",
		Status: "pending", CreatedAt: now,
	}
	// 5. 其他节点上的任务（operator 不可见）
	otherNodeTask := model.Task{
		Name: "other-node-task", NodeID: otherNode.ID, ExecutorType: "rsync",
		Status: "success", LastRunAt: &otherStart, CreatedAt: now,
	}

	for _, item := range []*model.Task{&oldRecentlyFinished, &currentlyRunning, &olderFinished, &neverRan, &otherNodeTask} {
		if err := db.Create(item).Error; err != nil {
			t.Fatalf("创建任务 %q 失败: %v", item.Name, err)
		}
	}
	otherFinish := now.Add(-30 * time.Second)
	for _, run := range []model.TaskRun{
		{TaskID: oldRecentlyFinished.ID, Status: "failed", StartedAt: &oldTaskStart, FinishedAt: &oldTaskFinish, DurationMs: 60000},
		{TaskID: currentlyRunning.ID, Status: "success", FinishedAt: &runningPrevFinish, DurationMs: 10000},
		{TaskID: currentlyRunning.ID, Status: "running", StartedAt: &runningStart},
		{TaskID: olderFinished.ID, Status: "success", StartedAt: &olderTaskStart, FinishedAt: &olderTaskFinish, DurationMs: 300000},
		{TaskID: otherNodeTask.ID, Status: "success", StartedAt: &otherStart, FinishedAt: &otherFinish, DurationMs: 30000},
	} {
		if run.TaskID == otherNodeTask.ID {
			run.NodeIDSnapshot = otherNode.ID
		} else {
			run.NodeIDSnapshot = ownedNode.ID
		}
		if err := db.Create(&run).Error; err != nil {
			t.Fatalf("创建 TaskRun 失败: %v", err)
		}
	}

	adminRouter := withAdminRole(gin.New())
	handler := NewTaskHandler(db, nil)
	adminRouter.GET("/tasks", handler.List)

	fetchNames := func(r *gin.Engine, path string) []string {
		t.Helper()
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, path, nil))
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s 期望 200，实际 %d body=%s", path, resp.Code, resp.Body.String())
		}
		var payload struct {
			Data []struct {
				Name string `json:"name"`
			} `json:"data"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
			t.Fatalf("GET %s 解析响应失败: %v", path, err)
		}
		names := make([]string, len(payload.Data))
		for i, item := range payload.Data {
			names[i] = item.Name
		}
		return names
	}

	assertOrder := func(got, want []string, label string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s 数量=%d, want %d: got=%v want=%v", label, len(got), len(want), got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s 顺序错误: got=%v want=%v", label, got, want)
			}
		}
	}

	// sort=-recent_activity & sort_by=recent_activity&sort_order=desc
	wantRecent := []string{"other-node-task", "currently-running", "old-recently-finished", "older-finished", "newly-created-never-ran"}
	assertOrder(fetchNames(adminRouter, "/tasks?sort=-recent_activity"), wantRecent, "sort=-recent_activity")
	assertOrder(fetchNames(adminRouter, "/tasks?sort_by=recent_activity&sort_order=desc"), wantRecent, "sort_by=recent_activity")

	// sort=-last_finished_at: 最近完成优先，从未运行垫底
	wantFinished := []string{"other-node-task", "old-recently-finished", "older-finished", "currently-running", "newly-created-never-ran"}
	assertOrder(fetchNames(adminRouter, "/tasks?sort=-last_finished_at"), wantFinished, "sort=-last_finished_at")

	// sort=-last_run_at: last_run_at=NULL 必须垫底
	wantLastRun := []string{"currently-running", "other-node-task", "old-recently-finished", "older-finished", "newly-created-never-ran"}
	assertOrder(fetchNames(adminRouter, "/tasks?sort=-last_run_at"), wantLastRun, "sort=-last_run_at")

	// operator 视角：保留 ownership 过滤
	opRouter := gin.New()
	opRouter.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "operator")
		c.Set(middleware.CtxUserID, op.ID)
		c.Next()
	})
	opRouter.GET("/tasks", handler.List)
	assertOrder(
		fetchNames(opRouter, "/tasks?sort=-recent_activity&page_size=2&page=1"),
		[]string{"currently-running", "old-recently-finished"},
		"operator sort=-recent_activity page 1",
	)

	// 单独传入 sort_order=asc（不传 sort_by）必须按默认 created_at 升序分页，
	// 同时间戳记录保留基线 tasks.id DESC 的稳定二级排序；显式传入 sort 时仍以 sort 优先于 sort_order。
	wantCreatedAsc := []string{"old-recently-finished", "currently-running", "older-finished", "other-node-task", "newly-created-never-ran"}
	assertOrder(fetchNames(adminRouter, "/tasks?sort_order=asc"), wantCreatedAsc, "standalone sort_order=asc")
	assertOrder(fetchNames(adminRouter, "/tasks?sort_by=invalid_field&sort_order=asc"), wantCreatedAsc, "invalid sort_by with sort_order=asc")
	assertOrder(fetchNames(adminRouter, "/tasks?sort=-recent_activity&sort_order=asc"), wantRecent, "explicit sort overrides sort_order")
}

func TestTaskQueuedExecutionListGetCancel(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.TaskCronOccurrence{}, &model.TaskLog{}, &model.TaskTrafficSample{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "queued", Host: "queued", Username: "root", AuthType: "key", BackupDir: "queued"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	next := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	entity := model.Task{Name: "queued", NodeID: node.ID, ExecutorType: "rsync", Status: "success", Enabled: true, CronSpec: "@every 1h", NextRunAt: &next}
	if err := db.Create(&entity).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskCronOccurrence{TaskID: entity.ID, ScheduledAt: next.Add(-2 * time.Hour), State: model.TaskCronOccurrenceStateQueued}).Error; err != nil {
		t.Fatal(err)
	}
	manager := taskPkg.NewManager(db, nil, nil, nil, nil, nil, 8, 90)
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	handler := NewTaskHandler(db, manager)
	router := withAdminRole(gin.New())
	router.GET("/tasks", handler.List)
	router.GET("/tasks/:id", handler.Get)
	router.POST("/tasks/:id/cancel", handler.Cancel)
	path := fmt.Sprintf("/tasks/%d", entity.ID)
	check := func(want bool) {
		t.Helper()
		for _, url := range []string{"/tasks", path} {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, url, nil))
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, fmt.Sprintf(`"has_queued_execution":%t`, want)) || !strings.Contains(body, `"has_active_run":false`) || strings.Contains(body, `"active_run_status"`) {
				t.Fatalf("%s queue=%v: %d %s", url, want, response.Code, body)
			}
		}
	}
	check(true)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path+"/cancel", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", response.Code, response.Body.String())
	}
	check(false)
	var after model.Task
	if err := db.First(&after, entity.ID).Error; err != nil || !after.Enabled || after.Status != "success" || after.NextRunAt == nil || !after.NextRunAt.Equal(next) {
		t.Fatalf("queue-only cancel changed task: status=%s next=%v err=%v", after.Status, after.NextRunAt, err)
	}
}

func TestTaskListAndGetPropagateDBErrorInsteadOfSwallowingTableProbe(t *testing.T) {
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.TaskRun{}, &model.NodeOwner{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("获取底层 DB 失败: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("关闭 DB 失败: %v", err)
	}

	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
	handler := NewTaskHandler(db, nil)
	r.GET("/tasks", handler.List)
	r.GET("/tasks/:id", handler.Get)

	listResp := httptest.NewRecorder()
	r.ServeHTTP(listResp, httptest.NewRequest(http.MethodGet, "/tasks?sort=-recent_activity", nil))
	if listResp.Code != http.StatusInternalServerError {
		t.Fatalf("DB 错误时 List 应返回 500，实际: %d body=%s", listResp.Code, listResp.Body.String())
	}

	getResp := httptest.NewRecorder()
	r.ServeHTTP(getResp, httptest.NewRequest(http.MethodGet, "/tasks/1", nil))
	if getResp.Code != http.StatusInternalServerError {
		t.Fatalf("DB 错误时 Get 应返回 500（而非 404），实际: %d body=%s", getResp.Code, getResp.Body.String())
	}
}

func TestTaskReadLatestOrdinaryRunCurrentNodeSQLitePostgres(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			var db *gorm.DB
			if engine == "sqlite" {
				db = openTaskHandlerTestDB(t)
			} else {
				t.Setenv("APP_ENV", "development")
				db, _ = openConfigHandlerTestDBPairForEngine(t, "postgres")
			}
			if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.NodeOwner{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}); err != nil {
				t.Fatal(err)
			}
			nodes := []model.Node{
				{Name: "current", Host: "10.1.0.1", Username: "root", AuthType: "key", BackupDir: "current"},
				{Name: "previous", Host: "10.1.0.2", Username: "root", AuthType: "key", BackupDir: "previous"},
			}
			for i := range nodes {
				if err := db.Create(&nodes[i]).Error; err != nil {
					t.Fatal(err)
				}
			}
			base := time.Date(2026, 5, 10, 12, 0, 0, 123456000, time.UTC)
			later := base.Add(time.Microsecond)
			future := base.Add(time.Hour)
			tasks := []model.Task{
				{Name: "current-history", NodeID: nodes[0].ID, Status: "success"},
				{Name: "later-history", NodeID: nodes[0].ID, Status: "success"},
				{Name: "unknown-history", NodeID: nodes[0].ID, Status: "pending"},
			}
			for i := range tasks {
				if err := db.Create(&tasks[i]).Error; err != nil {
					t.Fatal(err)
				}
			}
			runs := []model.TaskRun{
				{TaskID: tasks[0].ID, NodeIDSnapshot: nodes[0].ID, Status: "success", TriggerType: "manual", FinishedAt: &base, DurationMs: 77},
				{TaskID: tasks[0].ID, NodeIDSnapshot: nodes[0].ID, Status: "failed", TriggerType: "cron", FinishedAt: &base, DurationMs: 0},
				{TaskID: tasks[1].ID, NodeIDSnapshot: nodes[0].ID, Status: "success", FinishedAt: &later, DurationMs: 10},
				{TaskID: tasks[0].ID, NodeIDSnapshot: nodes[1].ID, Status: "success", FinishedAt: &future, DurationMs: 11},
				{TaskID: tasks[0].ID, NodeIDSnapshot: 0, Status: "success", FinishedAt: &future, DurationMs: 12},
				{TaskID: tasks[2].ID, NodeIDSnapshot: 0, Status: "success", FinishedAt: &future, DurationMs: 13},
				{TaskID: tasks[0].ID, NodeIDSnapshot: nodes[0].ID, Status: "success", TriggerType: "ReStOrE", FinishedAt: &future, DurationMs: 14},
				{TaskID: tasks[0].ID, NodeIDSnapshot: nodes[0].ID, Status: "success", TriggerType: "DRILL", FinishedAt: &future, DurationMs: 15},
			}
			for i := range runs {
				// Create through the normal current-node hook, then represent the
				// historical snapshot left by a migration or later task move.
				snapshot := runs[i].NodeIDSnapshot
				runs[i].NodeIDSnapshot = nodes[0].ID
				if err := db.Create(&runs[i]).Error; err != nil {
					t.Fatal(err)
				}
				if snapshot != nodes[0].ID {
					if err := db.Model(&model.TaskRun{}).Where("id = ?", runs[i].ID).UpdateColumn("node_id_snapshot", snapshot).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			if engine == "sqlite" {
				// Migrations can store bare UTC while GORM writes an offset. Equal
				// instants must break the tie on ID, including fractional seconds.
				if err := db.Exec("UPDATE task_runs SET finished_at = ? WHERE id = ?", "2026-05-10 12:00:00.123456", runs[0].ID).Error; err != nil {
					t.Fatal(err)
				}
				older := base.Add(-100 * time.Nanosecond)
				if err := db.Create(&model.TaskRun{TaskID: tasks[0].ID, NodeIDSnapshot: nodes[0].ID, Status: "success", FinishedAt: &older, DurationMs: 99}).Error; err != nil {
					t.Fatal(err)
				}
			}
			var taskSelects []string
			if err := db.Callback().Query().After("gorm:query").Register("test:task_projection", func(tx *gorm.DB) {
				sql := strings.ToLower(tx.Statement.SQL.String())
				if tx.Statement.Table == "tasks" && strings.Contains(sql, "select") && !strings.Contains(sql, "count(") {
					taskSelects = append(taskSelects, sql)
				}
			}); err != nil {
				t.Fatal(err)
			}
			r := withAdminRole(gin.New())
			handler := NewTaskHandler(db, nil)
			r.GET("/tasks", handler.List)
			r.GET("/tasks/:id", handler.Get)
			type readTask struct {
				ID             uint       `json:"id"`
				LastFinishedAt *time.Time `json:"last_finished_at"`
				LastDurationMs *int64     `json:"last_duration_ms"`
			}
			resp := httptest.NewRecorder()
			r.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/tasks?sort=-last_finished_at&status=success", nil))
			if resp.Code != http.StatusOK {
				t.Fatalf("list status=%d body=%s", resp.Code, resp.Body.String())
			}
			var list struct {
				Data []readTask `json:"data"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &list); err != nil {
				t.Fatal(err)
			}
			if len(list.Data) != 2 || list.Data[0].ID != tasks[1].ID || list.Data[1].ID != tasks[0].ID {
				t.Fatalf("unexpected list order: %+v", list.Data)
			}
			got := list.Data[1]
			if got.LastFinishedAt == nil || !got.LastFinishedAt.Equal(base) || got.LastDurationMs == nil || *got.LastDurationMs != 0 {
				t.Fatalf("wrong current-node run: %+v", got)
			}
			if len(taskSelects) != 1 || !strings.Contains(taskSelects[0], "left join task_runs as latest_finished_runs") || !strings.Contains(taskSelects[0], "last_duration_ms") {
				t.Fatalf("list must select order and metadata in one task statement: %v", taskSelects)
			}
			for _, tc := range []struct {
				id       uint
				finished *time.Time
				duration *int64
			}{
				{id: tasks[0].ID, finished: &base, duration: new(int64)},
				{id: tasks[2].ID},
			} {
				resp = httptest.NewRecorder()
				r.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", tc.id), nil))
				if resp.Code != http.StatusOK {
					t.Fatalf("get status=%d body=%s", resp.Code, resp.Body.String())
				}
				var detail struct {
					Data readTask `json:"data"`
				}
				if err := json.Unmarshal(resp.Body.Bytes(), &detail); err != nil {
					t.Fatal(err)
				}
				if tc.finished == nil {
					if detail.Data.LastFinishedAt != nil || detail.Data.LastDurationMs != nil {
						t.Fatalf("unknown snapshot leaked: %+v", detail.Data)
					}
				} else if detail.Data.LastFinishedAt == nil || !detail.Data.LastFinishedAt.Equal(*tc.finished) || detail.Data.LastDurationMs == nil || *detail.Data.LastDurationMs != *tc.duration {
					t.Fatalf("detail metadata: %+v", detail.Data)
				}
			}
			if err := db.Model(&model.Task{}).Where("id = ?", tasks[0].ID).Update("node_id", nodes[1].ID).Error; err != nil {
				t.Fatal(err)
			}
			resp = httptest.NewRecorder()
			r.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", tasks[0].ID), nil))
			var moved struct {
				Data readTask `json:"data"`
			}
			if resp.Code != http.StatusOK {
				t.Fatalf("moved get status=%d body=%s", resp.Code, resp.Body.String())
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &moved); err != nil {
				t.Fatal(err)
			}
			if moved.Data.LastFinishedAt == nil || !moved.Data.LastFinishedAt.Equal(future) || moved.Data.LastDurationMs == nil || *moved.Data.LastDurationMs != 11 {
				t.Fatalf("moved task metadata: %+v", moved.Data)
			}
		})
	}
}

func TestTaskListExcludesArchivedWhileRetainingHistory(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.TaskLog{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "archive-list-node", Host: "10.0.20.1", Username: "root", AuthType: "key", BackupDir: "archive-list"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	archivedAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	liveTask := model.Task{Name: "live-task-alpha", NodeID: node.ID, ExecutorType: "command", Command: "true", Status: "pending"}
	archivedTask := model.Task{Name: "archived-task-beta", NodeID: node.ID, ExecutorType: "command", Command: "true", Status: "success", ArchivedAt: &archivedAt}
	if err := db.Create(&liveTask).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&archivedTask).Error; err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: archivedTask.ID, NodeIDSnapshot: node.ID, TriggerType: "manual", Status: "success"}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	logEntry := model.TaskLog{TaskID: archivedTask.ID, TaskRunID: &run.ID, Level: "info", Message: "archived run log"}
	if err := db.Create(&logEntry).Error; err != nil {
		t.Fatal(err)
	}

	taskHandler := NewTaskHandler(db, nil)
	taskRunHandler := NewTaskRunHandler(db)
	r := withAdminRole(gin.New())
	r.GET("/tasks", taskHandler.List)
	r.GET("/tasks/:id", taskHandler.Get)
	r.GET("/tasks/:id/logs", taskHandler.Logs)
	r.GET("/tasks/:id/runs", taskRunHandler.ListByTask)

	// 1. Default list excludes archived tasks in both total and rows.
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/tasks", nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("GET /tasks status=%d body=%s", resp.Code, resp.Body.String())
	}
	var listPayload struct {
		Total int64        `json:"total"`
		Data  []model.Task `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &listPayload); err != nil {
		t.Fatal(err)
	}
	if listPayload.Total != 1 || len(listPayload.Data) != 1 || listPayload.Data[0].ID != liveTask.ID {
		t.Fatalf("GET /tasks returned archived task: total=%d data=%+v", listPayload.Total, listPayload.Data)
	}

	// 2. Keyword search (with OR conditions) must still exclude archived tasks.
	kwResp := httptest.NewRecorder()
	r.ServeHTTP(kwResp, httptest.NewRequest(http.MethodGet, "/tasks?keyword=archived-task-beta", nil))
	if kwResp.Code != http.StatusOK {
		t.Fatalf("GET /tasks keyword status=%d body=%s", kwResp.Code, kwResp.Body.String())
	}
	var kwPayload struct {
		Total int64        `json:"total"`
		Data  []model.Task `json:"data"`
	}
	if err := json.Unmarshal(kwResp.Body.Bytes(), &kwPayload); err != nil {
		t.Fatal(err)
	}
	if kwPayload.Total != 0 || len(kwPayload.Data) != 0 {
		t.Fatalf("GET /tasks keyword leaked archived task: total=%d data=%+v", kwPayload.Total, kwPayload.Data)
	}

	// 3. Get, Logs, and TaskRunHandler.ListByTask must still retain archived task history.
	getResp := httptest.NewRecorder()
	r.ServeHTTP(getResp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", archivedTask.ID), nil))
	if getResp.Code != http.StatusOK {
		t.Fatalf("GET archived task status=%d body=%s", getResp.Code, getResp.Body.String())
	}
	logsResp := httptest.NewRecorder()
	r.ServeHTTP(logsResp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d/logs", archivedTask.ID), nil))
	if logsResp.Code != http.StatusOK || !strings.Contains(logsResp.Body.String(), "archived run log") {
		t.Fatalf("GET archived task logs status=%d body=%s", logsResp.Code, logsResp.Body.String())
	}
	runsResp := httptest.NewRecorder()
	r.ServeHTTP(runsResp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d/runs", archivedTask.ID), nil))
	if runsResp.Code != http.StatusOK || !strings.Contains(runsResp.Body.String(), fmt.Sprintf(`"id":%d`, run.ID)) {
		t.Fatalf("GET archived task runs status=%d body=%s", runsResp.Code, runsResp.Body.String())
	}
}

func TestTaskCreateCronSpecSemantics(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "cron-create-node", Host: "10.0.21.1", Username: "root", AuthType: "key", BackupDir: "cron-create"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	policy := model.Policy{Name: "cron-policy", SourcePath: "/data/src", TargetPath: "/backup", CronSpec: "0 * * * *", Enabled: true}
	if err := model.CreatePolicyWithExplicitValues(db, &policy, model.PolicyCreateExplicitColumns()...); err != nil {
		t.Fatal(err)
	}
	upstream := model.Task{Name: "upstream-task", NodeID: node.ID, ExecutorType: "command", Command: "true", Status: "pending"}
	if err := db.Create(&upstream).Error; err != nil {
		t.Fatal(err)
	}

	handler := NewTaskHandler(db, nil)
	r := withAdminRole(gin.New())
	r.POST("/tasks", handler.Create)

	create := func(body string) (int, model.Task, string) {
		req := httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, req)
		var out struct {
			Data model.Task `json:"data"`
		}
		_ = json.Unmarshal(resp.Body.Bytes(), &out)
		var persisted model.Task
		if out.Data.ID != 0 {
			_ = db.First(&persisted, out.Data.ID).Error
		}
		return resp.Code, persisted, resp.Body.String()
	}

	// 1. Explicit empty cron_spec with policy -> manual task, CronOverride=true, does not hydrate policy cron.
	code, manualTask, body := create(fmt.Sprintf(`{"name":"manual-under-policy","node_id":%d,"policy_id":%d,"executor_type":"command","command":"true","cron_spec":""}`, node.ID, policy.ID))
	if code != http.StatusCreated || manualTask.CronSpec != "" || !manualTask.CronOverride {
		t.Fatalf("explicit empty cron_spec code=%d task=%+v body=%s", code, manualTask, body)
	}

	// 2. Explicit non-empty cron_spec with policy -> custom cron, CronOverride=true.
	code, customTask, body := create(fmt.Sprintf(`{"name":"custom-under-policy","node_id":%d,"policy_id":%d,"executor_type":"command","command":"true","cron_spec":"*/15 * * * *"}`, node.ID, policy.ID))
	if code != http.StatusCreated || customTask.CronSpec != "*/15 * * * *" || !customTask.CronOverride {
		t.Fatalf("explicit custom cron_spec code=%d task=%+v body=%s", code, customTask, body)
	}

	// 3. Omitted cron_spec with depends_on_task_id and policy -> does NOT inherit policy cron, succeeds.
	code, childTask, body := create(fmt.Sprintf(`{"name":"chain-child-under-policy","node_id":%d,"policy_id":%d,"depends_on_task_id":%d,"executor_type":"command","command":"true"}`, node.ID, policy.ID, upstream.ID))
	if code != http.StatusCreated || childTask.CronSpec != "" || childTask.CronOverride {
		t.Fatalf("chain subtask omitted cron_spec code=%d task=%+v body=%s", code, childTask, body)
	}

	// 4. Omitted cron_spec without depends_on_task_id and with policy -> inherits policy cron, CronOverride=false.
	code, inheritedTask, body := create(fmt.Sprintf(`{"name":"inherited-under-policy","node_id":%d,"policy_id":%d,"executor_type":"command","command":"true"}`, node.ID, policy.ID))
	if code != http.StatusCreated || inheritedTask.CronSpec != "0 * * * *" || inheritedTask.CronOverride {
		t.Fatalf("inherited cron_spec code=%d task=%+v body=%s", code, inheritedTask, body)
	}
}

type pauseRestoreMockRunner struct {
	mockTaskRunner
	pauseErr      error
	restoreCalls  int
	restoreTarget string
}

func (m *pauseRestoreMockRunner) Pause(taskID uint, cancelRunning bool) error {
	return m.pauseErr
}

func (m *pauseRestoreMockRunner) TriggerRestore(taskID uint, targetPath string) (uint, error) {
	m.restoreCalls++
	m.restoreTarget = targetPath
	return 77, nil
}

func TestTaskPauseSurfacesErrorAndRestoreRejectsInvalidJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}

	runner := &pauseRestoreMockRunner{pauseErr: fmt.Errorf("private details: %w", taskPkg.ErrPauseCancellationConflict)}
	handler := NewTaskHandler(db, runner)
	r := withAdminRole(gin.New())
	r.POST("/tasks/:id/pause", handler.Pause)
	r.POST("/tasks/:id/restore", handler.Restore)

	pauseReq := httptest.NewRequest(http.MethodPost, "/tasks/1/pause", strings.NewReader(`{"cancel_running":true}`))
	pauseReq.Header.Set("Content-Type", "application/json")
	pauseResp := httptest.NewRecorder()
	r.ServeHTTP(pauseResp, pauseReq)
	if pauseResp.Code != http.StatusConflict || !strings.Contains(pauseResp.Body.String(), "任务已暂停") || strings.Contains(pauseResp.Body.String(), "private details") {
		t.Fatalf("pause error status=%d body=%s", pauseResp.Code, pauseResp.Body.String())
	}

	// Restore: invalid JSON / unknown fields / trailing JSON / null / duplicate keys / case variants must return 400 and never invoke TriggerRestore.
	for _, badBody := range []string{
		`{invalid`,
		`{"unknown_field":true}`,
		`{"target_path":"/a"}{}`,
		`null`,
		`{"target_path":123}`,
		`{"target_path":null}`,
		`{"target_path":"/a","target_path":"/b"}`,
		`{"Target_Path":"/a"}`,
		"\u00a0{}\u00a0",
		`[]`,
		`{"target_path":"/\ud800"}`,
		`{"target_path":"/\udc00"}`,
		"{\"target_path\":\"/" + string([]byte{0xff}) + "\"}",
	} {
		req := httptest.NewRequest(http.MethodPost, "/tasks/1/restore", strings.NewReader(badBody))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, req)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("restore bad body %q status=%d body=%s, want 400", badBody, resp.Code, resp.Body.String())
		}
	}
	if runner.restoreCalls != 0 {
		t.Fatalf("TriggerRestore invoked %d times on invalid JSON", runner.restoreCalls)
	}

	// Restore: empty body succeeds with default empty target_path.
	emptyResp := httptest.NewRecorder()
	r.ServeHTTP(emptyResp, httptest.NewRequest(http.MethodPost, "/tasks/1/restore", nil))
	if emptyResp.Code != http.StatusOK || runner.restoreCalls != 1 || runner.restoreTarget != "" {
		t.Fatalf("restore empty body status=%d calls=%d target=%q body=%s", emptyResp.Code, runner.restoreCalls, runner.restoreTarget, emptyResp.Body.String())
	}

	// Restore: valid custom target_path succeeds.
	customReq := httptest.NewRequest(http.MethodPost, "/tasks/1/restore", strings.NewReader(`{"target_path":"/restore/custom"}`))
	customReq.Header.Set("Content-Type", "application/json")
	customResp := httptest.NewRecorder()
	r.ServeHTTP(customResp, customReq)
	if customResp.Code != http.StatusOK || runner.restoreCalls != 2 || runner.restoreTarget != "/restore/custom" {
		t.Fatalf("restore custom body status=%d calls=%d target=%q body=%s", customResp.Code, runner.restoreCalls, runner.restoreTarget, customResp.Body.String())
	}
	for _, tc := range []struct{ body, target string }{
		{`{"target_path":"/�"}`, "/�"},
		{`{"target_path":"/\ufffd"}`, "/�"},
		{`{"target_path":"/\ud83d\ude00"}`, "/😀"},
		{`{"target_path":"/\\ud800"}`, `/\ud800`},
	} {
		response := httptest.NewRecorder()
		r.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/tasks/1/restore", strings.NewReader(tc.body)))
		if response.Code != http.StatusOK || runner.restoreTarget != tc.target {
			t.Errorf("body=%s status=%d target=%q", tc.body, response.Code, runner.restoreTarget)
		}
	}
}

type taskHandlerSnapshotTxStub struct {
	TaskRsyncVersioningService
	txCalls        int
	nonTxCalls     int
	forceWrongRev  bool
	expectedTaskID uint
}

func (s *taskHandlerSnapshotTxStub) RsyncVersioningSummary(ctx context.Context, taskID uint) (backupasset.RsyncVersioningSummary, error) {
	s.nonTxCalls++
	return backupasset.RsyncVersioningSummary{
		Mode:               backupasset.PublicationLegacyMutable,
		State:              backupasset.RsyncVersioningLegacy,
		ReasonCode:         backupasset.RsyncVersioningReasonLegacy,
		CapabilityRevision: 1,
	}, nil
}

func (s *taskHandlerSnapshotTxStub) RsyncVersioningSummaryTx(ctx context.Context, db *gorm.DB, taskID uint) (backupasset.RsyncVersioningSummary, error) {
	s.txCalls++
	if db == nil {
		return backupasset.RsyncVersioningSummary{}, errors.New("expected non-nil snapshot tx")
	}
	var taskEntity model.Task
	if err := db.WithContext(ctx).First(&taskEntity, taskID).Error; err != nil {
		return backupasset.RsyncVersioningSummary{}, err
	}
	rev := taskPkg.TaskRevision(taskEntity)
	if s.forceWrongRev {
		rev = "999999999999999999"
	}
	return backupasset.RsyncVersioningSummary{
		Mode:                     backupasset.PublicationLegacyMutable,
		State:                    backupasset.RsyncVersioningLegacy,
		ReasonCode:               backupasset.RsyncVersioningReasonLegacy,
		TaskRevision:             rev,
		CapabilityRevision:       1,
		LocalVersioningSupported: true,
	}, nil
}

func TestTaskHandlerListAndGetUseConsistentSnapshotTxForVersioningSummary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "snap-node", Host: "", Username: "root", AuthType: "key", BackupDir: "/var/backups/snap"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	taskEntity := model.Task{
		Name: "snap-rsync", NodeID: node.ID, ExecutorType: "rsync",
		RsyncSource: "/src", RsyncTarget: "/dst", Status: string(taskPkg.StatusPending), Enabled: true,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatal(err)
	}

	stub := &taskHandlerSnapshotTxStub{expectedTaskID: taskEntity.ID}
	handler := NewTaskHandler(db, nil)
	handler.rsyncVersioning = stub
	r := withAdminRole(gin.New())
	r.GET("/tasks", handler.List)
	r.GET("/tasks/:id", handler.Get)

	listResp := httptest.NewRecorder()
	r.ServeHTTP(listResp, httptest.NewRequest(http.MethodGet, "/tasks", nil))
	if listResp.Code != http.StatusOK {
		t.Fatalf("GET /tasks status=%d body=%s", listResp.Code, listResp.Body.String())
	}
	var listEnvelope struct {
		Data []taskResponse `json:"data"`
	}
	if err := json.Unmarshal(listResp.Body.Bytes(), &listEnvelope); err != nil {
		t.Fatal(err)
	}
	if len(listEnvelope.Data) != 1 || listEnvelope.Data[0].RsyncPublication == nil ||
		listEnvelope.Data[0].RsyncPublication.State != backupasset.RsyncVersioningLegacy ||
		listEnvelope.Data[0].RsyncPublication.TaskRevision != listEnvelope.Data[0].Revision {
		t.Fatalf("unexpected list response=%+v", listEnvelope.Data)
	}
	if stub.txCalls != 1 || stub.nonTxCalls != 0 {
		t.Fatalf("expected List to use RsyncVersioningSummaryTx once, got txCalls=%d nonTxCalls=%d", stub.txCalls, stub.nonTxCalls)
	}

	// Simulate mismatched TaskRevision between task query and versioning summary: must degrade to blocked with task's Revision.
	stub.forceWrongRev = true
	getResp := httptest.NewRecorder()
	r.ServeHTTP(getResp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", taskEntity.ID), nil))
	if getResp.Code != http.StatusOK {
		t.Fatalf("GET /tasks/:id status=%d body=%s", getResp.Code, getResp.Body.String())
	}
	var getEnvelope struct {
		Data taskResponse `json:"data"`
	}
	if err := json.Unmarshal(getResp.Body.Bytes(), &getEnvelope); err != nil {
		t.Fatal(err)
	}
	if getEnvelope.Data.RsyncPublication == nil ||
		getEnvelope.Data.RsyncPublication.State != backupasset.RsyncVersioningBlocked ||
		getEnvelope.Data.RsyncPublication.TaskRevision != getEnvelope.Data.Revision {
		t.Fatalf("expected revision mismatch to degrade to blocked with task revision, got %+v", getEnvelope.Data.RsyncPublication)
	}
	if stub.txCalls != 2 || stub.nonTxCalls != 0 {
		t.Fatalf("expected Get to use RsyncVersioningSummaryTx, got txCalls=%d nonTxCalls=%d", stub.txCalls, stub.nonTxCalls)
	}
}

func TestTaskHandlerGetEnforcesSnapshotOwnershipInsideTransaction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTaskHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.NodeOwner{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}, &model.RestoreDrillEvidence{}); err != nil {
		t.Fatal(err)
	}
	ownedNode := model.Node{Name: "owned-node", Host: "", Username: "root", AuthType: "key", BackupDir: "/var/backups/owned"}
	otherNode := model.Node{Name: "other-node", Host: "", Username: "root", AuthType: "key", BackupDir: "/var/backups/other"}
	if err := db.Create(&ownedNode).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&otherNode).Error; err != nil {
		t.Fatal(err)
	}
	const operatorUserID uint = 42
	if err := db.Create(&model.NodeOwner{NodeID: ownedNode.ID, UserID: operatorUserID}).Error; err != nil {
		t.Fatal(err)
	}
	ownedTask := model.Task{Name: "owned-task", NodeID: ownedNode.ID, ExecutorType: "command", Command: "true", Status: "pending", Enabled: true}
	otherTask := model.Task{Name: "other-task", NodeID: otherNode.ID, ExecutorType: "command", Command: "true", Status: "pending", Enabled: true}
	if err := db.Create(&ownedTask).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&otherTask).Error; err != nil {
		t.Fatal(err)
	}

	handler := NewTaskHandler(db, nil)

	// 1. Unknown/empty role is denied fail-closed with 403.
	noRoleRouter := gin.New()
	noRoleRouter.GET("/tasks/:id", handler.Get)
	noRoleResp := httptest.NewRecorder()
	noRoleRouter.ServeHTTP(noRoleResp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", ownedTask.ID), nil))
	if noRoleResp.Code != http.StatusForbidden {
		t.Fatalf("GET /tasks/:id without role status=%d, want 403", noRoleResp.Code)
	}

	// 2. Operator can fetch owned task, while task on unowned node is blocked from the same snapshot tx.
	opRouter := gin.New()
	opRouter.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, "operator")
		c.Set(middleware.CtxUserID, operatorUserID)
		c.Next()
	})
	opRouter.GET("/tasks/:id", handler.Get)

	ownedResp := httptest.NewRecorder()
	opRouter.ServeHTTP(ownedResp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", ownedTask.ID), nil))
	if ownedResp.Code != http.StatusOK {
		t.Fatalf("operator owned GET status=%d body=%s", ownedResp.Code, ownedResp.Body.String())
	}
	otherResp := httptest.NewRecorder()
	opRouter.ServeHTTP(otherResp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", otherTask.ID), nil))
	if otherResp.Code != http.StatusForbidden {
		t.Fatalf("operator unowned GET status=%d body=%s, want 403", otherResp.Code, otherResp.Body.String())
	}
}

func TestTaskHandlerListAndGetDoNotBlockOnSQLiteImmediateWriterLock(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dsn := t.TempDir() + "/wal-contention.db?_journal_mode=WAL&_busy_timeout=50&_txlock=immediate"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.Task{}, &model.TaskRun{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "wal-node", Host: "", Username: "root", AuthType: "key", BackupDir: "/var/backups/wal"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	taskEntity := model.Task{
		Name: "wal-task", NodeID: node.ID, ExecutorType: "command",
		Command: "true", Status: "pending", Enabled: true,
	}
	if err := db.Create(&taskEntity).Error; err != nil {
		t.Fatal(err)
	}

	// Hold an active BEGIN IMMEDIATE writer transaction on a separate connection.
	writerDB, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	writerSQLDB, err := writerDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writerSQLDB.Close() })
	writerConn, err := writerSQLDB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writerConn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = writerConn.ExecContext(context.Background(), "ROLLBACK")
		_ = writerConn.Close()
	}()

	handler := NewTaskHandler(db, nil)
	r := withAdminRole(gin.New())
	r.GET("/tasks", handler.List)
	r.GET("/tasks/:id", handler.Get)

	listResp := httptest.NewRecorder()
	r.ServeHTTP(listResp, httptest.NewRequest(http.MethodGet, "/tasks", nil))
	if listResp.Code != http.StatusOK {
		t.Fatalf("GET /tasks blocked or failed under writer lock: status=%d body=%s", listResp.Code, listResp.Body.String())
	}

	getResp := httptest.NewRecorder()
	r.ServeHTTP(getResp, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", taskEntity.ID), nil))
	if getResp.Code != http.StatusOK {
		t.Fatalf("GET /tasks/:id blocked or failed under writer lock: status=%d body=%s", getResp.Code, getResp.Body.String())
	}
}
