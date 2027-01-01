package runtime

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

func guidedHistoryTestDB(t *testing.T, dialect string) *gorm.DB {
	t.Helper()
	if dialect == "sqlite" {
		db, err := gorm.Open(sqlite.Open("file:"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&cache=shared"), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sqlDB.Close() })
		return db
	}
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		if os.Getenv("REQUIRE_POSTGRES_MIGRATION_TEST") == "1" {
			t.Fatal("TEST_POSTGRES_DSN is required")
		}
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Fatal("TEST_POSTGRES_DSN must be a PostgreSQL URL")
	}
	admin, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(t.Name()))
	schema := fmt.Sprintf("guided_history_%x", digest[:8])
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	values := parsed.Query()
	values.Set("search_path", schema)
	parsed.RawQuery = values.Encode()
	db, err := gorm.Open(postgres.Open(parsed.String()), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	adminDB, err := admin.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		_ = admin.Exec("DROP SCHEMA " + schema + " CASCADE").Error
		_ = adminDB.Close()
	})
	return db
}

func TestGuidedHistoryBatchOwnershipFilteringAndCursor(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			t.Setenv("APP_ENV", "development")
			t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_GUIDED_HISTORY_KEY_FOR_TEST_ONLY")
			t.Setenv("DATA_ENCRYPTION_LEGACY_KEY", "")
			secure.ResetForTesting()
			t.Cleanup(secure.ResetForTesting)
			db := guidedHistoryTestDB(t, dialect)
			for _, ddl := range []string{
				`CREATE TABLE backup_asset_recovery_plans (id TEXT PRIMARY KEY, requester_id BIGINT, endpoint TEXT, recovery_point_id TEXT, target_node_id BIGINT, target_root_id TEXT, target_mode TEXT, conflict_policy TEXT, transition_revision BIGINT, encrypted_target_root_locator TEXT, root_locator_digest TEXT,database_target_node_id BIGINT)`,
				`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY, plan_id TEXT, state TEXT, failure_category TEXT, workspace_phase TEXT, target_mode TEXT, target_node_id BIGINT, target_root_id TEXT, transition_revision BIGINT, estimated_items BIGINT, estimated_bytes BIGINT, created_at TIMESTAMP, updated_at TIMESTAMP)`,
				`CREATE TABLE backup_asset_recovery_deliveries (job_id TEXT PRIMARY KEY, requester_id BIGINT, encrypted_destination TEXT, launch_manifest_digest TEXT, phase TEXT, failure_code TEXT, intent_digest TEXT, published_at TIMESTAMP, encrypted_execution_receipts TEXT, publication_evidence_digest TEXT)`,
				`CREATE TABLE backup_asset_recovery_job_items (id TEXT PRIMARY KEY, job_id TEXT, ordinal BIGINT, operation_kind TEXT, outcome TEXT, estimated_bytes BIGINT, bytes_written BIGINT, verified_size BIGINT, failure_category TEXT, created_at TIMESTAMP, updated_at TIMESTAMP,source_only BOOLEAN)`,
				`CREATE TABLE backup_asset_guided_targets (plan_id TEXT PRIMARY KEY, target_node_id BIGINT, target_root_id TEXT, encrypted_leaf TEXT, parent_device TEXT, parent_inode TEXT, parent_mount_id TEXT)`,
				`CREATE TABLE backup_asset_recovery_result_sets (id TEXT PRIMARY KEY, job_id TEXT, state TEXT, plaintext_deadline TIMESTAMP, hard_deadline TIMESTAMP, cleanup_phase TEXT, cleanup_owner TEXT, cleanup_lease_expires_at TIMESTAMP, cleanup_fence BIGINT, node_lease_id TEXT, node_fence BIGINT, cleanup_attempt BIGINT, created_at TIMESTAMP, updated_at TIMESTAMP)`,
				`CREATE TABLE recovery_points (id TEXT PRIMARY KEY, producing_task_id BIGINT, producing_task_name_snapshot TEXT)`,
				`CREATE TABLE nodes (id BIGINT PRIMARY KEY, name TEXT)`,
			} {
				if err := db.Exec(ddl).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := db.AutoMigrate(&model.WrappedDomainKey{}); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			ring := backupasset.NewKeyring(db, time.Now)
			if _, err := ring.Ensure(ctx, backupasset.KeyDomainCursorSigning); err != nil {
				t.Fatal(err)
			}
			api, err := recovery.NewAPIService(recovery.APIServiceDependencies{DB: db})
			if err != nil {
				t.Fatal(err)
			}
			runtime := &Runtime{contentAuthorizer: &runtimeContentAuthorizer{db: db}, recoveryAPI: api, keyring: ring}
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			point := strings.Repeat("f", 32)
			if err := db.Exec(`INSERT INTO recovery_points VALUES (?, ?, ?)`, point, 44, "backup task").Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`INSERT INTO nodes VALUES (?, ?)`, 5, "node five").Error; err != nil {
				t.Fatal(err)
			}
			for i, owner := range []uint{7, 7, 8} {
				plan, job, item := fmt.Sprintf("%032x", i+1), fmt.Sprintf("%032x", i+11), fmt.Sprintf("%032x", i+21)
				created := now.Add(time.Duration(i) * time.Minute)
				if err := db.Exec(`INSERT INTO backup_asset_recovery_plans VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,0)`, plan, owner, recovery.GuidedPlanEndpoint, point, 5, "root", "isolated", "fail_on_conflict", 1, "", "").Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Exec(`INSERT INTO backup_asset_recovery_jobs VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, job, plan, "queued", "", "none", "isolated", 5, "root", 1, 1, 12, created, created).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Exec(`INSERT INTO backup_asset_recovery_deliveries VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, job, owner, "restores/app", "", "awaiting_files", "", "", nil, "", "").Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Exec(`INSERT INTO backup_asset_recovery_job_items VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,false)`, item, job, 0, "create", "", 12, 0, 0, "", created, created).Error; err != nil {
					t.Fatal(err)
				}
			}
			// Exercise the pre-pagination selector independently of hydration,
			// which also requires sealed per-file assignment evidence.
			if err := db.Exec(`INSERT INTO nodes VALUES (6, 'archive_db'),(7,'node five')`).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`UPDATE backup_asset_recovery_plans SET database_target_node_id=CASE WHEN id=? THEN 7 ELSE 6 END`, fmt.Sprintf("%032x", 1)).Error; err != nil {
				t.Fatal(err)
			}
			checkIDs := func(node uint, term string, offset int, want ...string) {
				t.Helper()
				base := db.Table("backup_asset_recovery_jobs AS j").Joins("JOIN backup_asset_recovery_plans AS p ON p.id=j.plan_id").Where("p.requester_id=? AND p.endpoint=?", 7, recovery.GuidedPlanEndpoint)
				var ids []string
				if err := guidedHistoryMatches(base, GuidedJobFilter{Status: "all", TargetNodeID: node, Query: term}).Order("j.created_at DESC,j.id DESC").Offset(offset).Limit(1).Pluck("j.id", &ids).Error; err != nil || !slices.Equal(ids, want) {
					t.Fatalf("node=%d query=%q ids=%v err=%v", node, term, ids, err)
				}
			}
			checkIDs(6, "", 0, fmt.Sprintf("%032x", 12))
			checkIDs(6, "", 1)
			checkIDs(0, "archive_DB", 0, fmt.Sprintf("%032x", 12))
			checkIDs(0, "archive%", 0)
			checkIDs(5, "node five", 0, fmt.Sprintf("%032x", 12))
			checkIDs(0, "node five", 1, fmt.Sprintf("%032x", 11))
			checkIDs(0, "node five", 2)
			if err := db.Exec(`DELETE FROM nodes WHERE id=6`).Error; err != nil {
				t.Fatal(err)
			}
			checkIDs(6, "", 0, fmt.Sprintf("%032x", 12))
			checkIDs(0, "archive_db", 0)
			if err := db.Exec(`UPDATE backup_asset_recovery_plans SET database_target_node_id=0`).Error; err != nil {
				t.Fatal(err)
			}
			filter := GuidedJobFilter{Status: "active", TargetNodeID: 5, TaskID: 44, Query: "backup", Limit: 1}
			first, err := runtime.ListGuidedJobs(ctx, 7, filter)
			if err != nil || first.ActiveCount != 2 || len(first.Items) != 1 || first.Items[0].JobID != fmt.Sprintf("%032x", 12) || first.NextCursor == "" || first.Items[0].TotalItems != 1 || first.Items[0].EstimatedBytes != 12 {
				t.Fatalf("first=%+v err=%v", first, err)
			}
			filter.Cursor = first.NextCursor
			second, err := runtime.ListGuidedJobs(ctx, 7, filter)
			if err != nil || len(second.Items) != 1 || second.NextCursor != "" || second.Items[0].JobID != fmt.Sprintf("%032x", 11) {
				t.Fatalf("second=%+v err=%v", second, err)
			}
			if _, err := runtime.ListGuidedJobs(ctx, 8, filter); !errors.Is(err, recovery.ErrRecoveryAPIInvalidPage) {
				t.Fatalf("foreign cursor: %v", err)
			}
			filter.Query = "node"
			if _, err := runtime.ListGuidedJobs(ctx, 7, filter); !errors.Is(err, recovery.ErrRecoveryAPIInvalidPage) {
				t.Fatalf("changed filter: %v", err)
			}
			cutoff := now.Add(time.Minute)
			bounded, err := runtime.ListGuidedJobs(ctx, 7, GuidedJobFilter{Status: "all", From: &cutoff, To: &cutoff, Limit: 25})
			if err != nil || bounded.ActiveCount != 2 || len(bounded.Items) != 1 || bounded.Items[0].JobID != fmt.Sprintf("%032x", 12) {
				t.Fatalf("bounded=%+v err=%v", bounded, err)
			}
			empty, err := runtime.ListGuidedJobs(ctx, 7, GuidedJobFilter{Status: "history", Limit: 25})
			if err != nil || empty.ActiveCount != 2 || len(empty.Items) != 0 {
				t.Fatalf("empty=%+v err=%v", empty, err)
			}
			oldJob := fmt.Sprintf("%032x", 11)
			if err := db.Exec(`UPDATE backup_asset_recovery_jobs SET state = ?, failure_category = ? WHERE id = ?`, "needs_attention", "guided_delivery_failed", oldJob).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`UPDATE backup_asset_recovery_job_items SET outcome = ?, bytes_written = 12, verified_size = 12 WHERE job_id = ?`, "succeeded", oldJob).Error; err != nil {
				t.Fatal(err)
			}
			for _, status := range []string{"ready", "not_ready", "unknown"} {
				receipt := guidedReadinessReceipt(t, oldJob, status, now.Add(time.Hour))
				if err := db.Exec(`UPDATE backup_asset_recovery_deliveries SET phase = ?, failure_code = ?, published_at = ?, launch_manifest_digest = ?, publication_evidence_digest = ?, intent_digest = ?, encrypted_execution_receipts = ? WHERE job_id = ?`, "failed", "readiness_timeout", now, strings.Repeat("a", 64), strings.Repeat("b", 64), "intent", receipt, oldJob).Error; err != nil {
					t.Fatal(err)
				}
				history, err := runtime.ListGuidedJobs(ctx, 7, GuidedJobFilter{Status: "history", Limit: 25})
				if err != nil || len(history.Items) != 1 || history.Items[0].GuidedReadiness == nil || history.Items[0].GuidedReadiness.Status != status || history.Items[0].State != recovery.JobStateNeedsAttention || history.Items[0].FailureCode != "readiness_timeout" {
					t.Fatalf("history readiness %s: %+v err=%v", status, history, err)
				}
			}
			if err := db.Exec(`UPDATE backup_asset_recovery_jobs SET state = ?, failure_category = ? WHERE id = ?`, "succeeded", "", oldJob).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`UPDATE backup_asset_recovery_deliveries SET phase = ?, failure_code = ? WHERE job_id = ?`, "succeeded", "", oldJob).Error; err != nil {
				t.Fatal(err)
			}
			successHistory, err := runtime.ListGuidedJobs(ctx, 7, GuidedJobFilter{Status: "history", Limit: 25})
			if err != nil || len(successHistory.Items) != 1 || successHistory.Items[0].GuidedReadiness == nil || successHistory.Items[0].GuidedReadiness.Status != "unknown" {
				t.Fatalf("successful history with unknown recheck: %+v err=%v", successHistory, err)
			}
			if err := db.Exec(`UPDATE backup_asset_recovery_jobs SET state = ?, failure_category = ? WHERE id = ?`, "needs_attention", "guided_delivery_failed", oldJob).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`UPDATE backup_asset_recovery_deliveries SET phase = ? WHERE job_id = ?`, "failed", oldJob).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`UPDATE backup_asset_recovery_deliveries SET failure_code = ? WHERE job_id = ?`, "launch_failed", oldJob).Error; err != nil {
				t.Fatal(err)
			}
			history, err := runtime.ListGuidedJobs(ctx, 7, GuidedJobFilter{Status: "history", Limit: 25})
			if err != nil || len(history.Items) != 1 || history.Items[0].GuidedReadiness != nil {
				t.Fatalf("history non-check failure: %+v err=%v", history, err)
			}
			foreign, err := runtime.ListGuidedJobs(ctx, 8, GuidedJobFilter{Status: "history", Limit: 25})
			if err != nil || len(foreign.Items) != 0 {
				t.Fatalf("foreign history: %+v err=%v", foreign, err)
			}
			if err := db.Exec(`UPDATE backup_asset_recovery_job_items SET bytes_written = 1 WHERE job_id = ?`, first.Items[0].JobID).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := runtime.ListGuidedJobs(ctx, 7, GuidedJobFilter{Status: "all", Limit: 25}); !errors.Is(err, recovery.ErrRecoveryAPIUnavailable) {
				t.Fatalf("invalid pending bytes: %v", err)
			}
		})
	}
}
