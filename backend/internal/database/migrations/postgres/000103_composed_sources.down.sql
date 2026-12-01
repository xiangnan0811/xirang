-- Drain new writers before downgrading.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM composed_sources_usage) OR EXISTS (SELECT 1 FROM recovery_points WHERE composed_source) OR EXISTS (SELECT 1 FROM tasks WHERE executor_type = 'composed') THEN RAISE EXCEPTION '000103 downgrade blocked: composed sources used'; END IF;
END; $$;
DROP TRIGGER trg_composed_namespace_immutable ON recovery_points;
DROP FUNCTION composed_namespace_immutable();
DROP TRIGGER trg_composed_sources_downgrade_admission ON schema_migrations;
DROP FUNCTION composed_sources_downgrade_admission();
DROP TRIGGER trg_composed_point_used ON recovery_points;
DROP FUNCTION composed_sources_point_used();
DROP TRIGGER trg_composed_task_used ON tasks;
DROP FUNCTION composed_sources_task_used();
DROP TRIGGER trg_composed_sources_usage_immutable ON composed_sources_usage;
DROP FUNCTION composed_sources_usage_immutable();
DROP TABLE composed_sources_usage;
DROP TABLE task_backup_source_credentials;
ALTER TABLE recovery_points DROP COLUMN encrypted_source_namespace;
ALTER TABLE recovery_points DROP COLUMN composed_source;
ALTER TABLE tasks DROP COLUMN backup_sources_json;
