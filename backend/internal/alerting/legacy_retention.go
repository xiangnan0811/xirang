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

// ManagedRetentionRequestFailedCode identifies a failed managed retention request.
func ManagedRetentionRequestFailedCode(taskID uint) string {
	return fmt.Sprintf("XR-RETN-MANAGED-%d", taskID)
}

// RetentionAdmissionFailedCode identifies a retention admission failure.
func RetentionAdmissionFailedCode(taskID uint) string {
	return fmt.Sprintf("XR-RETN-ADMISSION-%d", taskID)
}

// RaiseLegacyRetentionPaused reports insufficiently proven legacy ownership.
func (d *Dispatcher) RaiseLegacyRetentionPaused(task model.Task) error {
	return d.raiseRetentionAlert(task, LegacyRetentionPausedCode(task.ID), "旧版备份自动清理已暂停：无法证明历史备份的归属或保留策略，存储可能持续增长。")
}

// RaiseManagedRetentionRequestFailed reports a request that was not accepted
// or whose retention policy could not be evaluated.
func (d *Dispatcher) RaiseManagedRetentionRequestFailed(task model.Task) error {
	return d.raiseRetentionAlert(task, ManagedRetentionRequestFailedCode(task.ID), "托管备份保留请求未成功受理或完成策略评估，自动清理可能延迟。")
}

// RaiseRetentionAdmissionFailed reports an unclassified retention admission failure.
func (d *Dispatcher) RaiseRetentionAdmissionFailed(task model.Task) error {
	return d.raiseRetentionAlert(task, RetentionAdmissionFailedCode(task.ID), "保留清理无法确认准入，自动清理可能延迟。")
}

func (d *Dispatcher) raiseRetentionAlert(task model.Task, code, message string) error {
	taskID := task.ID
	alert := model.Alert{
		NodeID: task.NodeID, NodeName: task.Node.Name, TaskID: &taskID,
		Severity: "warning", Status: "open", ErrorCode: code,
		Message: message, TriggeredAt: time.Now(),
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
