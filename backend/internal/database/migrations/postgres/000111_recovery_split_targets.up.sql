-- Drain old writers before upgrading. Existing plans and leases remain single-node.
ALTER TABLE backup_asset_recovery_plans ADD COLUMN database_target_node_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE backup_asset_recovery_node_leases ADD COLUMN database_node_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX idx_recovery_node_leases_database_node ON backup_asset_recovery_node_leases(database_node_id, state, lease_expires_at);
CREATE TABLE backup_asset_recovery_split_targets (
    plan_id VARCHAR(32) NOT NULL PRIMARY KEY REFERENCES backup_asset_recovery_plans(id) ON DELETE CASCADE,
    target_node_id BIGINT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT CHECK (target_node_id > 0),
    binding_digest VARCHAR(64) NOT NULL CHECK (binding_digest ~ '^[0-9a-f]{64}$'),
    evidence TEXT NOT NULL CHECK (length(evidence) > 0),
    created_at TIMESTAMPTZ NOT NULL
);
CREATE TABLE recovery_split_usage (id INTEGER PRIMARY KEY CHECK (id = 1));
CREATE FUNCTION recovery_split_usage_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'split usage is permanent';
END; $$;
CREATE TRIGGER trg_recovery_split_usage_immutable BEFORE UPDATE OR DELETE ON recovery_split_usage FOR EACH ROW EXECUTE FUNCTION recovery_split_usage_immutable();
CREATE FUNCTION recovery_split_plan_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW.database_target_node_id IS DISTINCT FROM OLD.database_target_node_id OR (NEW.database_target_node_id <> 0 AND (NEW.target_node_id IS DISTINCT FROM OLD.target_node_id OR NEW.endpoint <> '/api/v1/recovery-plans/guided' OR NEW.target_mode <> 'isolated' OR NEW.binding_digest IS DISTINCT FROM OLD.binding_digest)) THEN
            RAISE EXCEPTION 'split recovery plan is immutable';
        END IF;
    ELSE
        IF NEW.database_target_node_id < 0 OR (NEW.database_target_node_id <> 0 AND (NEW.database_target_node_id = NEW.target_node_id OR NEW.endpoint <> '/api/v1/recovery-plans/guided' OR NEW.target_mode <> 'isolated')) THEN
            RAISE EXCEPTION 'invalid split recovery plan';
        END IF;
        IF NEW.database_target_node_id <> 0 THEN
            INSERT INTO recovery_split_usage(id) VALUES (1) ON CONFLICT DO NOTHING;
        END IF;
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_recovery_split_plan_guard BEFORE INSERT OR UPDATE ON backup_asset_recovery_plans FOR EACH ROW EXECUTE FUNCTION recovery_split_plan_guard();
CREATE FUNCTION recovery_split_target_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        RAISE EXCEPTION 'split target is immutable';
    ELSIF TG_OP = 'DELETE' THEN
        IF EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE id = OLD.plan_id) THEN
            RAISE EXCEPTION 'split target may only be deleted with its plan';
        END IF;
        RETURN OLD;
    END IF;
    PERFORM 1 FROM backup_asset_recovery_plans WHERE id = NEW.plan_id AND database_target_node_id = NEW.target_node_id AND database_target_node_id <> 0 AND binding_digest = NEW.binding_digest FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'split target must match its immutable plan';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_recovery_split_target_guard BEFORE INSERT OR UPDATE OR DELETE ON backup_asset_recovery_split_targets FOR EACH ROW EXECUTE FUNCTION recovery_split_target_guard();
CREATE FUNCTION recovery_split_lease_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM backup_asset_recovery_jobs j JOIN backup_asset_recovery_plans p ON p.id = j.plan_id WHERE j.id = NEW.job_id AND NEW.database_node_id = p.database_target_node_id AND (NEW.database_node_id = 0 OR EXISTS (SELECT 1 FROM backup_asset_recovery_split_targets s WHERE s.plan_id = p.id AND s.target_node_id = NEW.database_node_id))) THEN
        RAISE EXCEPTION 'invalid recovery node lease binding';
    END IF;
    IF NEW.state = 'active' THEN
        -- UPDATE already holds the lease row. Admission/takeover owns the ordered
        -- node locks before updating; taking them here would invert that order.
        IF TG_OP = 'INSERT' THEN
            PERFORM id FROM nodes WHERE id = NEW.node_id OR (NEW.database_node_id <> 0 AND id = NEW.database_node_id) ORDER BY id FOR UPDATE;
        END IF;
        IF EXISTS (SELECT 1 FROM backup_asset_recovery_node_leases l WHERE (TG_OP = 'INSERT' OR l.id <> OLD.id) AND l.state = 'active' AND (l.node_id = NEW.node_id OR l.database_node_id = NEW.node_id OR (NEW.database_node_id <> 0 AND (l.node_id = NEW.database_node_id OR l.database_node_id = NEW.database_node_id)))) THEN
            RAISE EXCEPTION 'overlapping recovery node lease';
        END IF;
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_recovery_split_lease_guard BEFORE INSERT OR UPDATE ON backup_asset_recovery_node_leases FOR EACH ROW EXECUTE FUNCTION recovery_split_lease_guard();
CREATE FUNCTION recovery_split_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.version < 111 AND (EXISTS (SELECT 1 FROM recovery_split_usage) OR EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE database_target_node_id <> 0) OR EXISTS (SELECT 1 FROM backup_asset_recovery_split_targets) OR EXISTS (SELECT 1 FROM backup_asset_recovery_node_leases WHERE database_node_id <> 0)) THEN
        RAISE EXCEPTION '000111 downgrade blocked: split recovery used';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_recovery_split_downgrade_admission BEFORE INSERT OR UPDATE ON schema_migrations FOR EACH ROW EXECUTE FUNCTION recovery_split_downgrade_admission();

ALTER TABLE backup_asset_recovery_job_items ADD COLUMN source_only BOOLEAN NOT NULL DEFAULT FALSE;
-- The historical unnamed outcome CHECK is the only one mentioning both outcome and bytes_written.
DO $$ DECLARE constraint_name TEXT; matches INTEGER; BEGIN
    SELECT count(*), min(conname::text) INTO matches, constraint_name FROM pg_constraint
    WHERE conrelid = 'backup_asset_recovery_job_items'::regclass AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%outcome%' AND pg_get_constraintdef(oid) LIKE '%bytes_written%';
    IF matches <> 1 THEN RAISE EXCEPTION 'unexpected recovery job item outcome constraint'; END IF;
    EXECUTE format('ALTER TABLE backup_asset_recovery_job_items DROP CONSTRAINT %I', constraint_name);
END; $$;
ALTER TABLE backup_asset_recovery_job_items ADD CONSTRAINT recovery_job_item_outcome_check CHECK (
    (NOT source_only AND (
        (outcome = '' AND bytes_written = 0 AND verified_size = 0 AND verified_digest = '' AND failure_category = '')
        OR (outcome = 'succeeded' AND failure_category = '' AND (
            (operation_kind IN ('create', 'overwrite') AND bytes_written = expected_post_bytes AND verified_size = expected_post_bytes AND verified_digest = expected_post_identity_digest)
            OR (operation_kind = 'delete' AND bytes_written = 0 AND verified_size = 0 AND verified_digest = '')
        ))
        OR (outcome = 'skipped' AND bytes_written = 0 AND verified_size = expected_prior_bytes AND verified_digest = expected_prior_digest AND failure_category = '')
        OR (outcome = 'failed' AND failure_category <> '')
    )) OR (source_only AND operation_kind = 'create' AND outcome = 'succeeded' AND bytes_written = 0
        AND verified_size = expected_post_bytes AND verified_digest = expected_post_identity_digest AND failure_category = '')
);
CREATE FUNCTION recovery_split_source_only_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.source_only THEN
        IF TG_OP = 'INSERT' THEN
            RAISE EXCEPTION 'source-only recovery item cannot be inserted';
        END IF;
        IF OLD.outcome <> '' OR NOT EXISTS (
            SELECT 1 FROM backup_asset_recovery_jobs j
            JOIN backup_asset_recovery_plans p ON p.id = j.plan_id
            JOIN backup_asset_recovery_split_targets s ON s.plan_id = p.id AND s.target_node_id = p.database_target_node_id AND s.binding_digest = p.binding_digest
            JOIN recovery_points r ON r.id = p.recovery_point_id AND r.repository_id = p.repository_id
            WHERE j.id = NEW.job_id AND p.id = NEW.plan_id AND p.state = 'executed'
              AND p.database_target_node_id <> 0 AND r.composed_source
        ) THEN
            RAISE EXCEPTION 'source-only recovery item requires an authorized composed split';
        END IF;
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_recovery_split_source_only_guard BEFORE INSERT OR UPDATE ON backup_asset_recovery_job_items FOR EACH ROW EXECUTE FUNCTION recovery_split_source_only_guard();
