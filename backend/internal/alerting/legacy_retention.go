package alerting

import (
	"fmt"
	"time"

	"xirang/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// LegacyRetentionPausedCode identifies the open safety alert for one Task.
func LegacyRetentionPausedCode(taskID uint) string {
	return fmt.Sprintf("XR-RETN-LEGACY-%d", taskID)
}

// RaiseLegacyRetentionPaused reports that ownership of legacy backup data is
// insufficiently proven for automatic retention. Keep one open alert per Task.
func (d *Dispatcher) RaiseLegacyRetentionPaused(task model.Task) error {
	code := LegacyRetentionPausedCode(task.ID)
	taskID := task.ID
	alert := model.Alert{
		NodeID: task.NodeID, NodeName: task.Node.Name, TaskID: &taskID,
		Severity: "warning", Status: "open", ErrorCode: code,
		Message: "保留清理已暂停：无法证明历史备份的归属或保留策略。", TriggeredAt: time.Now(),
		DeliveryDecision: model.AlertDeliveryDecisionPending,
	}
	created := false
	err := d.DB.Transaction(func(tx *gorm.DB) error {
		var locked model.Task
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").First(&locked, taskID).Error; err != nil {
			return err
		}
		var existing model.Alert
		result := tx.Where("error_code = ? AND status IN ?", code, []string{"open", "acked"}).Limit(1).Find(&existing)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 0 {
			return nil
		}
		if err := tx.Create(&alert).Error; err != nil {
			return err
		}
		created = true
		return nil
	})
	if err != nil || !created {
		return err
	}
	alertsTotal.WithLabelValues(alert.Severity).Inc()
	return d.dispatchCreatedAlert(&alert)
}
