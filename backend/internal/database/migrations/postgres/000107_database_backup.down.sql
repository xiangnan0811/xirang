-- Drain new writers before downgrading.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM database_backup_usage) OR EXISTS (SELECT 1 FROM policies WHERE backup_scope <> '') OR EXISTS (SELECT 1 FROM task_runs WHERE diagnostic_json <> '') OR EXISTS (SELECT 1 FROM database_backup_repairs) OR EXISTS (SELECT 1 FROM database_backup_artifacts) THEN
        RAISE EXCEPTION '000107 downgrade blocked: database backup used';
    END IF;
END; $$;
DROP TRIGGER trg_database_backup_downgrade_admission ON schema_migrations;
DROP TRIGGER trg_database_backup_policy_used ON policies;
DROP TRIGGER trg_database_backup_diagnostic_used ON task_runs;
DROP TRIGGER trg_database_backup_repair_used ON database_backup_repairs;
DROP TRIGGER trg_database_backup_artifact_used ON database_backup_artifacts;
DROP TRIGGER trg_database_backup_usage_immutable ON database_backup_usage;
DROP FUNCTION database_backup_downgrade_admission();
DROP FUNCTION database_backup_mark_used();
DROP FUNCTION database_backup_usage_immutable();
DROP TABLE database_backup_usage;
DROP TABLE database_backup_repairs;
DROP TABLE database_backup_artifacts;
ALTER TABLE task_runs DROP COLUMN diagnostic_json;
ALTER TABLE policies DROP COLUMN backup_scope;
