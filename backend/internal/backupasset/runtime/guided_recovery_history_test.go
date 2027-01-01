package runtime

import (
	"context"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xirang/backend/internal/backupasset/recovery"
)

func TestGuidedHistoryCountAndOwnership(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, statement := range []string{
		`CREATE TABLE backup_asset_recovery_plans (id TEXT, requester_id INTEGER, endpoint TEXT, target_node_id INTEGER, recovery_point_id TEXT,database_target_node_id INTEGER)`,
		`CREATE TABLE backup_asset_recovery_jobs (id TEXT, plan_id TEXT, state TEXT, created_at DATETIME)`,
		`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT, requester_id INTEGER)`,
		`CREATE TABLE recovery_points (id TEXT, producing_task_id INTEGER, producing_task_name_snapshot TEXT)`,
		`CREATE TABLE nodes (id INTEGER, name TEXT)`,
		`INSERT INTO backup_asset_recovery_plans VALUES ('p1', 7, '/api/v1/recovery-plans/guided', 1, 'point',0)`,
		`INSERT INTO backup_asset_recovery_plans VALUES ('p2', 7, '/api/v1/recovery-plans', 1, 'point',0)`,
		`INSERT INTO backup_asset_recovery_plans VALUES ('p3', 8, '/api/v1/recovery-plans/guided', 1, 'point',0)`,
		`INSERT INTO backup_asset_recovery_jobs VALUES ('j1', 'p1', 'running', CURRENT_TIMESTAMP)`,
		`INSERT INTO backup_asset_recovery_jobs VALUES ('j2', 'p2', 'running', CURRENT_TIMESTAMP)`,
		`INSERT INTO backup_asset_recovery_jobs VALUES ('j3', 'p3', 'running', CURRENT_TIMESTAMP)`,
		`INSERT INTO backup_asset_recovery_deliveries VALUES ('j1', 7), ('j2', 7), ('j3', 8)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	api, err := recovery.NewAPIService(recovery.APIServiceDependencies{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{contentAuthorizer: &runtimeContentAuthorizer{db: db}, recoveryAPI: api}
	page, err := runtime.ListGuidedJobs(context.Background(), 7, GuidedJobFilter{Status: "history", Limit: 10})
	if err != nil || page.ActiveCount != 1 || len(page.Items) != 0 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	page, err = runtime.ListGuidedJobs(context.Background(), 9, GuidedJobFilter{Status: "active", Limit: 10})
	if err != nil || page.ActiveCount != 0 || len(page.Items) != 0 {
		t.Fatalf("foreign page=%+v err=%v", page, err)
	}
}
