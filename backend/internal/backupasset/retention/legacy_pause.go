package retention

import (
	"context"
	"fmt"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

// PausedLegacyTasks returns Tasks with an unresolved legacy-retention safety alert.
func PausedLegacyTasks(ctx context.Context, db *gorm.DB) ([]uint, error) {
	if db == nil {
		return nil, fmt.Errorf("retention database is unavailable")
	}
	var ids []uint
	err := db.WithContext(ctx).Model(&model.Alert{}).
		Where("error_code LIKE ? AND status IN ? AND task_id IS NOT NULL", "XR-RETN-LEGACY-%", []string{"open", "acked"}).
		Distinct("task_id").Order("task_id").Pluck("task_id", &ids).Error
	return ids, err
}
