package ga

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/model"
)

func TestImportInventoryValidationUsesTransactionFactsAndRollsBack(t *testing.T) {
	for _, changed := range []string{"none", "class", "digest"} {
		t.Run(changed, func(t *testing.T) {
			db := openInventoryTestDB(t)
			pool, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			pool.SetMaxOpenConns(1)
			ctx := context.Background()
			inventory := NewInventoryService(InventoryDependencies{DB: db})
			if _, err := inventory.DryRun(ctx); err != nil {
				t.Fatal(err)
			}
			ready := NewDatabaseReadiness(DatabaseReadinessDependencies{DB: db, ExportValid: alwaysReady, KeysReady: alwaysReady})
			accepted, err := ready.CurrentReadiness(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = db.Transaction(func(tx *gorm.DB) error {
				now := time.Now().UTC()
				switch changed {
				case "class":
					if err := tx.Create(&model.BackupAssetManagedHistoryLatch{ID: "installation", Scope: "installation", FirstSemantics: "native_snapshot", FirstOrigin: "publication", FirstSeenAt: now, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
						return err
					}
				case "digest":
					if err := tx.Create(&model.Task{Name: "imported-command", NodeID: 1, ExecutorType: "command"}).Error; err != nil {
						return err
					}
				}
				return ValidateInventoryForEnablement(ctx, tx, accepted)
			})
			if changed == "none" && err != nil {
				t.Fatal(err)
			}
			if changed != "none" && !errors.Is(err, ErrEnablementAckRequired) {
				t.Fatalf("validation error=%v", err)
			}
			var tasks, latches int64
			if err := db.Model(&model.Task{}).Count(&tasks).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.BackupAssetManagedHistoryLatch{}).Count(&latches).Error; err != nil {
				t.Fatal(err)
			}
			if tasks != 0 || latches != 0 {
				t.Fatalf("transaction retained tasks=%d latches=%d", tasks, latches)
			}
		})
	}
}
