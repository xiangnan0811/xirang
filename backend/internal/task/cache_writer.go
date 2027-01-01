package task

import (
	"strings"

	"gorm.io/gorm"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

// updateCacheWriter runs only after the aggregate CAS succeeded and in the
// same transaction. A run-only update must never call it. Fields omitted by a
// partial update keep their original owners, even after history is pruned.
func updateCacheWriter(tx *gorm.DB, entity model.Task, runID uint, updates map[string]any) error {
	if entity.ExecutorType != backupsource.ExecutorType {
		return nil
	}
	var fields []string
	for _, name := range []string{"status", "last_error", "last_run_at", "retry_count", "verify_status"} {
		if _, ok := updates[name]; ok {
			fields = append(fields, name)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	if err := tx.Exec(`DELETE FROM task_cache_source_nodes WHERE task_id=? AND cache_field IN ?`, entity.ID, fields).Error; err != nil {
		return err
	}
	// A task-level action (pause/cancel) has no run-specific source. Similarly,
	// v1 executions have no extra source set beyond ordinary task authorization.
	if runID == 0 {
		return nil
	}
	return tx.Exec(`INSERT INTO task_cache_source_nodes(task_id,cache_field,node_id,run_id)
 SELECT ?,fields.name,src.node_id,src.run_id FROM task_run_source_nodes src CROSS JOIN
 (SELECT 'status' AS name UNION ALL SELECT 'last_error' UNION ALL SELECT 'last_run_at' UNION ALL SELECT 'retry_count' UNION ALL SELECT 'verify_status') fields
 WHERE src.run_id=? AND fields.name IN ?`, entity.ID, runID, fields).Error
}

// Entry can be compensated before the provider starts. Only the three fields
// changed on entry need a backup. This set is bounded by one attempt per task.
func enterCacheWriter(tx *gorm.DB, entity model.Task, runID uint, updates map[string]any) error {
	if entity.ExecutorType != backupsource.ExecutorType {
		return nil
	}
	if err := discardPriorCacheWriter(tx, entity); err != nil {
		return err
	}
	if err := tx.Exec(`UPDATE task_cache_source_nodes SET cache_field='prior_' || cache_field WHERE task_id=? AND cache_field IN ('status','last_error','last_run_at')`, entity.ID).Error; err != nil {
		return err
	}
	return updateCacheWriter(tx, entity, runID, updates)
}

func discardPriorCacheWriter(tx *gorm.DB, entity model.Task) error {
	if entity.ExecutorType != backupsource.ExecutorType {
		return nil
	}
	return tx.Exec(`DELETE FROM task_cache_source_nodes WHERE task_id=? AND cache_field IN ('prior_status','prior_last_error','prior_last_run_at')`, entity.ID).Error
}

func restoreCacheWriter(tx *gorm.DB, entity model.Task) error {
	if entity.ExecutorType != backupsource.ExecutorType {
		return nil
	}
	if err := tx.Exec(`DELETE FROM task_cache_source_nodes WHERE task_id=? AND cache_field IN ('status','last_error','last_run_at')`, entity.ID).Error; err != nil {
		return err
	}
	return tx.Exec(`UPDATE task_cache_source_nodes SET cache_field=substr(cache_field,7) WHERE task_id=? AND cache_field IN ('prior_status','prior_last_error','prior_last_run_at')`, entity.ID).Error
}

// Every run created outside reserveTaskRun must also carry the frozen source
// set. Never reconstruct a queued run's authority from later task edits.
func freezeChildSources(tx *gorm.DB, entity model.Task, run *model.TaskRun) error {
	if entity.ExecutorType != backupsource.ExecutorType {
		return tx.Create(run).Error
	}
	sources, err := taskSourceSnapshot(entity)
	if err != nil {
		return err
	}
	if strings.EqualFold(run.TriggerType, "retry") && run.BackupConfigFingerprint == "" {
		if err := loadTaskNodeForFingerprint(tx, &entity); err != nil {
			return err
		}
		run.BackupConfigFingerprint = model.TaskRunBackupConfigFingerprint(entity)
		if run.BackupConfigFingerprint == "" {
			return errTaskRunBackupBindingMismatch
		}
	}
	if err := tx.Create(run).Error; err != nil {
		return err
	}
	return saveRunSources(tx, run.ID, sources)
}
