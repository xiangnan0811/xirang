package repository

import (
	"context"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/config"
	"xirang/backend/internal/database"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestRcloneSummaryPostgresUsesCallerConnection(t *testing.T) {
	migratedDB := openProducerRetentionIntegrationDB(t, "postgres")
	dialector, ok := migratedDB.Dialector.(*postgres.Dialector)
	if !ok || dialector.Config == nil || dialector.DSN == "" {
		t.Fatal("PostgreSQL fixture has no scoped DSN")
	}
	// The migration driver retains a dedicated connection on its source pool.
	// All service and settings dependencies below share this fresh scoped pool.
	db, err := database.Open(config.Config{DBType: "postgres", PostgresDSN: dialector.DSN})
	if err != nil {
		t.Fatalf("open migrated fixture pool: %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	fixture := newRclonePortableVersioningWorkflowFixtureWithDB(t, db)
	record, ok := fixture.service.rclonePreflights.get(fixture.preflight.PreflightID)
	if !ok {
		t.Fatal("missing ready candidate")
	}
	values := completeRepositoryFoundationSettings(true)
	rows := make([]model.SystemSetting, 0, len(values))
	for _, key := range settings.BackupAssetFoundationSettingKeys() {
		value, ok := values[key]
		if !ok {
			t.Fatalf("missing setting %q", key)
		}
		rows = append(rows, model.SystemSetting{Key: key, Value: value})
	}
	if err := db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"})}).Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	fixture.service.foundation = backupasset.NewFoundationService(settings.NewService(db))
	tombstones, err := NewLifecycleManagedHistoryTombstones(db)
	if err != nil {
		t.Fatal(err)
	}
	fixture.service.history, err = NewManagedHistoryResolver(ManagedHistoryResolverDependencies{DB: db, Tombstones: tombstones})
	if err != nil {
		t.Fatal(err)
	}
	if stats := pool.Stats(); stats.InUse != 0 {
		t.Fatalf("fixture left connections checked out: %+v", stats)
	}
	previous := pool.Stats().MaxOpenConnections
	pool.SetMaxOpenConns(1)
	defer pool.SetMaxOpenConns(previous)
	snapshotCtx, cancelSnapshot := context.WithTimeout(context.Background(), 3*time.Second)
	if err := database.WithReadonlySnapshot(snapshotCtx, db, func(snapshot *gorm.DB) error {
		var readOnly string
		if err := snapshot.Raw("SHOW transaction_read_only").Scan(&readOnly).Error; err != nil {
			return err
		}
		if readOnly != "on" {
			t.Fatalf("snapshot transaction_read_only = %q", readOnly)
		}
		summary, err := fixture.service.RcloneVersioningSummaryTx(snapshotCtx, snapshot, fixture.task.ID)
		if err != nil || summary.State != backupasset.RcloneStateReady {
			t.Fatalf("read-only ready summary = %+v, err=%v", summary, err)
		}
		return nil
	}); err != nil {
		cancelSnapshot()
		t.Fatalf("read-only summary snapshot: %v (pool=%+v)", err, pool.Stats())
	}
	cancelSnapshot()
	// Acquire the only pool slot independently of GORM, then use a fresh
	// context for the writable phase. This distinguishes a leaked snapshot
	// connection from a deadline consumed by the preceding read.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	connection, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("borrow pool slot after snapshot: %v (pool=%+v)", err, pool.Stats())
	}
	var one int
	if err := connection.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil || one != 1 {
		_ = connection.Close()
		t.Fatalf("use pool slot after snapshot: value=%d err=%v", one, err)
	}
	if err := connection.Close(); err != nil {
		t.Fatalf("release pool slot after snapshot: %v", err)
	}
	tx := db.WithContext(ctx).Begin()
	if tx.Error != nil {
		t.Fatalf("begin transaction after snapshot: %v (pool=%+v, statement pool=%T)", tx.Error, pool.Stats(), db.Statement.ConnPool)
	}
	defer tx.Rollback()
	summary, err := fixture.service.RcloneVersioningSummaryTx(ctx, tx, fixture.task.ID)
	if err != nil || summary.State != backupasset.RcloneStateReady {
		t.Fatalf("ready summary = %+v, err=%v", summary, err)
	}
	if err := tx.Model(&model.SystemSetting{}).Where("key = ?", "backup_assets.manifest_timeout").Update("value", "1h").Error; err != nil {
		t.Fatal(err)
	}
	_, ready, err := fixture.service.rcloneCandidateProgressTx(ctx, tx, fixture.task.ID, fixture.revision)
	if err != nil || ready {
		t.Fatalf("candidate after transaction-local setting change ready=%t err=%v", ready, err)
	}
	available, err := fixture.service.history.rcloneCleanRollbackAvailableTx(ctx, tx, record.candidate.plan.repository.ID)
	if err != nil || !available {
		t.Fatalf("clean rollback available=%t err=%v", available, err)
	}
	receipt := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := tx.Create(&model.RecoveryPointLifecycleTombstone{
		RecoveryPointID: "ffffffffffffffffffffffffffffffff", RepositoryID: record.candidate.plan.repository.ID,
		OriginalSemantics: string(backupasset.PointNativeSnapshot), TerminalOperation: string(backupasset.LifecycleRetentionExpire),
		TerminalState: string(backupasset.RecoveryPointExpired), ManagedHistory: true, ResultCode: "provider_deleted", CreatedAt: fixture.now,
		PurgedAt: &fixture.now, DeletionReceiptDigest: &receipt,
	}).Error; err != nil {
		t.Fatal(err)
	}
	available, err = fixture.service.history.rcloneCleanRollbackAvailableTx(ctx, tx, record.candidate.plan.repository.ID)
	if err != nil || available {
		t.Fatalf("transaction-local tombstone available=%t err=%v", available, err)
	}
}
