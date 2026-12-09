-- Drain new writers before downgrading.
CREATE TEMP TABLE guided_target_down_guard (valid INTEGER NOT NULL CHECK (valid = 1));
INSERT INTO guided_target_down_guard SELECT CASE WHEN EXISTS (SELECT 1 FROM backup_asset_guided_targets) THEN 0 ELSE 1 END;
DROP TABLE guided_target_down_guard;
DROP TRIGGER trg_guided_target_downgrade_insert;
DROP TRIGGER trg_guided_target_downgrade_update;
DROP TRIGGER trg_guided_target_plan_immutable;
DROP TABLE backup_asset_guided_targets;
