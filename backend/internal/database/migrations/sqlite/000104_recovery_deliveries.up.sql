-- Existing jobs are intentionally not backfilled. New delivery rows belong to
-- the transaction that creates an authorized recovery job.
CREATE TABLE backup_asset_recovery_deliveries (
    job_id TEXT NOT NULL PRIMARY KEY REFERENCES backup_asset_recovery_jobs(id) ON DELETE RESTRICT,
    requester_id INTEGER NOT NULL REFERENCES users(id) ON DELETE RESTRICT CHECK (requester_id > 0),
    start_idempotency_key_digest TEXT NOT NULL CHECK (length(start_idempotency_key_digest) = 64 AND start_idempotency_key_digest NOT GLOB '*[^0-9a-f]*'),
    start_intent_digest TEXT NOT NULL CHECK (length(start_intent_digest) = 64 AND start_intent_digest NOT GLOB '*[^0-9a-f]*'),
    start_proof_digest TEXT NOT NULL CHECK (length(start_proof_digest) = 64 AND start_proof_digest NOT GLOB '*[^0-9a-f]*'),
    start_session_digest TEXT NOT NULL CHECK (length(start_session_digest) = 64 AND start_session_digest NOT GLOB '*[^0-9a-f]*'),
    intent_digest TEXT NOT NULL CHECK (length(intent_digest) = 64 AND intent_digest NOT GLOB '*[^0-9a-f]*'),
    encrypted_destination TEXT NOT NULL CHECK (length(encrypted_destination) > 0),
    launch_manifest_digest TEXT NOT NULL DEFAULT '' CHECK (launch_manifest_digest = '' OR length(launch_manifest_digest) = 64) CHECK (launch_manifest_digest = '' OR launch_manifest_digest NOT GLOB '*[^0-9a-f]*'),
    phase TEXT NOT NULL CHECK (phase IN ('awaiting_files', 'publishing', 'published', 'starting', 'checking', 'succeeded', 'failed', 'unknown')),
    publication_evidence_digest TEXT NOT NULL DEFAULT '' CHECK (publication_evidence_digest = '' OR length(publication_evidence_digest) = 64) CHECK (publication_evidence_digest = '' OR publication_evidence_digest NOT GLOB '*[^0-9a-f]*'),
    published_at DATETIME,
    encrypted_execution_receipts TEXT NOT NULL DEFAULT '',
    failure_code TEXT NOT NULL DEFAULT '' CHECK (length(failure_code) <= 64) CHECK (failure_code = '' OR phase = 'failed' OR phase = 'unknown'),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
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
CREATE TRIGGER trg_recovery_delivery_requester_owner BEFORE INSERT ON backup_asset_recovery_deliveries WHEN NOT EXISTS (
    SELECT 1 FROM backup_asset_recovery_jobs AS job
    JOIN backup_asset_recovery_plans AS plan ON plan.id = job.plan_id
    WHERE job.id = NEW.job_id AND plan.requester_id = NEW.requester_id
)
BEGIN
    SELECT RAISE(ABORT, 'recovery delivery requester must own job plan');
END;
-- SQLite REPLACE can delete a conflicting row without firing DELETE triggers.
CREATE TRIGGER trg_recovery_delivery_no_replace_binding BEFORE INSERT ON backup_asset_recovery_deliveries WHEN EXISTS (
    SELECT 1 FROM backup_asset_recovery_deliveries AS old
    WHERE (old.job_id = NEW.job_id AND (
        old.requester_id IS NOT NEW.requester_id OR old.start_idempotency_key_digest IS NOT NEW.start_idempotency_key_digest OR
        old.start_intent_digest IS NOT NEW.start_intent_digest OR old.start_proof_digest IS NOT NEW.start_proof_digest OR
        old.start_session_digest IS NOT NEW.start_session_digest OR
        old.intent_digest IS NOT NEW.intent_digest OR old.encrypted_destination IS NOT NEW.encrypted_destination OR
        old.launch_manifest_digest IS NOT NEW.launch_manifest_digest OR
        (old.publication_evidence_digest <> '' AND (old.publication_evidence_digest IS NOT NEW.publication_evidence_digest OR old.published_at IS NOT NEW.published_at))
    )) OR (old.job_id <> NEW.job_id AND (old.start_proof_digest = NEW.start_proof_digest OR
        (old.requester_id = NEW.requester_id AND old.start_idempotency_key_digest = NEW.start_idempotency_key_digest)))
)
BEGIN
    SELECT RAISE(ABORT, 'recovery delivery binding and publication evidence are immutable');
END;
CREATE TRIGGER trg_recovery_delivery_immutable BEFORE UPDATE ON backup_asset_recovery_deliveries WHEN
    OLD.job_id IS NOT NEW.job_id OR OLD.intent_digest IS NOT NEW.intent_digest OR
    OLD.requester_id IS NOT NEW.requester_id OR OLD.start_idempotency_key_digest IS NOT NEW.start_idempotency_key_digest OR
    OLD.start_intent_digest IS NOT NEW.start_intent_digest OR OLD.start_proof_digest IS NOT NEW.start_proof_digest OR
    OLD.start_session_digest IS NOT NEW.start_session_digest OR
    OLD.encrypted_destination IS NOT NEW.encrypted_destination OR OLD.launch_manifest_digest IS NOT NEW.launch_manifest_digest OR
    (OLD.publication_evidence_digest <> '' AND (OLD.publication_evidence_digest IS NOT NEW.publication_evidence_digest OR OLD.published_at IS NOT NEW.published_at))
BEGIN
    SELECT RAISE(ABORT, 'recovery delivery binding and publication evidence are immutable');
END;
CREATE TRIGGER trg_recovery_delivery_no_delete BEFORE DELETE ON backup_asset_recovery_deliveries
BEGIN
    SELECT RAISE(ABORT, 'recovery delivery is permanent');
END;
CREATE TRIGGER trg_recovery_delivery_downgrade_insert BEFORE INSERT ON schema_migrations WHEN NEW.version < 104 AND EXISTS (SELECT 1 FROM backup_asset_recovery_deliveries)
BEGIN
    SELECT RAISE(ABORT, '000104 downgrade blocked: recovery delivery exists');
END;
CREATE TRIGGER trg_recovery_delivery_downgrade_update BEFORE UPDATE ON schema_migrations WHEN NEW.version < 104 AND EXISTS (SELECT 1 FROM backup_asset_recovery_deliveries)
BEGIN
    SELECT RAISE(ABORT, '000104 downgrade blocked: recovery delivery exists');
END;
