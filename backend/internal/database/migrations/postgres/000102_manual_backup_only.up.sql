-- Drain old writers before upgrading.
ALTER TABLE task_runs ADD COLUMN manual_backup_only BOOLEAN NOT NULL DEFAULT FALSE;
CREATE FUNCTION task_runs_manual_backup_only_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.manual_backup_only IS DISTINCT FROM NEW.manual_backup_only THEN
        RAISE EXCEPTION 'manual backup admission is immutable';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER trg_task_runs_manual_backup_only_immutable BEFORE UPDATE OF manual_backup_only ON task_runs
FOR EACH ROW EXECUTE FUNCTION task_runs_manual_backup_only_immutable();
CREATE FUNCTION manual_backup_only_downgrade_blocked() RETURNS boolean LANGUAGE sql AS $$
SELECT EXISTS (SELECT 1 FROM task_runs r WHERE r.manual_backup_only AND (
    r.status IN ('pending', 'running', 'retrying')
    OR EXISTS (SELECT 1 FROM task_run_effects e WHERE e.task_run_id = r.id AND e.effect_type = 'retry' AND (e.status = 'running' OR (e.status IN ('pending', 'failed') AND e.attempts < 8)))
    OR EXISTS (SELECT 1 FROM tasks t WHERE t.id = r.task_id AND t.status = 'retrying' AND r.id = (SELECT MAX(latest.id) FROM task_runs latest WHERE latest.task_id = t.id AND latest.trigger_type NOT IN ('restore', 'drill')))
));
$$;
CREATE FUNCTION manual_backup_only_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.version < 102 AND manual_backup_only_downgrade_blocked() THEN
        RAISE EXCEPTION '000102 downgrade blocked: restricted backup work remains';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER trg_manual_backup_only_downgrade_admission BEFORE INSERT OR UPDATE ON schema_migrations
FOR EACH ROW EXECUTE FUNCTION manual_backup_only_downgrade_admission();
