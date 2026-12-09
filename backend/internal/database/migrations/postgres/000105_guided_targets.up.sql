-- Existing plans have no scoped target authority and are not backfilled.
CREATE TABLE backup_asset_guided_targets (
    plan_id VARCHAR(32) NOT NULL PRIMARY KEY REFERENCES backup_asset_recovery_plans(id) ON DELETE RESTRICT,
    target_node_id BIGINT NOT NULL CHECK (target_node_id > 0),
    target_root_id VARCHAR(32) NOT NULL CHECK (length(target_root_id) BETWEEN 1 AND 32),
    encrypted_leaf TEXT NOT NULL CHECK (length(encrypted_leaf) > 0),
    parent_device TEXT NOT NULL CHECK (parent_device ~ '^(0|[1-9][0-9]{0,19})$' AND (length(parent_device) < 20 OR parent_device <= '18446744073709551615')),
    parent_inode TEXT NOT NULL CHECK (parent_inode ~ '^(0|[1-9][0-9]{0,19})$' AND (length(parent_inode) < 20 OR parent_inode <= '18446744073709551615')),
    parent_mount_id TEXT NOT NULL CHECK (parent_mount_id ~ '^(0|[1-9][0-9]{0,19})$' AND (length(parent_mount_id) < 20 OR parent_mount_id <= '18446744073709551615')),
    created_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX idx_guided_target_root ON backup_asset_guided_targets(target_root_id);
CREATE FUNCTION guided_target_plan() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM 1 FROM backup_asset_recovery_plans AS plan WHERE plan.id = NEW.plan_id
        AND plan.endpoint = '/api/v1/recovery-plans/guided' AND plan.target_mode = 'isolated'
        AND plan.target_node_id = NEW.target_node_id AND plan.target_root_id = NEW.target_root_id FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'guided target must match its guided plan';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_guided_target_plan BEFORE INSERT ON backup_asset_guided_targets FOR EACH ROW EXECUTE FUNCTION guided_target_plan();
CREATE FUNCTION guided_target_plan_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM backup_asset_guided_targets WHERE plan_id = OLD.id) AND (
        OLD.id IS DISTINCT FROM NEW.id OR OLD.endpoint IS DISTINCT FROM NEW.endpoint OR OLD.target_mode IS DISTINCT FROM NEW.target_mode
        OR OLD.target_node_id IS DISTINCT FROM NEW.target_node_id OR OLD.target_root_id IS DISTINCT FROM NEW.target_root_id
        OR OLD.encrypted_target_root_locator IS DISTINCT FROM NEW.encrypted_target_root_locator OR OLD.root_locator_digest IS DISTINCT FROM NEW.root_locator_digest) THEN
        RAISE EXCEPTION 'guided target plan binding is immutable';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_guided_target_plan_immutable BEFORE UPDATE ON backup_asset_recovery_plans FOR EACH ROW EXECUTE FUNCTION guided_target_plan_immutable();
CREATE FUNCTION guided_target_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'guided target is immutable';
END; $$;
CREATE TRIGGER trg_guided_target_no_update BEFORE UPDATE ON backup_asset_guided_targets FOR EACH ROW EXECUTE FUNCTION guided_target_immutable();
CREATE TRIGGER trg_guided_target_no_delete BEFORE DELETE ON backup_asset_guided_targets FOR EACH ROW EXECUTE FUNCTION guided_target_immutable();
CREATE FUNCTION guided_target_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.version < 105 AND EXISTS (SELECT 1 FROM backup_asset_guided_targets) THEN
        RAISE EXCEPTION '000105 downgrade blocked: guided target exists';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_guided_target_downgrade_admission BEFORE INSERT OR UPDATE ON schema_migrations FOR EACH ROW EXECUTE FUNCTION guided_target_downgrade_admission();
