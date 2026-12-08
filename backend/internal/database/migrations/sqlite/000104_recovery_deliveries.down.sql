-- Drain new writers before downgrading.
CREATE TEMP TABLE recovery_delivery_down_guard (valid INTEGER NOT NULL CHECK (valid = 1));
INSERT INTO recovery_delivery_down_guard SELECT CASE WHEN EXISTS (SELECT 1 FROM backup_asset_recovery_deliveries) THEN 0 ELSE 1 END;
DROP TABLE recovery_delivery_down_guard;
DROP TRIGGER trg_recovery_delivery_downgrade_insert;
DROP TRIGGER trg_recovery_delivery_downgrade_update;
DROP TABLE backup_asset_recovery_deliveries;
