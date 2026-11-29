-- Drain old writers before upgrading.
ALTER TABLE task_runs ADD COLUMN manual_backup_only BOOLEAN NOT NULL DEFAULT 0 CHECK (manual_backup_only IN (0, 1));
CREATE TRIGGER trg_task_runs_manual_backup_only_immutable BEFORE UPDATE OF manual_backup_only ON task_runs
WHEN OLD.manual_backup_only IS NOT NEW.manual_backup_only
BEGIN
    SELECT RAISE(ABORT, 'manual backup admission is immutable');
END;
CREATE VIEW manual_backup_only_downgrade_blocked AS
SELECT 1 FROM task_runs r WHERE r.manual_backup_only = 1 AND (
    r.status IN ('pending', 'running', 'retrying')
    OR EXISTS (SELECT 1 FROM task_run_effects e WHERE e.task_run_id = r.id AND e.effect_type = 'retry' AND (e.status = 'running' OR (e.status IN ('pending', 'failed') AND e.attempts < 8)))
    OR EXISTS (SELECT 1 FROM tasks t WHERE t.id = r.task_id AND t.status = 'retrying' AND r.id = (SELECT MAX(latest.id) FROM task_runs latest WHERE latest.task_id = t.id AND latest.trigger_type NOT IN ('restore', 'drill')))
);
CREATE TRIGGER trg_manual_backup_only_downgrade_insert BEFORE INSERT ON schema_migrations
WHEN NEW.version < 102 AND EXISTS (SELECT 1 FROM manual_backup_only_downgrade_blocked)
BEGIN
    SELECT RAISE(ABORT, '000102 downgrade blocked: restricted backup work remains');
END;
CREATE TRIGGER trg_manual_backup_only_downgrade_update BEFORE UPDATE ON schema_migrations
WHEN NEW.version < 102 AND EXISTS (SELECT 1 FROM manual_backup_only_downgrade_blocked)
BEGIN
    SELECT RAISE(ABORT, '000102 downgrade blocked: restricted backup work remains');
END;
