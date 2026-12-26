-- Drain new writers before downgrading.
CREATE TEMP TABLE backup_asset_automation_down_guard (valid INTEGER NOT NULL CHECK (valid = 1));
INSERT INTO backup_asset_automation_down_guard SELECT CASE WHEN COALESCE((SELECT used FROM backup_asset_automation WHERE slot = 1), 1) <> 0 OR EXISTS (SELECT 1 FROM backup_asset_auto_links) THEN 0 ELSE 1 END;
DROP TABLE backup_asset_automation_down_guard;
DROP TRIGGER trg_backup_asset_automation_downgrade_insert;
DROP TRIGGER trg_backup_asset_automation_downgrade_update;
DROP TRIGGER trg_backup_asset_auto_links_used;
DROP TRIGGER trg_backup_asset_automation_no_insert;
DROP TRIGGER trg_backup_asset_automation_no_delete;
DROP TRIGGER trg_backup_asset_automation_monotonic;
DROP TABLE backup_asset_auto_links;
DROP TABLE backup_asset_automation;
