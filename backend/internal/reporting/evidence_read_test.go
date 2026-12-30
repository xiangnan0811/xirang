package reporting

import (
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func TestReportEvidenceRead(t *testing.T) {
	for _, tc := range []struct {
		name, table string
		failAt      int
	}{
		{"bindings", "policy_nodes", 1},
		{"policies", "policies", 1},
		{"tasks", "tasks", 1},
		{"RPO", "backup_completions", 1},
		{"RTO", "task_runs", 1},
		{"second_policy", "backup_completions", 2},
		{"verified_zero", "", 0},
		{"no_evidence", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openReportingTestDB(t)
			now := reportingTimeAnchor
			cfg := model.ReportConfig{ID: 1, Name: "weekly", ScopeType: "all", Period: "weekly", IntegrationIDs: "[98765]"}
			create := func(r any) {
				t.Helper()
				if err := db.Create(r).Error; err != nil {
					t.Fatal(err)
				}
			}
			create(&cfg)
			create(&model.Node{ID: 1, Name: "storage"})
			create(&model.Report{ConfigID: 1, PeriodStart: now.AddDate(0, 0, -14), PeriodEnd: now.AddDate(0, 0, -7), TotalRuns: 4, SuccessRuns: 3, GeneratedAt: now.AddDate(0, 0, -7)})
			var history []model.Report
			if err := db.Find(&history).Error; err != nil {
				t.Fatal(err)
			}
			n := 1
			if tc.failAt == 2 {
				n = 2
			}
			for i := 1; i <= n; i++ {
				p := model.Policy{ID: uint(i), Name: fmt.Sprintf("p%d", i), RPOMinutes: 60, RTOMinutes: 60}
				create(&p)
				task := model.Task{ID: uint(i), Name: p.Name, NodeID: 1, PolicyID: &p.ID, ExecutorType: "rsync"}
				create(&model.PolicyNode{PolicyID: p.ID, NodeID: 1})
				create(&task)
				if tc.name == "no_evidence" {
					continue
				}
				for j, trigger := range []string{"cron", "cron", "restore"} {
					start := now.Add(-time.Hour + time.Duration(j)*time.Second)
					run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: 1, ExecutorTypeSnapshot: "rsync", TriggerType: trigger, Status: "success", StartedAt: &start, FinishedAt: &start}
					create(&run)
					if trigger == "cron" {
						recordReportCompletion(t, db, task.ID, run.ID, 1, start)
					}
				}
			}
			dispatcher := newReportDispatcher()
			prev := swapDispatcher(dispatcher)
			defer swapDispatcher(prev)
			defer dispatcher.cancel()
			// Observe the dispatcher's first channel lookup and stop it before
			// any provider call. The success cases prove the observer is live.
			var dispatches atomic.Int32
			injected := errors.New("injected evidence read")
			calls := 0
			if err := db.Callback().Query().Before("gorm:query").Register("test:evidence", func(tx *gorm.DB) {
				if tx.Statement.Table == "integrations" {
					dispatches.Add(1)
					_ = tx.AddError(gorm.ErrRecordNotFound)
					return
				}
				if tx.Statement.Table == tc.table {
					calls++
					if calls == tc.failAt {
						_ = tx.AddError(injected)
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			report, err := Generate(db, cfg, now.AddDate(0, 0, -7), now)
			dispatcher.wg.Wait()
			var after []model.Report
			if readErr := db.Order("id").Find(&after).Error; readErr != nil {
				t.Fatal(readErr)
			}
			t.Logf("read fault=%s hits=%d err=%v added=%d channelLookups=%d", tc.table, calls, err, len(after)-len(history), dispatches.Load())
			if len(after) == 0 || !reflect.DeepEqual(history[0], after[0]) {
				t.Fatal("historical row changed")
			}
			if tc.table != "" {
				if !errors.Is(err, injected) || report != nil || len(after) != len(history) || dispatches.Load() != 0 {
					t.Error("expected original read error, no report or dispatch")
				}
				return
			}
			if err != nil || report == nil || len(after) != 2 || dispatches.Load() != 1 {
				t.Fatalf("expected one successful generation: %v", err)
			}
			if tc.name == "no_evidence" {
				if report.ActualRPOMinutes != nil || report.ActualRTOMinutes != nil ||
					report.RPOCompliant == nil || *report.RPOCompliant || report.RTOCompliant == nil || *report.RTOCompliant {
					t.Fatalf("missing evidence must not imply compliance: %+v", report)
				}
				return
			}
			if report.ActualRPOMinutes == nil || *report.ActualRPOMinutes != 0 || report.ActualRTOMinutes == nil || *report.ActualRTOMinutes != 0 ||
				report.RPOCompliant == nil || !*report.RPOCompliant || report.RTOCompliant == nil || !*report.RTOCompliant {
				t.Fatalf("zero evidence lost: %+v", report)
			}
		})
	}
}
