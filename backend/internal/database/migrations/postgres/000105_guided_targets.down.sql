-- Drain new writers before downgrading.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM backup_asset_guided_targets) THEN
        RAISE EXCEPTION '000105 downgrade blocked: guided target exists';
    END IF;
END; $$;
DROP TRIGGER trg_guided_target_downgrade_admission ON schema_migrations;
DROP FUNCTION guided_target_downgrade_admission();
DROP TRIGGER trg_guided_target_plan_immutable ON backup_asset_recovery_plans;
DROP FUNCTION guided_target_plan_immutable();
DROP TABLE backup_asset_guided_targets;
DROP FUNCTION guided_target_plan();
DROP FUNCTION guided_target_immutable();
