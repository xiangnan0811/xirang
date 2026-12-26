// Package authoritylock provides transaction-scoped locks shared by backup
// automation and the task writers that change its safety decisions.
package authoritylock

import (
	"context"
	"fmt"

	"gorm.io/gorm"
)

const automationKey = "xirang:backup-asset-automation:v1"

// LockAutomation must be the first database operation in the caller's write
// transaction, before task, target-ownership, or repository locks.
func LockAutomation(ctx context.Context, tx *gorm.DB) error {
	if tx == nil {
		return fmt.Errorf("automation lock database is unavailable")
	}
	var err error
	switch tx.Name() {
	case "postgres":
		err = tx.WithContext(ctx).Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", automationKey).Error
	case "sqlite":
		// This acquires SQLite's write reservation even when there are no tasks.
		err = tx.WithContext(ctx).Exec("UPDATE tasks SET id = id WHERE 0").Error
	default:
		return fmt.Errorf("unsupported automation lock database: %s", tx.Name())
	}
	if err != nil {
		return fmt.Errorf("lock backup asset automation: %w", err)
	}
	return nil
}
