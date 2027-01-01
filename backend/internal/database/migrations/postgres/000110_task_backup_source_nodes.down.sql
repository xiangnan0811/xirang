-- Drain new writers before downgrading.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM task_backup_source_nodes_usage) OR EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE whole_tree) OR EXISTS (SELECT 1 FROM task_backup_source_nodes) OR EXISTS (SELECT 1 FROM task_run_source_nodes) OR EXISTS (SELECT 1 FROM task_cache_source_nodes) OR EXISTS (SELECT 1 FROM alert_source_nodes) OR EXISTS (SELECT 1 FROM traffic_sample_source_nodes) OR EXISTS (SELECT 1 FROM recovery_followups) OR EXISTS (SELECT 1 FROM recovery_followup_preparations) THEN RAISE EXCEPTION '000110 downgrade blocked: source nodes used'; END IF;
END; $$;
DROP TRIGGER trg_task_backup_source_nodes_downgrade_admission ON schema_migrations;
DROP FUNCTION task_backup_source_nodes_downgrade_admission();
DROP TRIGGER trg_recovery_plans_whole_tree_guard ON backup_asset_recovery_plans;
DROP FUNCTION recovery_plans_whole_tree_guard();
ALTER TABLE backup_asset_recovery_plans DROP COLUMN whole_tree;
DROP TRIGGER trg_task_backup_source_nodes_used ON task_backup_source_nodes;
DROP TRIGGER trg_task_run_source_nodes_used ON task_run_source_nodes;
DROP TRIGGER trg_task_cache_source_nodes_used ON task_cache_source_nodes;
DROP TRIGGER trg_alert_source_nodes_used ON alert_source_nodes;
DROP TRIGGER trg_traffic_sample_source_nodes_used ON traffic_sample_source_nodes;
DROP TRIGGER trg_recovery_followups_used ON recovery_followups;
DROP TRIGGER trg_recovery_followup_preparations_used ON recovery_followup_preparations;
DROP FUNCTION task_backup_source_nodes_mark_used();
DROP TRIGGER trg_task_backup_source_nodes_usage_immutable ON task_backup_source_nodes_usage;
DROP FUNCTION task_backup_source_nodes_usage_immutable();
DROP TABLE task_backup_source_nodes;
DROP TABLE task_run_source_nodes;
DROP TABLE task_cache_source_nodes;
DROP TABLE alert_source_nodes;
DROP TABLE traffic_sample_source_nodes;
DROP TABLE recovery_followups;
DROP TABLE recovery_followup_preparations;
DROP TABLE task_backup_source_nodes_usage;
