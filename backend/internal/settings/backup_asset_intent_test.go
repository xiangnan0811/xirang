package settings

import (
	"context"
	"errors"
	"testing"

	"xirang/backend/internal/model"
)

func TestBackupAssetChangeNotificationsCoalesce(t *testing.T) {
	service := NewService(nil)
	service.NotifyBackupAssetChange()
	service.NotifyBackupAssetChange()
	select {
	case <-service.BackupAssetChanges():
	default:
		t.Fatal("missing change notification")
	}
	select {
	case <-service.BackupAssetChanges():
		t.Fatal("notifications did not coalesce")
	default:
	}
	service.NotifyBackupAssetChange()
	select {
	case <-service.BackupAssetChanges():
	default:
		t.Fatal("notification did not rearm after receive")
	}
}

func TestBackupAssetIntentPrecedenceAndUncachedReads(t *testing.T) {
	const key = "backup_assets.enabled"
	t.Setenv("BACKUP_ASSETS_ENABLED", "")
	db := setupTestDB(t)
	service := NewService(db)
	check := func(want bool, source string) {
		t.Helper()
		got, gotSource, err := service.BackupAssetIntent(context.Background())
		if err != nil || got != want || gotSource != source {
			t.Fatalf("intent = %v, %q, %v; want %v, %q, nil", got, gotSource, err, want, source)
		}
	}

	check(true, "default")
	t.Setenv("BACKUP_ASSETS_ENABLED", "false")
	check(false, "env")
	if err := service.Update(key, "true"); err != nil {
		t.Fatal(err)
	}
	check(true, "db")
	// Warm the legacy cache, then simulate another process changing the row.
	_ = service.GetEffective(key)
	if err := db.Model(&model.SystemSetting{}).Where("key = ?", key).Update("value", "false").Error; err != nil {
		t.Fatal(err)
	}
	check(false, "db")
	t.Setenv("BACKUP_ASSETS_ENABLED", "true")
	check(false, "db")
	if err := service.Delete(key); err != nil {
		t.Fatal(err)
	}
	check(true, "env")
	t.Setenv("BACKUP_ASSETS_ENABLED", "")
	check(true, "default")
}

func TestBackupAssetIntentFailsClosed(t *testing.T) {
	const key = "backup_assets.enabled"
	t.Setenv("BACKUP_ASSETS_ENABLED", "true")
	db := setupTestDB(t)
	service := NewService(db)
	if err := db.Create(&model.SystemSetting{Key: key, Value: "invalid"}).Error; err != nil {
		t.Fatal(err)
	}
	if enabled, source, err := service.BackupAssetIntent(context.Background()); enabled || source != "db" || err == nil {
		t.Fatalf("invalid DB override = %v, %q, %v", enabled, source, err)
	}
	if err := db.Where("key = ?", key).Delete(&model.SystemSetting{}).Error; err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKUP_ASSETS_ENABLED", "invalid")
	if enabled, source, err := service.BackupAssetIntent(context.Background()); enabled || source != "env" || err == nil {
		t.Fatalf("invalid environment = %v, %q, %v", enabled, source, err)
	}
	t.Setenv("BACKUP_ASSETS_ENABLED", "true")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if enabled, _, err := service.BackupAssetIntent(ctx); enabled || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read = %v, %v", enabled, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if enabled, _, err := service.BackupAssetIntent(context.Background()); enabled || err == nil {
		t.Fatalf("failed DB read = %v, %v", enabled, err)
	}
}
