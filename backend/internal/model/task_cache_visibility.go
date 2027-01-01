package model

import "gorm.io/gorm"

// TaskCacheSourceNode identifies the actual writer of one task cache field.
// RunID is evidence only: pruning a run must not change authorization.
type TaskCacheSourceNode struct {
	TaskID uint   `gorm:"primaryKey;autoIncrement:false"`
	NodeID uint   `gorm:"primaryKey;autoIncrement:false"`
	RunID  uint   `gorm:"not null"`
	Field  string `gorm:"column:cache_field;primaryKey;not null"`
}

// VisibleTaskStatus is also used for status filtering, before pagination.
const VisibleTaskStatus = `(CASE WHEN hidden_cache.status IS NULL THEN tasks.status ELSE COALESCE(latest_backup_run.status,'pending') END)`

// JoinTaskStatus projects the latest ordinary execution visible on the current
// node. Operators must also own the writer of the aggregate cache. A socket's
// original node set, if supplied, is an additional ceiling on both decisions.
func JoinTaskStatus(query *gorm.DB, scoped bool, userID uint, ceiling []uint) *gorm.DB {
	var scope string
	var args []any
	if scoped {
		condition, params := TaskSourceOwnership("candidate.task_id", "candidate.id", userID)
		scope, args = " AND "+condition, params
		if ceiling != nil {
			scope += ` AND NOT EXISTS (SELECT 1 FROM task_run_source_nodes frozen WHERE frozen.run_id = candidate.id AND frozen.node_id NOT IN ?)`
			args = append(args, ceiling)
		}
	}
	query = query.Joins(`LEFT JOIN task_runs AS latest_backup_run ON latest_backup_run.id = (
		SELECT candidate.id FROM task_runs AS candidate WHERE candidate.task_id = tasks.id
		AND candidate.node_id_snapshot = tasks.node_id AND candidate.node_id_snapshot > 0
		AND LOWER(TRIM(COALESCE(candidate.trigger_type,''))) NOT IN ('restore','drill','migration')`+scope+`
		ORDER BY candidate.id DESC LIMIT 1)`, args...)
	if !scoped {
		return query
	}
	missing := `NOT EXISTS (SELECT 1 FROM node_owners owner WHERE owner.node_id = src.node_id AND owner.user_id = ?)`
	params := []any{userID}
	if ceiling != nil {
		missing += " OR src.node_id NOT IN ?"
		params = append(params, ceiling)
	}
	return query.Joins(`LEFT JOIN (
		SELECT src.task_id,
		 MAX(CASE WHEN src.cache_field='status' THEN 1 END) AS status,
		 MAX(CASE WHEN src.cache_field='last_error' THEN 1 END) AS last_error,
		 MAX(CASE WHEN src.cache_field='last_run_at' THEN 1 END) AS last_run_at,
		 MAX(CASE WHEN src.cache_field='retry_count' THEN 1 END) AS retry_count,
		 MAX(CASE WHEN src.cache_field='verify_status' THEN 1 END) AS verify_status
		FROM task_cache_source_nodes src WHERE (`+missing+`) GROUP BY src.task_id
	) AS hidden_cache ON hidden_cache.task_id=tasks.id`, params...)
}
