package model

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/secure"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestGuidedTargetIdentityAndLeafSurviveReopen(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_GUIDED_TARGET_MODEL_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	path := filepath.Join(t.TempDir(), "guided-target.db")
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&BackupAssetGuidedTarget{}); err != nil {
		t.Fatal(err)
	}
	target := BackupAssetGuidedTarget{PlanID: "plan", TargetNodeID: 1, TargetRootID: "root", EncryptedLeaf: "private-leaf", ParentDevice: math.MaxUint64, ParentInode: 1 << 63, ParentMountID: 42}
	if err := db.Create(&target).Error; err != nil {
		t.Fatal(err)
	}
	var stored struct{ EncryptedLeaf, ParentDevice, ParentInode string }
	if err := db.Table(target.TableName()).Select("encrypted_leaf, parent_device, parent_inode").Where("plan_id = ?", target.PlanID).Scan(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored.EncryptedLeaf, "enc:") || strings.Contains(stored.EncryptedLeaf, "private-leaf") || stored.ParentDevice != "18446744073709551615" || stored.ParentInode != "9223372036854775808" {
		t.Fatalf("unexpected stored target: %+v", stored)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err = db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	var loaded BackupAssetGuidedTarget
	if err := db.First(&loaded, "plan_id = ?", target.PlanID).Error; err != nil {
		t.Fatal(err)
	}
	if loaded.EncryptedLeaf != "private-leaf" || loaded.ParentDevice != math.MaxUint64 || loaded.ParentInode != 1<<63 || loaded.ParentMountID != 42 {
		t.Fatalf("incorrect reopened target: %+v", loaded)
	}
	encoded, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != "{}" {
		t.Fatalf("guided target leaked into JSON: %s", encoded)
	}
}
