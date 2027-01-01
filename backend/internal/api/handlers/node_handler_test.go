package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/credentialaudit"
	"xirang/backend/internal/model"
	nodePkg "xirang/backend/internal/node"
	gormrepo "xirang/backend/internal/repository/gorm"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/sshutil"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func openNodeHandlerTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_loc=UTC", handlerTestDBName(t))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	return db
}

func TestNodeDeleteSourceDependenciesSQLitePostgres(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			t.Setenv("APP_ENV", "development")
			t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
			secure.ResetForTesting()
			t.Cleanup(secure.ResetForTesting)
			db := openMigratedRetryTransactionDB(t, engine)
			if engine == "sqlite" {
				if err := db.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
					t.Fatal(err)
				}
			}
			var nodes []model.Node
			for i := range 4 {
				node := model.Node{Name: fmt.Sprintf("source-delete-%d", i), Host: fmt.Sprintf("10.5.0.%d", i+1), Port: 22, Username: "reader", AuthType: "key", BackupDir: fmt.Sprintf("source-delete-%d", i)}
				if err := db.Create(&node).Error; err != nil {
					t.Fatal(err)
				}
				nodes = append(nodes, node)
			}
			task := model.Task{Name: "source-delete-task", NodeID: nodes[0].ID, Status: "failed", ExecutorType: "local"}
			if err := db.Create(&task).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec("INSERT INTO task_backup_source_nodes (task_id, node_id) VALUES (?, ?), (?, ?)", task.ID, nodes[0].ID, task.ID, nodes[1].ID).Error; err != nil {
				t.Fatal(err)
			}
			handler := NewNodeHandler(db, nil, nodePkg.NewNodeService(gormrepo.NewNodeRepository(db)))
			router := gin.New()
			router.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Next() })
			router.DELETE("/nodes/:id", handler.Delete)
			router.POST("/nodes/batch-delete", handler.BatchDelete)
			deleteNode := func(id uint) *httptest.ResponseRecorder {
				t.Helper()
				resp := httptest.NewRecorder()
				router.ServeHTTP(resp, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/nodes/%d", id), nil))
				return resp
			}
			batchDelete := func(ids ...uint) *httptest.ResponseRecorder {
				t.Helper()
				body, err := json.Marshal(map[string]any{"ids": ids})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, "/nodes/batch-delete", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				resp := httptest.NewRecorder()
				router.ServeHTTP(resp, req)
				return resp
			}
			assertConflict := func(resp *httptest.ResponseRecorder, kind string) {
				t.Helper()
				if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), `"kind":"`+kind+`"`) || !strings.Contains(resp.Body.String(), fmt.Sprintf(`"task_id":%d`, task.ID)) || !strings.Contains(resp.Body.String(), fmt.Sprintf(`"node_id":%d`, nodes[1].ID)) {
					t.Fatalf("expected %s conflict: %d %s", kind, resp.Code, resp.Body.String())
				}
			}
			assertConflict(deleteNode(nodes[1].ID), "task_source")
			operatorRouter := gin.New()
			operatorRouter.DELETE("/nodes/:id", func(c *gin.Context) { c.Set("role", "operator"); c.Next() }, handler.Delete)
			operatorResponse := httptest.NewRecorder()
			operatorRouter.ServeHTTP(operatorResponse, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/nodes/%d", nodes[1].ID), nil))
			if operatorResponse.Code != http.StatusConflict || strings.Contains(operatorResponse.Body.String(), "task_id") || strings.Contains(operatorResponse.Body.String(), "task_source") {
				t.Fatalf("operator source conflict disclosure: %d %s", operatorResponse.Code, operatorResponse.Body.String())
			}
			now := time.Now().UTC()
			if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("archived_at", now).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.Node{}).Where("id = ?", nodes[1].ID).Update("archived", true).Error; err != nil {
				t.Fatal(err)
			}
			assertConflict(deleteNode(nodes[1].ID), "task_source")
			assertConflict(batchDelete(nodes[1].ID, nodes[2].ID), "task_source")
			var count int64
			if err := db.Model(&model.Node{}).Where("id IN ?", []uint{nodes[1].ID, nodes[2].ID}).Count(&count).Error; err != nil || count != 2 {
				t.Fatalf("batch conflict changed nodes: count=%d err=%v", count, err)
			}
			if err := db.Exec("DELETE FROM task_backup_source_nodes WHERE task_id = ? AND node_id = ?", task.ID, nodes[1].ID).Error; err != nil {
				t.Fatal(err)
			}
			run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: nodes[0].ID, TriggerType: "manual", Status: model.TaskRunStatusRunning}
			if err := db.Create(&run).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec("INSERT INTO task_run_source_nodes (run_id, node_id, pause_writers) VALUES (?, ?, ?), (?, ?, ?)", run.ID, nodes[1].ID, true, run.ID, nodes[3].ID, false).Error; err != nil {
				t.Fatal(err)
			}
			for _, status := range []string{model.TaskRunStatusPending, model.TaskRunStatusRunning, model.TaskRunStatusRetrying} {
				if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).Update("status", status).Error; err != nil {
					t.Fatal(err)
				}
				assertConflict(deleteNode(nodes[1].ID), "active_task_run")
			}
			assertConflict(batchDelete(nodes[1].ID, nodes[2].ID), "active_task_run")
			if err := db.Model(&model.Node{}).Where("id IN ?", []uint{nodes[1].ID, nodes[2].ID}).Count(&count).Error; err != nil || count != 2 {
				t.Fatalf("active batch conflict changed nodes: count=%d err=%v", count, err)
			}
			if resp := deleteNode(nodes[3].ID); resp.Code != http.StatusOK {
				t.Fatalf("active non-pausing source should be deletable: %d %s", resp.Code, resp.Body.String())
			}
			if err := db.Model(&model.TaskRun{}).Where("id = ?", run.ID).Update("status", model.TaskRunStatusFailed).Error; err != nil {
				t.Fatal(err)
			}
			if resp := deleteNode(nodes[1].ID); resp.Code != http.StatusOK {
				t.Fatalf("historical source should be deletable: %d %s", resp.Code, resp.Body.String())
			}
			if err := db.Table("task_run_source_nodes").Where("run_id = ? AND node_id = ?", run.ID, nodes[1].ID).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("historical source snapshot lost: count=%d err=%v", count, err)
			}
			if err := db.Exec("INSERT INTO task_backup_source_nodes (task_id, node_id) VALUES (?, ?)", task.ID, nodes[2].ID).Error; err != nil {
				t.Fatal(err)
			}
			if resp := batchDelete(nodes[0].ID, nodes[2].ID); resp.Code != http.StatusOK {
				t.Fatalf("deleting task and its source together: %d %s", resp.Code, resp.Body.String())
			}
		})
	}
}

func TestNodeBatchDeleteRejectsEmptyIDs(t *testing.T) {
	db := openNodeHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Task{}, &model.Alert{}, &model.PolicyNode{}, &model.NodeOwner{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}

	r := gin.New()
	handler := NewNodeHandler(db, nil, nodePkg.NewNodeService(gormrepo.NewNodeRepository(db)))
	r.POST("/nodes/batch-delete", handler.BatchDelete)

	req := httptest.NewRequest(http.MethodPost, "/nodes/batch-delete", strings.NewReader(`{"ids":[]}`))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusBadRequest {
		t.Fatalf("期望状态码 400，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "ids 不能为空") {
		t.Fatalf("期望返回 ids 不能为空，实际: %s", resp.Body.String())
	}
}

func TestNodeBatchDeleteAssociationsSQLitePostgres(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			t.Setenv("APP_ENV", "development")
			t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
			secure.ResetForTesting()
			t.Cleanup(secure.ResetForTesting)
			db := openMigratedRetryTransactionDB(t, engine)
			if engine == "sqlite" {
				if err := db.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
					t.Fatalf("enable SQLite foreign keys: %v", err)
				}
				var enabled int
				if err := db.Raw("PRAGMA foreign_keys").Scan(&enabled).Error; err != nil || enabled != 1 {
					t.Fatalf("SQLite foreign keys enabled=%d err=%v", enabled, err)
				}
			}

			selected := seedBatchNodes(t, db)
			control := model.Node{Name: "control-node", Host: "10.0.0.3", Port: 22, Username: "reader", AuthType: "key", BackupDir: "control-node"}
			if err := db.Create(&control).Error; err != nil {
				t.Fatalf("create control node: %v", err)
			}
			policy := model.Policy{Name: "shared-policy", SourcePath: "/src", TargetPath: "/dst", CronSpec: "0 * * * *"}
			if err := db.Create(&policy).Error; err != nil {
				t.Fatalf("create shared policy: %v", err)
			}

			type associationID struct {
				ID     uint
				NodeID uint
			}
			type policyLinkID struct {
				PolicyID uint
				NodeID   uint
			}
			nodeIDs := []uint{selected[0].ID, selected[1].ID, control.ID}
			var links []policyLinkID
			var tasks, alerts []associationID
			for i, nodeID := range nodeIDs {
				link := model.PolicyNode{PolicyID: policy.ID, NodeID: nodeID}
				if err := db.Create(&link).Error; err != nil {
					t.Fatalf("create policy link: %v", err)
				}
				links = append(links, policyLinkID{PolicyID: policy.ID, NodeID: nodeID})
				task := model.Task{Name: fmt.Sprintf("delete-task-%d", i), NodeID: nodeID, PolicyID: &policy.ID, Status: "failed", ExecutorType: "local"}
				if err := db.Create(&task).Error; err != nil {
					t.Fatalf("create task: %v", err)
				}
				tasks = append(tasks, associationID{ID: task.ID, NodeID: nodeID})
				alert := model.Alert{NodeID: nodeID, NodeName: fmt.Sprintf("delete-node-%d", i), Severity: "warning", Status: "open", ErrorCode: "XR-TEST-001", Message: "test", Retryable: true, TriggeredAt: time.Now().UTC()}
				if err := db.Create(&alert).Error; err != nil {
					t.Fatalf("create alert: %v", err)
				}
				alerts = append(alerts, associationID{ID: alert.ID, NodeID: nodeID})
			}

			assertIdentities := func(wantNodes []uint, wantLinks []policyLinkID, wantTasks, wantAlerts []associationID) {
				t.Helper()
				var gotNodes []uint
				if err := db.Model(&model.Node{}).Order("id").Pluck("id", &gotNodes).Error; err != nil {
					t.Fatalf("read nodes: %v", err)
				}
				var gotLinks []policyLinkID
				if err := db.Table("policy_nodes").Select("policy_id, node_id").Order("node_id").Scan(&gotLinks).Error; err != nil {
					t.Fatalf("read policy links: %v", err)
				}
				var gotTasks, gotAlerts []associationID
				if err := db.Table("tasks").Select("id, node_id").Order("id").Scan(&gotTasks).Error; err != nil {
					t.Fatalf("read tasks: %v", err)
				}
				if err := db.Table("alerts").Select("id, node_id").Order("id").Scan(&gotAlerts).Error; err != nil {
					t.Fatalf("read alerts: %v", err)
				}
				if !reflect.DeepEqual(gotNodes, wantNodes) || !reflect.DeepEqual(gotLinks, wantLinks) || !reflect.DeepEqual(gotTasks, wantTasks) || !reflect.DeepEqual(gotAlerts, wantAlerts) {
					t.Fatalf("identities differ:\n nodes got %v want %v\n links got %v want %v\n tasks got %v want %v\n alerts got %v want %v", gotNodes, wantNodes, gotLinks, wantLinks, gotTasks, wantTasks, gotAlerts, wantAlerts)
				}
			}

			r := gin.New()
			handler := NewNodeHandler(db, nil, nodePkg.NewNodeService(gormrepo.NewNodeRepository(db)))
			r.POST("/nodes/batch-delete", func(c *gin.Context) {
				c.Set("role", "admin")
				c.Next()
			}, handler.BatchDelete)
			payload := fmt.Sprintf(`{"ids":[%d,%d,999,%d]}`, nodeIDs[0], nodeIDs[1], nodeIDs[0])
			request := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/nodes/batch-delete", strings.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				resp := httptest.NewRecorder()
				r.ServeHTTP(resp, req)
				return resp
			}

			const callbackName = "test_node_batch_delete_after_sql"
			const injectedMessage = "synthetic node delete failure"
			observedDelete := false
			if err := db.Callback().Delete().After("gorm:delete").Register(callbackName, func(tx *gorm.DB) {
				if tx.Statement.Schema != nil && tx.Statement.Schema.Table == "nodes" && tx.Error == nil && tx.RowsAffected == 2 && tx.Statement.SQL.Len() > 0 {
					observedDelete = true
					_ = tx.AddError(fmt.Errorf("%s", injectedMessage))
				}
			}); err != nil {
				t.Fatalf("register node deletion failure: %v", err)
			}
			callbackInstalled := true
			t.Cleanup(func() {
				if callbackInstalled {
					if err := db.Callback().Delete().Remove(callbackName); err != nil {
						t.Errorf("remove node deletion failure: %v", err)
					}
				}
			})

			// A frozen source node is provenance. Deleting it must remain possible
			// after the producing task has moved to another node.
			now := time.Now().UTC()
			assetRepo := model.BackupRepository{ID: strings.Repeat("a", 32), ProviderKind: "rsync", DisplayName: "retained", VersionMode: "full_copy_tree", Status: "offline", CapabilityRevision: 1, CapabilitiesJSON: "{}", ImmutabilityLevel: "xirang_managed"}
			if err := db.Create(&assetRepo).Error; err != nil {
				t.Fatalf("create asset repository: %v", err)
			}
			makePoint := func(id string, taskID, snapshotNode uint, state string) model.RecoveryPoint {
				t.Helper()
				point := model.RecoveryPoint{ID: id, RepositoryID: assetRepo.ID, ProducingTaskID: &taskID, ProducingNodeIDSnapshot: snapshotNode, LineageJSON: "{}", Semantics: "xirang_manifest", State: state, ConsistencyJSON: "{}", FidelityJSON: "{}", CapabilityRevision: 1, CapabilitiesJSON: "{}", ImmutabilityLevel: "xirang_managed", PhysicalAvailability: "offline", HoldState: "none"}
				if err := db.Create(&point).Error; err != nil {
					t.Fatalf("create point: %v", err)
				}
				return point
			}
			moved := makePoint(strings.Repeat("b", 32), tasks[2].ID, nodeIDs[0], "committed")
			retained := makePoint(strings.Repeat("c", 32), tasks[1].ID, nodeIDs[1], "committed")
			if err := db.Model(&model.Task{}).Where("id = ?", tasks[1].ID).Update("archived_at", now).Error; err != nil {
				t.Fatalf("archive task: %v", err)
			}
			blocked := request()
			if blocked.Code != http.StatusConflict || !strings.Contains(blocked.Body.String(), retained.ID) || !strings.Contains(blocked.Body.String(), fmt.Sprintf(`"task_id":%d`, tasks[1].ID)) || !strings.Contains(blocked.Body.String(), fmt.Sprintf(`"node_id":%d`, nodeIDs[1])) {
				t.Fatalf("retained point batch conflict: %d %s", blocked.Code, blocked.Body.String())
			}
			assertIdentities(nodeIDs, links, tasks, alerts)
			var unchanged model.RecoveryPoint
			if err := db.First(&unchanged, "id = ?", retained.ID).Error; err != nil || unchanged.PointRevision != retained.PointRevision || unchanged.ProducingTaskID == nil || *unchanged.ProducingTaskID != tasks[1].ID {
				t.Fatalf("conflict changed point: %+v, %v", unchanged, err)
			}
			adminSingle := gin.New()
			adminSingle.DELETE("/nodes/:id", func(c *gin.Context) { c.Set("role", "admin"); c.Next() }, handler.Delete)
			adminResponse := httptest.NewRecorder()
			adminSingle.ServeHTTP(adminResponse, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/nodes/%d", nodeIDs[1]), nil))
			if adminResponse.Code != http.StatusConflict || !strings.Contains(adminResponse.Body.String(), retained.ID) {
				t.Fatalf("single retained point conflict: %d %s", adminResponse.Code, adminResponse.Body.String())
			}
			single := gin.New()
			single.DELETE("/nodes/:id", func(c *gin.Context) { c.Set("role", "operator"); c.Next() }, handler.Delete)
			operatorResponse := httptest.NewRecorder()
			single.ServeHTTP(operatorResponse, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/nodes/%d", nodeIDs[1]), nil))
			if operatorResponse.Code != http.StatusConflict || strings.Contains(operatorResponse.Body.String(), retained.ID) || strings.Contains(operatorResponse.Body.String(), "task_id") {
				t.Fatalf("operator conflict disclosure: %d %s", operatorResponse.Code, operatorResponse.Body.String())
			}
			if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", retained.ID).Update("state", "failed").Error; err != nil {
				t.Fatalf("finish point: %v", err)
			}
			activeRun := model.TaskRun{TaskID: tasks[1].ID, NodeIDSnapshot: nodeIDs[1], TriggerType: "manual", Status: model.TaskRunStatusRunning}
			if err := db.Create(&activeRun).Error; err != nil {
				t.Fatalf("create active run: %v", err)
			}
			blocked = request()
			if blocked.Code != http.StatusConflict || !strings.Contains(blocked.Body.String(), "active_task_run") {
				t.Fatalf("active run batch conflict: %d %s", blocked.Code, blocked.Body.String())
			}
			assertIdentities(nodeIDs, links, tasks, alerts)
			if err := db.Model(&model.TaskRun{}).Where("id = ?", activeRun.ID).Update("status", model.TaskRunStatusFailed).Error; err != nil {
				t.Fatalf("finish run: %v", err)
			}
			drillRun := model.TaskRun{TaskID: tasks[2].ID, NodeIDSnapshot: nodeIDs[2], TriggerType: "drill", Status: model.TaskRunStatusRunning}
			if err := db.Create(&drillRun).Error; err != nil {
				t.Fatalf("create drill run: %v", err)
			}
			drill := model.RestoreDrillEvidence{PolicyID: policy.ID, TaskID: tasks[2].ID, TaskRunID: drillRun.ID, SandboxNodeID: nodeIDs[1], SandboxPath: "/tmp/drill", Status: model.TaskRunStatusRunning}
			if err := db.Create(&drill).Error; err != nil {
				t.Fatalf("create drill evidence: %v", err)
			}
			blocked = request()
			if blocked.Code != http.StatusConflict || !strings.Contains(blocked.Body.String(), "active_drill") {
				t.Fatalf("active drill batch conflict: %d %s", blocked.Code, blocked.Body.String())
			}
			assertIdentities(nodeIDs, links, tasks, alerts)
			if err := db.Model(&model.RestoreDrillEvidence{}).Where("id = ?", drill.ID).Update("status", model.TaskRunStatusFailed).Error; err != nil {
				t.Fatalf("finish drill evidence: %v", err)
			}
			if err := db.Model(&model.TaskRun{}).Where("id = ?", drillRun.ID).Update("status", model.TaskRunStatusFailed).Error; err != nil {
				t.Fatalf("finish drill run: %v", err)
			}
			requester := seedStepUpUser(t, db, "node-delete-plan-requester", "admin")
			digest := strings.Repeat("d", 64)
			plan := model.BackupAssetRecoveryPlan{
				ID: strings.Repeat("d", 32), RequesterID: requester.ID, Endpoint: "recovery", IdempotencyKeyDigest: digest,
				RepositoryID: assetRepo.ID, RecoveryPointID: moved.ID, SourceRevisionDigest: digest, SourceRevisionKind: "immutable",
				ImmutableLocatorDigest: digest, ImmutableManifestDigest: digest, CatalogGenerationID: strings.Repeat("e", 32),
				TargetMode: "isolated", TargetNodeID: nodeIDs[1], TargetRootID: "root", RootLocatorDigest: digest, PathDigest: digest,
				TargetBaseRevision: "1", CredentialScopeRevision: "1", RootRevision: "1", FilesystemRevision: "1",
				SelectionDigest: digest, BindingDigest: digest, CapabilityRevision: "1", ConflictPolicy: "fail_on_conflict",
				OperationSetDigest: digest, DeleteSetDigest: "3f5a5d5213612b170da6ce2f2f90775a31d4e40269bb785042589af64011b7cf",
				SecurityDecision: "allow_clean", SecurityDecisionDigest: digest, SecurityFindingSetDigest: digest,
				SecurityPolicyRevision: "1", PreflightRevision: "1", PreflightExpiresAt: now.Add(time.Hour), State: "expired",
				CreatedAt: now, UpdatedAt: now,
			}
			if err := db.Create(&plan).Error; err != nil {
				t.Fatalf("create expired recovery plan: %v", err)
			}
			blocked = request()
			if blocked.Code != http.StatusConflict || !strings.Contains(blocked.Body.String(), "recovery_plan") {
				t.Fatalf("recovery plan batch conflict: %d %s", blocked.Code, blocked.Body.String())
			}
			assertIdentities(nodeIDs, links, tasks, alerts)
			if err := db.Delete(&plan).Error; err != nil {
				t.Fatalf("remove recovery plan: %v", err)
			}

			resp := request()
			if !observedDelete {
				t.Fatal("node delete callback did not observe successful SQL affecting two rows")
			}
			var failure struct {
				Code    int             `json:"code"`
				Message string          `json:"message"`
				Data    json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &failure); err != nil {
				t.Fatalf("decode failure response: %v", err)
			}
			if resp.Code != http.StatusInternalServerError || failure.Code != http.StatusInternalServerError || failure.Message != "服务器内部错误" || string(failure.Data) != "null" || strings.Contains(resp.Body.String(), injectedMessage) {
				t.Fatalf("unexpected failure response: status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertIdentities(nodeIDs, links, tasks, alerts)

			if err := db.Callback().Delete().Remove(callbackName); err != nil {
				t.Fatalf("remove node deletion failure: %v", err)
			}
			callbackInstalled = false
			resp = request()
			var success struct {
				Data struct {
					Deleted     int    `json:"deleted"`
					NotFoundIDs []uint `json:"not_found_ids"`
				} `json:"data"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &success); err != nil {
				t.Fatalf("decode success response: %v", err)
			}
			if resp.Code != http.StatusOK || success.Data.Deleted != 2 || !reflect.DeepEqual(success.Data.NotFoundIDs, []uint{999}) {
				t.Fatalf("unexpected success response: status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertIdentities(nodeIDs[2:], links[2:], tasks[2:], alerts[2:])
			var movedAfter model.RecoveryPoint
			if err := db.First(&movedAfter, "id = ?", moved.ID).Error; err != nil || movedAfter.ProducingTaskID == nil || *movedAfter.ProducingTaskID != tasks[2].ID || movedAfter.PointRevision != moved.PointRevision {
				t.Fatalf("moved task point changed after source node deletion: %+v, %v", movedAfter, err)
			}
		})
	}
}

func TestNodeMigrateReturnsInternalErrorWhenPolicyLookupFails(t *testing.T) {
	db := openNodeHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}); err != nil {
		t.Fatalf("初始化节点表失败: %v", err)
	}

	source := model.Node{Name: "source-node", Host: "10.0.0.21", Port: 22, Username: "root", AuthType: "password", Password: "FAKE_NODE_PASSWORD_FOR_TEST_ONLY", BackupDir: "/backup/source"}
	target := model.Node{Name: "target-node", Host: "10.0.0.22", Port: 22, Username: "root", AuthType: "password", Password: "FAKE_NODE_PASSWORD_FOR_TEST_ONLY", BackupDir: "/backup/target"}
	if err := db.Create(&source).Error; err != nil {
		t.Fatalf("创建源节点失败: %v", err)
	}
	if err := db.Create(&target).Error; err != nil {
		t.Fatalf("创建目标节点失败: %v", err)
	}

	r := gin.New()
	handler := NewNodeHandler(db, nil, nodePkg.NewNodeService(gormrepo.NewNodeRepository(db)))
	r.POST("/nodes/:id/migrate", func(c *gin.Context) {
		c.Set("role", "admin")
		c.Next()
	}, handler.Migrate)

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/nodes/%d/migrate", source.ID), strings.NewReader(fmt.Sprintf(`{"targetNodeId":%d}`, target.ID)))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusInternalServerError {
		t.Fatalf("期望策略查询失败返回 500，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	var envelope Response
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if envelope.Code != http.StatusInternalServerError {
		t.Fatalf("期望标准错误信封，实际: %+v", envelope)
	}
}

func TestNodeMigratePreflightReturnsInternalErrorWhenPolicyLookupFails(t *testing.T) {
	db := openNodeHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}); err != nil {
		t.Fatalf("初始化节点表失败: %v", err)
	}

	source := model.Node{Name: "source-node", Host: "10.0.0.21", Port: 22, Username: "root", AuthType: "password", Password: "FAKE_NODE_PASSWORD_FOR_TEST_ONLY", BackupDir: "/backup/source"}
	target := model.Node{Name: "target-node", Host: "10.0.0.22", Port: 22, Username: "root", AuthType: "password", Password: "FAKE_NODE_PASSWORD_FOR_TEST_ONLY", BackupDir: "/backup/target"}
	if err := db.Create(&source).Error; err != nil {
		t.Fatalf("创建源节点失败: %v", err)
	}
	if err := db.Create(&target).Error; err != nil {
		t.Fatalf("创建目标节点失败: %v", err)
	}

	r := gin.New()
	handler := NewNodeHandler(db, nil, nodePkg.NewNodeService(gormrepo.NewNodeRepository(db)))
	r.POST("/nodes/:id/migrate-preflight", func(c *gin.Context) {
		c.Set("role", "admin")
		c.Next()
	}, handler.MigratePreflight)

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/nodes/%d/migrate-preflight", source.ID), strings.NewReader(fmt.Sprintf(`{"targetNodeId":%d}`, target.ID)))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)

	if resp.Code != http.StatusInternalServerError {
		t.Fatalf("预检策略查询失败期望返回 500，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}
	var envelope Response
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if envelope.Code != http.StatusInternalServerError {
		t.Fatalf("期望标准错误信封，实际: %+v", envelope)
	}
}

func TestMigrationPreflightAuditDoesNotCopyDiagnosticHostOrPath(t *testing.T) {
	db := openNodeHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.PolicyNode{}, &model.Task{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}
	source := model.Node{Name: "source-audit-node", Host: "10.91.0.1", Port: 22, Username: "root", AuthType: "password", BackupDir: "source-audit-node"}
	target := model.Node{Name: "target-audit-node", Host: "10.91.0.2", Port: 22, Username: "root", AuthType: "password", Password: "", BackupDir: "target-audit-node"}
	if err := db.Create(&source).Error; err != nil {
		t.Fatalf("创建源节点失败: %v", err)
	}
	if err := db.Create(&target).Error; err != nil {
		t.Fatalf("创建目标节点失败: %v", err)
	}
	policy := model.Policy{Name: "preflight-policy", SourcePath: "/very/sensitive/source/path", TargetPath: "/backup/target", Enabled: true}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: source.ID}).Error; err != nil {
		t.Fatalf("创建策略节点关联失败: %v", err)
	}
	if err := db.Create(&model.Task{Name: "preflight-task", NodeID: source.ID, PolicyID: &policy.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: "/very/sensitive/source/path", RsyncTarget: "/tmp/not-used", Status: "pending"}).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	r := gin.New()
	handler := NewNodeHandler(db, nil, nodePkg.NewNodeService(gormrepo.NewNodeRepository(db)))
	r.POST("/nodes/:id/migrate-preflight", func(c *gin.Context) {
		c.Set("userID", uint(101))
		c.Set("username", "alice")
		c.Set("role", "admin")
		handler.MigratePreflight(c)
	})

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/nodes/%d/migrate-preflight", source.ID), strings.NewReader(fmt.Sprintf(`{"targetNodeId":%d}`, target.ID)))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("预检认证失败仍应返回结构化 200，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}

	var events []model.CredentialAuditEvent
	if err := db.Where("action = ?", "node_migration.preflight").Find(&events).Error; err != nil {
		t.Fatalf("应写入 node_migration.preflight 审计事件: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("源和目标应分别审计，实际: %d", len(events))
	}
	auditedNodes := make(map[uint]bool)
	for _, event := range events {
		if event.Purpose != sshutil.PurposeNodeMigration || event.Outcome != credentialaudit.OutcomeBlocked || event.NodeID == nil ||
			(*event.NodeID != source.ID && *event.NodeID != target.ID) || auditedNodes[*event.NodeID] {
			t.Fatalf("migration preflight audit event 不符合预期: %+v", event)
		}
		auditedNodes[*event.NodeID] = true
		for _, forbidden := range []string{"10.91.0.", "target-audit-node", "source-audit-node", "/very/sensitive/source/path", "FAKE_", "SSH 连接目标节点失败"} {
			if strings.Contains(event.Metadata, forbidden) || strings.Contains(event.ErrorMessage, forbidden) {
				t.Fatalf("preflight audit 不应复制诊断主机/路径/证据 %q: metadata=%s error=%s", forbidden, event.Metadata, event.ErrorMessage)
			}
		}
		var metadata map[string]any
		if err := json.Unmarshal([]byte(event.Metadata), &metadata); err != nil {
			t.Fatalf("metadata json: %v", err)
		}
		if metadata["source_node_id"] == nil || metadata["target_node_id"] == nil || metadata["policy_count"] == nil || metadata["check_count"] == nil || metadata["failure_count"] == nil || metadata["stage"] != "complete" {
			t.Fatalf("preflight audit metadata 缺少安全字段: %#v", metadata)
		}
	}
}

func TestMigrationPreflightResponseSanitizesDiagnosticFields(t *testing.T) {
	db := openNodeHandlerTestDB(t)
	if err := db.AutoMigrate(&model.Node{}, &model.Policy{}, &model.PolicyNode{}, &model.Task{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatalf("初始化测试数据表失败: %v", err)
	}
	source := model.Node{Name: "source-response-node", Host: "source-db.example.internal", Port: 22, Username: "root", AuthType: "password", Password: "FAKE_SOURCE_PASSWORD_FOR_TEST_ONLY", BackupDir: "source-response-node"}
	target := model.Node{Name: "target-response-node", Host: "10.92.0.2", Port: 22, Username: "root", AuthType: "password", Password: "", BackupDir: "target-response-node"}
	if err := db.Create(&source).Error; err != nil {
		t.Fatalf("创建源节点失败: %v", err)
	}
	if err := db.Create(&target).Error; err != nil {
		t.Fatalf("创建目标节点失败: %v", err)
	}
	policy := model.Policy{Name: "response-policy", SourcePath: "/sensitive/include/source", TargetPath: "/backup/target", Enabled: true}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: source.ID}).Error; err != nil {
		t.Fatalf("创建策略节点关联失败: %v", err)
	}
	if err := db.Create(&model.Task{Name: "response-task", NodeID: source.ID, PolicyID: &policy.ID, Source: "policy", ExecutorType: "rsync", RsyncSource: "/sensitive/include/source", RsyncTarget: "/tmp/not-used", Status: "pending"}).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	r := gin.New()
	handler := NewNodeHandler(db, nil, nodePkg.NewNodeService(gormrepo.NewNodeRepository(db)))
	r.POST("/nodes/:id/migrate-preflight", func(c *gin.Context) {
		c.Set("userID", uint(101))
		c.Set("username", "alice")
		c.Set("role", "admin")
		handler.MigratePreflight(c)
	})

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/nodes/%d/migrate-preflight", source.ID), strings.NewReader(fmt.Sprintf(`{"targetNodeId":%d}`, target.ID)))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("预检认证失败仍应返回结构化 200，实际: %d，响应: %s", resp.Code, resp.Body.String())
	}

	var envelope struct {
		Code int                      `json:"code"`
		Data MigratePreflightResponse `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if envelope.Code != http.StatusOK {
		t.Fatalf("响应信封不符合预期: %+v", envelope)
	}
	if envelope.Data.SourceNode.Host != "[HOST_REDACTED]" || envelope.Data.TargetNode.Host != "[HOST_REDACTED]" {
		t.Fatalf("host 字段应保留但脱敏: %+v", envelope.Data)
	}
	if len(envelope.Data.Policies) != 1 || envelope.Data.Policies[0].SourcePath != "[PATH_REDACTED]" {
		t.Fatalf("policy sourcePath 字段应保留但脱敏: %+v", envelope.Data.Policies)
	}
	body := resp.Body.String()
	for _, forbidden := range []string{"source-db.example.internal", "10.92.0.2", "/sensitive/include/source", "FAKE_SOURCE_PASSWORD_FOR_TEST_ONLY", "no supported methods"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("preflight 响应泄漏 %q: %s", forbidden, body)
		}
	}
	if !strings.Contains(body, "SSH 连接目标节点失败") || !strings.Contains(body, "SSH 认证失败") {
		t.Fatalf("preflight 响应应保留有用的通用失败分类: %s", body)
	}
}

func TestPreflightAuditOutcomeClassifiesSSHFailureAsBlocked(t *testing.T) {
	checks := []PreflightCheckItem{
		{Name: "ssh", Status: "fail", Message: "SSH 连接目标节点失败: FAKE_PASSWORD_FOR_TEST_ONLY"},
		{Name: "disk", Status: "skip"},
	}
	if got := preflightAuditOutcome(checks); got != credentialaudit.OutcomeBlocked {
		t.Fatalf("ssh failure 应归类为 blocked，got %s", got)
	}
}

func TestParseDiskProbeAcceptsFullUsage(t *testing.T) {
	used, total, ok := sshutil.ParseDiskProbe("100G 100G")
	if !ok {
		t.Fatalf("期望 100%% 磁盘占用可被解析")
	}
	if used != 100 || total != 100 {
		t.Fatalf("解析结果不符合预期，used=%d total=%d", used, total)
	}
}

func TestNodeUpdateResponseUsesNestedNodeAndOptionalWarning(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_NODE_UPDATE_DATA_KEY_32_BYTES")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)

	const password = "FAKE_NODE_UPDATE_PASSWORD_FOR_TEST_ONLY"
	const warning = "备份目录标识已更改，已有备份数据不会自动迁移"
	stringPtr := func(value string) *string { return &value }
	tests := []struct {
		name       string
		oldDir     string
		requestDir *string
		wantDir    string
		wantWarn   bool
	}{
		{name: "omitted", oldDir: "original", wantDir: "original"},
		{name: "empty", oldDir: "original", requestDir: stringPtr(""), wantDir: "original"},
		{name: "whitespace only", oldDir: "original", requestDir: stringPtr(" \t\u3000"), wantDir: "original"},
		{name: "same identifier", oldDir: "original", requestDir: stringPtr("original"), wantDir: "original"},
		{name: "same identifier with whitespace", oldDir: " original ", requestDir: stringPtr(" original "), wantDir: " original "},
		{name: "changed identifier", oldDir: "original", requestDir: stringPtr("updated"), wantDir: "updated", wantWarn: true},
		{name: "added whitespace", oldDir: "original", requestDir: stringPtr(" original "), wantDir: " original ", wantWarn: true},
		{name: "removed whitespace", oldDir: " original ", requestDir: stringPtr("original"), wantDir: "original", wantWarn: true},
		{name: "legacy empty identifier", oldDir: "", requestDir: stringPtr("updated"), wantDir: "updated", wantWarn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := openNodeHandlerTestDB(t)
			if err := db.AutoMigrate(&model.Node{}, &model.SSHKey{}); err != nil {
				t.Fatalf("初始化节点更新测试表失败: %v", err)
			}
			node := model.Node{
				Name: "node-update-before", Host: "10.0.0.31", Port: 22,
				Username: "root", AuthType: "password", Password: password,
				BackupDir: tt.oldDir, Status: "offline",
			}
			if err := db.Create(&node).Error; err != nil {
				t.Fatalf("创建节点失败: %v", err)
			}

			router := gin.New()
			handler := NewNodeHandler(db, nil, nodePkg.NewNodeService(gormrepo.NewNodeRepository(db)))
			router.PUT("/nodes/:id", handler.Update)
			body := map[string]interface{}{
				"name": "node-update-after", "host": "10.0.0.32", "port": 22,
				"username": "root", "auth_type": "password", "password": password,
			}
			if tt.requestDir != nil {
				body["backup_dir"] = *tt.requestDir
			}
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("编码节点更新请求失败: %v", err)
			}
			req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/nodes/%d", node.ID), bytes.NewReader(encoded))
			req.Header.Set("Content-Type", "application/json")
			resp := httptest.NewRecorder()
			router.ServeHTTP(resp, req)
			if resp.Code != http.StatusOK {
				t.Fatalf("节点更新期望 200，实际 status=%d body=%s", resp.Code, resp.Body.String())
			}

			var envelope struct {
				Code int                        `json:"code"`
				Data map[string]json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("解析节点更新响应失败: %v", err)
			}
			if envelope.Code != http.StatusOK {
				t.Fatalf("节点更新响应 code 不符合预期: %d", envelope.Code)
			}
			var updated model.Node
			if err := json.Unmarshal(envelope.Data["node"], &updated); err != nil {
				t.Fatalf("解析响应 data.node 失败: %v", err)
			}
			if updated.ID != node.ID || updated.Name != "node-update-after" || updated.BackupDir != tt.wantDir {
				t.Fatalf("响应 data.node 未包含更新后的节点: %+v", updated)
			}
			gotWarning, exists := envelope.Data["warning"]
			if tt.wantWarn {
				var got string
				if !exists || json.Unmarshal(gotWarning, &got) != nil || got != warning {
					t.Fatalf("响应 warning 不符合预期，want=%q got=%s", warning, gotWarning)
				}
			} else if exists {
				t.Fatalf("响应不应包含 warning，got=%s", gotWarning)
			}
			if strings.Contains(resp.Body.String(), password) || updated.Password != "" || updated.PrivateKey != "" {
				t.Fatalf("节点更新响应泄漏敏感凭据: %s", resp.Body.String())
			}
		})
	}
}

func TestNodeUpdateRejectsBlankBackupDirForLegacyEmptyIdentifier(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_NODE_UPDATE_DATA_KEY_32_BYTES")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)

	tests := []struct {
		name      string
		include   bool
		backupDir string
	}{
		{name: "omitted"},
		{name: "empty", include: true},
		{name: "whitespace only", include: true, backupDir: " \t\u3000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := openNodeHandlerTestDB(t)
			if err := db.AutoMigrate(&model.Node{}, &model.SSHKey{}); err != nil {
				t.Fatalf("初始化节点更新测试表失败: %v", err)
			}
			node := model.Node{
				Name: "node-update-before", Host: "10.0.0.31", Port: 22,
				Username: "root", AuthType: "password", Password: "FAKE_NODE_UPDATE_PASSWORD_FOR_TEST_ONLY",
				BackupDir: "", Status: "offline",
			}
			if err := db.Create(&node).Error; err != nil {
				t.Fatalf("创建节点失败: %v", err)
			}

			router := gin.New()
			handler := NewNodeHandler(db, nil, nodePkg.NewNodeService(gormrepo.NewNodeRepository(db)))
			router.PUT("/nodes/:id", handler.Update)
			body := map[string]interface{}{
				"name": "node-update-after", "host": "10.0.0.32", "port": 22,
				"username": "root", "auth_type": "password",
			}
			if tt.include {
				body["backup_dir"] = tt.backupDir
			}
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("编码节点更新请求失败: %v", err)
			}
			req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/nodes/%d", node.ID), bytes.NewReader(encoded))
			req.Header.Set("Content-Type", "application/json")
			resp := httptest.NewRecorder()
			router.ServeHTTP(resp, req)
			if resp.Code != http.StatusBadRequest {
				t.Fatalf("节点更新期望 400，实际 status=%d body=%s", resp.Code, resp.Body.String())
			}
			var stored model.Node
			if err := db.First(&stored, node.ID).Error; err != nil {
				t.Fatalf("查询节点失败: %v", err)
			}
			if stored.BackupDir != "" {
				t.Fatalf("节点的备份目录标识应保持为空，实际 %q", stored.BackupDir)
			}
		})
	}
}
