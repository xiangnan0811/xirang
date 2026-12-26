-- Drain new writers before downgrading.
DO $$
BEGIN
    IF COALESCE((SELECT used FROM backup_asset_automation WHERE slot = 1), 1) <> 0 OR EXISTS (SELECT 1 FROM backup_asset_auto_links) THEN
        RAISE EXCEPTION '000108 downgrade blocked: backup asset automation used';
    END IF;
END; $$;
DROP TRIGGER trg_backup_asset_automation_downgrade_admission ON schema_migrations;
DROP TRIGGER trg_backup_asset_auto_links_used ON backup_asset_auto_links;
DROP TRIGGER trg_backup_asset_automation_immutable ON backup_asset_automation;
DROP FUNCTION backup_asset_automation_downgrade_admission();
DROP FUNCTION backup_asset_auto_links_mark_used();
DROP FUNCTION backup_asset_automation_immutable();
DROP TABLE backup_asset_auto_links;
DROP TABLE backup_asset_automation;
