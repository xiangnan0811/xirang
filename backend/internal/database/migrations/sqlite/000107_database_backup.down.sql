-- Drain new writers before downgrading.
CREATE TEMP TABLE database_backup_down_guard (valid INTEGER NOT NULL CHECK (valid = 1));
INSERT INTO database_backup_down_guard SELECT CASE WHEN EXISTS (SELECT 1 FROM database_backup_usage) OR EXISTS (SELECT 1 FROM policies WHERE backup_scope <> '') OR EXISTS (SELECT 1 FROM task_runs WHERE diagnostic_json <> '') OR EXISTS (SELECT 1 FROM database_backup_repairs) OR EXISTS (SELECT 1 FROM database_backup_artifacts) THEN 0 ELSE 1 END;
DROP TABLE database_backup_down_guard;
DROP TRIGGER trg_database_backup_downgrade_insert;
DROP TRIGGER trg_database_backup_downgrade_update;
DROP TRIGGER trg_database_backup_policy_insert;
DROP TRIGGER trg_database_backup_policy_update;
DROP TRIGGER trg_database_backup_diagnostic_insert;
DROP TRIGGER trg_database_backup_diagnostic_update;
DROP TRIGGER trg_database_backup_repair_insert;
DROP TRIGGER trg_database_backup_artifact_insert;
DROP TRIGGER trg_database_backup_usage_no_delete;
DROP TRIGGER trg_database_backup_usage_no_update;
DROP TABLE database_backup_usage;
DROP TABLE database_backup_repairs;
DROP TABLE database_backup_artifacts;
ALTER TABLE task_runs DROP COLUMN diagnostic_json;
ALTER TABLE policies DROP COLUMN backup_scope;
