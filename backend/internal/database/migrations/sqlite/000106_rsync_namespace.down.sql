-- Drain new writers before downgrading.
CREATE TEMP TABLE rsync_namespace_down_guard (valid INTEGER NOT NULL CHECK (valid = 1));
INSERT INTO rsync_namespace_down_guard SELECT CASE WHEN EXISTS (SELECT 1 FROM rsync_namespace_usage) OR EXISTS (SELECT 1 FROM recovery_points WHERE encrypted_rsync_namespace IS NOT NULL) THEN 0 ELSE 1 END;
DROP TABLE rsync_namespace_down_guard;
DROP TRIGGER trg_rsync_namespace_downgrade_insert;
DROP TRIGGER trg_rsync_namespace_downgrade_update;
DROP TRIGGER trg_rsync_namespace_insert;
DROP TRIGGER trg_rsync_namespace_used;
DROP TRIGGER trg_rsync_namespace_immutable;
DROP TRIGGER trg_rsync_namespace_usage_no_delete;
DROP TRIGGER trg_rsync_namespace_usage_no_update;
DROP TABLE rsync_namespace_usage;
ALTER TABLE recovery_points DROP COLUMN encrypted_rsync_namespace;
