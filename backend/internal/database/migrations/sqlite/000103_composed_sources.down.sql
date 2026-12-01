-- Drain new writers before downgrading.
CREATE TEMP TABLE composed_sources_down_guard (valid INTEGER NOT NULL CHECK (valid = 1));
INSERT INTO composed_sources_down_guard SELECT CASE WHEN EXISTS (SELECT 1 FROM composed_sources_usage) OR EXISTS (SELECT 1 FROM recovery_points WHERE composed_source = 1) OR EXISTS (SELECT 1 FROM tasks WHERE executor_type = 'composed') THEN 0 ELSE 1 END;
DROP TABLE composed_sources_down_guard;
DROP TRIGGER trg_composed_namespace_immutable;
DROP TRIGGER trg_composed_sources_downgrade_insert;
DROP TRIGGER trg_composed_sources_downgrade_update;
DROP TRIGGER trg_composed_point_immutable;
DROP TRIGGER trg_composed_point_used_insert;
DROP TRIGGER trg_composed_task_used_update;
DROP TRIGGER trg_composed_sources_usage_no_delete;
DROP TRIGGER trg_composed_sources_usage_no_update;
DROP TRIGGER trg_composed_task_used_insert;
DROP TABLE composed_sources_usage;
DROP TABLE task_backup_source_credentials;
ALTER TABLE recovery_points DROP COLUMN encrypted_source_namespace;
ALTER TABLE recovery_points DROP COLUMN composed_source;
ALTER TABLE tasks DROP COLUMN backup_sources_json;
