-- Drain new writers before downgrading.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM rsync_namespace_usage) OR EXISTS (SELECT 1 FROM recovery_points WHERE encrypted_rsync_namespace IS NOT NULL) THEN
        RAISE EXCEPTION '000106 downgrade blocked: rsync namespace used';
    END IF;
END; $$;
DROP TRIGGER trg_rsync_namespace_downgrade_admission ON schema_migrations;
DROP TRIGGER trg_rsync_namespace_point_guard ON recovery_points;
DROP TRIGGER trg_rsync_namespace_usage_immutable ON rsync_namespace_usage;
DROP FUNCTION rsync_namespace_downgrade_admission();
DROP FUNCTION rsync_namespace_point_guard();
DROP FUNCTION rsync_namespace_usage_immutable();
DROP TABLE rsync_namespace_usage;
ALTER TABLE recovery_points DROP COLUMN encrypted_rsync_namespace;
