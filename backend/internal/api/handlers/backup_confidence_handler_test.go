package handlers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	repositorypkg "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/backuphealth"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/reporting"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func openBackupConfidenceTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", handlerTestDBName(t))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.Policy{}, &model.PolicyNode{}, &model.NodeOwner{}, &model.Task{}, &model.TaskRun{}, &model.TaskBackupSourceNode{}, &model.TaskCacheSourceNode{}, &model.TaskRunSourceNode{}, &model.AlertSourceNode{}, &model.BackupCompletion{}, &model.RestoreDrillEvidence{}, &model.Alert{}, &model.DatabaseBackupRepair{}, &model.TaskRepositoryLink{}, &model.RecoveryPoint{}, &model.BackupRepository{}, &model.RepositoryAccessBinding{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}
	return db
}

type backupConfidenceTestResponse struct {
	Data struct {
		Summary struct {
			Healthy      int `json:"healthy"`
			Warning      int `json:"warning"`
			AtRisk       int `json:"at_risk"`
			Insufficient int `json:"insufficient"`
			Total        int `json:"total"`
		} `json:"summary"`
		Items []struct {
			ID         string `json:"id"`
			Scope      string `json:"scope"`
			PolicyID   uint   `json:"policy_id"`
			PolicyName string `json:"policy_name"`
			NodeID     uint   `json:"node_id"`
			NodeName   string `json:"node_name"`
			Status     string `json:"status"`
			Score      int    `json:"score"`
			Reasons    []struct {
				Code     string `json:"code"`
				Severity string `json:"severity"`
				Message  string `json:"message"`
			} `json:"reasons"`
			Evidence []struct {
				Type      string `json:"type"`
				Status    string `json:"status"`
				Message   string `json:"message"`
				TaskRunID uint   `json:"task_run_id"`
				AlertID   uint   `json:"alert_id"`
			} `json:"evidence"`
			NextSteps []struct {
				Code  string `json:"code"`
				Label string `json:"label"`
			} `json:"next_steps"`
			Targets []struct {
				NodeID       uint       `json:"node_id"`
				NodeName     string     `json:"node_name"`
				LastBackupAt *time.Time `json:"last_backup_at"`
			} `json:"targets"`
		} `json:"items"`
	} `json:"data"`
}

func callBackupConfidence(t *testing.T, db *gorm.DB) (*httptest.ResponseRecorder, backupConfidenceTestResponse) {
	t.Helper()
	return callBackupConfidenceWithUser(t, db, "admin", 0)
}

func callBackupConfidenceWithUser(t *testing.T, db *gorm.DB, role string, userID uint) (*httptest.ResponseRecorder, backupConfidenceTestResponse) {
	t.Helper()
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxRole, role)
		if userID != 0 {
			c.Set(middleware.CtxUserID, userID)
		}
		c.Next()
	})
	r.GET("/overview/backup-confidence", NewBackupConfidenceHandler(db).Get)

	req := httptest.NewRequest(http.MethodGet, "/overview/backup-confidence", nil)
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	var result backupConfidenceTestResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatalf("解析响应失败: %v, body=%s", err, resp.Body.String())
	}
	return resp, result
}

func seedConfidencePolicy(t *testing.T, db *gorm.DB, name string, opts ...func(*model.Policy)) (model.Policy, model.Node, model.Task) {
	t.Helper()
	node := model.Node{Name: name + "-node", Host: "10.0.0.1", Port: 22, Username: "root", AuthType: "password", Status: "online", BackupDir: name + "-backup"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	policy := model.Policy{Name: name, SourcePath: "/srv/" + name, TargetPath: "/backup", CronSpec: "0 * * * *", Enabled: true, VerifyEnabled: true, DrillEnabled: true}
	for _, opt := range opts {
		opt(&policy)
	}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatalf("创建策略节点关联失败: %v", err)
	}
	task := model.Task{Name: name + "-task", NodeID: node.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Status: "success", VerifyStatus: "passed", Enabled: true}
	if err := db.Create(&task).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	return policy, node, task
}
func addRun(t *testing.T, db *gorm.DB, taskID uint, status string, trigger string, finishedAt time.Time, verifyStatus string) model.TaskRun {
	t.Helper()
	finishedAt = finishedAt.UTC().Truncate(time.Microsecond)
	startedAt := finishedAt.Add(-5 * time.Minute)
	var task model.Task
	if err := db.Preload("Node").Preload("Policy").First(&task, taskID).Error; err != nil {
		t.Fatalf("读取执行任务失败: %v", err)
	}
	run := model.TaskRun{
		TaskID:                  taskID,
		NodeIDSnapshot:          task.NodeID,
		ExecutorTypeSnapshot:    task.ExecutorType,
		BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task),
		TriggerType:             trigger,
		Status:                  status,
		StartedAt:               &startedAt,
		FinishedAt:              &finishedAt,
		DurationMs:              int64(5 * time.Minute / time.Millisecond),
		VerifyStatus:            verifyStatus,
		Progress:                100,
		CreatedAt:               finishedAt,
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("创建执行记录失败: %v", err)
	}
	if status == "success" && trigger != "restore" && trigger != "drill" {
		if err := db.Transaction(func(tx *gorm.DB) error {
			return backuphealth.RecordLegacyTransferTx(context.Background(), tx, backuphealth.LegacyTransferInput{
				TaskID:       task.ID,
				TaskRunID:    run.ID,
				NodeID:       task.NodeID,
				ExecutorType: run.ExecutorTypeSnapshot,
				CompletedAt:  finishedAt,
			})
		}); err != nil {
			t.Fatalf("创建备份完成事实失败: %v", err)
		}
	}
	return run
}

func addDrillEvidence(t *testing.T, db *gorm.DB, policy model.Policy, task model.Task, run model.TaskRun, status string, confidenceEligible bool, failedStep string) model.RestoreDrillEvidence {
	t.Helper()
	startedAt := run.CreatedAt.Add(-10 * time.Minute)
	finishedAt := run.CreatedAt
	evidence := model.RestoreDrillEvidence{
		PolicyID:           policy.ID,
		TaskID:             task.ID,
		TaskRunID:          run.ID,
		SandboxNodeID:      task.NodeID,
		SandboxNodeName:    "sandbox-node",
		SandboxPath:        "/tmp/xirang-drill",
		Status:             status,
		FailedStep:         failedStep,
		ConfidenceEligible: confidenceEligible,
		StartedAt:          &startedAt,
		FinishedAt:         &finishedAt,
		DurationMs:         int64(10 * time.Minute / time.Millisecond),
		RestoreStatus:      status,
		VerifyStatus:       status,
		PostVerifyStatus:   "skipped",
		CleanupStatus:      "success",
		CreatedAt:          finishedAt,
	}
	if err := db.Create(&evidence).Error; err != nil {
		t.Fatalf("创建恢复演练证据失败: %v", err)
	}
	return evidence
}

func reasonCodes(item struct {
	ID         string `json:"id"`
	Scope      string `json:"scope"`
	PolicyID   uint   `json:"policy_id"`
	PolicyName string `json:"policy_name"`
	NodeID     uint   `json:"node_id"`
	NodeName   string `json:"node_name"`
	Status     string `json:"status"`
	Score      int    `json:"score"`
	Reasons    []struct {
		Code     string `json:"code"`
		Severity string `json:"severity"`
		Message  string `json:"message"`
	} `json:"reasons"`
	Evidence []struct {
		Type      string `json:"type"`
		Status    string `json:"status"`
		Message   string `json:"message"`
		TaskRunID uint   `json:"task_run_id"`
		AlertID   uint   `json:"alert_id"`
	} `json:"evidence"`
	NextSteps []struct {
		Code  string `json:"code"`
		Label string `json:"label"`
	} `json:"next_steps"`
	Targets []struct {
		NodeID       uint       `json:"node_id"`
		NodeName     string     `json:"node_name"`
		LastBackupAt *time.Time `json:"last_backup_at"`
	} `json:"targets"`
}) map[string]bool {
	codes := make(map[string]bool, len(item.Reasons))
	for _, reason := range item.Reasons {
		codes[reason.Code] = true
	}
	return codes
}

func openBackupConfidencePostgresTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := openBackupHealthPostgresTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Node{}, &model.Policy{}, &model.PolicyNode{}, &model.NodeOwner{}, &model.Task{}, &model.TaskRun{}, &model.TaskBackupSourceNode{}, &model.TaskCacheSourceNode{}, &model.TaskRunSourceNode{}, &model.AlertSourceNode{}, &model.BackupCompletion{}, &model.RestoreDrillEvidence{}, &model.Alert{}, &model.DatabaseBackupRepair{}, &model.TaskRepositoryLink{}, &model.RecoveryPoint{}, &model.BackupRepository{}, &model.RepositoryAccessBinding{}, &model.AppCredential{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestBackupConfidenceMissingRequiredRepairTableFails(t *testing.T) {
	checkMissingConfidenceTables(t, openBackupConfidenceTestDB)
}

func TestBackupConfidenceMissingSchemaPostgres(t *testing.T) {
	checkMissingConfidenceTables(t, openBackupConfidencePostgresTestDB)
}

func checkMissingConfidenceTables(t *testing.T, openDB func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		table any
	}{
		{"repairs", &model.DatabaseBackupRepair{}},
		{"links", &model.TaskRepositoryLink{}},
		{"completions", &model.BackupCompletion{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openDB(t)
			seedConfidencePolicy(t, db, "missing-required-table")
			if err := db.Migrator().DropTable(tc.table); err != nil {
				t.Fatal(err)
			}
			resp, _ := callBackupConfidence(t, db)
			if resp.Code != http.StatusInternalServerError {
				t.Fatalf("missing %s table must fail closed: %s", tc.name, resp.Body.String())
			}
		})
	}
}

func TestBackupConfidenceDrillHistoryIsBounded(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, _, task := seedConfidencePolicy(t, db, "long-drill-history")
	now := time.Now().UTC().Truncate(time.Microsecond)
	addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	for i := range 100 {
		run := addRun(t, db, task.ID, "failed", "drill", now.Add(time.Duration(i)*time.Second), "failed")
		addDrillEvidence(t, db, policy, task, run, "failed", false, "restore")
	}
	queries := 0
	if err := db.Callback().Query().After("gorm:query").Register("confidence:test-count", func(*gorm.DB) { queries++ }); err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
		t.Fatalf("unexpected response: %s", resp.Body.String())
	}
	t.Logf("100 historical drills: %d queries, %d evidence entries", queries, len(result.Data.Items[0].Evidence))
	if !reasonCodes(result.Data.Items[0])["drill_failed"] || len(result.Data.Items[0].Evidence) > 12 || queries > 35 {
		t.Fatalf("unbounded history or lost failure: queries=%d evidence=%d response=%s", queries, len(result.Data.Items[0].Evidence), resp.Body.String())
	}
}

func TestBackupConfidenceManagedHistoryQueriesAreBatched(t *testing.T) {
	checkManagedHistoryBatching(t, openBackupConfidenceTestDB(t))
}

func TestBackupConfidenceManagedHistoryPostgres(t *testing.T) {
	checkManagedHistoryBatching(t, openBackupConfidencePostgresTestDB(t))
}

func checkManagedHistoryBatching(t *testing.T, db *gorm.DB) {
	t.Helper()
	checkNativeConfidenceIdentity(t, db)
	if err := db.Model(&model.BackupRepository{}).Where("id = ?", strings.Repeat("d", 32)).Update("repository_identity", "native-repository-a").Error; err != nil {
		t.Fatal(err)
	}
	var task model.Task
	if err := db.Preload("Node").Preload("Policy").Where("name = ?", "native-identity-task").First(&task).Error; err != nil {
		t.Fatal(err)
	}
	var runs []model.TaskRun
	now := time.Now().UTC().Truncate(time.Microsecond)
	for i := range 257 {
		when := now.Add(time.Duration(i+1) * time.Second)
		runs = append(runs, model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, ExecutorTypeSnapshot: "restic", BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task), TriggerType: "manual", Status: "success", CreatedAt: when, FinishedAt: &when})
	}
	if err := db.CreateInBatches(&runs, 100).Error; err != nil {
		t.Fatal(err)
	}
	facts := make([]model.BackupCompletion, 0, len(runs))
	for i := range runs {
		facts = append(facts, model.BackupCompletion{TaskID: &task.ID, TaskRunID: &runs[i].ID, NodeID: task.NodeID, ExecutorType: "restic", FactKind: model.BackupCompletionKindManagedCommitted, EvidenceStatus: model.BackupCompletionEvidenceVerified, CompletedAt: *runs[i].FinishedAt, EvidenceRef: fmt.Sprintf("%032x", i+1)})
	}
	if err := db.CreateInBatches(&facts, 100).Error; err != nil {
		t.Fatal(err)
	}
	queries := 0
	if err := db.Callback().Query().After("gorm:query").Register("confidence:batch-count", func(*gorm.DB) { queries++ }); err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	t.Logf("257 newer managed facts: %d queries", queries)
	if resp.Code != http.StatusOK || reasonCodes(result.Data.Items[0])["no_successful_backup"] || queries > 35 {
		t.Fatalf("managed history was not scanned in batches or missed the older valid point: queries=%d response=%s", queries, resp.Body.String())
	}
}

func TestBackupConfidenceMigratedEndpointSQLite(t *testing.T) {
	checkMigratedConfidenceEndpoint(t, "sqlite")
}

func TestBackupConfidenceMigratedEndpointPostgres(t *testing.T) {
	checkMigratedConfidenceEndpoint(t, "postgres")
}

func checkMigratedConfidenceEndpoint(t *testing.T, engine string) {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	db := openMigratedRetryTransactionDB(t, engine)
	checkManagedConfidencePoint(t, db)
	checkNativeConfidenceIdentity(t, db)
	if err := db.Model(&model.BackupRepository{}).Where("id = ?", strings.Repeat("d", 32)).Update("repository_identity", "native-repository-a").Error; err != nil {
		t.Fatal(err)
	}
	var owner, outsider model.User
	if err := db.Where("username = ?", "native-owner").First(&owner).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("username = ?", "native-outsider").First(&outsider).Error; err != nil {
		t.Fatal(err)
	}
	admin := model.User{Username: "migrated-confidence-admin", PasswordHash: "fixture", Role: "admin"}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	manager := newStepUpTestJWTManager(db)
	router := gin.New()
	router.Use(middleware.AuthMiddleware(manager, db))
	router.GET("/api/v1/overview/backup-confidence", middleware.RBAC("tasks:read"), NewBackupConfidenceHandler(db).Get)
	router.GET("/api/v1/settings/security-risk-summary", middleware.RequireRole("admin"), NewSettingsHandler(db, settings.NewService(db)).SecurityRiskSummary)
	for _, actor := range []struct {
		user  model.User
		items int
	}{{admin, 2}, {owner, 1}, {outsider, 0}} {
		token, err := manager.GenerateToken(actor.user)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/overview/backup-confidence", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		var result backupConfidenceTestResponse
		if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if resp.Code != http.StatusOK || len(result.Data.Items) != actor.items {
			t.Fatalf("%s scoped response: %d %s", actor.user.Username, resp.Code, resp.Body.String())
		}
		if actor.user.ID == owner.ID && reasonCodes(result.Data.Items[0])["no_successful_backup"] {
			t.Fatalf("owner did not receive verified current point: %s", resp.Body.String())
		}
	}
	if err := db.Model(&model.Policy{}).Where("name = ?", "managed-point").Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	var policy model.Policy
	if err := db.Where("name = ?", "native-identity").First(&policy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&policy).Update("rpo_minutes", 60).Error; err != nil {
		t.Fatal(err)
	}
	var fact model.BackupCompletion
	if err := db.Where("evidence_ref = ?", strings.Repeat("f", 32)).First(&fact).Error; err != nil {
		t.Fatal(err)
	}
	addRun(t, db, *fact.TaskID, "success", "manual", fact.CompletedAt.Add(-20*time.Minute), "passed")
	reportConfig := model.ReportConfig{Name: "historical-rpo", ScopeType: "all", Period: "weekly", Cron: "0 0 * * *", IntegrationIDs: "[]", Enabled: true}
	if err := db.Create(&reportConfig).Error; err != nil {
		t.Fatal(err)
	}
	checkReport := func() {
		t.Helper()
		report, err := reporting.Generate(db, reportConfig, fact.CompletedAt.Add(-time.Hour), fact.CompletedAt.Add(time.Hour))
		if err != nil || report.ActualRPOMinutes == nil || *report.ActualRPOMinutes != 20 || report.RPOCompliant == nil || !*report.RPOCompliant {
			t.Fatalf("historical RPO report: %+v (%v)", report, err)
		}
	}
	request := func(user model.User, path string) *httptest.ResponseRecorder {
		t.Helper()
		token, err := manager.GenerateToken(user)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		return resp
	}
	check := func(want bool) {
		t.Helper()
		for _, user := range []model.User{admin, owner} {
			resp := request(user, "/api/v1/overview/backup-confidence")
			var result backupConfidenceTestResponse
			if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil || resp.Code != http.StatusOK {
				t.Fatalf("%s confidence: %s (%v)", user.Username, resp.Body.String(), err)
			}
			found := false
			for _, item := range result.Data.Items {
				if item.PolicyID != policy.ID {
					continue
				}
				found = true
				codes := reasonCodes(item)
				if codes["no_successful_backup"] == want || codes["rpo_unknown"] == want || len(item.Targets) != 1 || (item.Targets[0].LastBackupAt != nil) != want {
					t.Fatalf("%s availability=%v: %s", user.Username, want, resp.Body.String())
				}
			}
			if !found {
				t.Fatalf("%s missing policy: %s", user.Username, resp.Body.String())
			}
		}
		resp := request(admin, "/api/v1/settings/security-risk-summary")
		var result struct {
			Data securityRiskSummaryResponse `json:"data"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil || resp.Code != http.StatusOK {
			t.Fatalf("settings: %s (%v)", resp.Body.String(), err)
		}
		found := false
		for _, item := range result.Data.Items {
			if item.Code == "backup_restore_posture" {
				found = true
				missing := strings.Contains(strings.Join(item.Examples, ","), "存在启用策略缺少成功备份证据")
				if missing == want {
					t.Fatalf("settings availability=%v: %s", want, resp.Body.String())
				}
			}
		}
		if !found {
			t.Fatalf("settings posture missing: %s", resp.Body.String())
		}
		var retained model.BackupCompletion
		if err := db.First(&retained, fact.ID).Error; err != nil || retained.EvidenceRef != fact.EvidenceRef || retained.EvidenceStatus != fact.EvidenceStatus || !retained.CompletedAt.Equal(fact.CompletedAt) {
			t.Fatalf("historical completion changed: %+v (%v)", retained, err)
		}
	}
	updateRepository := func(values map[string]any) {
		t.Helper()
		if err := db.Model(&model.BackupRepository{}).Where("id = ?", strings.Repeat("d", 32)).Updates(values).Error; err != nil {
			t.Fatal(err)
		}
	}
	check(true)
	checkReport()
	binding := model.RepositoryAccessBinding{ID: strings.Repeat("8", 32), RepositoryID: strings.Repeat("d", 32), BindingKind: "restic", EncryptedConfig: "fixture", ConfigFingerprint: strings.Repeat("a", 64), Status: "active"}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	service, err := repositorypkg.NewService(repositorypkg.Dependencies{DB: db, Foundation: backupasset.NewFoundationService(settings.NewService(db))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Disconnect(context.Background(), binding.RepositoryID, repositorypkg.RequestContext{}); err != nil {
		t.Fatalf("disconnect repository: %v", err)
	}
	check(false)
	checkReport()
	var disconnectedPoint model.RecoveryPoint
	if err := db.First(&disconnectedPoint, "id = ?", fact.EvidenceRef).Error; err != nil || disconnectedPoint.State != "committed" || disconnectedPoint.PhysicalAvailability != "online" {
		t.Fatalf("disconnect changed historical native point: %+v (%v)", disconnectedPoint, err)
	}
	// Model the persisted state after reconnecting the same identity. Reconnect
	// may increment the repository revision without changing the committed fact.
	if err := db.Model(&binding).Updates(map[string]any{"status": "active", "revoked_at": nil}).Error; err != nil {
		t.Fatal(err)
	}
	updateRepository(map[string]any{"status": "online", "capability_revision": gorm.Expr("capability_revision + 1")})
	check(true)
	updateRepository(map[string]any{"repository_identity": "native-repository-b"})
	check(false)
	updateRepository(map[string]any{"repository_identity": "native-repository-a"})
	check(true)
	if resp := request(outsider, "/api/v1/settings/security-risk-summary"); resp.Code != http.StatusForbidden {
		t.Fatalf("operator settings response: %d", resp.Code)
	}
	unauthenticated := httptest.NewRecorder()
	router.ServeHTTP(unauthenticated, httptest.NewRequest(http.MethodGet, "/api/v1/overview/backup-confidence", nil))
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("missing token returned %d", unauthenticated.Code)
	}
}

func TestBackupConfidenceCurrentEvidencePostgres(t *testing.T) {
	db := openBackupConfidencePostgresTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "pg-confidence", func(p *model.Policy) { p.RPOMinutes = 60 })
	other := model.Task{Name: "second", NodeID: node.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Enabled: true}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	addRun(t, db, task.ID, "success", "manual", now.Add(-time.Minute), "passed")
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["rpo_unknown"] || result.Data.Items[0].Targets[0].LastBackupAt != nil {
		t.Fatalf("missing task coverage not reported: %s", resp.Body.String())
	}
	addRun(t, db, other.ID, "success", "manual", now.Add(-2*time.Hour), "passed")
	resp, result = callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["rpo_exceeded"] {
		t.Fatalf("worst task RPO not reported: %s", resp.Body.String())
	}
	if err := db.Model(&task).Update("rsync_target", "/changed").Error; err != nil {
		t.Fatal(err)
	}
	resp, result = callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["no_successful_backup"] {
		t.Fatalf("changed target retained stale proof: %s", resp.Body.String())
	}
	checkManagedConfidencePoint(t, db)
	checkNativeConfidenceIdentity(t, db)
	checkHistoricalDrillConfidence(t, db)
}

func TestBackupConfidenceHistoricalDrillVisibility(t *testing.T) {
	checkHistoricalDrillConfidence(t, openBackupConfidenceTestDB(t))
}

func checkHistoricalDrillConfidence(t *testing.T, db *gorm.DB) {
	t.Helper()
	policy, node, task := seedConfidencePolicy(t, db, "historical-drill")
	if err := db.Create(&model.User{ID: 43, Username: "historical-drill-operator", PasswordHash: "fixture", Role: "operator"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: 43, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	source := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	failed := addRun(t, db, task.ID, "failed", "drill", now.Add(-time.Minute), "failed")
	failedEvidence := addDrillEvidence(t, db, policy, task, failed, "failed", false, "restore")
	if err := db.Model(&failedEvidence).Update("source_task_run_id", source.ID).Error; err != nil {
		t.Fatal(err)
	}
	passed := addRun(t, db, task.ID, "success", "drill", now, "passed")
	passedEvidence := addDrillEvidence(t, db, policy, task, passed, "success", true, "")
	if err := db.Model(&passedEvidence).Update("source_task_run_id", source.ID).Error; err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"admin", "operator"} {
		resp, result := callBackupConfidenceWithUser(t, db, role, 43)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s response: %s", role, resp.Body.String())
		}
		found := false
		for _, item := range result.Data.Items {
			if item.PolicyID != policy.ID {
				continue
			}
			if reasonCodes(item)["drill_failed"] || reasonCodes(item)["drill_not_confident"] {
				t.Fatalf("%s current drill misclassified: %s", role, resp.Body.String())
			}
			for _, evidence := range item.Evidence {
				if evidence.TaskRunID == failed.ID && evidence.Status == "failed" && strings.Contains(evidence.Message, "历史演练") {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("%s historical drill omitted: %s", role, resp.Body.String())
		}
	}
}

func TestBackupConfidenceNativeIdentity(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	if err := db.AutoMigrate(&model.TaskRepositoryLink{}, &model.RecoveryPoint{}, &model.BackupRepository{}); err != nil {
		t.Fatal(err)
	}
	checkNativeConfidenceIdentity(t, db)
}

func checkNativeConfidenceIdentity(t *testing.T, db *gorm.DB) {
	t.Helper()
	policy, node, task := seedConfidencePolicy(t, db, "native-identity")
	if err := db.Model(&task).Update("executor_type", "restic").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Node").Preload("Policy").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: node.ID, ExecutorTypeSnapshot: "restic", BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task), TriggerType: "manual", Status: "success", CreatedAt: now.Add(-time.Minute)}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	identity := "native-repository-a"
	repository := model.BackupRepository{ID: strings.Repeat("d", 32), ProviderKind: "restic", RepositoryIdentity: &identity, VersionMode: "native_snapshot", ImmutabilityLevel: "backend_versioned", Status: "online"}
	if err := db.Create(&repository).Error; err != nil {
		t.Fatal(err)
	}
	link := model.TaskRepositoryLink{ID: strings.Repeat("e", 32), TaskID: &task.ID, NodeIDSnapshot: node.ID, RepositoryID: repository.ID, PublicationMode: "native_snapshot", LinkedAt: now.Add(-time.Hour)}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	lineage, err := backupasset.EncodePublicationLineage(backupasset.PublicationLineageV1{Version: 1, TaskRepositoryLinkID: link.ID, TaskID: task.ID, TaskRunID: run.ID, Trigger: "manual", PublicationMode: link.PublicationMode, PointCodecVersion: 1, TagCodecVersion: 1, StartedAt: now.Add(-time.Minute), PreparedAt: now, PointDeadlineAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(identity))
	consistency, err := backupasset.EncodePublicationConsistency(backupasset.PublicationConsistencyV1{Version: 1, Provider: backupasset.ProviderRestic, RepositoryIdentityDigest: fmt.Sprintf("%x", digest), ProviderCommitDigest: strings.Repeat("f", 64)})
	if err != nil {
		t.Fatal(err)
	}
	point := model.RecoveryPoint{ID: strings.Repeat("f", 32), RepositoryID: repository.ID, ProducingTaskID: &task.ID, ProducingTaskRunID: &run.ID, ProducingNodeIDSnapshot: node.ID, LineageJSON: lineage, ConsistencyJSON: consistency, State: "committed", Semantics: "native_snapshot", ImmutabilityLevel: "backend_versioned", PhysicalAvailability: "online", HoldState: "none", CommittedAt: &now}
	if err := db.Create(&point).Error; err != nil {
		t.Fatal(err)
	}
	if err := backuphealth.RecordManagedCommitted(context.Background(), db, backuphealth.ManagedCommittedInput{TaskID: task.ID, TaskRunID: run.ID, NodeID: node.ID, ExecutorType: "restic", RecoveryPointID: point.ID, CommittedAt: now}); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		resp, result := callBackupConfidence(t, db)
		if resp.Code != http.StatusOK {
			t.Fatalf("response: %s", resp.Body.String())
		}
		for _, item := range result.Data.Items {
			if item.PolicyID == policy.ID {
				if got := !reasonCodes(item)["no_successful_backup"]; got != want {
					t.Fatalf("native applicability=%v want %v: %s", got, want, resp.Body.String())
				}
				return
			}
		}
		t.Fatalf("policy missing: %s", resp.Body.String())
	}
	check(true)
	owner := model.User{Username: "native-owner", PasswordHash: "fixture", Role: "operator"}
	outsider := model.User{Username: "native-outsider", PasswordHash: "fixture", Role: "operator"}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&outsider).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: owner.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	ownerResp, ownerResult := callBackupConfidenceWithUser(t, db, "operator", owner.ID)
	if ownerResp.Code != http.StatusOK || len(ownerResult.Data.Items) != 1 || ownerResult.Data.Items[0].PolicyID != policy.ID || reasonCodes(ownerResult.Data.Items[0])["no_successful_backup"] {
		t.Fatalf("owner cannot see managed backup: %s", ownerResp.Body.String())
	}
	otherResp, otherResult := callBackupConfidenceWithUser(t, db, "operator", outsider.ID)
	if otherResp.Code != http.StatusOK || len(otherResult.Data.Items) != 0 {
		t.Fatalf("unowned managed backup was disclosed: %s", otherResp.Body.String())
	}
	if err := db.Model(&repository).Update("repository_identity", "native-repository-b").Error; err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestBackupConfidenceManagedCommittedPoint(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	if err := db.AutoMigrate(&model.TaskRepositoryLink{}, &model.RecoveryPoint{}, &model.BackupRepository{}, &model.RepositoryAccessBinding{}); err != nil {
		t.Fatal(err)
	}
	checkManagedConfidencePoint(t, db)
}

func checkManagedConfidencePoint(t *testing.T, db *gorm.DB) {
	t.Helper()
	policy, node, task := seedConfidencePolicy(t, db, "managed-point")
	if err := db.Preload("Node").Preload("Policy").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: node.ID, ExecutorTypeSnapshot: "rsync", BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task), TriggerType: "manual", Status: "success", CreatedAt: now.Add(-time.Minute)}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	repositoryID := strings.Repeat("a", 32)
	rootDigest := strings.Repeat("c", 64)
	salt := bytes.Repeat([]byte{0x42}, provider.IdentitySaltBytes)
	identity, err := provider.DeriveScopedIdentity(salt, provider.ScopedIdentityDocument{Provider: backupasset.ProviderRsync, TaskID: task.ID, NodeID: node.ID, EndpointFacts: []string{"identity_class:xirang_managed_repository", "layout:" + provider.RsyncManagedTreeLayoutRevisionV1, "managed_root_identity:" + rootDigest, "repository:" + repositoryID}})
	if err != nil {
		t.Fatal(err)
	}
	repository := model.BackupRepository{ID: repositoryID, ProviderKind: "rsync", RepositoryIdentity: &identity, VersionMode: "full_copy_tree", ImmutabilityLevel: "xirang_managed", Status: "online"}
	if err := db.Create(&repository).Error; err != nil {
		t.Fatal(err)
	}
	link := model.TaskRepositoryLink{ID: strings.Repeat("b", 32), TaskID: &task.ID, NodeIDSnapshot: node.ID, RepositoryID: repository.ID, PublicationMode: "versioned_full_copy", LinkedAt: now.Add(-time.Hour)}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	bindingJSON, err := json.Marshal(map[string]any{"version": 2, "provider": "rsync", "identity_class": "xirang_managed_repository", "task_id": task.ID, "node_id": node.ID, "repository_id": repository.ID, "task_repository_link_id": link.ID, "layout_revision": provider.RsyncManagedTreeLayoutRevisionV1, "managed_root_locator": "/managed/root", "root_marker_digest": strings.Repeat("b", 64), "managed_root_identity_digest": rootDigest, "publication_mode": link.PublicationMode, "preflight_id": strings.Repeat("d", 32), "preflight_digest": strings.Repeat("e", 64), "seed_full_copy_required": false, "rollback_prepared": false, "identity_salt": fmt.Sprintf("%x", salt)})
	if err != nil {
		t.Fatal(err)
	}
	binding := model.RepositoryAccessBinding{ID: strings.Repeat("9", 32), RepositoryID: repository.ID, BindingKind: "managed_rsync_v2", EncryptedConfig: string(bindingJSON), ConfigFingerprint: strings.Repeat("f", 64), Status: "active"}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	lineage, err := backupasset.EncodePublicationLineage(backupasset.PublicationLineageV1{Version: 1, TaskRepositoryLinkID: link.ID, TaskID: task.ID, TaskRunID: run.ID, Trigger: "manual", PublicationMode: link.PublicationMode, PointCodecVersion: 1, StartedAt: now.Add(-time.Minute), PreparedAt: now, PointDeadlineAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	proof, err := backupasset.EncodePublicationConsistency(backupasset.PublicationConsistencyV1{Version: 1, Provider: backupasset.ProviderRsync, RepositoryIdentityDigest: rootDigest, ProviderCommitDigest: strings.Repeat("f", 64)})
	if err != nil {
		t.Fatal(err)
	}
	point := model.RecoveryPoint{ID: strings.Repeat("c", 32), RepositoryID: repository.ID, ProducingTaskID: &task.ID, ProducingTaskRunID: &run.ID, ProducingNodeIDSnapshot: node.ID, LineageJSON: lineage, ConsistencyJSON: proof, State: "committed", Semantics: "xirang_manifest", ImmutabilityLevel: "xirang_managed", PhysicalAvailability: "online", HoldState: "none", CommittedAt: &now}
	if err := db.Create(&point).Error; err != nil {
		t.Fatal(err)
	}
	if err := backuphealth.RecordManagedCommitted(context.Background(), db, backuphealth.ManagedCommittedInput{TaskID: task.ID, TaskRunID: run.ID, NodeID: node.ID, ExecutorType: "rsync", RecoveryPointID: point.ID, CommittedAt: now}); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		resp, result := callBackupConfidence(t, db)
		if resp.Code != http.StatusOK {
			t.Fatalf("response: %s", resp.Body.String())
		}
		for _, item := range result.Data.Items {
			if item.PolicyID == policy.ID {
				if got := !reasonCodes(item)["no_successful_backup"]; got != want {
					t.Fatalf("managed applicability=%v want %v: %s", got, want, resp.Body.String())
				}
				return
			}
		}
		t.Fatalf("policy missing: %s", resp.Body.String())
	}
	check(true)
	for _, status := range []string{"offline", "degraded", "connecting", "disconnected"} {
		if err := db.Model(&repository).Update("status", status).Error; err != nil {
			t.Fatal(err)
		}
		check(false)
	}
	if err := db.Model(&repository).Update("status", "online").Error; err != nil {
		t.Fatal(err)
	}
	check(true)
	addRun(t, db, task.ID, "failed", "manual", now.Add(time.Minute), "failed")
	check(true)
	if err := db.Model(&repository).Update("repository_identity", "different-repository").Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := db.Model(&repository).Update("repository_identity", identity).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&point).Update("physical_availability", "missing").Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := db.Model(&point).Updates(map[string]any{"state": "verifying", "physical_availability": "online"}).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := db.Model(&point).Update("state", "committed").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&link).Update("unlinked_at", now).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestBackupConfidenceDoesNotBorrowAnotherPolicyBackup(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, _ := seedConfidencePolicy(t, db, "unbacked")
	other := model.Policy{Name: "other", SourcePath: "/other", TargetPath: "/backup", CronSpec: "0 * * * *", Enabled: true}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	otherTask := model.Task{Name: "other-task", NodeID: node.ID, PolicyID: &other.ID, ExecutorType: "rsync", Enabled: true}
	if err := db.Create(&otherTask).Error; err != nil {
		t.Fatal(err)
	}
	addRun(t, db, otherTask.ID, "success", "manual", time.Now().UTC().Add(-time.Hour), "passed")
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 2 {
		t.Fatalf("unexpected response %d: %s", resp.Code, resp.Body.String())
	}
	for _, item := range result.Data.Items {
		if item.PolicyID == policy.ID {
			if len(item.Targets) != 1 || item.Targets[0].LastBackupAt != nil || !reasonCodes(item)["no_successful_backup"] {
				t.Fatalf("another policy's backup was attributed to unbacked policy: %+v", item)
			}
			return
		}
	}
	t.Fatal("unbacked policy missing")
}

func TestBackupConfidenceRequiresEveryTaskBackup(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "multiple", func(p *model.Policy) { p.RPOMinutes = 60 })
	other := model.Task{Name: "second", NodeID: node.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Enabled: true}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	addRun(t, db, task.ID, "success", "manual", time.Now().UTC().Add(-10*time.Minute), "passed")
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
		t.Fatalf("unexpected response %d: %s", resp.Code, resp.Body.String())
	}
	item := result.Data.Items[0]
	codes := reasonCodes(item)
	if !codes["no_successful_backup"] || !codes["rpo_unknown"] || len(item.Targets) != 1 || item.Targets[0].LastBackupAt != nil {
		t.Fatalf("one task masked missing coverage: %s", resp.Body.String())
	}
	addRun(t, db, other.ID, "success", "manual", time.Now().UTC().Add(-2*time.Hour), "passed")
	resp, result = callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["rpo_exceeded"] {
		t.Fatalf("oldest task must determine policy RPO: %s", resp.Body.String())
	}
}

func TestBackupConfidenceOperatorCannotSeeUnownedHistoricalDrillSource(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "historical-source")
	other := model.Node{Name: "other-source", Host: "other", Username: "root", AuthType: "password", BackupDir: "other"}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	source := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	drill := addRun(t, db, task.ID, "failed", "drill", now, "failed")
	evidence := addDrillEvidence(t, db, policy, task, drill, "failed", false, "restore")
	if err := db.Model(&evidence).Update("source_task_run_id", source.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&source).UpdateColumn("node_id_snapshot", other.ID).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidenceWithUser(t, db, "operator", 42)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["drill_missing"] {
		t.Fatalf("unowned historical source was disclosed: %s", resp.Body.String())
	}
	for _, item := range result.Data.Items[0].Evidence {
		if item.TaskRunID == drill.ID {
			t.Fatalf("unowned historical drill run was disclosed: %s", resp.Body.String())
		}
	}
}

func TestBackupConfidenceEligibleDrillNeedsVerifiedSource(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, _, task := seedConfidencePolicy(t, db, "drill-source")
	now := time.Now().UTC()
	addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	drill := addRun(t, db, task.ID, "success", "drill", now, "passed")
	addDrillEvidence(t, db, policy, task, drill, "success", true, "")
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["drill_not_confident"] {
		t.Fatalf("drill without source was accepted: %s", resp.Body.String())
	}
}

func TestBackupConfidenceRestoreFallbackChronologyAndSettings(t *testing.T) {
	checkRestoreFallbackChronologyAndSettings(t, openBackupConfidenceTestDB)
	t.Run("per-task", func(t *testing.T) { checkPerTaskConfidenceFallback(t, openBackupConfidenceTestDB(t)) })
	t.Run("legacy-freshness", func(t *testing.T) { checkLegacyConfidenceFreshness(t, openBackupConfidenceTestDB) })
}

func TestBackupConfidenceRestoreFallbackSettingsPostgres(t *testing.T) {
	checkRestoreFallbackChronologyAndSettings(t, openBackupConfidencePostgresTestDB)
	t.Run("per-task", func(t *testing.T) { checkPerTaskConfidenceFallback(t, openBackupConfidencePostgresTestDB(t)) })
	t.Run("legacy-freshness", func(t *testing.T) { checkLegacyConfidenceFreshness(t, openBackupConfidencePostgresTestDB) })
}

func checkLegacyConfidenceFreshness(t *testing.T, openDB func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, executor := range []string{"restic", "rsync", "rclone"} {
		t.Run(executor, func(t *testing.T) {
			db := openDB(t)
			if err := db.AutoMigrate(&model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}, &model.AuditLog{}); err != nil {
				t.Fatal(err)
			}
			svc := settings.NewService(db)
			if err := svc.Update("backup_assets.enabled", "false"); err != nil {
				t.Fatal(err)
			}
			_, _, task := seedConfidencePolicy(t, db, "legacy-"+executor, func(p *model.Policy) { p.RPOMinutes = 60 })
			if err := db.Model(&task).Updates(map[string]any{"executor_type": executor, "rsync_source": "/source", "rsync_target": "/target"}).Error; err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Truncate(time.Microsecond)
			success := addRun(t, db, task.ID, "success", "manual", now.Add(-10*time.Minute), "passed")
			failed := addRun(t, db, task.ID, "failed", "manual", now.Add(-time.Minute), "none")
			router := gin.New()
			router.Use(injectAdminRole())
			router.GET("/settings/security-risk-summary", NewSettingsHandler(db, svc).SecurityRiskSummary)
			check := func(wantSuccess, wantFailure bool) {
				t.Helper()
				resp, result := callBackupConfidence(t, db)
				if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
					t.Fatalf("confidence: %s", resp.Body.String())
				}
				item := result.Data.Items[0]
				codes := reasonCodes(item)
				if codes["recent_backup_failed"] != wantFailure || codes["no_successful_backup"] == wantSuccess || codes["rpo_unknown"] == wantSuccess || len(item.Targets) != 1 || (item.Targets[0].LastBackupAt != nil) != wantSuccess {
					t.Fatalf("confidence success=%v failure=%v: %s", wantSuccess, wantFailure, resp.Body.String())
				}
				if wantSuccess && !item.Targets[0].LastBackupAt.Equal(*success.FinishedAt) {
					t.Fatalf("wrong completion time: %s", resp.Body.String())
				}
				var backup, rpo, failure bool
				for _, evidence := range item.Evidence {
					backup = backup || (evidence.Type == "backup" && evidence.TaskRunID == success.ID)
					rpo = rpo || (evidence.Type == "rpo" && evidence.TaskRunID == success.ID && evidence.Status == "observed")
					failure = failure || (evidence.Type == "backup_attempt" && evidence.TaskRunID == failed.ID && evidence.Status == "failed")
				}
				if backup != wantSuccess || rpo != wantSuccess || (wantFailure && !failure) {
					t.Fatalf("confidence evidence: %s", resp.Body.String())
				}
				settingsResp := doSettingsAnomalySmoke(router, http.MethodGet, "/settings/security-risk-summary", "")
				var envelope struct {
					Data securityRiskSummaryResponse `json:"data"`
				}
				if err := json.Unmarshal(settingsResp.Body.Bytes(), &envelope); err != nil || settingsResp.Code != http.StatusOK {
					t.Fatalf("settings: %s (%v)", settingsResp.Body.String(), err)
				}
				for _, posture := range envelope.Data.Items {
					if posture.Code == "backup_restore_posture" {
						examples := strings.Join(posture.Examples, ",")
						if strings.Contains(examples, "存在启用策略缺少成功备份证据") == wantSuccess || strings.Contains(examples, "存在最近备份失败的策略") != wantFailure || (wantFailure && posture.Severity != "critical") {
							t.Fatalf("settings success=%v failure=%v: %s", wantSuccess, wantFailure, settingsResp.Body.String())
						}
						return
					}
				}
				t.Fatalf("settings posture missing: %s", settingsResp.Body.String())
			}
			check(executor == "restic", true)
			if err := db.Model(&task).Update("rsync_target", "/changed-target").Error; err != nil {
				t.Fatal(err)
			}
			check(false, false)
		})
	}
}

func checkPerTaskConfidenceFallback(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}, &model.AuditLog{}); err != nil {
		t.Fatal(err)
	}
	policy, nodeA, taskA := seedConfidencePolicy(t, db, "per-task-fallback")
	nodeB := model.Node{Name: "fallback-b", Host: "fallback-b", Username: "root", AuthType: "password", BackupDir: "fallback-b"}
	if err := db.Create(&nodeB).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: nodeB.ID}).Error; err != nil {
		t.Fatal(err)
	}
	taskB := model.Task{Name: "fallback-task-b", NodeID: nodeB.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Enabled: true}
	if err := db.Create(&taskB).Error; err != nil {
		t.Fatal(err)
	}
	ownerA := model.User{Username: "fallback-owner-a", PasswordHash: "fixture", Role: "operator"}
	ownerB := model.User{Username: "fallback-owner-b", PasswordHash: "fixture", Role: "operator"}
	for _, user := range []*model.User{&ownerA, &ownerB} {
		if err := db.Create(user).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, owner := range []model.NodeOwner{{UserID: ownerA.ID, NodeID: nodeA.ID}, {UserID: ownerB.ID, NodeID: nodeB.ID}} {
		if err := db.Create(&owner).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	addRun(t, db, taskB.ID, "success", "manual", now.Add(-4*time.Hour), "passed")
	failedB := addRun(t, db, taskB.ID, "failed", "restore", now.Add(-3*time.Hour), "none")
	failedA := addRun(t, db, taskA.ID, "failed", "restore", now.Add(-2*time.Hour), "none")
	addRun(t, db, taskA.ID, "success", "manual", now.Add(-time.Hour), "passed")
	check := func(role string, userID uint, want []uint) {
		t.Helper()
		resp, result := callBackupConfidenceWithUser(t, db, role, userID)
		if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
			t.Fatalf("%s response: %s", role, resp.Body.String())
		}
		item := result.Data.Items[0]
		current := make(map[uint]bool)
		for _, evidence := range item.Evidence {
			if evidence.Type == "task_attempt" && strings.Contains(evidence.Message, "最近任务执行") {
				current[evidence.TaskRunID] = true
			}
		}
		if reasonCodes(item)["recent_run_failed"] != (len(want) > 0) || len(current) != len(want) {
			t.Fatalf("%s current failures=%v want=%v: %s", role, current, want, resp.Body.String())
		}
		for _, id := range want {
			if !current[id] {
				t.Fatalf("%s missing failure %d: %s", role, id, resp.Body.String())
			}
		}
	}
	check("admin", 0, []uint{failedB.ID})
	_, historical := callBackupConfidenceWithUser(t, db, "admin", 0)
	foundHistorical := false
	for _, evidence := range historical.Data.Items[0].Evidence {
		if evidence.TaskRunID == failedA.ID && strings.Contains(evidence.Message, "历史") {
			foundHistorical = true
		}
	}
	if !foundHistorical {
		t.Fatalf("task A historical failure missing: %+v", historical.Data.Items[0].Evidence)
	}
	check("operator", ownerA.ID, nil)
	check("operator", ownerB.ID, []uint{failedB.ID})
	router := gin.New()
	router.Use(injectAdminRole())
	router.GET("/settings/security-risk-summary", NewSettingsHandler(db, settings.NewService(db)).SecurityRiskSummary)
	settingsResp := doSettingsAnomalySmoke(router, http.MethodGet, "/settings/security-risk-summary", "")
	var envelope struct {
		Data securityRiskSummaryResponse `json:"data"`
	}
	if err := json.Unmarshal(settingsResp.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	foundCritical := false
	for _, item := range envelope.Data.Items {
		if item.Code == "backup_restore_posture" && item.Severity == "critical" {
			foundCritical = true
		}
	}
	if settingsResp.Code != http.StatusOK || !foundCritical {
		t.Fatalf("settings omitted task B failure: %s", settingsResp.Body.String())
	}
	addRun(t, db, taskA.ID, "success", "restore", now, "none")
	check("admin", 0, []uint{failedB.ID})
	newFailedA := addRun(t, db, taskA.ID, "failed", "restore", now.Add(time.Minute), "none")
	check("admin", 0, []uint{newFailedA.ID, failedB.ID})
	addRun(t, db, taskB.ID, "success", "restore", now.Add(2*time.Minute), "none")
	check("admin", 0, []uint{newFailedA.ID})
	addRun(t, db, taskA.ID, "success", "manual", now.Add(3*time.Minute), "passed")
	check("admin", 0, nil)

	// Restore reservations normally carry their proven backup source rather
	// than their own configuration fingerprint.
	oldSource := addRun(t, db, taskA.ID, "success", "manual", now.Add(4*time.Minute), "passed")
	if err := db.Model(&oldSource).Update("backup_config_fingerprint", "obsolete").Error; err != nil {
		t.Fatal(err)
	}
	currentA := addRun(t, db, taskA.ID, "failed", "restore", now.Add(4*time.Minute+30*time.Second), "none")
	obsolete := addRun(t, db, taskA.ID, "failed", "restore", now.Add(5*time.Minute), "none")
	if err := db.Model(&obsolete).Updates(map[string]any{"backup_config_fingerprint": "", "backup_source_run_id": oldSource.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check("admin", 0, []uint{currentA.ID})
	unknown := addRun(t, db, taskA.ID, "failed", "restore", now.Add(6*time.Minute), "none")
	if err := db.Model(&unknown).Updates(map[string]any{"backup_config_fingerprint": "", "backup_source_run_id": failedB.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check("admin", 0, []uint{unknown.ID})
	oldFingerprint := addRun(t, db, taskA.ID, "failed", "restore", now.Add(6*time.Minute+30*time.Second), "none")
	if err := db.Model(&oldFingerprint).Update("backup_config_fingerprint", "obsolete").Error; err != nil {
		t.Fatal(err)
	}
	check("admin", 0, []uint{unknown.ID})
	addRun(t, db, taskA.ID, "success", "restore", now.Add(7*time.Minute), "none")
	check("admin", 0, nil)

	// A repair can make B's own old failure historical even while another
	// task has a newer current failure; a new B failure remains current.
	if err := db.Model(&taskB).Updates(map[string]any{"source": "policy", "rsync_target": "/repaired-b", "status": "failed"}).Error; err != nil {
		t.Fatal(err)
	}
	oldB := addRun(t, db, taskB.ID, "failed", "restore", now.Add(8*time.Minute), "none")
	ready := now.Add(9 * time.Minute)
	repair := model.DatabaseBackupRepair{TaskID: taskB.ID, NodeID: nodeB.ID, PolicyID: policy.ID, NewTarget: "/repaired-b", State: "ready", CreatedAt: now, UpdatedAt: ready}
	if err := db.Create(&repair).Error; err != nil {
		t.Fatal(err)
	}
	newA := addRun(t, db, taskA.ID, "failed", "restore", now.Add(10*time.Minute), "none")
	active := model.TaskRun{TaskID: taskB.ID, NodeIDSnapshot: nodeB.ID, TriggerType: "drill", Status: "running", CreatedAt: now.Add(9 * time.Minute)}
	if err := db.Create(&active).Error; err != nil {
		t.Fatal(err)
	}
	check("admin", 0, []uint{newA.ID, oldB.ID})
	if err := db.Model(&active).Update("status", "canceled").Error; err != nil {
		t.Fatal(err)
	}
	check("admin", 0, []uint{newA.ID})
	_, repaired := callBackupConfidenceWithUser(t, db, "admin", 0)
	foundRepair := false
	for _, evidence := range repaired.Data.Items[0].Evidence {
		if evidence.TaskRunID == oldB.ID && strings.Contains(evidence.Message, "修复前") {
			foundRepair = true
		}
	}
	if !foundRepair {
		t.Fatalf("task B repair history missing: %+v", repaired.Data.Items[0].Evidence)
	}
	newB := addRun(t, db, taskB.ID, "failed", "restore", now.Add(11*time.Minute), "none")
	check("admin", 0, []uint{newA.ID, newB.ID})
	addRun(t, db, taskB.ID, "success", "restore", now.Add(12*time.Minute), "none")

	// A moved task's old-node failure must not become current or leak to an
	// operator who owns the new node but not its former node.
	nodeC := model.Node{Name: "fallback-c", Host: "fallback-c", Username: "root", AuthType: "password", BackupDir: "fallback-c"}
	if err := db.Create(&nodeC).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: nodeC.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: ownerB.ID, NodeID: nodeC.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&taskA).Update("node_id", nodeC.ID).Error; err != nil {
		t.Fatal(err)
	}
	check("admin", 0, nil)
	check("operator", ownerB.ID, nil)
	resp, moved := callBackupConfidenceWithUser(t, db, "operator", ownerB.ID)
	for _, evidence := range moved.Data.Items[0].Evidence {
		if evidence.TaskRunID == newA.ID {
			t.Fatalf("unowned old-node failure leaked: %s", resp.Body.String())
		}
	}
}

func checkRestoreFallbackChronologyAndSettings(t *testing.T, openDB func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, tc := range []struct {
		name       string
		mode       string
		wantFailed bool
	}{
		{"older-restore-higher-id", "older", false},
		{"newer-restore-lower-id", "newer", true},
		{"later-finish-earlier-reservation", "delayed", true},
		{"tied-finish", "tie", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openDB(t)
			if err := db.AutoMigrate(&model.SystemSetting{}, &model.SSHKey{}, &model.CredentialAuditEvent{}, &model.AuditLog{}); err != nil {
				t.Fatal(err)
			}
			policy, _, task := seedConfidencePolicy(t, db, "restore-chronology")
			now := time.Now().UTC().Truncate(time.Microsecond)
			var backup, restore model.TaskRun
			switch tc.mode {
			case "older":
				backup = addRun(t, db, task.ID, "success", "manual", now, "passed")
				restore = addRun(t, db, task.ID, "failed", "restore", now.Add(-time.Hour), "none")
			case "newer", "delayed":
				restore = addRun(t, db, task.ID, "failed", "restore", now, "none")
				if tc.mode == "delayed" {
					if err := db.Model(&restore).UpdateColumn("created_at", now.Add(-2*time.Hour)).Error; err != nil {
						t.Fatal(err)
					}
				}
				backup = addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
			case "tie":
				restore = addRun(t, db, task.ID, "failed", "restore", now, "none")
				backup = addRun(t, db, task.ID, "success", "manual", now, "passed")
			}
			drill := addRun(t, db, task.ID, "success", "drill", now.Add(time.Minute), "passed")
			evidence := addDrillEvidence(t, db, policy, task, drill, "success", true, "")
			if err := db.Model(&evidence).Update("source_task_run_id", backup.ID).Error; err != nil {
				t.Fatal(err)
			}
			resp, result := callBackupConfidence(t, db)
			if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || reasonCodes(result.Data.Items[0])["recent_run_failed"] != tc.wantFailed {
				t.Fatalf("restore chronology misclassified: %s", resp.Body.String())
			}
			if !tc.wantFailed {
				found := false
				for _, entry := range result.Data.Items[0].Evidence {
					found = found || (entry.TaskRunID == restore.ID && strings.Contains(entry.Message, "历史任务执行"))
				}
				if !found {
					t.Fatalf("older restore failure missing from history: %s", resp.Body.String())
				}
			}
			router := gin.New()
			router.Use(injectAdminRole())
			router.GET("/settings/security-risk-summary", NewSettingsHandler(db, settings.NewService(db)).SecurityRiskSummary)
			settingsResp := doSettingsAnomalySmoke(router, http.MethodGet, "/settings/security-risk-summary", "")
			var envelope struct {
				Data securityRiskSummaryResponse `json:"data"`
			}
			if err := json.Unmarshal(settingsResp.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			for _, item := range envelope.Data.Items {
				if item.Code == "backup_restore_posture" {
					want := "info"
					if tc.wantFailed {
						want = "critical"
					}
					if settingsResp.Code != http.StatusOK || item.Severity != want {
						t.Fatalf("settings severity=%q want=%q body=%s", item.Severity, want, settingsResp.Body.String())
					}
					return
				}
			}
			t.Fatalf("settings backup posture missing: %s", settingsResp.Body.String())
		})
	}
}

func TestBackupConfidenceOtherTaskBackupCannotHideRestoreFailure(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "restore-task-isolation")
	other := model.Task{Name: "other-backup", NodeID: node.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Enabled: true}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	addRun(t, db, task.ID, "success", "manual", now.Add(-2*time.Hour), "passed")
	addRun(t, db, task.ID, "failed", "restore", now.Add(-time.Hour), "none")
	addRun(t, db, other.ID, "success", "manual", now, "passed")
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["recent_run_failed"] {
		t.Fatalf("another task hid restore failure: %s", resp.Body.String())
	}
}

func TestBackupConfidenceFallbackSupersededTaskAndTimes(t *testing.T) {
	early := time.Now().UTC().Add(-time.Hour)
	late := early.Add(time.Minute)
	for _, tc := range []struct {
		name    string
		failure *model.TaskRun
		primary *model.TaskRun
		other   []model.TaskRun
		want    bool
	}{
		{"later-backup-lower-id", &model.TaskRun{ID: 20, TaskID: 1, FinishedAt: &early}, &model.TaskRun{ID: 1, TaskID: 1, FinishedAt: &late}, nil, true},
		{"later-failure-lower-id", &model.TaskRun{ID: 1, TaskID: 1, FinishedAt: &late}, &model.TaskRun{ID: 20, TaskID: 1, FinishedAt: &early}, nil, false},
		{"equal-times", &model.TaskRun{ID: 1, TaskID: 1, FinishedAt: &late}, &model.TaskRun{ID: 20, TaskID: 1, FinishedAt: &late}, nil, false},
		{"different-task", &model.TaskRun{ID: 1, TaskID: 1, FinishedAt: &early}, &model.TaskRun{ID: 20, TaskID: 2, FinishedAt: &late}, nil, false},
		{"same-task-secondary", &model.TaskRun{ID: 1, TaskID: 1, FinishedAt: &early}, &model.TaskRun{ID: 20, TaskID: 2, FinishedAt: &late}, []model.TaskRun{{ID: 3, TaskID: 1, FinishedAt: &late}}, true},
		{"unknown-failure-time", &model.TaskRun{ID: 1, TaskID: 1}, &model.TaskRun{ID: 2, TaskID: 1, FinishedAt: &late}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backup := tc.primary
			if backup == nil || backup.TaskID != tc.failure.TaskID {
				for i := range tc.other {
					if tc.other[i].TaskID == tc.failure.TaskID {
						backup = &tc.other[i]
					}
				}
			}
			if got := confidenceFallbackSuperseded(tc.failure, backup); got != tc.want {
				t.Fatalf("superseded=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestBackupConfidenceMigrationFollowsCurrentEvidence(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, _, task := seedConfidencePolicy(t, db, "migration-preview")
	now := time.Now().UTC().Truncate(time.Microsecond)
	backup := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	migration := addRun(t, db, task.ID, "failed", "migration", now.Add(-time.Minute), "none")
	drill := addRun(t, db, task.ID, "success", "drill", now, "passed")
	evidence := addDrillEvidence(t, db, policy, task, drill, "success", true, "")
	if err := db.Model(&evidence).Update("source_task_run_id", backup.ID).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || len(result.Data.Items[0].Evidence) < 4 {
		t.Fatalf("response: %s", resp.Body.String())
	}
	entries := result.Data.Items[0].Evidence
	if entries[0].Type != "backup_attempt" || entries[1].Type != "backup" || entries[2].Type != "drill" || entries[3].Type != "task_attempt" || entries[3].TaskRunID != migration.ID {
		t.Fatalf("history displaced current evidence: %s", resp.Body.String())
	}
}

func TestBackupConfidenceMixedHistoryFollowsCurrentEvidence(t *testing.T) {
	now := time.Now().UTC()
	run := model.TaskRun{ID: 1, TaskID: 1, Status: "success", CreatedAt: now, VerifyStatus: "passed"}
	taskID, runID := uint(1), uint(1)
	ctx := confidencePolicyContext{
		Policy: model.Policy{ID: 1, RPOMinutes: 60}, Tasks: []model.Task{{ID: 1}}, LatestBackupRun: &run,
		LatestCompletion:     &model.BackupCompletion{TaskID: &taskID, TaskRunID: &runID, CompletedAt: now, FactKind: model.BackupCompletionKindLegacyTransferCompleted},
		LatestDrill:          &model.RestoreDrillEvidence{TaskID: 1, TaskRunID: 2, Status: "success", ConfidenceEligible: true, CreatedAt: now},
		HistoricalAttempts:   []model.TaskRun{{ID: 3, TaskID: 1, Status: "failed", CreatedAt: now}},
		HistoricalMigrations: []model.TaskRun{{ID: 4, TaskID: 1, Status: "failed", CreatedAt: now}},
		OldNodeRuns:          []model.TaskRun{{ID: 5, TaskID: 1, Status: "failed", CreatedAt: now}},
		HistoricalDrills:     []model.RestoreDrillEvidence{{TaskID: 1, TaskRunID: 6, Status: "failed", CreatedAt: now}},
	}
	item := buildBackupConfidenceItem(now, ctx)
	if len(item.Evidence) != 8 {
		t.Fatalf("unexpected evidence: %+v", item.Evidence)
	}
	for i, want := range []string{"backup_attempt", "backup", "rpo", "drill", "task_attempt", "task_attempt", "task_attempt", "task_attempt"} {
		if item.Evidence[i].Type != want {
			t.Fatalf("evidence order: %+v", item.Evidence)
		}
	}
	for i, want := range []uint{3, 4, 5, 6} {
		if item.Evidence[i+4].TaskRunID != want {
			t.Fatalf("history identities: %+v", item.Evidence)
		}
	}
}

func TestBackupConfidenceMigrationAttemptIsHistorical(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	_, _, task := seedConfidencePolicy(t, db, "historical-migration")
	now := time.Now().UTC()
	backup := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	migration := addRun(t, db, task.ID, "failed", "migration", now, "none")
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
		t.Fatalf("response: %s", resp.Body.String())
	}
	item := result.Data.Items[0]
	if reasonCodes(item)["recent_backup_failed"] || reasonCodes(item)["recent_run_failed"] || reasonCodes(item)["no_successful_backup"] {
		t.Fatalf("migration affected current backup scoring: %s", resp.Body.String())
	}
	foundBackup, foundMigration := false, false
	for _, evidence := range item.Evidence {
		foundBackup = foundBackup || (evidence.Type == "backup_attempt" && evidence.TaskRunID == backup.ID)
		foundMigration = foundMigration || (evidence.Type == "task_attempt" && evidence.TaskRunID == migration.ID)
	}
	if !foundBackup || !foundMigration {
		t.Fatalf("current backup or historical migration missing: %s", resp.Body.String())
	}
}

func TestBackupConfidenceApplicableDrillFailureRemainsCurrent(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, _, task := seedConfidencePolicy(t, db, "current-drill-failure")
	now := time.Now().UTC()
	source := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	drill := addRun(t, db, task.ID, "failed", "drill", now, "failed")
	evidence := addDrillEvidence(t, db, policy, task, drill, "failed", false, "restore")
	if err := db.Model(&evidence).Update("source_task_run_id", source.ID).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["drill_failed"] || reasonCodes(result.Data.Items[0])["drill_missing"] {
		t.Fatalf("applicable failure was hidden: %s", resp.Body.String())
	}
}

func TestBackupConfidenceUnprovenDrillSourceRemainsCurrent(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, _, task := seedConfidencePolicy(t, db, "unproven-drill")
	now := time.Now().UTC()
	if err := db.Model(&task).Update("rsync_target", "/old").Error; err != nil {
		t.Fatal(err)
	}
	source := addRun(t, db, task.ID, "failed", "manual", now.Add(-time.Hour), "none")
	if err := db.Model(&task).Update("rsync_target", "/current").Error; err != nil {
		t.Fatal(err)
	}
	addRun(t, db, task.ID, "success", "manual", now.Add(-time.Minute), "passed")
	drill := addRun(t, db, task.ID, "failed", "drill", now, "failed")
	evidence := addDrillEvidence(t, db, policy, task, drill, "failed", false, "restore")
	if err := db.Model(&evidence).Update("source_task_run_id", source.ID).Error; err != nil {
		t.Fatal(err)
	}
	alert := model.Alert{NodeID: task.NodeID, TaskID: &task.ID, TaskRunID: &drill.ID, PolicyName: policy.Name, Status: "open", Severity: "critical", ErrorCode: "XR-DRILL-drill_restore_failed-1", Message: "unknown source", TriggeredAt: now}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["drill_failed"] || !reasonCodes(result.Data.Items[0])["drill_alert"] {
		t.Fatalf("unproven source was incorrectly treated as historical: %s", resp.Body.String())
	}
}

func TestBackupConfidenceObsoleteFailedDrillIsHistorical(t *testing.T) {
	checkObsoleteFailedDrill(t, openBackupConfidenceTestDB(t))
}

func TestBackupConfidenceObsoleteDrillAlertPostgres(t *testing.T) {
	checkObsoleteFailedDrill(t, openBackupConfidencePostgresTestDB(t))
}

func checkObsoleteFailedDrill(t *testing.T, db *gorm.DB) {
	t.Helper()
	policy, _, task := seedConfidencePolicy(t, db, "obsolete-drill")
	now := time.Now().UTC()
	oldSource := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	if err := db.Model(&task).Update("rsync_target", "/changed").Error; err != nil {
		t.Fatal(err)
	}
	addRun(t, db, task.ID, "success", "manual", now.Add(-time.Minute), "passed")
	drill := addRun(t, db, task.ID, "failed", "drill", now, "failed")
	evidence := addDrillEvidence(t, db, policy, task, drill, "failed", false, "restore")
	if err := db.Model(&evidence).Update("source_task_run_id", oldSource.ID).Error; err != nil {
		t.Fatal(err)
	}
	alert := model.Alert{NodeID: task.NodeID, TaskID: &task.ID, TaskRunID: &drill.ID, PolicyName: policy.Name, Status: "open", Severity: "critical", ErrorCode: "XR-DRILL-drill_restore_failed-1", Message: "historical drill", TriggeredAt: now}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatal(err)
	}
	owner := model.User{Username: "obsolete-drill-owner", PasswordHash: "fixture", Role: "operator"}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: owner.ID, NodeID: task.NodeID}).Error; err != nil {
		t.Fatal(err)
	}
	for _, actor := range []struct {
		role string
		id   uint
	}{{"admin", 0}, {"operator", owner.ID}} {
		resp, result := callBackupConfidenceWithUser(t, db, actor.role, actor.id)
		if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
			t.Fatalf("response: %s", resp.Body.String())
		}
		item := result.Data.Items[0]
		if reasonCodes(item)["drill_failed"] || reasonCodes(item)["drill_alert"] || reasonCodes(item)["recent_run_failed"] || !reasonCodes(item)["drill_missing"] {
			t.Fatalf("obsolete drill affected %s scoring: %s", actor.role, resp.Body.String())
		}
		foundDrill, foundAlert := false, false
		for _, entry := range item.Evidence {
			foundDrill = foundDrill || (entry.Type == "task_attempt" && entry.TaskRunID == drill.ID && strings.Contains(entry.Message, "历史演练"))
			foundAlert = foundAlert || (entry.AlertID == alert.ID && strings.Contains(entry.Message, "历史演练告警"))
		}
		if !foundDrill || !foundAlert {
			t.Fatalf("%s obsolete failed drill or alert not preserved: %s", actor.role, resp.Body.String())
		}
	}
}

func TestBackupConfidenceFindsCurrentDrillPastObsoleteHistory(t *testing.T) {
	checkCurrentDrillPastObsoleteHistory(t, openBackupConfidenceTestDB(t))
}

func TestBackupConfidenceObsoleteDrillPagesPostgres(t *testing.T) {
	checkCurrentDrillPastObsoleteHistory(t, openBackupConfidencePostgresTestDB(t))
}

func checkCurrentDrillPastObsoleteHistory(t *testing.T, db *gorm.DB) {
	t.Helper()
	checkNativeConfidenceIdentity(t, db)
	if err := db.Model(&model.BackupRepository{}).Where("id = ?", strings.Repeat("d", 32)).Update("repository_identity", "native-repository-a").Error; err != nil {
		t.Fatal(err)
	}
	var task model.Task
	if err := db.Preload("Policy").Where("name = ?", "native-identity-task").First(&task).Error; err != nil {
		t.Fatal(err)
	}
	var source model.TaskRun
	if err := db.Where("task_id = ? AND trigger_type = ?", task.ID, "manual").First(&source).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	current := addRun(t, db, task.ID, "success", "drill", now.Add(time.Minute), "passed")
	currentEvidence := addDrillEvidence(t, db, *task.Policy, task, current, "success", true, "")
	if err := db.Model(&currentEvidence).Update("source_task_run_id", source.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Update("rsync_target", "/obsolete").Error; err != nil {
		t.Fatal(err)
	}
	obsoleteSource := addRun(t, db, task.ID, "failed", "manual", now.Add(2*time.Minute), "none")
	if err := db.Model(&obsoleteSource).UpdateColumn("status", "success").Error; err != nil {
		t.Fatal(err)
	}
	for i := range 130 {
		run := addRun(t, db, task.ID, "failed", "drill", now.Add(time.Duration(i+3)*time.Minute), "failed")
		evidence := addDrillEvidence(t, db, *task.Policy, task, run, "failed", false, "restore")
		if err := db.Model(&evidence).Update("source_task_run_id", obsoleteSource.ID).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&task).Update("rsync_target", "").Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || reasonCodes(result.Data.Items[0])["drill_failed"] || reasonCodes(result.Data.Items[0])["drill_missing"] || reasonCodes(result.Data.Items[0])["recent_backup_failed"] {
		t.Fatalf("obsolete history affected current confidence: %s", resp.Body.String())
	}
	foundCurrent, foundHistoricalAttempt := false, false
	for _, evidence := range result.Data.Items[0].Evidence {
		foundCurrent = foundCurrent || (evidence.Type == "drill" && evidence.TaskRunID == current.ID)
		foundHistoricalAttempt = foundHistoricalAttempt || (evidence.TaskRunID == obsoleteSource.ID && strings.Contains(evidence.Message, "历史配置"))
	}
	if !foundCurrent || !foundHistoricalAttempt {
		t.Fatalf("applicable drill or historical attempt missing: %s", resp.Body.String())
	}
}

func TestBackupConfidenceOtherTaskDrillCannotMaskMissingDrill(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "drill-missing-task")
	other := model.Task{Name: "second", NodeID: node.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Enabled: true}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	source := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	drill := addRun(t, db, task.ID, "success", "drill", now, "passed")
	evidence := addDrillEvidence(t, db, policy, task, drill, "success", true, "")
	if err := db.Model(&evidence).Update("source_task_run_id", source.ID).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["drill_missing"] {
		t.Fatalf("another task masked missing drill: %s", resp.Body.String())
	}
	for _, evidence := range result.Data.Items[0].Evidence {
		if evidence.Type == "drill" {
			if evidence.Status != "missing" {
				t.Fatalf("first drill evidence did not report missing coverage: %s", resp.Body.String())
			}
			return
		}
	}
	t.Fatalf("drill evidence missing: %s", resp.Body.String())
}

func TestBackupConfidenceOtherTaskDrillCannotMaskFailure(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "drill-isolation")
	other := model.Task{Name: "second", NodeID: node.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Enabled: true}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	failed := addRun(t, db, task.ID, "failed", "drill", now.Add(-time.Minute), "failed")
	addDrillEvidence(t, db, policy, task, failed, "failed", false, "verify")
	succeeded := addRun(t, db, other.ID, "success", "drill", now, "passed")
	addDrillEvidence(t, db, policy, other, succeeded, "success", true, "")
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["drill_failed"] {
		t.Fatalf("another task masked drill failure: %s", resp.Body.String())
	}
}

func TestBackupConfidenceIncompleteCoverageDoesNotEraseNodeEvidence(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, _, task := seedConfidencePolicy(t, db, "partial-coverage")
	if err := db.Model(&task).Update("executor_type", "restic").Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	completed := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	failed := addRun(t, db, task.ID, "failed", "manual", now.Add(-time.Minute), "failed")
	other := model.Node{Name: "uncovered", Host: "uncovered", Username: "root", AuthType: "key", BackupDir: "uncovered"}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: other.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Task{Name: "new-task", NodeID: other.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
		t.Fatalf("unexpected response %d: %s", resp.Code, resp.Body.String())
	}
	item := result.Data.Items[0]
	if !reasonCodes(item)["no_successful_backup"] || !reasonCodes(item)["recent_backup_failed"] || len(item.Evidence) < 2 || item.Evidence[0].TaskRunID != failed.ID || item.Evidence[1].Type != "backup" || item.Evidence[1].Status != "missing" {
		t.Fatalf("expected a task failure and incomplete policy coverage: %+v", item)
	}
	for _, target := range item.Targets {
		if target.NodeID == task.NodeID && target.LastBackupAt != nil && target.LastBackupAt.Equal(*completed.FinishedAt) {
			return
		}
	}
	t.Fatalf("missing prior verified backup on covered node: %+v", item.Targets)
}

func TestBackupConfidenceOtherTaskSuccessCannotMaskFailure(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "failure-isolation")
	other := model.Task{Name: "second", NodeID: node.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Enabled: true}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	failed := addRun(t, db, task.ID, "failed", "manual", now.Add(-time.Minute), "failed")
	latest := addRun(t, db, other.ID, "success", "manual", now, "passed")
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["recent_backup_failed"] || !reasonCodes(result.Data.Items[0])["verify_failed"] {
		t.Fatalf("another task masked current failure: %s", resp.Body.String())
	}
	evidence := result.Data.Items[0].Evidence
	if len(evidence) < 2 || evidence[0].Type != "backup_attempt" || evidence[0].TaskRunID != latest.ID || evidence[1].Type != "backup_attempt" || evidence[1].TaskRunID != failed.ID {
		t.Fatalf("expected latest policy attempt before other task failure: %+v", evidence)
	}
}

func TestBackupConfidenceOldNodeFailureIsNotCurrent(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, _, task := seedConfidencePolicy(t, db, "moved-task")
	now := time.Now().UTC()
	oldRun := addRun(t, db, task.ID, "failed", "manual", now.Add(-time.Minute), "failed")
	newNode := model.Node{Name: "new-node", Host: "new-host", Username: "root", AuthType: "password", BackupDir: "new"}
	if err := db.Create(&newNode).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: newNode.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Update("node_id", newNode.ID).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || reasonCodes(result.Data.Items[0])["recent_backup_failed"] || reasonCodes(result.Data.Items[0])["recent_run_failed"] || !reasonCodes(result.Data.Items[0])["no_successful_backup"] {
		t.Fatalf("old-node failure treated as current: %s", resp.Body.String())
	}
	found := false
	for _, evidence := range result.Data.Items[0].Evidence {
		if evidence.TaskRunID == oldRun.ID && strings.Contains(evidence.Message, "历史节点") {
			found = true
		}
	}
	if !found {
		t.Fatalf("admin lost historical node evidence: %s", resp.Body.String())
	}
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: newNode.ID}).Error; err != nil {
		t.Fatal(err)
	}
	resp, result = callBackupConfidenceWithUser(t, db, "operator", 42)
	for _, evidence := range result.Data.Items[0].Evidence {
		if evidence.TaskRunID == oldRun.ID {
			t.Fatalf("operator saw unowned historical node evidence: %s", resp.Body.String())
		}
	}
}

func TestBackupConfidenceChangedTargetNeedsNewBackup(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	_, _, task := seedConfidencePolicy(t, db, "changed-target", func(p *model.Policy) { p.RPOMinutes = 60 })
	addRun(t, db, task.ID, "success", "manual", time.Now().UTC().Add(-time.Minute), "passed")
	if err := db.Model(&task).Update("rsync_target", "/different-target").Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["no_successful_backup"] || result.Data.Items[0].Targets[0].LastBackupAt != nil {
		t.Fatalf("old target completion attributed to changed target: %s", resp.Body.String())
	}
}

func TestBackupConfidenceTargetABAAndCredentialRotation(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	if err := db.AutoMigrate(&model.AppCredential{}); err != nil {
		t.Fatal(err)
	}
	checkTargetABAAndCredentialRotation(t, db)
}

func TestBackupConfidenceABACredentialPostgres(t *testing.T) {
	checkTargetABAAndCredentialRotation(t, openBackupConfidencePostgresTestDB(t))
}

func checkTargetABAAndCredentialRotation(t *testing.T, db *gorm.DB) {
	t.Helper()
	credential := model.AppCredential{Name: "rotation", Type: "mysql", Config: `{"password":"first"}`}
	if err := db.Create(&credential).Error; err != nil {
		t.Fatal(err)
	}
	policy, node, task := seedConfidencePolicy(t, db, "target-aba", func(p *model.Policy) { p.AppCredentialID = &credential.ID })
	_ = policy
	first, err := secure.EncryptString(`{"mode":"same"}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).UpdateColumns(map[string]any{"rsync_target": "/a", "executor_config": first}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	check := func(want bool) {
		t.Helper()
		resp, result := callBackupConfidence(t, db)
		if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || (!reasonCodes(result.Data.Items[0])["no_successful_backup"]) != want {
			t.Fatalf("unexpected target applicability want=%v: %s", want, resp.Body.String())
		}
	}
	check(true)
	second, err := secure.EncryptString(`{"mode":"same"}`)
	if err != nil || first == second {
		t.Fatalf("rewrap failed: %v", err)
	}
	if err := db.Model(&task).UpdateColumn("executor_config", second).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&credential).Update("config", `{"password":"rotated"}`).Error; err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := db.Model(&task).Update("rsync_target", "/b").Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := db.Model(&task).Update("rsync_target", "/a").Error; err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := db.Model(&node).Update("host", "different-endpoint").Error; err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := db.Model(&node).Update("host", "10.0.0.1").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Update("rsync_target", "/b").Error; err != nil {
		t.Fatal(err)
	}
	addRun(t, db, task.ID, "failed", "manual", now, "failed")
	if err := db.Model(&task).Update("rsync_target", "/a").Error; err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestBackupConfidenceSharedRcloneTerminalOrder(t *testing.T) {
	checkRcloneTerminalOrder(t, openBackupConfidenceTestDB)
}

func TestBackupConfidenceSharedRcloneTerminalOrderPostgres(t *testing.T) {
	checkRcloneTerminalOrder(t, openBackupConfidencePostgresTestDB)
}

func checkRcloneTerminalOrder(t *testing.T, openDB func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, tie := range []bool{false, true} {
		name := "reversed-reservations"
		if tie {
			name = "tied-terminals"
		}
		t.Run(name, func(t *testing.T) {
			db := openDB(t)
			policyA, node, taskA := seedConfidencePolicy(t, db, "writer-a")
			if err := db.Model(&taskA).Updates(map[string]any{"executor_type": "rclone", "rsync_source": "/a", "rsync_target": "remote:one"}).Error; err != nil {
				t.Fatal(err)
			}
			policyB := model.Policy{Name: "writer-b", SourcePath: "/b", TargetPath: "/backup", CronSpec: "0 * * * *", Enabled: true}
			if err := db.Create(&policyB).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&model.PolicyNode{PolicyID: policyB.ID, NodeID: node.ID}).Error; err != nil {
				t.Fatal(err)
			}
			taskB := model.Task{Name: "writer-b-task", NodeID: node.ID, PolicyID: &policyB.ID, ExecutorType: "rclone", RsyncSource: "/b", RsyncTarget: "remote:two", Enabled: true}
			if err := db.Create(&taskB).Error; err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Truncate(time.Microsecond)
			finishB := now.Add(-time.Minute)
			if tie {
				finishB = now
			}
			runA := addRun(t, db, taskA.ID, "success", "manual", now, "passed")
			runB := addRun(t, db, taskB.ID, "success", "manual", finishB, "passed")
			if err := db.Model(&runA).Updates(map[string]any{"created_at": now.Add(-2 * time.Hour), "backup_generation_state": model.TaskRunGenerationStateVerified}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&runB).Updates(map[string]any{"created_at": now.Add(-time.Hour), "backup_generation_state": model.TaskRunGenerationStateVerified}).Error; err != nil {
				t.Fatal(err)
			}
			if runA.ResourceKey == "" || runA.ResourceKey != runB.ResourceKey {
				t.Fatal("fixture does not share the mutable writer domain")
			}
			resp, result := callBackupConfidence(t, db)
			if resp.Code != http.StatusOK || len(result.Data.Items) != 2 {
				t.Fatalf("response: %s", resp.Body.String())
			}
			for _, item := range result.Data.Items {
				missing := reasonCodes(item)["no_successful_backup"]
				if item.PolicyID == policyA.ID && missing != tie || item.PolicyID == policyB.ID && !missing {
					t.Fatalf("wrong shared writer head: tie=%v response=%s", tie, resp.Body.String())
				}
			}
		})
	}
}

func TestBackupConfidenceRcloneUncertainHeadBlocksFallback(t *testing.T) {
	checkRcloneUncertainHead(t, openBackupConfidenceTestDB)
}

func TestBackupConfidenceRcloneUncertainHeadPostgres(t *testing.T) {
	checkRcloneUncertainHead(t, openBackupConfidencePostgresTestDB)
}

func checkRcloneUncertainHead(t *testing.T, openDB func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, state := range []string{model.TaskRunGenerationStateDirty, model.TaskRunGenerationStateUnknown, model.TaskRunGenerationStateWriting, model.TaskRunGenerationStateNoStart} {
		t.Run(state, func(t *testing.T) {
			db := openDB(t)
			_, _, task := seedConfidencePolicy(t, db, "rclone-head")
			if err := db.Model(&task).Updates(map[string]any{"executor_type": "rclone", "rsync_source": "/a", "rsync_target": "remote:one"}).Error; err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Truncate(time.Microsecond)
			good := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
			if err := db.Model(&good).UpdateColumn("backup_generation_state", model.TaskRunGenerationStateVerified).Error; err != nil {
				t.Fatal(err)
			}
			bad := addRun(t, db, task.ID, "failed", "manual", now, "none")
			updates := map[string]any{"backup_generation_state": state}
			if state == model.TaskRunGenerationStateWriting || state == model.TaskRunGenerationStateUnknown {
				updates["finished_at"] = nil
			}
			if err := db.Model(&bad).Updates(updates).Error; err != nil {
				t.Fatal(err)
			}
			resp, result := callBackupConfidence(t, db)
			if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || reasonCodes(result.Data.Items[0])["no_successful_backup"] != (state != model.TaskRunGenerationStateNoStart) {
				t.Fatalf("incorrect resource head for %s: %s", state, resp.Body.String())
			}
		})
	}
}

func TestBackupConfidenceSharedRcloneWriteInvalidatesPriorGeneration(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "rclone-owner")
	if err := db.Model(&task).Updates(map[string]any{"executor_type": "rclone", "rsync_source": "/source", "rsync_target": "remote:one"}).Error; err != nil {
		t.Fatal(err)
	}
	otherPolicy := model.Policy{Name: "rclone-other", SourcePath: "/other", TargetPath: "/backup", CronSpec: "0 * * * *", Enabled: true}
	if err := db.Create(&otherPolicy).Error; err != nil {
		t.Fatal(err)
	}
	other := model.Task{Name: "other", NodeID: node.ID, PolicyID: &otherPolicy.ID, ExecutorType: "rclone", RsyncSource: "/other", RsyncTarget: "remote:two", Enabled: true}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	first := addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	if first.ResourceKey == "" {
		t.Fatal("fixture did not freeze the rclone collision domain")
	}
	second := addRun(t, db, other.ID, "failed", "manual", now, "failed")
	if second.ResourceKey != first.ResourceKey {
		t.Fatal("fixture does not share the rclone collision domain")
	}
	resp, result := callBackupConfidence(t, db)
	for _, item := range result.Data.Items {
		if item.PolicyID == policy.ID {
			if resp.Code != http.StatusOK || !reasonCodes(item)["no_successful_backup"] {
				t.Fatalf("shared writer failed to invalidate prior generation: %s", resp.Body.String())
			}
			return
		}
	}
	t.Fatalf("policy missing: %s", resp.Body.String())
}

func TestBackupConfidenceNoStartPreservesMutableCompletion(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	_, _, task := seedConfidencePolicy(t, db, "mutable-no-start")
	now := time.Now().UTC()
	addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
	failed := addRun(t, db, task.ID, "canceled", "manual", now, "none")
	if err := db.Model(&failed).UpdateColumn("backup_generation_state", model.TaskRunGenerationStateNoStart).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || reasonCodes(result.Data.Items[0])["no_successful_backup"] || !reasonCodes(result.Data.Items[0])["recent_backup_failed"] {
		t.Fatalf("no-start must preserve completion and report cancellation: %s", resp.Body.String())
	}
}

func TestBackupConfidenceAlertScoringDoesNotLoadHistory(t *testing.T) {
	checkBoundedConfidenceAlerts(t, openBackupConfidenceTestDB(t))
}

func TestBackupConfidenceAlertScoringPostgres(t *testing.T) {
	checkBoundedConfidenceAlerts(t, openBackupConfidencePostgresTestDB(t))
}

func checkBoundedConfidenceAlerts(t *testing.T, db *gorm.DB) {
	t.Helper()
	policy, node, task := seedConfidencePolicy(t, db, "alert-bounded")
	owner := model.User{Username: "alert-owner", PasswordHash: "fixture", Role: "operator"}
	outsider := model.User{Username: "alert-outsider", PasswordHash: "fixture", Role: "operator"}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&outsider).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: owner.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Updates(map[string]any{"source": "policy", "rsync_target": "/repaired"}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := addRun(t, db, task.ID, "failed", "manual", now.Add(-2*time.Hour), "failed")
	ready := now.Add(-time.Hour)
	repair := model.DatabaseBackupRepair{TaskID: task.ID, NodeID: node.ID, PolicyID: policy.ID, NewTarget: "/repaired", State: "ready", CreatedAt: ready, UpdatedAt: ready}
	if err := db.Create(&repair).Error; err != nil {
		t.Fatal(err)
	}
	tied := addRun(t, db, task.ID, "failed", "manual", ready, "none")
	addRun(t, db, task.ID, "success", "manual", now.Add(-time.Minute), "passed")
	alerts := make([]model.Alert, 0, 102)
	for i := range 100 {
		alerts = append(alerts, model.Alert{NodeID: node.ID, TaskID: &task.ID, TaskRunID: &old.ID, PolicyName: policy.Name, Status: "open", Severity: "warning", ErrorCode: fmt.Sprintf("XR-VRFY-%d", i), Message: "old", TriggeredAt: now.Add(time.Duration(i) * time.Second)})
	}
	alerts = append(alerts, model.Alert{NodeID: node.ID, PolicyName: policy.Name, Status: "open", Severity: "critical", ErrorCode: fmt.Sprintf("XR-INTG-%d", policy.ID), Message: "integrity", TriggeredAt: now.Add(-time.Hour)})
	if err := db.CreateInBatches(&alerts, 100).Error; err != nil {
		t.Fatal(err)
	}
	maxAlertRows := int64(0)
	if err := db.Callback().Query().After("gorm:query").Register("confidence:alert-bound", func(tx *gorm.DB) {
		if tx.Statement.Table == "alerts" && tx.RowsAffected > maxAlertRows {
			maxAlertRows = tx.RowsAffected
		}
	}); err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["integrity_alert"] || reasonCodes(result.Data.Items[0])["verification_alert"] || maxAlertRows > 5 {
		t.Fatalf("unbounded alert read or incorrect score: rows=%d response=%s", maxAlertRows, resp.Body.String())
	}
	otherNode := model.Node{Name: "alert-other-node", Host: "other", Username: "root", AuthType: "password", BackupDir: "other"}
	if err := db.Create(&otherNode).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: otherNode.ID}).Error; err != nil {
		t.Fatal(err)
	}
	unownedAlert := model.Alert{NodeID: otherNode.ID, PolicyName: policy.Name, Status: "open", Severity: "warning", ErrorCode: "XR-VRFY-1000", Message: "unowned", TriggeredAt: now.Add(time.Hour)}
	if err := db.Create(&unownedAlert).Error; err != nil {
		t.Fatal(err)
	}
	resp, result = callBackupConfidenceWithUser(t, db, "operator", owner.ID)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || reasonCodes(result.Data.Items[0])["verification_alert"] {
		t.Fatalf("unowned alert affected operator scoring: %s", resp.Body.String())
	}
	for _, evidence := range result.Data.Items[0].Evidence {
		if evidence.AlertID == unownedAlert.ID {
			t.Fatalf("unowned alert leaked to operator: %s", resp.Body.String())
		}
	}
	resp, result = callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["verification_alert"] {
		t.Fatalf("admin did not score shared policy alert: %s", resp.Body.String())
	}
	currentAlert := model.Alert{NodeID: node.ID, TaskID: &task.ID, TaskRunID: &tied.ID, PolicyName: policy.Name, Status: "open", Severity: "warning", ErrorCode: "XR-VRFY-999", Message: "boundary tie", TriggeredAt: now.Add(-2 * time.Hour)}
	if err := db.Create(&currentAlert).Error; err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		alert := model.Alert{NodeID: node.ID, PolicyName: policy.Name, Status: "open", Severity: "warning", ErrorCode: fmt.Sprintf("XR-INTG-%d", i+1), Message: "newer", TriggeredAt: now.Add(time.Duration(i) * time.Second)}
		if err := db.Create(&alert).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, actor := range []struct {
		role string
		id   uint
	}{{"admin", 0}, {"operator", owner.ID}} {
		resp, result = callBackupConfidenceWithUser(t, db, actor.role, actor.id)
		if resp.Code != http.StatusOK || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["verification_alert"] || maxAlertRows > 5 {
			t.Fatalf("%s missing current verification alert beyond preview: rows=%d response=%s", actor.role, maxAlertRows, resp.Body.String())
		}
	}
	resp, result = callBackupConfidenceWithUser(t, db, "operator", outsider.ID)
	if resp.Code != http.StatusOK || len(result.Data.Items) != 0 {
		t.Fatalf("outsider saw alert scope: %s", resp.Body.String())
	}
}

func TestBackupConfidenceOlderIntegrityAlertStillAffectsScore(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, _ := seedConfidencePolicy(t, db, "older-integrity")
	now := time.Now().UTC()
	alerts := []model.Alert{{NodeID: node.ID, PolicyName: policy.Name, Severity: "critical", Status: "open", ErrorCode: fmt.Sprintf("XR-INTG-%d", policy.ID), Message: "integrity", TriggeredAt: now.Add(-time.Hour)}}
	for i := range 5 {
		alerts = append(alerts, model.Alert{NodeID: node.ID, PolicyName: policy.Name, Severity: "warning", Status: "open", ErrorCode: fmt.Sprintf("XR-OTHER-%d", i), Message: "other", TriggeredAt: now.Add(time.Duration(i) * time.Second)})
	}
	for i := range alerts {
		if err := db.Create(&alerts[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["integrity_alert"] {
		t.Fatalf("older integrity alert omitted from scoring: %s", resp.Body.String())
	}
	for _, evidence := range result.Data.Items[0].Evidence {
		if evidence.AlertID == alerts[0].ID {
			return
		}
	}
	t.Fatalf("older integrity alert omitted from evidence: %s", resp.Body.String())
}

func TestBackupConfidenceMutableFailureInvalidatesPriorCompletion(t *testing.T) {
	for _, status := range []string{"failed", "canceled", "running"} {
		t.Run(status, func(t *testing.T) {
			db := openBackupConfidenceTestDB(t)
			_, _, task := seedConfidencePolicy(t, db, "mutable-dirty")
			now := time.Now().UTC()
			addRun(t, db, task.ID, "success", "manual", now.Add(-time.Hour), "passed")
			attempt := addRun(t, db, task.ID, status, "manual", now.Add(-time.Minute), "none")
			if status == "running" {
				if err := db.Model(&attempt).UpdateColumn("backup_generation_state", model.TaskRunGenerationStateUnknown).Error; err != nil {
					t.Fatal(err)
				}
			}
			resp, result := callBackupConfidence(t, db)
			if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["no_successful_backup"] {
				t.Fatalf("interrupted mutable write left prior completion current: %s", resp.Body.String())
			}
			addRun(t, db, task.ID, "success", "manual", now, "passed")
			resp, result = callBackupConfidence(t, db)
			if resp.Code != http.StatusOK || reasonCodes(result.Data.Items[0])["no_successful_backup"] {
				t.Fatalf("successful retry did not establish current completion: %s", resp.Body.String())
			}
		})
	}
}

func TestBackupConfidenceUnverifiedPublishedPointIsNotBackup(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	if err := db.AutoMigrate(&model.TaskRepositoryLink{}, &model.RecoveryPoint{}, &model.BackupRepository{}); err != nil {
		t.Fatal(err)
	}
	_, node, task := seedConfidencePolicy(t, db, "unverified-point")
	now := time.Now().UTC()
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: node.ID, ExecutorTypeSnapshot: "rsync", TriggerType: "manual", Status: "success", CreatedAt: now}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	link := model.TaskRepositoryLink{ID: "link", TaskID: &task.ID, NodeIDSnapshot: node.ID, RepositoryID: "repo", PublicationMode: "versioned_full_copy", LinkedAt: now}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	point := model.RecoveryPoint{ID: "unverified", RepositoryID: "repo", ProducingTaskID: &task.ID, ProducingTaskRunID: &run.ID, ProducingNodeIDSnapshot: node.ID, State: "committed", CommittedAt: &now}
	if err := db.Create(&point).Error; err != nil {
		t.Fatal(err)
	}
	if err := backuphealth.RecordManagedUnverified(context.Background(), db, node.ID, point.ID, now); err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["no_successful_backup"] || result.Data.Items[0].Targets[0].LastBackupAt != nil {
		t.Fatalf("unverified point was treated as current backup: %s", resp.Body.String())
	}
}

func TestBackupConfidenceTransferDoesNotProveManagedPublication(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	if err := db.AutoMigrate(&model.TaskRepositoryLink{}, &model.RecoveryPoint{}, &model.BackupRepository{}); err != nil {
		t.Fatal(err)
	}
	_, node, task := seedConfidencePolicy(t, db, "managed-transfer")
	addRun(t, db, task.ID, "success", "manual", time.Now().UTC().Add(-time.Minute), "passed")
	link := model.TaskRepositoryLink{ID: "link", TaskID: &task.ID, NodeIDSnapshot: node.ID, RepositoryID: "repo", PublicationMode: "versioned_full_copy", LinkedAt: time.Now().UTC().Add(-time.Hour)}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["no_successful_backup"] || result.Data.Items[0].Targets[0].LastBackupAt != nil {
		t.Fatalf("transfer was mistaken for a published point: %s", resp.Body.String())
	}
}

func TestBackupConfidenceCompletionMustFollowRepair(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	if err := db.AutoMigrate(&model.DatabaseBackupRepair{}); err != nil {
		t.Fatal(err)
	}
	policy, node, task := seedConfidencePolicy(t, db, "repair-completion")
	if err := db.Model(&task).Updates(map[string]any{"source": "policy", "rsync_target": "/fixed"}).Error; err != nil {
		t.Fatal(err)
	}
	ready := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	addRun(t, db, task.ID, "success", "manual", ready.Add(-time.Minute), "passed")
	repair := model.DatabaseBackupRepair{TaskID: task.ID, NodeID: node.ID, PolicyID: policy.ID, NewTarget: "/fixed", State: "ready", CreatedAt: ready.Add(-time.Minute), UpdatedAt: ready}
	if err := db.Create(&repair).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["no_successful_backup"] || result.Data.Items[0].Targets[0].LastBackupAt != nil {
		t.Fatalf("pre-repair completion used after repair: %s", resp.Body.String())
	}
	addRun(t, db, task.ID, "success", "manual", ready, "passed")
	resp, result = callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || !reasonCodes(result.Data.Items[0])["no_successful_backup"] {
		t.Fatalf("repair-boundary tie was accepted: %s", resp.Body.String())
	}
	addRun(t, db, task.ID, "success", "manual", ready.Add(time.Minute), "passed")
	resp, result = callBackupConfidence(t, db)
	if resp.Code != http.StatusOK || reasonCodes(result.Data.Items[0])["no_successful_backup"] {
		t.Fatalf("post-repair completion not accepted: %s", resp.Body.String())
	}
}

func TestBackupConfidenceRepairKeepsFailureHistoricalUntilNewFailure(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	if err := db.AutoMigrate(&model.DatabaseBackupRepair{}); err != nil {
		t.Fatal(err)
	}
	policy, node, task := seedConfidencePolicy(t, db, "repair-confidence")
	target := "/backup/repaired"
	if err := db.Model(&task).Updates(map[string]any{"source": "policy", "rsync_target": target, "status": "failed"}).Error; err != nil {
		t.Fatal(err)
	}
	ready := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	old := addRun(t, db, task.ID, "failed", "manual", ready.Add(-time.Minute), "failed")
	repair := model.DatabaseBackupRepair{TaskID: task.ID, NodeID: node.ID, PolicyID: policy.ID, NewTarget: target, State: "ready", CreatedAt: ready.Add(-time.Minute), UpdatedAt: ready}
	if err := db.Create(&repair).Error; err != nil {
		t.Fatal(err)
	}
	alert := model.Alert{NodeID: node.ID, NodeName: node.Name, TaskID: &task.ID, TaskRunID: &old.ID, PolicyName: policy.Name, Severity: "warning", Status: "open", ErrorCode: "XR-VRFY-001", Message: "old verification failure", TriggeredAt: ready.Add(-time.Minute)}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupConfidence(t, db)
	if resp.Code != 200 || len(result.Data.Items) != 1 {
		t.Fatalf("response=%d %s", resp.Code, resp.Body.String())
	}
	item := result.Data.Items[0]
	if codes := reasonCodes(item); codes["recent_backup_failed"] || codes["verify_failed"] || codes["verification_alert"] || !codes["no_successful_backup"] {
		t.Fatalf("historical failure treated as current: %v", codes)
	}
	found := false
	alertFound := false
	for _, evidence := range item.Evidence {
		if evidence.TaskRunID == old.ID && strings.Contains(evidence.Message, "修复前") {
			found = true
		}
		if evidence.AlertID == alert.ID && strings.Contains(evidence.Message, "修复前") {
			alertFound = true
		}
	}
	if !alertFound {
		t.Fatalf("historical alert missing: %+v", item.Evidence)
	}
	if !found {
		t.Fatalf("historical failure missing: %+v", item.Evidence)
	}
	if err := db.Model(&old).UpdateColumn("executor_type_snapshot", "").Error; err != nil {
		t.Fatal(err)
	}
	resp, result = callBackupConfidence(t, db)
	if resp.Code != 200 || len(result.Data.Items) != 1 || reasonCodes(result.Data.Items[0])["recent_run_failed"] {
		t.Fatalf("legacy failure treated as current: %d %s", resp.Code, resp.Body.String())
	}
	addRun(t, db, task.ID, "failed", "manual", ready.Add(time.Minute), "failed")
	resp, result = callBackupConfidence(t, db)
	if resp.Code != 200 || len(result.Data.Items) != 1 || !reasonCodes(result.Data.Items[0])["recent_backup_failed"] || !reasonCodes(result.Data.Items[0])["verify_failed"] {
		t.Fatalf("new failure omitted: %d %s", resp.Code, resp.Body.String())
	}
}

func TestBackupConfidenceVerificationAlertsRespectRepairBoundary(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	if err := db.AutoMigrate(&model.DatabaseBackupRepair{}); err != nil {
		t.Fatal(err)
	}
	policy, node, task := seedConfidencePolicy(t, db, "repair-alert")
	target := "/backup/repair-alert"
	if err := db.Model(&task).Updates(map[string]any{"source": "policy", "rsync_target": target}).Error; err != nil {
		t.Fatal(err)
	}
	ready := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	old := addRun(t, db, task.ID, "failed", "manual", ready.Add(-time.Minute), "failed")
	tied := addRun(t, db, task.ID, "failed", "manual", ready, "failed")
	newer := addRun(t, db, task.ID, "failed", "manual", ready.Add(time.Minute), "failed")
	repair := model.DatabaseBackupRepair{TaskID: task.ID, NodeID: node.ID, PolicyID: policy.ID, NewTarget: target, State: "ready", CreatedAt: ready.Add(-time.Minute), UpdatedAt: ready}
	if err := db.Create(&repair).Error; err != nil {
		t.Fatal(err)
	}
	mkAlert := func(runID *uint, nodeID uint, code string) model.Alert {
		t.Helper()
		alert := model.Alert{NodeID: nodeID, NodeName: node.Name, TaskID: &task.ID, TaskRunID: runID, PolicyName: policy.Name, Severity: "warning", Status: "open", ErrorCode: code, Message: "verification failed", TriggeredAt: time.Now().UTC()}
		if err := db.Create(&alert).Error; err != nil {
			t.Fatal(err)
		}
		return alert
	}
	historical := mkAlert(&old.ID, node.ID, "XR-VRFY-001")
	tie := mkAlert(&tied.ID, node.ID, "XR-VRFY-002")
	newAlert := mkAlert(&newer.ID, node.ID, "XR-VRFY-003")
	missing := mkAlert(nil, node.ID, "XR-VRFY-004")
	wrongNode := mkAlert(&old.ID, node.ID+1, "XR-VRFY-005")
	otherCode := mkAlert(&old.ID, node.ID, "XR-INTG-001")
	alerts := []model.Alert{historical, tie, newAlert, missing, wrongNode, otherCode}
	classified, err := historicalVerificationAlerts(db, alerts)
	if err != nil {
		t.Fatal(err)
	}
	for _, alert := range alerts {
		if classified[alert.ID] != (alert.ID == historical.ID) {
			t.Fatalf("unexpected historical classification for %+v: %v", alert, classified)
		}
	}
	// The old alert remains visible as evidence but has no verification penalty.
	item := buildBackupConfidenceItem(time.Now(), confidencePolicyContext{Policy: policy, OpenAlerts: []model.Alert{historical}, HistoricalVerifyAlerts: classified})
	for _, reason := range item.Reasons {
		if reason.Code == "verification_alert" {
			t.Fatalf("historical verification penalized: %+v", item.Reasons)
		}
	}
	found := false
	for _, evidence := range item.Evidence {
		if evidence.AlertID == historical.ID && strings.Contains(evidence.Message, "修复前") {
			found = true
		}
	}
	if !found {
		t.Fatalf("historical alert missing from evidence: %+v", item.Evidence)
	}
	item = buildBackupConfidenceItem(time.Now(), confidencePolicyContext{Policy: policy, OpenAlerts: []model.Alert{historical, tie}, HistoricalVerifyAlerts: classified})
	found = false
	for _, reason := range item.Reasons {
		if reason.Code == "verification_alert" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ambiguous alert must retain penalty: %+v", item.Reasons)
	}
	var unchanged model.Alert
	if err := db.First(&unchanged, historical.ID).Error; err != nil || unchanged.Status != "open" {
		t.Fatalf("alert mutated: %+v %v", unchanged, err)
	}
}

func TestBackupConfidenceLatestDrillRequiresSandboxOwnership(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, source, task := seedConfidencePolicy(t, db, "drill-visibility")
	sandbox := model.Node{Name: "sandbox", Host: "sandbox", Username: "root", AuthType: "key", BackupDir: "sandbox"}
	if err := db.Create(&sandbox).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: source.ID}).Error; err != nil {
		t.Fatal(err)
	}
	backup := addRun(t, db, task.ID, "failed", "manual", time.Now().Add(-time.Hour), "none")
	drill := addRun(t, db, task.ID, "failed", "drill", time.Now(), "none")
	evidence := addDrillEvidence(t, db, policy, task, drill, "failed", false, "restore")
	if err := db.Model(&evidence).Update("sandbox_node_id", sandbox.ID).Error; err != nil {
		t.Fatal(err)
	}
	check := func(role string, wantDrill bool) {
		t.Helper()
		resp, result := callBackupConfidenceWithUser(t, db, role, 42)
		if resp.Code != http.StatusOK || len(result.Data.Items) != 1 {
			t.Fatalf("response: %s", resp.Body.String())
		}
		foundBackup, foundDrill := false, false
		for _, evidence := range result.Data.Items[0].Evidence {
			foundBackup = foundBackup || (evidence.Type == "backup_attempt" && evidence.TaskRunID == backup.ID)
			foundDrill = foundDrill || (evidence.Type == "drill" && evidence.TaskRunID == drill.ID)
		}
		if !foundBackup || foundDrill != wantDrill {
			t.Fatalf("backup=%v drill=%v want drill=%v: %s", foundBackup, foundDrill, wantDrill, resp.Body.String())
		}
	}
	check("operator", false)
	check("admin", true)
	if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: sandbox.ID}).Error; err != nil {
		t.Fatal(err)
	}
	check("operator", true)
}

func TestBackupConfidenceHealthyWithBackupAndEligibleDrill(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, _, task := seedConfidencePolicy(t, db, "policy-healthy", func(p *model.Policy) { p.RPOMinutes = 24 * 60 })
	now := time.Now()
	backupRun := addRun(t, db, task.ID, "success", "cron", now.Add(-time.Hour), "passed")
	drillRun := addRun(t, db, task.ID, "success", "drill", now.Add(-30*time.Minute), "passed")
	drillEvidence := addDrillEvidence(t, db, policy, task, drillRun, "success", true, "")
	if err := db.Model(&drillEvidence).Update("source_task_run_id", backupRun.ID).Error; err != nil {
		t.Fatal(err)
	}

	resp, result := callBackupConfidence(t, db)
	if resp.Code != http.StatusOK {
		t.Fatalf("期望状态码 200，实际: %d, body=%s", resp.Code, resp.Body.String())
	}
	if result.Data.Summary.Healthy != 1 || len(result.Data.Items) != 1 {
		t.Fatalf("期望 1 个健康项，summary=%+v items=%d", result.Data.Summary, len(result.Data.Items))
	}
	item := result.Data.Items[0]
	if item.Status != "healthy" {
		t.Fatalf("期望 healthy，实际: %s, reasons=%+v", item.Status, item.Reasons)
	}
	if item.Score != 100 {
		t.Fatalf("期望 score=100，实际: %d", item.Score)
	}
	if item.Evidence[0].TaskRunID != backupRun.ID {
		t.Fatalf("期望备份证据引用 run %d，实际: %+v", backupRun.ID, item.Evidence)
	}
	encoded := resp.Body.String()
	for _, sensitive := range []string{"password", "private_key", "executor_config", "Host", "10.0.0.1"} {
		if strings.Contains(encoded, sensitive) {
			t.Fatalf("confidence 响应不应暴露敏感/连接字段 %q: %s", sensitive, encoded)
		}
	}
}
func TestBackupConfidenceTaskRunSuccessWithoutFactIsNotBackupSuccess(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	_, _, task := seedConfidencePolicy(t, db, "policy-success-without-fact")
	now := time.Now().UTC()
	started := now.Add(-5 * time.Minute)
	finished := now
	if err := db.Create(&model.TaskRun{
		TaskID: task.ID, NodeIDSnapshot: task.NodeID, ExecutorTypeSnapshot: "rsync",
		TriggerType: "cron", Status: "success", VerifyStatus: "passed",
		StartedAt: &started, FinishedAt: &finished, CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("create task run: %v", err)
	}

	_, result := callBackupConfidence(t, db)
	item := result.Data.Items[0]
	codes := reasonCodes(item)
	if !codes["no_successful_backup"] {
		t.Fatalf("TaskRun success without a durable fact must remain missing backup evidence: %+v", item.Reasons)
	}
	if item.Status != "at_risk" {
		t.Fatalf("missing durable backup fact must keep confidence at risk, got %q", item.Status)
	}
}

func TestBackupConfidenceRecentFailureAndRPOExceeded(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, _, task := seedConfidencePolicy(t, db, "policy-risk", func(p *model.Policy) { p.RPOMinutes = 60 })
	now := time.Now()
	addRun(t, db, task.ID, "success", "cron", now.Add(-3*time.Hour), "passed")
	addRun(t, db, task.ID, "failed", "manual", now.Add(-20*time.Minute), "failed")
	drillRun := addRun(t, db, task.ID, "success", "drill", now.Add(-10*time.Minute), "passed")
	addDrillEvidence(t, db, policy, task, drillRun, "success", true, "")

	_, result := callBackupConfidence(t, db)
	item := result.Data.Items[0]
	codes := reasonCodes(item)
	if item.Status != "at_risk" {
		t.Fatalf("期望 at_risk，实际: %s reasons=%+v", item.Status, item.Reasons)
	}
	if !codes["recent_backup_failed"] || !codes["rpo_unknown"] {
		t.Fatalf("失败写入后应报告 recent_backup_failed 与 rpo_unknown，实际: %+v", codes)
	}
	if len(item.NextSteps) == 0 {
		t.Fatalf("非健康状态必须提供下一步")
	}
}

func TestBackupConfidenceMissingDrillIsInsufficient(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	_, _, task := seedConfidencePolicy(t, db, "policy-no-drill")
	addRun(t, db, task.ID, "success", "cron", time.Now().Add(-time.Hour), "passed")

	_, result := callBackupConfidence(t, db)
	item := result.Data.Items[0]
	codes := reasonCodes(item)
	if item.Status != "insufficient" {
		t.Fatalf("缺少恢复演练应为 insufficient，实际: %s", item.Status)
	}
	if !codes["drill_missing"] {
		t.Fatalf("期望包含 drill_missing，实际: %+v", codes)
	}
	if len(item.NextSteps) == 0 {
		t.Fatalf("非健康状态必须提供下一步")
	}
}

func TestBackupConfidenceFailedDrillAndIntegrityAlert(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, node, task := seedConfidencePolicy(t, db, "policy-drill-failed")
	now := time.Now()
	addRun(t, db, task.ID, "success", "cron", now.Add(-time.Hour), "passed")
	drillRun := addRun(t, db, task.ID, "failed", "drill", now.Add(-20*time.Minute), "failed")
	addDrillEvidence(t, db, policy, task, drillRun, "failed", false, "verify")
	alert := model.Alert{
		NodeID:      node.ID,
		NodeName:    node.Name,
		PolicyName:  policy.Name,
		Severity:    "warning",
		Status:      "open",
		ErrorCode:   fmt.Sprintf("XR-INTG-%d", policy.ID),
		Message:     "完整性校验失败，password=FAKE_PASSWORD_FOR_TEST_ONLY，路径 /var/run/app/token",
		Retryable:   false,
		TriggeredAt: now,
	}
	if err := db.Create(&alert).Error; err != nil {
		t.Fatalf("创建告警失败: %v", err)
	}

	resp, result := callBackupConfidence(t, db)
	item := result.Data.Items[0]
	codes := reasonCodes(item)
	if item.Status != "at_risk" {
		t.Fatalf("期望 at_risk，实际: %s reasons=%+v", item.Status, item.Reasons)
	}
	if !codes["drill_failed"] || !codes["integrity_alert"] {
		t.Fatalf("期望包含 drill_failed 与 integrity_alert，实际: %+v", codes)
	}
	if len(item.NextSteps) == 0 {
		t.Fatalf("非健康状态必须提供下一步")
	}
	encoded := resp.Body.String()
	for _, sensitive := range []string{"FAKE_PASSWORD_FOR_TEST_ONLY", "/var/run/app/token"} {
		if strings.Contains(encoded, sensitive) {
			t.Fatalf("confidence 告警证据应脱敏 %q: %s", sensitive, encoded)
		}
	}
}

func TestBackupConfidenceRecentFailedDrillOverridesMissingProof(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	policy, _, task := seedConfidencePolicy(t, db, "policy-failed-drill-risk")
	now := time.Now()
	addRun(t, db, task.ID, "success", "cron", now.Add(-time.Hour), "passed")
	drillRun := addRun(t, db, task.ID, "failed", "drill", now.Add(-10*time.Minute), "failed")
	addDrillEvidence(t, db, policy, task, drillRun, "failed", false, "cleanup")

	_, result := callBackupConfidence(t, db)
	item := result.Data.Items[0]
	codes := reasonCodes(item)
	if item.Status != "at_risk" {
		t.Fatalf("失败演练应强于证据不足并返回 at_risk，实际: %s reasons=%+v", item.Status, item.Reasons)
	}
	if !codes["drill_failed"] {
		t.Fatalf("期望包含 drill_failed，实际: %+v", codes)
	}
}

func TestBackupConfidenceOperatorOnlySeesOwnedPolicyTargets(t *testing.T) {
	db := openBackupConfidenceTestDB(t)
	_, ownedNode, ownedTask := seedConfidencePolicy(t, db, "policy-owned")
	_, unownedNode, unownedTask := seedConfidencePolicy(t, db, "policy-unowned")
	now := time.Now()
	addRun(t, db, ownedTask.ID, "success", "cron", now.Add(-time.Hour), "passed")
	addRun(t, db, unownedTask.ID, "success", "cron", now.Add(-time.Hour), "passed")
	user := model.User{Username: "operator-confidence", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY", Role: "operator"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: ownedNode.ID, UserID: user.ID}).Error; err != nil {
		t.Fatalf("创建 ownership 失败: %v", err)
	}

	_, result := callBackupConfidenceWithUser(t, db, "operator", user.ID)
	if len(result.Data.Items) != 1 {
		t.Fatalf("operator 仅应看到 1 个拥有节点的策略，实际: %d", len(result.Data.Items))
	}
	item := result.Data.Items[0]
	if item.PolicyName != "policy-owned" || item.NodeID != ownedNode.ID {
		t.Fatalf("operator 看到了非拥有策略/节点: policy=%s node=%d unowned=%d", item.PolicyName, item.NodeID, unownedNode.ID)
	}
	if len(item.Targets) != 1 || item.Targets[0].NodeID != ownedNode.ID {
		t.Fatalf("operator 响应 targets 不应包含非拥有节点: %+v", item.Targets)
	}
}

// TestBackupConfidenceNoVisibleTasksDoesNotLeakUnownedDrill: operator sees a
// shared policy via an owned node that has no tasks, while unowned sibling has
// drill evidence — must not surface that evidence.
func TestBackupConfidenceNoVisibleTasksDoesNotLeakUnownedDrill(t *testing.T) {
	db := openBackupConfidenceTestDB(t)

	ownedNode := model.Node{Name: "shared-owned-node", Host: "10.2.0.1", Port: 22, Username: "root", AuthType: "password", Status: "online", BackupDir: "shared-owned"}
	unownedNode := model.Node{Name: "shared-unowned-node", Host: "10.2.0.2", Port: 22, Username: "root", AuthType: "password", Status: "online", BackupDir: "shared-unowned"}
	for _, n := range []*model.Node{&ownedNode, &unownedNode} {
		if err := db.Create(n).Error; err != nil {
			t.Fatalf("创建节点失败: %v", err)
		}
	}
	policy := model.Policy{Name: "shared-confidence", SourcePath: "/srv/shared", TargetPath: "/backup", CronSpec: "0 * * * *", Enabled: true, VerifyEnabled: true, DrillEnabled: true}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}
	for _, link := range []model.PolicyNode{
		{PolicyID: policy.ID, NodeID: ownedNode.ID},
		{PolicyID: policy.ID, NodeID: unownedNode.ID},
	} {
		if err := db.Create(&link).Error; err != nil {
			t.Fatalf("创建策略节点关联失败: %v", err)
		}
	}
	// Only unowned node has a task + successful drill.
	unownedTask := model.Task{Name: "unowned-task", NodeID: unownedNode.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Status: "success", VerifyStatus: "passed", Enabled: true}
	if err := db.Create(&unownedTask).Error; err != nil {
		t.Fatalf("创建 unowned task 失败: %v", err)
	}
	now := time.Now()
	backupRun := addRun(t, db, unownedTask.ID, "success", "cron", now.Add(-time.Hour), "passed")
	_ = backupRun
	drillRun := addRun(t, db, unownedTask.ID, "success", "drill", now.Add(-30*time.Minute), "passed")
	addDrillEvidence(t, db, policy, unownedTask, drillRun, "success", true, "")

	user := model.User{Username: "operator-shared-confidence", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY", Role: "operator"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: ownedNode.ID, UserID: user.ID}).Error; err != nil {
		t.Fatalf("创建 ownership 失败: %v", err)
	}

	resp, result := callBackupConfidenceWithUser(t, db, "operator", user.ID)
	if resp.Code != http.StatusOK {
		t.Fatalf("期望 200，实际: %d body=%s", resp.Code, resp.Body.String())
	}
	if len(result.Data.Items) != 1 {
		t.Fatalf("期望 1 项，实际: %d", len(result.Data.Items))
	}
	item := result.Data.Items[0]
	codes := reasonCodes(item)
	// Must treat drill as missing (no visible tasks), not healthy from unowned drill.
	if !codes["drill_missing"] {
		t.Fatalf("无可见任务时不应泄露 unowned 演练；期望 drill_missing，实际 reasons=%+v evidence=%+v", item.Reasons, item.Evidence)
	}
	for _, ev := range item.Evidence {
		if ev.Type == "drill" && ev.Status != "missing" {
			t.Fatalf("不应返回 unowned drill 证据: %+v", ev)
		}
	}
	if item.Status == "healthy" {
		t.Fatalf("无可见备份/演练时不应 healthy: status=%s", item.Status)
	}
}

// TestBackupConfidenceDrillRequiresSandboxOwnership: owned source task with
// unowned sandbox must not surface drill evidence.
func TestBackupConfidenceDrillRequiresSandboxOwnership(t *testing.T) {
	db := openBackupConfidenceTestDB(t)

	source := model.Node{Name: "conf-src", Host: "10.4.0.1", Port: 22, Username: "root", AuthType: "password", Status: "online", BackupDir: "conf-src"}
	sandbox := model.Node{Name: "conf-sbx", Host: "10.4.0.2", Port: 22, Username: "root", AuthType: "password", Status: "online", BackupDir: "conf-sbx"}
	for _, n := range []*model.Node{&source, &sandbox} {
		if err := db.Create(n).Error; err != nil {
			t.Fatalf("创建节点失败: %v", err)
		}
	}
	policy := model.Policy{Name: "conf-both-ends", SourcePath: "/srv/conf", TargetPath: "/backup", CronSpec: "0 * * * *", Enabled: true, VerifyEnabled: true, DrillEnabled: true}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: source.ID}).Error; err != nil {
		t.Fatalf("创建策略节点关联失败: %v", err)
	}
	task := model.Task{Name: "conf-task", NodeID: source.ID, PolicyID: &policy.ID, ExecutorType: "rsync", Status: "success", VerifyStatus: "passed", Enabled: true}
	if err := db.Create(&task).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	now := time.Now()
	addRun(t, db, task.ID, "success", "cron", now.Add(-time.Hour), "passed")
	drillRun := addRun(t, db, task.ID, "success", "drill", now.Add(-30*time.Minute), "passed")
	// Sandbox is unowned by the operator below.
	evidence := model.RestoreDrillEvidence{
		PolicyID:           policy.ID,
		TaskID:             task.ID,
		TaskRunID:          drillRun.ID,
		SandboxNodeID:      sandbox.ID,
		SandboxNodeName:    "conf-sbx",
		SandboxPath:        "/tmp/xirang-drill",
		Status:             "success",
		ConfidenceEligible: true,
		StartedAt:          &now,
		FinishedAt:         &now,
		DurationMs:         1000,
		RestoreStatus:      "success",
		VerifyStatus:       "success",
		PostVerifyStatus:   "skipped",
		CleanupStatus:      "success",
		CreatedAt:          now,
	}
	if err := db.Create(&evidence).Error; err != nil {
		t.Fatalf("创建演练证据失败: %v", err)
	}

	user := model.User{Username: "operator-src-only", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY", Role: "operator"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: source.ID, UserID: user.ID}).Error; err != nil {
		t.Fatalf("创建 ownership 失败: %v", err)
	}

	resp, result := callBackupConfidenceWithUser(t, db, "operator", user.ID)
	if resp.Code != http.StatusOK {
		t.Fatalf("期望 200，实际: %d body=%s", resp.Code, resp.Body.String())
	}
	if len(result.Data.Items) != 1 {
		t.Fatalf("期望 1 项，实际: %d", len(result.Data.Items))
	}
	item := result.Data.Items[0]
	codes := reasonCodes(item)
	if !codes["drill_missing"] {
		t.Fatalf("仅拥有源节点时不应看到沙箱演练证据，期望 drill_missing，实际: %+v evidence=%+v", item.Reasons, item.Evidence)
	}
	for _, ev := range item.Evidence {
		if ev.Type == "drill" && ev.Status != "missing" {
			t.Fatalf("不应返回 unowned-sandbox drill 证据: %+v", ev)
		}
	}
}
