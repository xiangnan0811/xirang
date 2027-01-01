-- Drain new writers before downgrading.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM recovery_split_usage) OR EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE database_target_node_id <> 0) OR EXISTS (SELECT 1 FROM backup_asset_recovery_split_targets) OR EXISTS (SELECT 1 FROM backup_asset_recovery_node_leases WHERE database_node_id <> 0) THEN
        RAISE EXCEPTION '000111 downgrade blocked: split recovery used';
    END IF;
END; $$;
DROP TRIGGER trg_recovery_split_source_only_guard ON backup_asset_recovery_job_items;
DROP FUNCTION recovery_split_source_only_guard();
ALTER TABLE backup_asset_recovery_job_items DROP CONSTRAINT recovery_job_item_outcome_check;
ALTER TABLE backup_asset_recovery_job_items DROP COLUMN source_only;
ALTER TABLE backup_asset_recovery_job_items ADD CONSTRAINT recovery_job_item_outcome_check CHECK (
    (outcome = '' AND bytes_written = 0 AND verified_size = 0 AND verified_digest = '' AND failure_category = '')
    OR (outcome = 'succeeded' AND failure_category = '' AND (
        (operation_kind IN ('create', 'overwrite') AND bytes_written = expected_post_bytes AND verified_size = expected_post_bytes AND verified_digest = expected_post_identity_digest)
        OR (operation_kind = 'delete' AND bytes_written = 0 AND verified_size = 0 AND verified_digest = '')
    ))
    OR (outcome = 'skipped' AND bytes_written = 0 AND verified_size = expected_prior_bytes AND verified_digest = expected_prior_digest AND failure_category = '')
    OR (outcome = 'failed' AND failure_category <> '')
);
DROP TRIGGER trg_recovery_split_downgrade_admission ON schema_migrations;
DROP FUNCTION recovery_split_downgrade_admission();
DROP TRIGGER trg_recovery_split_lease_guard ON backup_asset_recovery_node_leases;
DROP FUNCTION recovery_split_lease_guard();
DROP TRIGGER trg_recovery_split_target_guard ON backup_asset_recovery_split_targets;
DROP FUNCTION recovery_split_target_guard();
DROP TRIGGER trg_recovery_split_plan_guard ON backup_asset_recovery_plans;
DROP FUNCTION recovery_split_plan_guard();
DROP TRIGGER trg_recovery_split_usage_immutable ON recovery_split_usage;
DROP FUNCTION recovery_split_usage_immutable();
DROP TABLE backup_asset_recovery_split_targets;
DROP TABLE recovery_split_usage;
DROP INDEX idx_recovery_node_leases_database_node;
ALTER TABLE backup_asset_recovery_node_leases DROP COLUMN database_node_id;
ALTER TABLE backup_asset_recovery_plans DROP COLUMN database_target_node_id;
