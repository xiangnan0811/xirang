package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func TestOverviewMultinodeScopeBeforeAggregationAndLimits(t *testing.T) {
	for _, engine := range []struct {
		name string
		open func(*testing.T) *gorm.DB
	}{{"sqlite", openHealthIncidentTimelineTestDB}, {"postgres", openBackupHealthPostgresTestDB}} {
		t.Run(engine.name, func(t *testing.T) { testOverviewMultinodeScopeBeforeAggregationAndLimits(t, engine.open(t)) })
	}
}

func testOverviewMultinodeScopeBeforeAggregationAndLimits(t *testing.T, db *gorm.DB) {
	migrateHealthIncidentTimelineTables(t, db)
	if err := db.AutoMigrate(&model.User{}, &model.TaskTrafficSample{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	nodes := []model.Node{{Name: "primary", Host: "a", Username: "root", BackupDir: "a"}, {Name: "secondary", Host: "b", Username: "root", BackupDir: "b"}}
	for i := range nodes {
		if err := db.Create(&nodes[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	const userID = uint(42)
	if err := db.Create(&model.User{ID: userID, Username: "multinode-overview", Role: "operator", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{UserID: userID, NodeID: nodes[0].ID}).Error; err != nil {
		t.Fatal(err)
	}
	tasks := []model.Task{
		{Name: "visible legacy", NodeID: nodes[0].ID, ExecutorType: "rsync"},
		{Name: "current source", NodeID: nodes[0].ID, ExecutorType: "composed", BackupSourcesJSON: fmt.Sprintf(`{"version":2,"sources":[{"id":"files","kind":"files","node_id":%d,"path":"/srv/data","output":"files"}]}`, nodes[1].ID)},
		{Name: "historical source", NodeID: nodes[0].ID, ExecutorType: "rsync"},
	}
	for i := range tasks {
		if err := db.Create(&tasks[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.TaskBackupSourceNode{TaskID: tasks[1].ID, NodeID: nodes[1].ID}).Error; err != nil {
		t.Fatal(err)
	}
	for i := range tasks {
		at := now.Add(time.Duration(i-4) * time.Minute)
		run := model.TaskRun{TaskID: tasks[i].ID, NodeIDSnapshot: nodes[0].ID, ExecutorTypeSnapshot: tasks[i].ExecutorType, TriggerType: "manual", Status: "failed", StartedAt: &at, FinishedAt: &at, CreatedAt: at, UpdatedAt: at}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if err := db.Create(&model.TaskRunSourceNode{RunID: run.ID, NodeID: nodes[1].ID}).Error; err != nil {
				t.Fatal(err)
			}
		}
		fact := model.BackupCompletion{TaskID: &tasks[i].ID, TaskRunID: &run.ID, NodeID: nodes[0].ID, EvidenceStatus: model.BackupCompletionEvidenceVerified, CompletedAt: at}
		if err := db.Create(&fact).Error; err != nil {
			t.Fatal(err)
		}
		sample := model.TaskTrafficSample{TaskID: tasks[i].ID, NodeID: nodes[0].ID, RunStartedAt: at, SampledAt: at, ThroughputMbps: float64(i+1) * 10}
		if err := db.Create(&sample).Error; err != nil {
			t.Fatal(err)
		}
		alert := model.Alert{NodeID: nodes[0].ID, TaskID: &tasks[i].ID, TaskRunID: &run.ID, Status: "open", Severity: "warning", TriggeredAt: at}
		if err := db.Create(&alert).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.AlertDelivery{AlertID: alert.ID, Status: "failed", CreatedAt: at}).Error; err != nil {
			t.Fatal(err)
		}
		running := model.TaskRun{TaskID: tasks[i].ID, NodeIDSnapshot: nodes[0].ID, ExecutorTypeSnapshot: tasks[i].ExecutorType, TriggerType: "manual", Status: "running", CreatedAt: now.AddDate(0, 0, -8)}
		if err := db.Create(&running).Error; err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if err := db.Create(&model.TaskRunSourceNode{RunID: running.ID, NodeID: nodes[1].ID}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.Create(&model.Alert{NodeID: nodes[0].ID, Status: "open", Severity: "warning", TriggeredAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	previousSampleCap, previousRunCap := trafficSampleCap, trafficTaskRunCap
	trafficSampleCap, trafficTaskRunCap = 1, 1
	t.Cleanup(func() { trafficSampleCap, trafficTaskRunCap = previousSampleCap, previousRunCap })
	check := func(want int, wantTrafficTruncated bool, wantAlerts int64) {
		t.Helper()
		resp, health := callBackupHealthAt(t, db, "operator", userID, func() time.Time { return now })
		if resp.Code != http.StatusOK {
			t.Fatalf("health status=%d %s", resp.Code, resp.Body.String())
		}
		var total int
		for _, point := range health.Data.Trend {
			total += point.Total
		}
		if total != want || len(health.Data.RecentRuns) != want {
			t.Fatalf("health total=%d recent=%+v want=%d", total, health.Data.RecentRuns, want)
		}
		if want == 1 && (health.Data.StaleNodes == nil || health.Data.Summary.HealthyNodes != 1) {
			t.Fatalf("visible completion omitted: %+v", health.Data)
		}
		handler := NewOverviewTrafficHandler(db, func() time.Time { return now })
		r := gin.New()
		r.GET("/traffic", func(c *gin.Context) {
			c.Set(middleware.CtxRole, "operator")
			c.Set(middleware.CtxUserID, userID)
			handler.Get(c)
		})
		response := httptest.NewRecorder()
		r.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/traffic", nil))
		var traffic struct {
			Data overviewTrafficResponse `json:"data"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &traffic) != nil {
			t.Fatalf("traffic status=%d %s", response.Code, response.Body.String())
		}
		var started, failed, samples int
		for _, point := range traffic.Data.Points {
			started += point.StartedCount
			failed += point.FailedCount
			samples += point.SampleCount
		}
		if started != 1 || failed != 1 || samples != 1 || traffic.Data.Truncated != wantTrafficTruncated {
			t.Fatalf("traffic=%+v", traffic.Data)
		}
		summary := NewTaskFailureSummaryHandler(db, func() time.Time { return now })
		assertTaskFailureSummary(t, performTaskFailureSummaryHandlerRequest(t, summary, "operator", userID, "/summary", nil), int64(want))
		r = gin.New()
		r.GET("/nodes/:id/summary", func(c *gin.Context) {
			c.Set(middleware.CtxRole, "operator")
			c.Set(middleware.CtxUserID, userID)
			NewNodeSummaryHandler(db).Get(c)
		})
		response = httptest.NewRecorder()
		r.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/nodes/%d/summary", nodes[0].ID), nil))
		var result struct {
			Data nodeSummaryResponse `json:"data"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Data.OpenAlerts != wantAlerts || result.Data.RunningTasks != int64(want) {
			t.Fatalf("node summary=%s", response.Body.String())
		}
		incident := NewHealthIncidentTimelineHandler(db)
		owned := []uint{nodes[0].ID}
		if want == 3 {
			owned = append(owned, nodes[1].ID)
		}
		alerts, err := incident.recentAlerts(db, now.Add(-time.Hour), owned, true, userID)
		if err != nil || int64(len(alerts)) != wantAlerts {
			t.Fatalf("timeline alerts=%+v err=%v", alerts, err)
		}
		deliveries, err := incident.recentDeliveryFailures(db, now.Add(-time.Hour), owned, true, userID)
		if err != nil || len(deliveries) != want {
			t.Fatalf("timeline deliveries=%+v err=%v", deliveries, err)
		}
	}
	check(1, false, 2)
	if err := db.Create(&model.NodeOwner{UserID: userID, NodeID: nodes[1].ID}).Error; err != nil {
		t.Fatal(err)
	}
	check(3, true, 4)
	if err := db.Where("user_id = ? AND node_id = ?", userID, nodes[1].ID).Delete(&model.NodeOwner{}).Error; err != nil {
		t.Fatal(err)
	}
	check(1, false, 2)
}

func TestHealthIncidentImpactMultinodeFiltersAndDeduplicatesBeforeCap(t *testing.T) {
	for _, engine := range []struct {
		name string
		open func(*testing.T) *gorm.DB
	}{{"sqlite", openHealthIncidentTimelineTestDB}, {"postgres", openBackupHealthPostgresTestDB}} {
		t.Run(engine.name, func(t *testing.T) {
			testHealthIncidentImpactMultinodeFiltersAndDeduplicatesBeforeCap(t, engine.open(t))
		})
	}
}

func testHealthIncidentImpactMultinodeFiltersAndDeduplicatesBeforeCap(t *testing.T, db *gorm.DB) {
	migrateHealthIncidentTimelineTables(t, db)
	key := model.SSHKey{Name: "disabled", Username: "root", PrivateKey: "test", Fingerprint: "impact-multi", Disabled: true}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	nodes := []model.Node{{Name: "primary", Host: "a", Username: "root", BackupDir: "a"}, {Name: "impacted", Host: "b", Username: "root", BackupDir: "b", AuthType: "key", SSHKeyID: &key.ID}, {Name: "unowned", Host: "c", Username: "root", BackupDir: "c"}}
	for i := range nodes {
		if err := db.Create(&nodes[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.User{ID: 42, Username: "multinode-impact", Role: "operator", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes[:2] {
		if err := db.Create(&model.NodeOwner{UserID: 42, NodeID: node.ID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	hidden := make([]model.Task, maxHealthIncidentSourceRows+1)
	for i := range hidden {
		hidden[i] = model.Task{Name: fmt.Sprintf("hidden-%d", i), NodeID: nodes[0].ID, ExecutorType: "local"}
	}
	if err := db.CreateInBatches(&hidden, 100).Error; err != nil {
		t.Fatal(err)
	}
	refs := make([]model.TaskBackupSourceNode, 0, 2*len(hidden))
	for _, task := range hidden {
		for _, n := range nodes[1:] {
			refs = append(refs, model.TaskBackupSourceNode{TaskID: task.ID, NodeID: n.ID})
		}
	}
	if err := db.CreateInBatches(&refs, 100).Error; err != nil {
		t.Fatal(err)
	}
	secondary := model.Task{Name: "secondary", NodeID: nodes[0].ID, ExecutorType: "local"}
	primary := model.Task{Name: "primary-and-source", NodeID: nodes[1].ID, ExecutorType: "local"}
	for _, task := range []*model.Task{&secondary, &primary} {
		if err := db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.TaskBackupSourceNode{TaskID: task.ID, NodeID: nodes[1].ID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	check := func(want int, truncated bool) {
		t.Helper()
		acc := newHealthIncidentAccumulator(time.Now())
		err := NewHealthIncidentTimelineHandler(db).addImpactFacts(db, acc, 42, []uint{nodes[0].ID, nodes[1].ID}, true)
		if err != nil || len(acc.impacts) != 1 || len(acc.impacts[0].Nodes) != 1 || len(acc.impacts[0].Nodes[0].TaskIDs) != want || acc.impactCap != truncated {
			t.Fatalf("impacts=%+v truncated=%t err=%v", acc.impacts, acc.impactCap, err)
		}
		ids := acc.impacts[0].Nodes[0].TaskIDs
		if ids[0] != secondary.ID || ids[1] != primary.ID {
			t.Fatalf("missing secondary or duplicate primary: %v", ids[:2])
		}
	}
	check(2, false)
	more := make([]model.Task, maxHealthIncidentSourceRows-1)
	for i := range more {
		more[i] = model.Task{Name: fmt.Sprintf("visible-%d", i), NodeID: nodes[1].ID, ExecutorType: "local"}
	}
	if err := db.CreateInBatches(&more, 100).Error; err != nil {
		t.Fatal(err)
	}
	check(maxHealthIncidentSourceRows, true)
}

func TestVisibleCompletionsPreserveRetainedHistory(t *testing.T) {
	db := openHealthIncidentTimelineTestDB(t)
	migrateHealthIncidentTimelineTables(t, db)
	now := time.Now().UTC()
	missingTask := uint(9001)
	oldRun := uint(9002)
	fact := model.BackupCompletion{TaskID: &missingTask, TaskRunID: &oldRun, NodeID: 1, EvidenceStatus: model.BackupCompletionEvidenceVerified, CompletedAt: now.Add(-time.Hour)}
	if err := db.Create(&fact).Error; err != nil {
		t.Fatal(err)
	}
	newTask := model.Task{NodeID: 1, Name: "hidden newest", ExecutorType: "local"}
	if err := db.Create(&newTask).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskBackupSourceNode{TaskID: newTask.ID, NodeID: 2}).Error; err != nil {
		t.Fatal(err)
	}
	newFact := model.BackupCompletion{TaskID: &newTask.ID, NodeID: 1, EvidenceStatus: model.BackupCompletionEvidenceVerified, CompletedAt: now}
	if err := db.Create(&newFact).Error; err != nil {
		t.Fatal(err)
	}
	facts, err := latestVisibleCompletions(db, []uint{1}, []uint{1})
	if err != nil || facts[1].ID != fact.ID {
		t.Fatalf("latest visible=%+v err=%v", facts, err)
	}
	if err := db.Create(&model.TaskRunSourceNode{RunID: oldRun, NodeID: 2}).Error; err != nil {
		t.Fatal(err)
	}
	facts, err = latestVisibleCompletions(db, []uint{1}, []uint{1})
	if err != nil || len(facts) != 0 {
		t.Fatalf("unowned retained run visible=%+v err=%v", facts, err)
	}
	facts, err = latestVisibleCompletions(db, []uint{1}, []uint{1, 2})
	if err != nil || facts[1].ID != newFact.ID {
		t.Fatalf("fully owned latest=%+v err=%v", facts, err)
	}
}

func TestOverviewDegradedPolicyIgnoresHiddenNewestRun(t *testing.T) {
	db := openBackupHealthTestDB(t)
	migrateBackupHealthTables(t, db)
	if err := db.AutoMigrate(&model.PolicyNode{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	user := model.User{Username: "policy-source-owner", Role: "operator", PasswordHash: "x"}
	node := model.Node{Name: "policy-primary", Host: "a", Username: "root", BackupDir: "a"}
	other := model.Node{Name: "policy-secondary", Host: "b", Username: "root", BackupDir: "b"}
	for _, row := range []any{&user, &node, &other} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.NodeOwner{UserID: user.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	policy := model.Policy{Name: "source-ranking", Enabled: true}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	visible := model.Task{Name: "policy-visible", NodeID: node.ID, ExecutorType: "rsync", PolicyID: &policy.ID}
	hidden := model.Task{Name: "policy-hidden", NodeID: node.ID, ExecutorType: "rsync", PolicyID: &policy.ID}
	for _, task := range []*model.Task{&visible, &hidden} {
		if err := db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.TaskBackupSourceNode{TaskID: hidden.ID, NodeID: other.ID}).Error; err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		at := now.Add(-time.Duration(i+2) * time.Minute)
		run := model.TaskRun{TaskID: visible.ID, NodeIDSnapshot: node.ID, ExecutorTypeSnapshot: "rsync", TriggerType: "manual", Status: "failed", CreatedAt: at}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
	}
	at := now.Add(-time.Minute)
	run := model.TaskRun{TaskID: hidden.ID, NodeIDSnapshot: node.ID, ExecutorTypeSnapshot: "rsync", TriggerType: "manual", Status: "success", CreatedAt: at}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	resp, result := callBackupHealthAt(t, db, "operator", user.ID, func() time.Time { return now })
	if resp.Code != http.StatusOK || result.Data.DegradedCount != 1 || result.Data.DegradedPolicies[0].ID != policy.ID {
		t.Fatalf("policy scope status=%d body=%s", resp.Code, resp.Body.String())
	}
}
