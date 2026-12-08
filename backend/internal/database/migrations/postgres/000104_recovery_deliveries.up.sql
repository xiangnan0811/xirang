-- Existing jobs are intentionally not backfilled. New delivery rows belong to
-- the transaction that creates an authorized recovery job.
CREATE TABLE backup_asset_recovery_deliveries (
    job_id VARCHAR(32) NOT NULL PRIMARY KEY REFERENCES backup_asset_recovery_jobs(id) ON DELETE RESTRICT,
    requester_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT CHECK (requester_id > 0),
    start_idempotency_key_digest TEXT NOT NULL CHECK (start_idempotency_key_digest ~ '^[0-9a-f]{64}$'),
    start_intent_digest TEXT NOT NULL CHECK (start_intent_digest ~ '^[0-9a-f]{64}$'),
    start_proof_digest TEXT NOT NULL CHECK (start_proof_digest ~ '^[0-9a-f]{64}$'),
    start_session_digest TEXT NOT NULL CHECK (start_session_digest ~ '^[0-9a-f]{64}$'),
    intent_digest TEXT NOT NULL CHECK (intent_digest ~ '^[0-9a-f]{64}$'),
    encrypted_destination TEXT NOT NULL CHECK (length(encrypted_destination) > 0),
    launch_manifest_digest TEXT NOT NULL DEFAULT '' CHECK (launch_manifest_digest = '' OR launch_manifest_digest ~ '^[0-9a-f]{64}$'),
    phase TEXT NOT NULL CHECK (phase IN ('awaiting_files', 'publishing', 'published', 'starting', 'checking', 'succeeded', 'failed', 'unknown')),
    publication_evidence_digest TEXT NOT NULL DEFAULT '' CHECK (publication_evidence_digest = '' OR publication_evidence_digest ~ '^[0-9a-f]{64}$'),
    published_at TIMESTAMPTZ,
    encrypted_execution_receipts TEXT NOT NULL DEFAULT '',
    failure_code TEXT NOT NULL DEFAULT '' CHECK (length(failure_code) <= 64) CHECK (failure_code = '' OR phase = 'failed' OR phase = 'unknown'),
    revision BIGINT NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    CHECK (publication_evidence_digest <> '' OR published_at IS NULL),
    CHECK (publication_evidence_digest = '' OR published_at IS NOT NULL),
    CHECK (phase <> 'published' OR publication_evidence_digest <> ''),
    CHECK (phase <> 'starting' OR publication_evidence_digest <> ''),
    CHECK (phase <> 'checking' OR publication_evidence_digest <> ''),
    CHECK (phase <> 'succeeded' OR publication_evidence_digest <> ''),
    CHECK (phase <> 'starting' OR launch_manifest_digest <> ''),
    CHECK (phase <> 'checking' OR launch_manifest_digest <> '')
);
CREATE UNIQUE INDEX idx_recovery_delivery_requester_start_key ON backup_asset_recovery_deliveries(requester_id, start_idempotency_key_digest);
CREATE UNIQUE INDEX idx_recovery_delivery_start_proof ON backup_asset_recovery_deliveries(start_proof_digest);
CREATE FUNCTION recovery_delivery_requester_owner() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM backup_asset_recovery_jobs AS job
        JOIN backup_asset_recovery_plans AS plan ON plan.id = job.plan_id
        WHERE job.id = NEW.job_id AND plan.requester_id = NEW.requester_id) THEN
        RAISE EXCEPTION 'recovery delivery requester must own job plan';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_recovery_delivery_requester_owner BEFORE INSERT ON backup_asset_recovery_deliveries FOR EACH ROW EXECUTE FUNCTION recovery_delivery_requester_owner();
CREATE FUNCTION recovery_delivery_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.job_id IS DISTINCT FROM NEW.job_id OR OLD.intent_digest IS DISTINCT FROM NEW.intent_digest OR
       OLD.requester_id IS DISTINCT FROM NEW.requester_id OR OLD.start_idempotency_key_digest IS DISTINCT FROM NEW.start_idempotency_key_digest OR
       OLD.start_intent_digest IS DISTINCT FROM NEW.start_intent_digest OR OLD.start_proof_digest IS DISTINCT FROM NEW.start_proof_digest OR
       OLD.start_session_digest IS DISTINCT FROM NEW.start_session_digest OR
       OLD.encrypted_destination IS DISTINCT FROM NEW.encrypted_destination OR OLD.launch_manifest_digest IS DISTINCT FROM NEW.launch_manifest_digest OR
       (OLD.publication_evidence_digest <> '' AND (OLD.publication_evidence_digest IS DISTINCT FROM NEW.publication_evidence_digest OR OLD.published_at IS DISTINCT FROM NEW.published_at)) THEN
        RAISE EXCEPTION 'recovery delivery binding and publication evidence are immutable';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_recovery_delivery_immutable BEFORE UPDATE ON backup_asset_recovery_deliveries FOR EACH ROW EXECUTE FUNCTION recovery_delivery_immutable();
CREATE FUNCTION recovery_delivery_no_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'recovery delivery is permanent';
END; $$;
CREATE TRIGGER trg_recovery_delivery_no_delete BEFORE DELETE ON backup_asset_recovery_deliveries FOR EACH ROW EXECUTE FUNCTION recovery_delivery_no_delete();
CREATE FUNCTION recovery_delivery_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.version < 104 AND EXISTS (SELECT 1 FROM backup_asset_recovery_deliveries) THEN
        RAISE EXCEPTION '000104 downgrade blocked: recovery delivery exists';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_recovery_delivery_downgrade_admission BEFORE INSERT OR UPDATE ON schema_migrations FOR EACH ROW EXECUTE FUNCTION recovery_delivery_downgrade_admission();
