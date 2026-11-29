-- Drain new writers before downgrading.
DO $$
BEGIN
    IF manual_backup_only_downgrade_blocked() THEN
        RAISE EXCEPTION '000102 downgrade blocked: restricted backup work remains';
    END IF;
END;
$$;
DROP TRIGGER trg_manual_backup_only_downgrade_admission ON schema_migrations;
DROP FUNCTION manual_backup_only_downgrade_admission();
DROP FUNCTION manual_backup_only_downgrade_blocked();
DROP TRIGGER trg_task_runs_manual_backup_only_immutable ON task_runs;
DROP FUNCTION task_runs_manual_backup_only_immutable();
ALTER TABLE task_runs DROP COLUMN manual_backup_only;
