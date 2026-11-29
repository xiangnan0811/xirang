-- Drain new writers before downgrading.
CREATE TEMP TABLE manual_backup_only_down_guard (valid INTEGER NOT NULL CHECK (valid = 1));
INSERT INTO manual_backup_only_down_guard SELECT CASE WHEN EXISTS (SELECT 1 FROM manual_backup_only_downgrade_blocked) THEN 0 ELSE 1 END;
DROP TABLE manual_backup_only_down_guard;
DROP TRIGGER trg_manual_backup_only_downgrade_insert;
DROP TRIGGER trg_manual_backup_only_downgrade_update;
DROP VIEW manual_backup_only_downgrade_blocked;
DROP TRIGGER trg_task_runs_manual_backup_only_immutable;
ALTER TABLE task_runs DROP COLUMN manual_backup_only;
