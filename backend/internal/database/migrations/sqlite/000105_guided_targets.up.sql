-- Existing plans have no scoped target authority and are not backfilled.
CREATE TABLE backup_asset_guided_targets (
    plan_id TEXT NOT NULL PRIMARY KEY REFERENCES backup_asset_recovery_plans(id) ON DELETE RESTRICT,
    target_node_id INTEGER NOT NULL CHECK (target_node_id > 0),
    target_root_id TEXT NOT NULL CHECK (length(target_root_id) BETWEEN 1 AND 32),
    encrypted_leaf TEXT NOT NULL CHECK (length(encrypted_leaf) > 0),
    parent_device TEXT NOT NULL CHECK (length(parent_device) BETWEEN 1 AND 20 AND parent_device NOT GLOB '*[^0-9]*' AND (parent_device = '0' OR substr(parent_device, 1, 1) <> '0') AND (length(parent_device) < 20 OR parent_device <= '18446744073709551615')),
    parent_inode TEXT NOT NULL CHECK (length(parent_inode) BETWEEN 1 AND 20 AND parent_inode NOT GLOB '*[^0-9]*' AND (parent_inode = '0' OR substr(parent_inode, 1, 1) <> '0') AND (length(parent_inode) < 20 OR parent_inode <= '18446744073709551615')),
    parent_mount_id TEXT NOT NULL CHECK (length(parent_mount_id) BETWEEN 1 AND 20 AND parent_mount_id NOT GLOB '*[^0-9]*' AND (parent_mount_id = '0' OR substr(parent_mount_id, 1, 1) <> '0') AND (length(parent_mount_id) < 20 OR parent_mount_id <= '18446744073709551615')),
    created_at DATETIME NOT NULL
);
CREATE UNIQUE INDEX idx_guided_target_root ON backup_asset_guided_targets(target_root_id);
CREATE TRIGGER trg_guided_target_plan BEFORE INSERT ON backup_asset_guided_targets WHEN NOT EXISTS (
    SELECT 1 FROM backup_asset_recovery_plans AS plan WHERE plan.id = NEW.plan_id
    AND plan.endpoint = '/api/v1/recovery-plans/guided' AND plan.target_mode = 'isolated'
    AND plan.target_node_id = NEW.target_node_id AND plan.target_root_id = NEW.target_root_id
)
BEGIN
    SELECT RAISE(ABORT, 'guided target must match its guided plan');
END;
CREATE TRIGGER trg_guided_target_plan_immutable BEFORE UPDATE ON backup_asset_recovery_plans WHEN EXISTS (
    SELECT 1 FROM backup_asset_guided_targets WHERE plan_id = OLD.id
) AND (OLD.id IS NOT NEW.id OR OLD.endpoint IS NOT NEW.endpoint OR OLD.target_mode IS NOT NEW.target_mode
    OR OLD.target_node_id IS NOT NEW.target_node_id OR OLD.target_root_id IS NOT NEW.target_root_id
    OR OLD.encrypted_target_root_locator IS NOT NEW.encrypted_target_root_locator OR OLD.root_locator_digest IS NOT NEW.root_locator_digest)
BEGIN
    SELECT RAISE(ABORT, 'guided target plan binding is immutable');
END;
-- REPLACE bypasses SQLite delete triggers; never allow replacing authority.
CREATE TRIGGER trg_guided_target_no_replace BEFORE INSERT ON backup_asset_guided_targets WHEN EXISTS (
    SELECT 1 FROM backup_asset_guided_targets WHERE plan_id = NEW.plan_id OR target_root_id = NEW.target_root_id
)
BEGIN
    SELECT RAISE(ABORT, 'guided target is immutable');
END;
CREATE TRIGGER trg_guided_target_no_update BEFORE UPDATE ON backup_asset_guided_targets
BEGIN
    SELECT RAISE(ABORT, 'guided target is immutable');
END;
CREATE TRIGGER trg_guided_target_no_delete BEFORE DELETE ON backup_asset_guided_targets
BEGIN
    SELECT RAISE(ABORT, 'guided target is permanent');
END;
CREATE TRIGGER trg_guided_target_downgrade_insert BEFORE INSERT ON schema_migrations WHEN NEW.version < 105 AND EXISTS (SELECT 1 FROM backup_asset_guided_targets)
BEGIN
    SELECT RAISE(ABORT, '000105 downgrade blocked: guided target exists');
END;
CREATE TRIGGER trg_guided_target_downgrade_update BEFORE UPDATE ON schema_migrations WHEN NEW.version < 105 AND EXISTS (SELECT 1 FROM backup_asset_guided_targets)
BEGIN
    SELECT RAISE(ABORT, '000105 downgrade blocked: guided target exists');
END;
