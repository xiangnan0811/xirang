package model

import "gorm.io/gorm"

// ScopeTrafficRunSources uses the stored run start time, since traffic samples
// do not carry a run ID. Legacy samples with no matching snapshot retain their
// normal task-level visibility.
func ScopeTrafficRunSources(q *gorm.DB, ownedIDs []uint) *gorm.DB {
	return q.Where(`NOT EXISTS (SELECT 1 FROM task_runs AS sample_run
		JOIN task_run_source_nodes AS sample_source ON sample_source.run_id = sample_run.id
		WHERE sample_run.task_id = task_traffic_samples.task_id
		AND sample_run.started_at = task_traffic_samples.run_started_at
		AND sample_source.node_id NOT IN ?)`, ownedIDs).
		Where(`NOT EXISTS (SELECT 1 FROM traffic_sample_source_nodes AS retained_source
		WHERE retained_source.sample_id = task_traffic_samples.id
		AND retained_source.node_id NOT IN ?)`, ownedIDs)
}

// AlertSourceNode retains a source identity for an alert after its run expires.
type AlertSourceNode struct {
	AlertID uint `gorm:"primaryKey;autoIncrement:false"`
	NodeID  uint `gorm:"primaryKey;autoIncrement:false"`
}

// TrafficSampleSourceNode retains a source identity after its run expires.
type TrafficSampleSourceNode struct {
	SampleID uint `gorm:"primaryKey;autoIncrement:false"`
	NodeID   uint `gorm:"primaryKey;autoIncrement:false"`
}

// TaskBackupSourceNode is the live reference maintained by SyncCredentials.
type TaskBackupSourceNode struct {
	TaskID uint `gorm:"primaryKey;autoIncrement:false"`
	NodeID uint `gorm:"primaryKey;autoIncrement:false"`
}

// TaskRunSourceNode records the original primary and all v2 sources. A
// historical identity is not a permanent foreign key to a live node.
type TaskRunSourceNode struct {
	RunID        uint `gorm:"primaryKey;autoIncrement:false"`
	NodeID       uint `gorm:"primaryKey;autoIncrement:false"`
	PauseWriters bool
}

// TaskSourceOwnership supplements the existing primary-node and drill checks.
// Use only fixed, qualified SQL column names, never request values. A task-only
// projection has no run expression. Legacy runs have no extra source rows.
func TaskSourceOwnership(taskIDExpr, runIDExpr string, userID uint) (string, []any) {
	args := []any{userID}
	if runIDExpr != "" {
		args = append(args, userID)
	}
	return TaskSourceOwnershipForOwner(taskIDExpr, runIDExpr, "?"), args
}

// TaskSourceOwnershipForOwner evaluates a joined owner in the same statement
// as the protected row, including when sending one event to many operators.
func TaskSourceOwnershipForOwner(taskIDExpr, runIDExpr, userIDExpr string) string {
	condition := `NOT EXISTS (SELECT 1 FROM task_backup_source_nodes AS live_src
		WHERE live_src.task_id = ` + taskIDExpr + ` AND NOT EXISTS (
		SELECT 1 FROM node_owners AS live_owner WHERE live_owner.node_id = live_src.node_id AND live_owner.user_id = ` + userIDExpr + `))`
	if runIDExpr != "" {
		condition += ` AND NOT EXISTS (SELECT 1 FROM task_run_source_nodes AS frozen_src
			WHERE frozen_src.run_id = ` + runIDExpr + ` AND NOT EXISTS (
			SELECT 1 FROM node_owners AS frozen_owner WHERE frozen_owner.node_id = frozen_src.node_id AND frozen_owner.user_id = ` + userIDExpr + `))`
	}
	return condition
}
