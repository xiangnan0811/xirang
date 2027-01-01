package handlers

import (
	"fmt"
	"strings"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

// visibleSourceTaskIDs must be used on the same read snapshot as the consuming query.
func visibleSourceTaskIDs(db *gorm.DB, ownedIDs []uint) (*gorm.DB, error) {
	hidden, err := model.TaskIDsWithUnownedSources(db, ownedIDs)
	if err != nil {
		return nil, err
	}
	query := db.Table("tasks").Select("id").Where("node_id IN ?", ownedIDs)
	if len(hidden) > 0 {
		query = query.Where("id NOT IN ?", hidden)
	}
	return query, nil
}

// scopeSourceHistory preserves retained rows with no current task, while requiring
// ownership of every current and recorded run source whenever they still exist.
// Expressions are fixed SQL column names supplied by these handlers.
func scopeSourceHistory(db, query *gorm.DB, taskExpr, runExpr string, ownedIDs []uint) (*gorm.DB, error) {
	visible, err := visibleSourceTaskIDs(db, ownedIDs)
	if err != nil {
		return nil, err
	}
	query = query.Where(fmt.Sprintf("(NOT EXISTS (SELECT 1 FROM tasks AS scoped_task WHERE scoped_task.id = %s) OR %s IN (?))", taskExpr, taskExpr), visible).
		Where(fmt.Sprintf("NOT EXISTS (SELECT 1 FROM task_backup_source_nodes AS scoped_source WHERE scoped_source.task_id = %s AND scoped_source.node_id NOT IN ?)", taskExpr), ownedIDs)
	if runExpr != "" {
		query = query.Where(fmt.Sprintf("NOT EXISTS (SELECT 1 FROM task_run_source_nodes AS scoped_run_source WHERE scoped_run_source.run_id = %s AND scoped_run_source.node_id NOT IN ?)", runExpr), ownedIDs)
	}
	return query, nil
}

// Snapshot counters use the original event node. Only a current or recorded
// multi-source relationship adds a dependency on the task's current primary.
// Callers already restrict the run/sample node to the operator's ownership.
func scopeSnapshotHistory(db, query *gorm.DB, taskExpr, runExpr string, ownedIDs []uint) (*gorm.DB, error) {
	hidden, err := model.TaskIDsWithUnownedSources(db, ownedIDs)
	if err != nil {
		return nil, err
	}
	if len(hidden) > 0 {
		query = query.Where(taskExpr+" NOT IN ?", hidden)
	}
	live := "SELECT 1 FROM task_backup_source_nodes AS current_source WHERE current_source.task_id = " + taskExpr
	query = query.Where("NOT EXISTS ("+live+" AND current_source.node_id NOT IN ?)", ownedIDs)
	var frozen string
	if runExpr != "" {
		run := "SELECT 1 FROM task_run_source_nodes AS run_source WHERE run_source.run_id = " + runExpr
		query = query.Where("NOT EXISTS ("+run+" AND run_source.node_id NOT IN ?)", ownedIDs)
		frozen = "EXISTS (" + run + ")"
	} else {
		// A sample can outlive its execution. Require the original sources
		// both before and after the retention transaction detaches the run.
		query = model.ScopeTrafficRunSources(query, ownedIDs)
		frozen = `EXISTS (SELECT 1 FROM task_runs AS sample_run JOIN task_run_source_nodes AS sample_source ON sample_source.run_id = sample_run.id
			WHERE sample_run.task_id = task_traffic_samples.task_id AND sample_run.started_at = task_traffic_samples.run_started_at)
			OR EXISTS (SELECT 1 FROM traffic_sample_source_nodes AS retained WHERE retained.sample_id = task_traffic_samples.id)`
	}
	return query.Where("NOT EXISTS (SELECT 1 FROM tasks AS current_task WHERE current_task.id = "+taskExpr+
		" AND current_task.node_id NOT IN ? AND (EXISTS ("+live+") OR "+frozen+"))", ownedIDs), nil
}

// scopeRetainedAlertSources protects alert evidence after its run is removed.
func scopeRetainedAlertSources(query *gorm.DB, alertExpr string, ownedIDs []uint) *gorm.DB {
	return query.Where(fmt.Sprintf("NOT EXISTS (SELECT 1 FROM alert_source_nodes AS retained_source WHERE retained_source.alert_id = %s AND retained_source.node_id NOT IN ?)", alertExpr), ownedIDs)
}

// latestVisibleCompletions applies task visibility before selecting each node's
// newest fact, so an inaccessible task cannot affect the freshness result.
func latestVisibleCompletions(db *gorm.DB, nodeIDs, ownedIDs []uint) (map[uint]model.BackupCompletion, error) {
	result := make(map[uint]model.BackupCompletion)
	if len(nodeIDs) == 0 || len(ownedIDs) == 0 {
		return result, nil
	}
	// Bind the ownership set once, including the subset of nodes requested
	// by the caller. Repeating it in each predicate exceeds SQLite's limit.
	requested := make(map[uint]bool, len(nodeIDs))
	for _, id := range nodeIDs {
		requested[id] = true
	}
	hidden, err := model.TaskIDsWithUnownedSources(db, ownedIDs)
	if err != nil {
		return nil, err
	}
	values := make([]string, len(ownedIDs))
	args := make([]any, 0, len(ownedIDs)+2)
	for i, id := range ownedIDs {
		values[i] = "(CAST(? AS BIGINT),0)"
		if requested[id] {
			values[i] = "(CAST(? AS BIGINT),1)"
		}
		args = append(args, id)
	}
	ranked := `WITH owned(node_id,requested) AS (VALUES ` + strings.Join(values, ",") + `)
		SELECT * FROM (SELECT bc.*, ROW_NUMBER() OVER (PARTITION BY bc.node_id ORDER BY bc.completed_at DESC, bc.id DESC) AS row_number
		FROM backup_completions AS bc WHERE bc.evidence_status = ? AND bc.node_id IN (SELECT node_id FROM owned WHERE requested=1)
		AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id=bc.task_id AND t.node_id NOT IN (SELECT node_id FROM owned))
		AND NOT EXISTS (SELECT 1 FROM task_backup_source_nodes s WHERE s.task_id=bc.task_id AND s.node_id NOT IN (SELECT node_id FROM owned))
		AND NOT EXISTS (SELECT 1 FROM task_run_source_nodes s WHERE s.run_id=bc.task_run_id AND s.node_id NOT IN (SELECT node_id FROM owned))`
	args = append(args, model.BackupCompletionEvidenceVerified)
	if len(hidden) > 0 {
		ranked += " AND (bc.task_id IS NULL OR bc.task_id NOT IN ?)"
		args = append(args, hidden)
	}
	var rows []model.BackupCompletion
	if err := db.Raw(ranked+") AS ranked WHERE ranked.row_number = 1", args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		result[row.NodeID] = row
	}
	return result, nil
}
