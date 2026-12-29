package alerting

import (
	"context"
	"fmt"
	"time"

	"xirang/backend/internal/backupasset/ga"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

// ReconcileAssetAlerts runs on the serialized inventory pass. Acknowledging an
// incident must not reopen it on every check. Recovery has its own delivery
// receipt, so a restart cannot resend the same transition.
func (d *Dispatcher) ReconcileAssetAlerts(ctx context.Context, state string, issues []ga.Issue) error {
	const prefix = model.AssetAutomationPrefix
	if state == "checking" {
		return nil
	} // Pending reconciliation cannot prove recovery.
	type incident struct {
		taskID  *uint
		message string
	}
	active := make(map[string]incident)
	if state == "blocked" {
		active[prefix+"SERVICE"] = incident{message: "备份文件服务暂时无法启用，请在备份概览查看原因。"}
	}
	for _, issue := range issues {
		if issue.Code != "repository_mismatch" && issue.Code != "backup_blocked" {
			continue
		}
		for _, id := range issue.TaskIDs {
			if id > 0 {
				active[fmt.Sprintf("%sTASK-%d", prefix, id)] = incident{
					taskID:  &id,
					message: fmt.Sprintf("任务 #%d 的备份可能被阻止，请核对仓库关联。", id),
				}
			}
		}
	}
	var open []model.Alert
	db := d.DB.WithContext(ctx)
	if err := db.Where("error_code LIKE ? AND status IN ?", prefix+"%", []string{"open", "acked"}).Find(&open).Error; err != nil {
		return err
	}
	for _, prior := range open {
		if current, present := active[prior.ErrorCode]; present {
			// A fresh inventory match supplies the missing link on older incidents.
			// Never infer it from a message or replay the original delivery.
			if current.taskID != nil && prior.TaskID == nil {
				if err := db.Model(&model.Alert{}).
					Where("id = ? AND task_id IS NULL AND status IN ?", prior.ID, []string{"open", "acked"}).
					UpdateColumn("task_id", *current.taskID).Error; err != nil {
					return err
				}
			}
			delete(active, prior.ErrorCode)
			continue
		}
		// Incomplete inventory cannot prove a task has recovered.
		if state == "blocked" && prior.ErrorCode != prefix+"SERVICE" {
			continue
		}
		now := time.Now().UTC()
		notice := model.Alert{NodeName: "localhost", TaskID: prior.TaskID, Status: "resolved", Severity: "warning", ErrorCode: prior.ErrorCode + "-END", Message: "备份资产问题已解除，请在备份概览查看当前状态。", TriggeredAt: now, DeliveryDecision: model.AlertDeliveryDecisionPending}
		if err := db.Transaction(func(tx *gorm.DB) error {
			result := tx.Model(&model.Alert{}).Where("id = ? AND status IN ?", prior.ID, []string{"open", "acked"}).Update("status", "resolved")
			if result.Error != nil || result.RowsAffected == 0 || state == "disabled" {
				return result.Error
			}
			return tx.Create(&notice).Error
		}); err != nil {
			return err
		}
		if notice.ID != 0 {
			if err := d.dispatchCreatedAlert(&notice); err != nil {
				return err
			}
		}
	}
	for code, current := range active {
		if err := d.raiseAndDispatch(&model.Alert{NodeName: "localhost", TaskID: current.taskID, Status: "open", Severity: "warning", ErrorCode: code, Message: current.message, TriggeredAt: time.Now().UTC()}); err != nil {
			return err
		}
	}
	return nil
}
