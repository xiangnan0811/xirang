package repository

import (
	"context"

	"gorm.io/gorm"

	"xirang/backend/internal/model"
)

// VerifiedMutableRcloneHeads returns only uniquely established mutable resource
// heads. Reservations can precede writes, so completion order, not run ID,
// determines which writer last changed a resource.
func VerifiedMutableRcloneHeads(ctx context.Context, db *gorm.DB, keys []string) (map[string]model.TaskRun, error) {
	heads := make(map[string]model.TaskRun, len(keys))
	if len(keys) == 0 {
		return heads, nil
	}
	base := db.WithContext(ctx).Table("task_runs AS r").Where("r.resource_key IN ? AND LOWER(TRIM(COALESCE(r.trigger_type, ''))) NOT IN ? AND TRIM(COALESCE(r.backup_generation_state, '')) <> ?", keys, []string{"restore", "drill", "migration"}, model.TaskRunGenerationStateNoStart)
	ranked := base.Select(`r.id, r.task_id, r.node_id_snapshot, r.resource_key,
 r.backup_config_fingerprint, r.backup_generation_state, r.status, r.finished_at,
 ROW_NUMBER() OVER (PARTITION BY r.resource_key ORDER BY
 CASE WHEN r.finished_at IS NULL THEN 0 ELSE 1 END, r.finished_at DESC, r.id DESC) AS resource_rank`)
	var runs []model.TaskRun
	if err := db.WithContext(ctx).Table("(?) AS resource_ranked", ranked).Where("resource_rank <= 2").Order("resource_key, resource_rank").Find(&runs).Error; err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(keys))
	for _, run := range runs {
		if !seen[run.ResourceKey] {
			seen[run.ResourceKey] = true
			if run.FinishedAt != nil && !run.FinishedAt.IsZero() && run.Status == model.TaskRunStatusSuccess && run.BackupGenerationState == model.TaskRunGenerationStateVerified {
				heads[run.ResourceKey] = run
			}
			continue
		}
		if head, ok := heads[run.ResourceKey]; ok && (run.FinishedAt == nil || head.FinishedAt.Equal(*run.FinishedAt)) {
			delete(heads, run.ResourceKey)
		}
	}
	return heads, nil
}
