package middleware

import (
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DrillRunVisibility restricts drill runs to operators owning both the
// current task node, immutable source node, and sandbox identified by matching evidence.
// alias must be a fixed, caller-controlled SQL table alias.
func DrillRunVisibility(query *gorm.DB, alias string, userID uint) *gorm.DB {
	return drillRunVisibility(query, alias, userID)
}

// DrillRunVisibilityForOwner correlates the predicate with the fixed owner alias.
func DrillRunVisibilityForOwner(query *gorm.DB, alias string) *gorm.DB {
	return drillRunVisibility(query, alias, clause.Column{Table: "owner", Name: "user_id"})
}

func drillRunVisibility(query *gorm.DB, alias string, userID interface{}) *gorm.DB {
	predicate := fmt.Sprintf(`(%[1]s.trigger_type <> 'drill' OR (%[1]s.node_id_snapshot IN (SELECT node_id FROM node_owners WHERE user_id = ?) AND EXISTS (
		SELECT 1 FROM tasks AS drill_task WHERE drill_task.id = %[1]s.task_id
		AND drill_task.node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?)
	) AND EXISTS (
		SELECT 1 FROM restore_drill_evidences AS drill_evidence
		WHERE drill_evidence.task_run_id = %[1]s.id AND drill_evidence.task_id = %[1]s.task_id
		AND drill_evidence.sandbox_node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?)
	)))`, alias)
	return query.Where(predicate, userID, userID, userID)
}

// DrillAlertVisibility excludes unproven drill alerts and permits a linked
// drill alert only when its run, task, sandbox and both source boundaries match.
// alias must be a fixed, caller-controlled SQL table alias.
func DrillAlertVisibility(query *gorm.DB, alias string, userID uint) *gorm.DB {
	predicate := fmt.Sprintf(`((COALESCE(%[1]s.error_code, '') NOT LIKE ? AND NOT EXISTS (
		SELECT 1 FROM task_runs AS alert_run WHERE alert_run.id = %[1]s.task_run_id AND alert_run.trigger_type = 'drill'
	)) OR EXISTS (
		SELECT 1 FROM task_runs AS alert_run
		JOIN tasks AS alert_task ON alert_task.id = alert_run.task_id
		JOIN restore_drill_evidences AS alert_evidence ON alert_evidence.task_run_id = alert_run.id AND alert_evidence.task_id = alert_run.task_id
		WHERE alert_run.id = %[1]s.task_run_id AND alert_run.task_id = %[1]s.task_id AND alert_run.trigger_type = 'drill'
		AND alert_evidence.sandbox_node_id = %[1]s.node_id
		AND alert_run.node_id_snapshot IN (SELECT node_id FROM node_owners WHERE user_id = ?)
		AND alert_task.node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?)
		AND alert_evidence.sandbox_node_id IN (SELECT node_id FROM node_owners WHERE user_id = ?)
	))`, alias)
	return query.Where(predicate, "XR-DRILL-%", userID, userID, userID)
}
