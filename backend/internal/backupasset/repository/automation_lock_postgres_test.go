package repository

import (
	"context"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func TestAutomationLockSerializesTaskEditPostgres(t *testing.T) {
	fixture := newPostgresRsyncRestoreResolverFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var point model.RecoveryPoint
	if err := fixture.db.WithContext(ctx).First(&point, "id = ?", fixture.ref.RecoveryPointID).Error; err != nil {
		t.Fatal(err)
	}
	if point.ProducingTaskID == nil {
		t.Fatal("fixture has no task")
	}
	taskID := *point.ProducingTaskID
	holder := fixture.db.WithContext(ctx).Begin()
	if holder.Error != nil {
		t.Fatal(holder.Error)
	}
	defer holder.Rollback()
	if err := authoritylock.LockAutomation(ctx, holder); err != nil {
		t.Fatal(err)
	}
	var holderPID int
	if err := holder.Raw("SELECT pg_backend_pid()").Scan(&holderPID).Error; err != nil {
		t.Fatal(err)
	}
	if err := holder.Model(&model.Task{}).Where("id = ?", taskID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		result <- fixture.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := authoritylock.LockAutomation(ctx, tx); err != nil {
				return err
			}
			var task model.Task
			if err := tx.First(&task, taskID).Error; err != nil {
				return err
			}
			if task.Enabled {
				return gorm.ErrInvalidData
			}
			return nil
		})
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int64
		if err := fixture.db.WithContext(ctx).Raw(`SELECT COUNT(*) FROM pg_locks waiting JOIN pg_locks held
			ON held.locktype = waiting.locktype AND held.database = waiting.database
			AND held.classid = waiting.classid AND held.objid = waiting.objid AND held.objsubid = waiting.objsubid
			WHERE waiting.locktype = 'advisory' AND NOT waiting.granted AND held.granted AND held.pid = ?
			AND held.pid = ANY(pg_blocking_pids(waiting.pid))`, holderPID).Scan(&waiting).Error; err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("automation operation bypassed edit lock: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := holder.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatalf("automation operation did not observe committed task edit: %v", err)
	}
}
