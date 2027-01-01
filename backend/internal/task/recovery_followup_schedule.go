package task

import (
	"context"
	"strings"
	"xirang/backend/internal/model"
)

// CheckSchedule projects the current process's scheduler state after commit.
// Startup and periodic reconciliation own repairs; GET never registers a job.
func (v *RecoveryFollowupView) CheckSchedule(ctx context.Context, runner TaskRunner) {
	if v.Action != "migrate" {
		return
	}
	v.SchedulePending = true
	m, ok := runner.(*Manager)
	if !ok || m == nil || m.db == nil {
		return
	}
	m.scheduleMu.Lock()
	defer m.scheduleMu.Unlock()
	var tasks []model.Task
	if err := m.db.WithContext(ctx).Select("id, enabled, archived_at, cron_spec, next_run_at").Where("id IN ?", []uint{v.sourceID, v.TaskID}).Find(&tasks).Error; err != nil || len(tasks) != 2 {
		return
	}
	for _, item := range tasks {
		expected := item.Enabled && item.ArchivedAt == nil && strings.TrimSpace(item.CronSpec) != ""
		registered := m.scheduler != nil && m.scheduler.HasTask(item.ID)
		if expected != registered || expected && item.NextRunAt == nil {
			return
		}
	}
	v.SchedulePending = false
}
