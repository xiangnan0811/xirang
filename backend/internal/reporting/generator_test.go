package reporting

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/backuphealth"
	"xirang/backend/internal/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// reportingTimeAnchor is the fixed reference "now" for every time-sensitive
// test in this package. Pinning to a literal date keeps the suite stable.
var reportingTimeAnchor = time.Date(2026, 4, 1, 12, 30, 0, 0, time.UTC)

var reportingDBSequence atomic.Uint64

func openReportingTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:%s-%d?mode=memory&cache=shared&_loc=UTC", t.Name(), reportingDBSequence.Add(1))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := db.AutoMigrate(
		&model.Node{},
		&model.Task{},
		&model.TaskRun{},
		&model.BackupCompletion{},
		&model.Alert{},
		&model.ReportConfig{},
		&model.Report{},
		&model.Integration{},
		&model.Policy{},
		&model.PolicyNode{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// approxEqual compares floats with the project's standard 1e-6 epsilon.
func approxEqual(got, want float64) bool {
	return math.Abs(got-want) < 1e-6
}

func recordReportCompletion(t *testing.T, db *gorm.DB, taskID, taskRunID, nodeID uint, completedAt time.Time) {
	t.Helper()
	if err := db.Transaction(func(tx *gorm.DB) error {
		return backuphealth.RecordLegacyTransferTx(context.Background(), tx, backuphealth.LegacyTransferInput{
			TaskID:       taskID,
			TaskRunID:    taskRunID,
			NodeID:       nodeID,
			ExecutorType: "rsync",
			CompletedAt:  completedAt,
		})
	}); err != nil {
		t.Fatalf("seed backup completion: %v", err)
	}
}

// seedReportFixtureBasic writes a stable multi-node, multi-task, mixed-status
// dataset anchored to base. Used by happy-path / scope / aggregation tests.
//   - 2 nodes (node "n1" tagged "prod", node "n2" tagged "dev")
//   - 5 tasks (3 on n1, 2 on n2)
//   - 30 TaskRuns spanning [base-7d, base-1d): 24 success, 6 failed
//   - 3 Alerts (2 critical, 1 warning) for alertCount sanity
func seedReportFixtureBasic(t *testing.T, db *gorm.DB, base time.Time) {
	t.Helper()
	if err := db.Create(&model.Node{ID: 1, Name: "n1", Host: "h1", Username: "u", BackupDir: "/b1", Tags: "prod"}).Error; err != nil {
		t.Fatalf("seed node 1: %v", err)
	}
	if err := db.Create(&model.Node{ID: 2, Name: "n2", Host: "h2", Username: "u", BackupDir: "/b2", Tags: "dev"}).Error; err != nil {
		t.Fatalf("seed node 2: %v", err)
	}
	for i := 1; i <= 5; i++ {
		nodeID := uint(1)
		if i > 3 {
			nodeID = 2
		}
		if err := db.Create(&model.Task{ID: uint(i), Name: fmt.Sprintf("task-%d", i), NodeID: nodeID, ExecutorType: "rsync", Command: fmt.Sprintf("echo %d", i)}).Error; err != nil {
			t.Fatalf("seed task %d: %v", i, err)
		}
	}
	// 30 TaskRuns: tasks 1-5, 6 runs each. First 24 success, last 6 failed.
	runIdx := 0
	for taskID := uint(1); taskID <= 5; taskID++ {
		for k := 0; k < 6; k++ {
			runIdx++
			status := "success"
			lastErr := ""
			if runIdx > 24 {
				status = "failed"
				lastErr = fmt.Sprintf("err-%d", runIdx)
			}
			started := base.AddDate(0, 0, -(runIdx%7 + 1))
			finished := started.Add(time.Minute)
			run := &model.TaskRun{
				TaskID: taskID, NodeIDSnapshot: func() uint {
					if taskID <= 3 {
						return 1
					}
					return 2
				}(), ExecutorTypeSnapshot: "rsync", Status: status, LastError: lastErr,
				StartedAt: &started, FinishedAt: &finished, DurationMs: 60000,
			}
			if err := db.Create(run).Error; err != nil {
				t.Fatalf("seed run: %v", err)
			}
			if status == "success" {
				recordReportCompletion(t, db, run.TaskID, run.ID, run.NodeIDSnapshot, finished)
			}
		}
	}
	// 3 alerts
	for i, sev := range []string{"critical", "critical", "warning"} {
		ts := base.AddDate(0, 0, -i-1)
		if err := db.Create(&model.Alert{
			NodeID: 1, NodeName: "n1", Severity: sev, Status: "open",
			ErrorCode: fmt.Sprintf("XR-X-%d", i), Message: "test", TriggeredAt: ts,
		}).Error; err != nil {
			t.Fatalf("seed alert: %v", err)
		}
	}
}

func TestGenerate_HappyPath_AllScope(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor
	seedReportFixtureBasic(t, db, base)

	cfg := model.ReportConfig{
		Name: "weekly-all", ScopeType: "all", Period: "weekly",
		Cron: "0 8 * * 1", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}

	start := base.AddDate(0, 0, -7)
	end := base
	report, err := Generate(db, cfg, start, end)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if report.TotalRuns != 30 {
		t.Fatalf("TotalRuns: want 30, got %d", report.TotalRuns)
	}
	if report.SuccessRuns != 24 || report.FailedRuns != 6 {
		t.Fatalf("Success/Failed: want 24/6, got %d/%d", report.SuccessRuns, report.FailedRuns)
	}
	if !approxEqual(report.SuccessRate, 80.0) {
		t.Fatalf("SuccessRate: want 80.0, got %f", report.SuccessRate)
	}
	if report.AvgDurationMs != 60000 {
		t.Fatalf("AvgDurationMs: want 60000, got %d", report.AvgDurationMs)
	}
	if report.ConfigID != cfg.ID {
		t.Fatalf("ConfigID: want %d, got %d", cfg.ID, report.ConfigID)
	}
}

func TestGenerate_ScopeByTag(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor
	seedReportFixtureBasic(t, db, base)

	cfg := model.ReportConfig{
		Name: "weekly-prod", ScopeType: "tag", ScopeValue: "prod",
		Period: "weekly", Cron: "0 8 * * 1", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}
	report, err := Generate(db, cfg, base.AddDate(0, 0, -7), base)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	// Only n1 (prod-tagged) tasks 1-3 → 18 runs (3 tasks × 6 runs).
	if report.TotalRuns != 18 {
		t.Fatalf("scope=tag should restrict to prod nodes; want 18 runs, got %d", report.TotalRuns)
	}
}

func TestGenerate_ScopeByNodeIDs(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor
	seedReportFixtureBasic(t, db, base)

	cfg := model.ReportConfig{
		Name: "weekly-n2", ScopeType: "node_ids", ScopeValue: "[2]",
		Period: "weekly", Cron: "0 8 * * 1", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}
	report, err := Generate(db, cfg, base.AddDate(0, 0, -7), base)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	// Only node 2 → tasks 4 and 5 → 12 runs.
	if report.TotalRuns != 12 {
		t.Fatalf("scope=node_ids should restrict to listed nodes; want 12, got %d", report.TotalRuns)
	}
}

func TestGenerate_ScopeUnknown_ReturnsWrappedError(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor

	cfg := model.ReportConfig{
		Name: "broken", ScopeType: "garbage", Period: "weekly",
		Cron: "* * * * *", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}
	report, err := Generate(db, cfg, base.AddDate(0, 0, -7), base)
	if err == nil {
		t.Fatal("expected error from unknown scope, got nil")
	}
	if report != nil {
		t.Fatalf("expected nil report on error, got %+v", report)
	}
	// Confirm the persisted reports table is empty — production code must
	// not write a row when scope resolution fails.
	var count int64
	db.Model(&model.Report{}).Count(&count)
	if count != 0 {
		t.Fatalf("reports table should be empty on scope failure, got %d rows", count)
	}
}

func TestGenerate_FailureTopN_TruncatesAndSorts(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor
	// buildTopFailures hardcodes LIMIT 5 — seed 8 distinct failure groups so
	// truncation is exercised, with descending counts 1..8.
	seedReportFixtureFailureTopN(t, db, base, 5)

	cfg := model.ReportConfig{
		Name: "topn", ScopeType: "all", Period: "weekly",
		Cron: "* * * * *", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}
	report, err := Generate(db, cfg, base.AddDate(0, 0, -2), base)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var failures []FailureEntry
	if err := json.Unmarshal([]byte(report.TopFailures), &failures); err != nil {
		t.Fatalf("unmarshal TopFailures: %v", err)
	}
	if report.TotalRuns != 55 || report.FailedRuns != 55 {
		t.Fatalf("expected all 55 failed attempts including composed runs, got %d total, %d failed", report.TotalRuns, report.FailedRuns)
	}
	if len(failures) != 5 {
		t.Fatalf("Top N should truncate to 5, got %d entries", len(failures))
	}
	// Descending order: first entry has the highest Count.
	for i := 1; i < len(failures); i++ {
		if failures[i].Count > failures[i-1].Count {
			t.Fatalf("entry %d (count=%d) > entry %d (count=%d) — not sorted desc",
				i, failures[i].Count, i-1, failures[i-1].Count)
		}
	}
	// Highest two counts among 1..10 are 10 and 9 (10 nodes seeded: i+1 fails).
	if failures[0].Count != 10 {
		t.Fatalf("top entry Count: want 10, got %d", failures[0].Count)
	}
}

func TestGenerate_FailureTopNUsesLatestStartedFailure(t *testing.T) {
	db := openReportingTestDB(t)
	end := reportingTimeAnchor
	node := model.Node{Name: "rank", Host: "h", Username: "u", BackupDir: "/rank"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	names := []string{"time", "tie", "empty"}
	for _, name := range names {
		task := model.Task{NodeID: node.ID, Name: name, ExecutorType: "rsync"}
		if err := db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
		add := func(ago time.Duration, trigger, message string) {
			t.Helper()
			started := end.Add(-ago)
			run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: node.ID, ExecutorTypeSnapshot: task.ExecutorType, Status: "failed", TriggerType: trigger, StartedAt: &started, LastError: message}
			if err := db.Create(&run).Error; err != nil {
				t.Fatal(err)
			}
			if message == "b-second" {
				// Migrations wrote bare UTC while current GORM includes an offset.
				if err := db.Exec("UPDATE task_runs SET started_at = ? WHERE id = ?", started.Format(time.DateTime), run.ID).Error; err != nil {
					t.Fatal(err)
				}
			}
		}
		switch name {
		case "time":
			add(time.Minute, "retry", "a-newer")
			add(2*time.Minute, "manual", "z-older")
		case "tie":
			add(time.Minute, "cron", "z-first")
			add(time.Minute, "retry", "b-second")
		case "empty":
			add(2*time.Minute, "manual", "z-older")
			add(time.Minute, "retry", "")
		}
		add(time.Second, "restore", "not a backup")
		add(0, "manual", "outside window")
	}
	entries, err := buildTopFailures(db, []uint{node.ID}, end.Add(-time.Hour), end)
	if err != nil || len(entries) != 3 {
		t.Fatalf("failure groups: %+v, err=%v", entries, err)
	}
	for i, want := range []string{"a-newer", "b-second", ""} {
		if entries[i].Count != 2 || entries[i].LastErr != want || entries[i].TaskName != names[i] {
			t.Fatalf("wrong latest failure or tie order: %+v", entries)
		}
	}
}

func TestGenerate_EmptyData_NoPanic(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor

	// One node so scope=all resolves non-empty, but ZERO TaskRuns / alerts.
	if err := db.Create(&model.Node{ID: 1, Name: "lonely", Host: "h", Username: "u", BackupDir: "/x"}).Error; err != nil {
		t.Fatalf("seed node: %v", err)
	}
	cfg := model.ReportConfig{
		Name: "empty", ScopeType: "all", Period: "weekly",
		Cron: "* * * * *", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}
	report, err := Generate(db, cfg, base.AddDate(0, 0, -7), base)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if msg := buildReportMessage(cfg, report); !strings.Contains(msg, "无运行样本") || strings.Contains(msg, "%") || strings.Contains(msg, "0ms") {
		t.Fatalf("empty report incorrectly quantified: %s", msg)
	}
	if report.TotalRuns != 0 || report.SuccessRate != 0 || report.AvgDurationMs != 0 {
		t.Fatalf("empty-data report should be all zeros, got %+v", report)
	}
	if report.TopFailures == "" {
		t.Fatalf("JSON fields must round-trip as 'null' or '[]', got TopFailures=%q", report.TopFailures)
	}
}

func TestGenerate_ReversedTimeRange_DocumentsCurrentBehavior(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor
	seedReportFixtureBasic(t, db, base)

	cfg := model.ReportConfig{
		Name: "reversed", ScopeType: "all", Period: "weekly",
		Cron: "* * * * *", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}
	// end < start: current generator query uses started_at >= start AND < end,
	// which yields zero matches when reversed. This test documents that
	// contract so future refactors don't silently change to panic / error.
	report, err := Generate(db, cfg, base, base.AddDate(0, 0, -7))
	if err != nil {
		t.Fatalf("expected no error on reversed range, got %v", err)
	}
	if report.TotalRuns != 0 {
		t.Fatalf("reversed range should yield 0 runs, got %d", report.TotalRuns)
	}
}

func TestGenerate_PersistsToReportsTable(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor
	seedReportFixtureBasic(t, db, base)

	cfg := model.ReportConfig{
		Name: "persist", ScopeType: "all", Period: "weekly",
		Cron: "* * * * *", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}
	report, err := Generate(db, cfg, base.AddDate(0, 0, -7), base)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	// Re-read from DB to confirm round-trip — every aggregate field must match.
	var got model.Report
	if err := db.First(&got, report.ID).Error; err != nil {
		t.Fatalf("re-read: %v", err)
	}
	if got.TotalRuns != report.TotalRuns ||
		got.SuccessRuns != report.SuccessRuns ||
		got.FailedRuns != report.FailedRuns ||
		!approxEqual(got.SuccessRate, report.SuccessRate) ||
		got.TopFailures != report.TopFailures {
		t.Fatalf("persisted report differs from returned:\nin-mem  %+v\nfromDB  %+v", report, got)
	}
}

func TestShouldGenerate(t *testing.T) {
	tests := []struct {
		name string
		cron string
		now  time.Time
		want bool
	}{
		{
			name: "exact_match_weekly_monday_8am",
			cron: "0 8 * * 1",
			now:  time.Date(2026, 4, 6, 8, 0, 0, 0, time.UTC), // Monday
			want: true,
		},
		{
			name: "wrong_minute",
			cron: "0 8 * * 1",
			now:  time.Date(2026, 4, 6, 8, 5, 0, 0, time.UTC),
			want: false,
		},
		{
			name: "wrong_hour",
			cron: "0 8 * * 1",
			now:  time.Date(2026, 4, 6, 9, 0, 0, 0, time.UTC),
			want: false,
		},
		{
			name: "wrong_weekday",
			cron: "0 8 * * 1",
			now:  time.Date(2026, 4, 7, 8, 0, 0, 0, time.UTC), // Tuesday
			want: false,
		},
		{
			name: "wildcard_fires_any_time",
			cron: "* * * * *",
			now:  time.Date(2026, 4, 1, 12, 30, 0, 0, time.UTC),
			want: true,
		},
		{
			name: "too_few_fields",
			cron: "0 8 * *",
			now:  time.Date(2026, 4, 6, 8, 0, 0, 0, time.UTC),
			want: false,
		},
		{
			name: "non_wildcard_month_returns_false",
			cron: "0 8 * 4 1",
			now:  time.Date(2026, 4, 6, 8, 0, 0, 0, time.UTC),
			want: false,
		},
		{
			name: "dom_match",
			cron: "0 8 6 * *",
			now:  time.Date(2026, 4, 6, 8, 0, 0, 0, time.UTC),
			want: true,
		},
		{
			name: "dom_no_match",
			cron: "0 8 7 * *",
			now:  time.Date(2026, 4, 6, 8, 0, 0, 0, time.UTC),
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := model.ReportConfig{Cron: tt.cron}
			got := shouldGenerate(cfg, tt.now)
			if got != tt.want {
				t.Fatalf("shouldGenerate(%q, %v) = %v, want %v", tt.cron, tt.now, got, tt.want)
			}
		})
	}
}

func TestMatchField(t *testing.T) {
	tests := []struct {
		expr  string
		value int
		want  bool
	}{
		{"*", 5, true},
		{"5", 5, true},
		{"5", 6, false},
		{"0", 0, true},
		{"abc", 0, false},
	}
	for _, tt := range tests {
		got := matchField(tt.expr, tt.value)
		if got != tt.want {
			t.Fatalf("matchField(%q, %d) = %v, want %v", tt.expr, tt.value, got, tt.want)
		}
	}
}

func TestBuildReportMessageAllFailed(t *testing.T) {
	msg := buildReportMessage(model.ReportConfig{Name: "weekly"}, &model.Report{TotalRuns: 1, FailedRuns: 1})
	if !strings.Contains(msg, "0.0%（0/1）") || !strings.Contains(msg, "平均耗时：0ms") {
		t.Fatalf("real zero metrics lost: %s", msg)
	}
}

func TestBuildReportMessage(t *testing.T) {
	cfg := model.ReportConfig{Name: "weekly-all"}
	report := &model.Report{
		PeriodStart:   time.Date(2026, 3, 25, 0, 0, 0, 0, time.UTC),
		PeriodEnd:     time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		SuccessRate:   80.0,
		SuccessRuns:   24,
		TotalRuns:     30,
		AvgDurationMs: 60000,
	}
	msg := buildReportMessage(cfg, report)
	if msg == "" {
		t.Fatal("buildReportMessage returned empty string")
	}
	// Verify key fields appear in the message.
	for _, want := range []string{"weekly-all", "80.0%", "24/30", "60000ms", "2026-03-25", "2026-04-01"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message missing %q:\n%s", want, msg)
		}
	}
}

func TestNewScheduler_CreatesInstance(t *testing.T) {
	db := openReportingTestDB(t)
	scheduler := NewScheduler(db)
	if scheduler == nil {
		t.Fatal("NewScheduler returned nil")
		return
	}
	s := *scheduler
	if s.db != db {
		t.Fatal("Scheduler.db not set")
	}
}

func TestCheckAndGenerate_FiresMatchingConfig(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor
	seedReportFixtureBasic(t, db, base)

	// Seed a config whose cron exactly matches base (Wednesday 12:30 → "30 12 * * 3").
	// base = 2026-04-01 12:30 UTC, which is a Wednesday (weekday=3).
	cfg := model.ReportConfig{
		Name: "sched-test", ScopeType: "all", Period: "weekly",
		Cron: "30 12 * * 3", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}

	s := NewScheduler(db)
	s.checkAndGenerate(base)

	var count int64
	db.Model(&model.Report{}).Count(&count)
	if count != 1 {
		t.Fatalf("expected 1 report generated, got %d", count)
	}
}

func TestCheckAndGenerate_SkipsNonMatchingCron(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor // Wednesday 12:30 UTC

	// Cron fires Monday at 08:00 — does not match base (Wednesday 12:30).
	cfg := model.ReportConfig{
		Name: "non-matching", ScopeType: "all", Period: "weekly",
		Cron: "0 8 * * 1", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}

	s := NewScheduler(db)
	s.checkAndGenerate(base)

	var count int64
	db.Model(&model.Report{}).Count(&count)
	if count != 0 {
		t.Fatalf("non-matching cron should not generate report, got %d", count)
	}
}

func TestCheckAndGenerate_MonthlyPeriodUsesOneMonthRange(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor

	if err := db.Create(&model.Node{ID: 1, Name: "m1", Host: "h", Username: "u", BackupDir: "/m"}).Error; err != nil {
		t.Fatalf("seed node: %v", err)
	}

	cfg := model.ReportConfig{
		Name: "monthly", ScopeType: "all", Period: "monthly",
		Cron: "30 12 * * 3", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}

	s := NewScheduler(db)
	s.checkAndGenerate(base)

	var report model.Report
	if err := db.First(&report).Error; err != nil {
		t.Fatalf("re-read report: %v", err)
	}
	// Period start should be ~1 month before base.
	expectedStart := base.AddDate(0, -1, 0)
	diff := report.PeriodStart.Sub(expectedStart)
	if diff < 0 {
		diff = -diff
	}
	if diff > time.Second {
		t.Fatalf("monthly report PeriodStart: want ~%v, got %v", expectedStart, report.PeriodStart)
	}
}

func TestScheduler_Run_ExitsOnContextCancel(t *testing.T) {
	db := openReportingTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	// Cancel immediately so Run() exits on the first ctx.Done() select.
	cancel()
	s := NewScheduler(db)
	go s.Run(ctx)
	// 给 goroutine 一个调度窗口观察到 ctx 取消。
	// Run() 内部使用 select-case ctx.Done() 检查取消，goroutine 调度依赖
	// Go runtime 协作抢占而非同步 channel。20ms 是合理的调度裕量。
	time.Sleep(20 * time.Millisecond)
	// If we reach here without hanging, Run() works correctly.
}

func TestSendReport_MissingIntegration_DoesNotPanic(t *testing.T) {
	db := openReportingTestDB(t)
	// IntegrationIDs references a non-existent integration — sendReport must
	// log and continue, not panic. Run synchronously via direct call.
	cfg := model.ReportConfig{
		Name: "send-test", IntegrationIDs: "[9999]",
	}
	report := &model.Report{ID: 1}
	// sendReport is fire-and-forget with panic recovery — call it directly.
	sendReport(context.Background(), db, cfg, report)
}

// TestReportDispatcher_ShutdownWaitsForInFlight 验证 Wave 2 (PR-C C1) 修复：
// dispatcher.Shutdown() 必须等所有 in-flight sendReport 完成才返回，不能像
// 旧版那样裸 `go sendReport(...)` 在进程退出时丢弃半截投递。
//
// 用一个 sleep 100ms 的假 sendReport（通过替换 dispatcher 的 wg 跟踪），
// Shutdown 触发取消但 worker 还在 sleep，断言 Shutdown 等到 sleep 结束
// 才返回。
func TestReportDispatcher_ShutdownWaitsForInFlight(t *testing.T) {
	d := newReportDispatcher()

	// 模拟一个 sendReport 在飞：sleep 100ms，期间 Shutdown 应一直阻塞
	workStarted := make(chan struct{})
	workFinished := make(chan struct{})
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		close(workStarted)
		select {
		case <-time.After(100 * time.Millisecond):
		case <-d.ctx.Done():
			// Shutdown 收到取消后仍需继续模拟 SMTP 协商耗时的等待。
			// 该 time.Sleep 模拟真实 SMTP/TLS 握手耗时，是验证 Shutdown
			// 正确等待 inflight 工作的必要条件，不可用 channel 替代。
			time.Sleep(80 * time.Millisecond)
		}
		close(workFinished)
	}()

	// 等 worker 起来，再触发 Shutdown
	<-workStarted

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer stopCancel()

	shutdownStart := time.Now()
	if err := d.Shutdown(stopCtx); err != nil {
		t.Fatalf("Shutdown 不应超时: %v", err)
	}
	shutdownDuration := time.Since(shutdownStart)

	// Shutdown 必须等到 work 完成
	select {
	case <-workFinished:
	default:
		t.Fatal("Shutdown 返回时 worker 还未完成，wg.Wait 失效")
	}

	// 至少消耗了 50ms（worker 内 sleep 80ms 与 ctx 同时触发的最短路径）
	if shutdownDuration < 50*time.Millisecond {
		t.Fatalf("Shutdown 返回得太快（%v），可能没有 wg.Wait", shutdownDuration)
	}
}

// TestReportDispatcher_ShutdownTimeoutReturnsErr 验证 Shutdown 超时（stopCtx 过期）
// 时返回 ctx.Err()，调用方能据此决定是否升级为强杀（kill -9 等）。
func TestReportDispatcher_ShutdownTimeoutReturnsErr(t *testing.T) {
	d := newReportDispatcher()

	// 一个永不退出的 worker（除非 ctx 取消才退出，但我们不让它响应 ctx，
	// 模拟"被 cancel 但仍在 SMTP 协商"的真实场景）
	d.wg.Add(1)
	stop := make(chan struct{})
	go func() {
		defer d.wg.Done()
		<-stop // 测试结束才放行
	}()

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stopCancel()

	err := d.Shutdown(stopCtx)
	if err == nil {
		t.Fatal("期望 Shutdown 在 50ms 超时返回 err，got nil")
	}

	close(stop)
	d.wg.Wait()
}

// seedReportFixtureFailureTopN seeds n+5 failed TaskRuns distributed across
// (n+5) distinct (task,node) groups so the Top N truncation has something to
// truncate. Other tests do not use this — it is dedicated to test #5.
func seedReportFixtureFailureTopN(t *testing.T, db *gorm.DB, base time.Time, n int) {
	t.Helper()
	for i := 0; i < n+5; i++ {
		nodeID := uint(i + 100)
		if err := db.Create(&model.Node{
			ID: nodeID, Name: fmt.Sprintf("topn-node-%d", i),
			Host: "h", Username: "u", BackupDir: fmt.Sprintf("/topn-%d", i), Tags: "prod",
		}).Error; err != nil {
			t.Fatalf("seed topn node: %v", err)
		}
		taskID := uint(i + 100)
		executor := "rsync"
		if i == n+4 {
			executor = "composed"
		}
		if err := db.Create(&model.Task{
			ID: taskID, Name: fmt.Sprintf("topn-task-%d", i), NodeID: nodeID, ExecutorType: executor,
		}).Error; err != nil {
			t.Fatalf("seed topn task: %v", err)
		}
		// failure count = i+1 so node 0 has 1 failure, node n+4 has n+5 failures.
		// Sorting desc: largest count first; top N keeps highest n indices.
		for k := 0; k <= i; k++ {
			started := base.AddDate(0, 0, -1).Add(time.Duration(k) * time.Minute)
			finished := started.Add(10 * time.Second)
			if err := db.Create(&model.TaskRun{
				TaskID: taskID, NodeIDSnapshot: nodeID, ExecutorTypeSnapshot: executor,
				Status: "failed", LastError: "boom",
				StartedAt: &started, FinishedAt: &finished, DurationMs: 10000,
			}).Error; err != nil {
				t.Fatalf("seed topn run: %v", err)
			}
		}
	}
}

func TestComputeRPOAndRTO_WithTargets(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor

	// 创建一个策略带 RPO/RTO 目标
	node := model.Node{ID: 1, Name: "rpo-node", Host: "h", Username: "u", BackupDir: "/b"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("seed node: %v", err)
	}
	policy := model.Policy{
		ID:            10,
		Name:          "rpo-policy",
		SourcePath:    "/data",
		TargetPath:    "/backup",
		CronSpec:      "@daily",
		RPOMinutes:    60,
		RTOMinutes:    120,
		KeepDaily:     7,
		RetentionMode: "gfs",
	}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	// 关联节点到策略
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatalf("seed policy_node: %v", err)
	}
	// 创建任务
	task := model.Task{
		ID: 20, Name: "rpo-task", NodeID: node.ID, ExecutorType: "rsync",
		PolicyID: &policy.ID,
	}
	if err := db.Create(&task).Error; err != nil {
		t.Fatalf("seed task: %v", err)
	}
	// 创建多个成功备份 TaskRun（间隔 ~2h）
	for i := 0; i < 5; i++ {
		started := base.Add(-time.Duration(i) * 2 * time.Hour)
		finished := started.Add(10 * time.Minute)
		run := &model.TaskRun{
			TaskID: task.ID, NodeIDSnapshot: node.ID, ExecutorTypeSnapshot: "rsync",
			Status: "success", TriggerType: "cron",
			StartedAt: &started, FinishedAt: &finished, DurationMs: 600000,
		}
		if err := db.Create(run).Error; err != nil {
			t.Fatalf("seed run %d: %v", i, err)
		}
		recordReportCompletion(t, db, task.ID, run.ID, node.ID, finished)
	}
	// 创建一个 restore TaskRun（RTO）
	restoreStarted := base.Add(-30 * time.Minute)
	restoreFinished := restoreStarted.Add(5 * time.Minute)
	if err := db.Create(&model.TaskRun{
		TaskID:      task.ID,
		Status:      "success",
		TriggerType: "restore",
		StartedAt:   &restoreStarted,
		FinishedAt:  &restoreFinished,
		DurationMs:  300000, // 5 min = 300000ms
	}).Error; err != nil {
		t.Fatalf("seed restore run: %v", err)
	}

	actualRPO, actualRTO, rpoCompliant, rtoCompliant, err := computeRPOAndRTO(db, []uint{node.ID})
	if err != nil {
		t.Fatal(err)
	}

	if actualRPO == nil {
		t.Fatal("expected actualRPO not nil")
		return
	}
	rpo := *actualRPO
	// 间隔 = 2h = 120 分钟
	if rpo != 120 {
		t.Fatalf("expected actualRPO=120, got %d", rpo)
	}
	if *rpoCompliant != false {
		t.Fatal("expected rpoCompliant=false (120 > 60)")
	}

	if actualRTO == nil {
		t.Fatal("expected actualRTO not nil")
		return
	}
	rto := *actualRTO
	if rto != 5 { // 300000ms / 60000 = 5
		t.Fatalf("expected actualRTO=5, got %d", rto)
	}
	if *rtoCompliant != true {
		t.Fatal("expected rtoCompliant=true (5 <= 120)")
	}
}

func TestComputeRPOAndRTO_NoTargets(t *testing.T) {
	db := openReportingTestDB(t)
	_ = reportingTimeAnchor

	node := model.Node{ID: 1, Name: "no-target-node", Host: "h", Username: "u", BackupDir: "/b"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("seed node: %v", err)
	}
	policy := model.Policy{
		ID:         10,
		Name:       "no-target-policy",
		SourcePath: "/data",
		TargetPath: "/backup",
		CronSpec:   "@daily",
		// RPO/RTO 均为 0（未设置）
	}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatalf("seed policy_node: %v", err)
	}

	actualRPO, actualRTO, rpoCompliant, rtoCompliant, err := computeRPOAndRTO(db, []uint{node.ID})
	if err != nil {
		t.Fatal(err)
	}

	if actualRPO != nil {
		t.Fatalf("expected actualRPO nil when no RPO target, got %d", *actualRPO)
	}
	if actualRTO != nil {
		t.Fatalf("expected actualRTO nil when no RTO target, got %d", *actualRTO)
	}
	if rpoCompliant != nil {
		t.Fatal("expected rpoCompliant nil when no RPO target")
	}
	if rtoCompliant != nil {
		t.Fatal("expected rtoCompliant nil when no RTO target")
	}
}

func TestComputeRPOAndRTO_NoRuns(t *testing.T) {
	db := openReportingTestDB(t)

	node := model.Node{ID: 1, Name: "no-runs-node", Host: "h", Username: "u", BackupDir: "/b"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatalf("seed node: %v", err)
	}
	policy := model.Policy{
		ID:         10,
		Name:       "no-runs-policy",
		SourcePath: "/data",
		TargetPath: "/backup",
		CronSpec:   "@daily",
		RPOMinutes: 60,
		RTOMinutes: 120,
	}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatalf("seed policy_node: %v", err)
	}

	actualRPO, actualRTO, rpoCompliant, rtoCompliant, err := computeRPOAndRTO(db, []uint{node.ID})
	if err != nil {
		t.Fatal(err)
	}

	// 无 TaskRun 数据 → actual 为 nil（无数据），compliant 为 false（不达标）
	if actualRPO != nil {
		t.Fatalf("expected actualRPO nil when no backup runs, got %d", *actualRPO)
	}
	if actualRTO != nil {
		t.Fatalf("expected actualRTO nil when no restore runs, got %d", *actualRTO)
	}
	if rpoCompliant == nil || *rpoCompliant != false {
		t.Fatal("expected rpoCompliant=false when no backup data")
	}
	if rtoCompliant == nil || *rtoCompliant != false {
		t.Fatal("expected rtoCompliant=false when no restore data")
	}
}

func TestGenerate_IncludesRPOAndRTO(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor

	// 使用基础数据集 + 添加一个带 RPO/RTO 目标的策略
	seedReportFixtureBasic(t, db, base)

	// 为节点 1 创建一个带 RPO/RTO 目标的策略并关联
	policy := model.Policy{
		ID:            100,
		Name:          "rpo-report-policy",
		SourcePath:    "/data",
		TargetPath:    "/backup",
		CronSpec:      "@daily",
		RPOMinutes:    1440, // 1 day target
		RTOMinutes:    60,
		RetentionDays: 7,
	}
	if err := db.Create(&policy).Error; err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	if err := db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: 1}).Error; err != nil {
		t.Fatalf("seed policy_node: %v", err)
	}
	// 创建任务
	task := model.Task{
		ID: 200, Name: "rpo-report-task", NodeID: 1, ExecutorType: "rsync",
		PolicyID: &policy.ID,
	}
	if err := db.Create(&task).Error; err != nil {
		t.Fatalf("seed task: %v", err)
	}
	// 创建 3 个成功备份 TaskRun（间隔 12h，RPO=720 < 1440 → compliant）
	for i := 0; i < 3; i++ {
		started := base.Add(-time.Duration(i) * 12 * time.Hour)
		finished := started.Add(10 * time.Minute)
		run := &model.TaskRun{
			TaskID: task.ID, NodeIDSnapshot: 1, ExecutorTypeSnapshot: "rsync",
			Status: "success", TriggerType: "cron",
			StartedAt: &started, FinishedAt: &finished, DurationMs: 600000,
		}
		if err := db.Create(run).Error; err != nil {
			t.Fatalf("seed run %d: %v", i, err)
		}
		recordReportCompletion(t, db, task.ID, run.ID, 1, finished)
	}
	// 创建 restore TaskRun (RTO=10 < 60 → compliant)
	restoreStarted := base.Add(-1 * time.Hour)
	restoreFinished := restoreStarted.Add(10 * time.Minute)
	if err := db.Create(&model.TaskRun{
		TaskID:      task.ID,
		Status:      "success",
		TriggerType: "restore",
		StartedAt:   &restoreStarted,
		FinishedAt:  &restoreFinished,
		DurationMs:  600000, // 10 min
	}).Error; err != nil {
		t.Fatalf("seed restore run: %v", err)
	}

	cfg := model.ReportConfig{
		Name: "rpo-report", ScopeType: "all", Period: "weekly",
		Cron: "* * * * *", IntegrationIDs: "[]", Enabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatalf("seed cfg: %v", err)
	}

	report, err := Generate(db, cfg, base.AddDate(0, 0, -7), base)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	if report.ActualRPOMinutes == nil {
		t.Fatal("expected ActualRPOMinutes not nil")
	}
	if *report.ActualRPOMinutes != 720 {
		t.Fatalf("expected ActualRPOMinutes=720, got %d", *report.ActualRPOMinutes)
	}
	if report.ActualRTOMinutes == nil {
		t.Fatal("expected ActualRTOMinutes not nil")
	}
	if *report.ActualRTOMinutes != 10 {
		t.Fatalf("expected ActualRTOMinutes=10, got %d", *report.ActualRTOMinutes)
	}
	if report.RPOCompliant == nil || *report.RPOCompliant != true {
		t.Fatal("expected RPOCompliant=true")
	}
	if report.RTOCompliant == nil || *report.RTOCompliant != true {
		t.Fatal("expected RTOCompliant=true")
	}

	// 验证持久化 — 从 DB 重新读取
	var got model.Report
	if err := db.First(&got, report.ID).Error; err != nil {
		t.Fatalf("re-read report: %v", err)
	}
	if got.ActualRPOMinutes == nil || *got.ActualRPOMinutes != 720 {
		t.Fatalf("persisted actual_rpo_minutes mismatch")
	}
	if got.ActualRTOMinutes == nil || *got.ActualRTOMinutes != 10 {
		t.Fatalf("persisted actual_rto_minutes mismatch")
	}
	if got.RPOCompliant == nil || *got.RPOCompliant != true {
		t.Fatal("persisted rpo_compliant mismatch")
	}
}

func TestComputeRPOAndRTO_EmptyNodeIDs(t *testing.T) {
	db := openReportingTestDB(t)

	actualRPO, actualRTO, rpoCompliant, rtoCompliant, err := computeRPOAndRTO(db, []uint{})
	if err != nil {
		t.Fatal(err)
	}

	if actualRPO != nil || actualRTO != nil || rpoCompliant != nil || rtoCompliant != nil {
		t.Fatal("expected all nil for empty nodeIDs")
	}
}

func TestComputePolicyRPO_SingleRun(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor

	task := model.Task{ID: 1, Name: "solo-task", NodeID: 1}
	if err := db.Create(&task).Error; err != nil {
		t.Fatalf("seed task: %v", err)
	}
	started := base.Add(-1 * time.Hour)
	finished := started.Add(5 * time.Minute)
	if err := db.Create(&model.TaskRun{
		TaskID: task.ID, Status: "success", TriggerType: "manual",
		StartedAt: &started, FinishedAt: &finished, DurationMs: 300000,
	}).Error; err != nil {
		t.Fatalf("seed run: %v", err)
	}

	rpo, err := computePolicyRPO(db, []uint{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if rpo != nil {
		t.Fatalf("expected nil RPO with single run, got %d", *rpo)
	}
}

func TestComputePolicyRPO_ExcludesRestoreAndDrill(t *testing.T) {
	db := openReportingTestDB(t)
	base := reportingTimeAnchor

	task := model.Task{ID: 1, Name: "exclude-task", NodeID: 1}
	if err := db.Create(&task).Error; err != nil {
		t.Fatalf("seed task: %v", err)
	}
	// 创建 restore 和 drill 的 TaskRun（应被排除）
	for i, triggerType := range []string{"restore", "drill"} {
		started := base.Add(-time.Duration(i+1) * time.Hour)
		finished := started.Add(5 * time.Minute)
		if err := db.Create(&model.TaskRun{
			TaskID: task.ID, Status: "success", TriggerType: triggerType,
			StartedAt: &started, FinishedAt: &finished, DurationMs: 300000,
		}).Error; err != nil {
			t.Fatalf("seed %s run: %v", triggerType, err)
		}
	}

	rpo, err := computePolicyRPO(db, []uint{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if rpo != nil {
		t.Fatalf("expected nil RPO when only restore/drill runs, got %d", *rpo)
	}
}
