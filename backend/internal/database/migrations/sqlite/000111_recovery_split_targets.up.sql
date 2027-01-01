-- Drain old writers before upgrading. Existing plans and leases remain single-node.
ALTER TABLE backup_asset_recovery_plans ADD COLUMN database_target_node_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE backup_asset_recovery_node_leases ADD COLUMN database_node_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX idx_recovery_node_leases_database_node ON backup_asset_recovery_node_leases(database_node_id, state, lease_expires_at);
CREATE TABLE backup_asset_recovery_split_targets (
    plan_id TEXT NOT NULL PRIMARY KEY REFERENCES backup_asset_recovery_plans(id) ON DELETE CASCADE,
    target_node_id BIGINT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT CHECK (target_node_id > 0),
    binding_digest TEXT NOT NULL CHECK (length(binding_digest) = 64 AND binding_digest NOT GLOB '*[^0-9a-f]*'),
    evidence TEXT NOT NULL CHECK (length(evidence) > 0),
    created_at DATETIME NOT NULL
);
CREATE TABLE recovery_split_usage (id INTEGER PRIMARY KEY CHECK (id = 1));
CREATE TRIGGER trg_recovery_split_usage_no_update BEFORE UPDATE ON recovery_split_usage BEGIN
    SELECT RAISE(ABORT, 'split usage is permanent');
END;
CREATE TRIGGER trg_recovery_split_usage_no_delete BEFORE DELETE ON recovery_split_usage BEGIN
    SELECT RAISE(ABORT, 'split usage is permanent');
END;
CREATE TRIGGER trg_recovery_split_plan_insert BEFORE INSERT ON backup_asset_recovery_plans WHEN NEW.database_target_node_id < 0 OR (NEW.database_target_node_id <> 0 AND (NEW.database_target_node_id = NEW.target_node_id OR NEW.endpoint <> '/api/v1/recovery-plans/guided' OR NEW.target_mode <> 'isolated')) BEGIN
    SELECT RAISE(ABORT, 'invalid split recovery plan');
END;
CREATE TRIGGER trg_recovery_split_plan_update BEFORE UPDATE ON backup_asset_recovery_plans WHEN NEW.database_target_node_id IS NOT OLD.database_target_node_id OR (NEW.database_target_node_id <> 0 AND (NEW.target_node_id IS NOT OLD.target_node_id OR NEW.endpoint <> '/api/v1/recovery-plans/guided' OR NEW.target_mode <> 'isolated' OR NEW.binding_digest IS NOT OLD.binding_digest)) BEGIN
    SELECT RAISE(ABORT, 'split recovery plan is immutable');
END;
CREATE TRIGGER trg_recovery_split_plan_used AFTER INSERT ON backup_asset_recovery_plans WHEN NEW.database_target_node_id <> 0 BEGIN
    INSERT OR IGNORE INTO recovery_split_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_recovery_split_target_insert BEFORE INSERT ON backup_asset_recovery_split_targets WHEN NOT EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE id = NEW.plan_id AND database_target_node_id = NEW.target_node_id AND database_target_node_id <> 0 AND binding_digest = NEW.binding_digest) OR EXISTS (SELECT 1 FROM backup_asset_recovery_split_targets WHERE plan_id = NEW.plan_id) BEGIN
    SELECT RAISE(ABORT, 'split target must match its immutable plan');
END;
CREATE TRIGGER trg_recovery_split_target_update BEFORE UPDATE ON backup_asset_recovery_split_targets BEGIN
    SELECT RAISE(ABORT, 'split target is immutable');
END;
CREATE TRIGGER trg_recovery_split_target_delete BEFORE DELETE ON backup_asset_recovery_split_targets WHEN EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE id = OLD.plan_id) BEGIN
    SELECT RAISE(ABORT, 'split target may only be deleted with its plan');
END;
CREATE TRIGGER trg_recovery_split_lease_insert BEFORE INSERT ON backup_asset_recovery_node_leases WHEN NOT EXISTS (SELECT 1 FROM backup_asset_recovery_jobs j JOIN backup_asset_recovery_plans p ON p.id = j.plan_id WHERE j.id = NEW.job_id AND NEW.database_node_id = p.database_target_node_id AND (NEW.database_node_id = 0 OR EXISTS (SELECT 1 FROM backup_asset_recovery_split_targets s WHERE s.plan_id = p.id AND s.target_node_id = NEW.database_node_id))) OR (NEW.state = 'active' AND EXISTS (SELECT 1 FROM backup_asset_recovery_node_leases l WHERE l.state = 'active' AND (l.node_id = NEW.node_id OR l.database_node_id = NEW.node_id OR (NEW.database_node_id <> 0 AND (l.node_id = NEW.database_node_id OR l.database_node_id = NEW.database_node_id))))) BEGIN
    SELECT RAISE(ABORT, 'invalid or overlapping recovery node lease');
END;
CREATE TRIGGER trg_recovery_split_lease_update BEFORE UPDATE ON backup_asset_recovery_node_leases WHEN NOT EXISTS (SELECT 1 FROM backup_asset_recovery_jobs j JOIN backup_asset_recovery_plans p ON p.id = j.plan_id WHERE j.id = NEW.job_id AND NEW.database_node_id = p.database_target_node_id AND (NEW.database_node_id = 0 OR EXISTS (SELECT 1 FROM backup_asset_recovery_split_targets s WHERE s.plan_id = p.id AND s.target_node_id = NEW.database_node_id))) OR (NEW.state = 'active' AND EXISTS (SELECT 1 FROM backup_asset_recovery_node_leases l WHERE l.id <> OLD.id AND l.state = 'active' AND (l.node_id = NEW.node_id OR l.database_node_id = NEW.node_id OR (NEW.database_node_id <> 0 AND (l.node_id = NEW.database_node_id OR l.database_node_id = NEW.database_node_id))))) BEGIN
    SELECT RAISE(ABORT, 'invalid or overlapping recovery node lease');
END;
CREATE TRIGGER trg_recovery_split_downgrade_insert BEFORE INSERT ON schema_migrations WHEN NEW.version < 111 AND (EXISTS (SELECT 1 FROM recovery_split_usage) OR EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE database_target_node_id <> 0) OR EXISTS (SELECT 1 FROM backup_asset_recovery_split_targets) OR EXISTS (SELECT 1 FROM backup_asset_recovery_node_leases WHERE database_node_id <> 0)) BEGIN
    SELECT RAISE(ABORT, '000111 downgrade blocked: split recovery used');
END;
CREATE TRIGGER trg_recovery_split_downgrade_update BEFORE UPDATE ON schema_migrations WHEN NEW.version < 111 AND (EXISTS (SELECT 1 FROM recovery_split_usage) OR EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE database_target_node_id <> 0) OR EXISTS (SELECT 1 FROM backup_asset_recovery_split_targets) OR EXISTS (SELECT 1 FROM backup_asset_recovery_node_leases WHERE database_node_id <> 0)) BEGIN
    SELECT RAISE(ABORT, '000111 downgrade blocked: split recovery used');
END;

-- The item table has no inbound foreign keys; other tables contain triggers that reference its name.
PRAGMA legacy_alter_table = ON;
ALTER TABLE backup_asset_recovery_job_items RENAME TO recovery_job_items_111_old;
CREATE TABLE backup_asset_recovery_job_items (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
    plan_id TEXT NOT NULL CHECK (length(plan_id) = 32 AND plan_id NOT GLOB '*[^0-9a-f]*'),
    job_id TEXT NOT NULL CHECK (length(job_id) = 32 AND job_id NOT GLOB '*[^0-9a-f]*'),
    plan_item_id TEXT CHECK (plan_item_id IS NULL
        OR (length(plan_item_id) = 32 AND plan_item_id NOT GLOB '*[^0-9a-f]*')),
    ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
    operation_kind TEXT NOT NULL CHECK (operation_kind IN ('create', 'overwrite', 'skip', 'delete')),
    target_path_digest TEXT NOT NULL CHECK (length(target_path_digest) = 64 AND target_path_digest NOT GLOB '*[^0-9a-f]*'),
    semantic_target_digest TEXT NOT NULL CHECK (length(semantic_target_digest) = 64 AND semantic_target_digest NOT GLOB '*[^0-9a-f]*'),
    target_object_digest TEXT NOT NULL CHECK (length(target_object_digest) = 64 AND target_object_digest NOT GLOB '*[^0-9a-f]*'),
    expected_prior_kind TEXT NOT NULL CHECK (expected_prior_kind IN ('absent', 'present')),
    expected_prior_digest TEXT NOT NULL DEFAULT '' CHECK (expected_prior_digest = ''
        OR (length(expected_prior_digest) = 64 AND expected_prior_digest NOT GLOB '*[^0-9a-f]*')),
    expected_post_identity_digest TEXT NOT NULL DEFAULT '' CHECK (expected_post_identity_digest = ''
        OR (length(expected_post_identity_digest) = 64 AND expected_post_identity_digest NOT GLOB '*[^0-9a-f]*')),
    expected_post_bytes INTEGER NOT NULL DEFAULT -1 CHECK (expected_post_bytes >= -1),
    expected_prior_bytes INTEGER NOT NULL DEFAULT -1 CHECK (expected_prior_bytes >= -1),
    encrypted_target_relative_locator TEXT NOT NULL CHECK (encrypted_target_relative_locator <> ''),
    target_locator_key_version INTEGER NOT NULL CHECK (target_locator_key_version > 0),
    target_locator_cipher_version INTEGER NOT NULL CHECK (target_locator_cipher_version > 0),
    display_class TEXT NOT NULL CHECK (display_class IN ('regular', 'directory', 'link', 'special')),
    estimated_bytes INTEGER NOT NULL DEFAULT 0 CHECK (estimated_bytes >= 0),
    outcome TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('', 'succeeded', 'failed', 'skipped')),
    bytes_written INTEGER NOT NULL DEFAULT 0 CHECK (bytes_written >= 0),
    verified_size INTEGER NOT NULL DEFAULT 0 CHECK (verified_size >= 0),
    verified_digest TEXT NOT NULL DEFAULT '' CHECK (verified_digest = ''
        OR (length(verified_digest) = 64 AND verified_digest NOT GLOB '*[^0-9a-f]*')),
    failure_category TEXT NOT NULL DEFAULT '' CHECK (length(failure_category) <= 64),
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    source_only INTEGER NOT NULL DEFAULT 0 CHECK (source_only IN (0, 1)),
    UNIQUE (id, job_id),
    UNIQUE (job_id, ordinal),
    UNIQUE (job_id, plan_item_id),
    UNIQUE (job_id, target_path_digest),
    UNIQUE (job_id, semantic_target_digest),
    UNIQUE (job_id, target_object_digest),
    CHECK (semantic_target_digest <> target_object_digest),
    CHECK (
        (operation_kind = 'delete' AND plan_item_id IS NULL)
        OR (operation_kind IN ('create', 'overwrite', 'skip') AND plan_item_id IS NOT NULL)
    ),
    CHECK (
        (operation_kind = 'create'
            AND expected_prior_kind = 'absent' AND expected_prior_digest = ''
            AND length(expected_post_identity_digest) = 64
            AND expected_post_bytes >= 0 AND expected_prior_bytes = -1)
        OR (operation_kind = 'overwrite'
            AND expected_prior_kind = 'present' AND length(expected_prior_digest) = 64
            AND length(expected_post_identity_digest) = 64
            AND expected_post_bytes >= 0 AND expected_prior_bytes >= 0)
        OR (operation_kind = 'skip'
            AND expected_prior_kind = 'present' AND length(expected_prior_digest) = 64
            AND expected_post_identity_digest = expected_prior_digest
            AND expected_post_bytes = -1 AND expected_prior_bytes >= 0)
        OR (operation_kind = 'delete'
            AND expected_prior_kind = 'present' AND length(expected_prior_digest) = 64
            AND expected_post_identity_digest = ''
            AND expected_post_bytes = -1 AND expected_prior_bytes = -1)
    ),
    CHECK (
        (source_only = 0 AND (
        (outcome = '' AND bytes_written = 0 AND verified_size = 0 AND verified_digest = ''
            AND failure_category = '')
        OR (outcome = 'succeeded' AND failure_category = '' AND (
            (operation_kind IN ('create', 'overwrite')
                AND bytes_written = expected_post_bytes
                AND verified_size = expected_post_bytes
                AND verified_digest = expected_post_identity_digest)
            OR (operation_kind = 'delete' AND bytes_written = 0
                AND verified_size = 0 AND verified_digest = '')
        ))
        OR (outcome = 'skipped' AND bytes_written = 0
            AND verified_size = expected_prior_bytes
            AND verified_digest = expected_prior_digest
            AND failure_category = '')
        OR (outcome = 'failed' AND failure_category <> '')
        )) OR (source_only = 1 AND operation_kind = 'create' AND outcome = 'succeeded'
            AND bytes_written = 0 AND verified_size = expected_post_bytes
            AND verified_digest = expected_post_identity_digest AND failure_category = '')
    ),
    CHECK (
        (operation_kind = 'skip' AND outcome IN ('', 'skipped', 'failed'))
        OR (operation_kind <> 'skip' AND outcome IN ('', 'succeeded', 'failed'))
    ),
    CHECK (failure_category <> 'remote_outcome_unresolved' OR outcome = 'failed'),
    FOREIGN KEY (job_id, plan_id) REFERENCES backup_asset_recovery_jobs(id, plan_id) ON DELETE CASCADE,
    FOREIGN KEY (plan_item_id, plan_id)
        REFERENCES backup_asset_recovery_plan_items(id, plan_id) ON DELETE RESTRICT
);
INSERT INTO backup_asset_recovery_job_items (id, plan_id, job_id, plan_item_id, ordinal, operation_kind, target_path_digest, semantic_target_digest, target_object_digest, expected_prior_kind, expected_prior_digest, expected_post_identity_digest, expected_post_bytes, expected_prior_bytes, encrypted_target_relative_locator, target_locator_key_version, target_locator_cipher_version, display_class, estimated_bytes, outcome, bytes_written, verified_size, verified_digest, failure_category, created_at, updated_at) SELECT id, plan_id, job_id, plan_item_id, ordinal, operation_kind, target_path_digest, semantic_target_digest, target_object_digest, expected_prior_kind, expected_prior_digest, expected_post_identity_digest, expected_post_bytes, expected_prior_bytes, encrypted_target_relative_locator, target_locator_key_version, target_locator_cipher_version, display_class, estimated_bytes, outcome, bytes_written, verified_size, verified_digest, failure_category, created_at, updated_at FROM recovery_job_items_111_old;
DROP TABLE recovery_job_items_111_old;
CREATE INDEX idx_backup_asset_recovery_job_items_job_outcome
    ON backup_asset_recovery_job_items(job_id, outcome, ordinal);

CREATE TRIGGER trg_backup_asset_recovery_job_items_insert_binding
BEFORE INSERT ON backup_asset_recovery_job_items
BEGIN
    SELECT CASE WHEN NOT EXISTS (
        SELECT 1
        FROM backup_asset_recovery_jobs AS job
        JOIN backup_asset_recovery_plans AS plan ON plan.id = job.plan_id
        WHERE job.id = NEW.job_id
          AND job.plan_id = NEW.plan_id
          AND (
              NEW.operation_kind <> 'delete'
              OR (job.target_mode = 'in_place' AND plan.conflict_policy = 'exact_mirror')
          )
    ) THEN RAISE(ABORT, 'recovery job item insert binding mismatch') END;
END;

CREATE TRIGGER trg_backup_asset_recovery_job_items_binding_immutable
BEFORE UPDATE OF
    id, plan_id, job_id, plan_item_id, ordinal, operation_kind, target_path_digest,
    semantic_target_digest, target_object_digest,
    expected_prior_kind, expected_prior_digest, expected_post_identity_digest,
    expected_post_bytes, expected_prior_bytes, encrypted_target_relative_locator,
    target_locator_key_version, target_locator_cipher_version, display_class,
    estimated_bytes, created_at
ON backup_asset_recovery_job_items
BEGIN
    SELECT RAISE(ABORT, 'recovery job item binding is immutable');
END;

CREATE TRIGGER trg_backup_asset_recovery_job_items_projection
BEFORE UPDATE ON backup_asset_recovery_job_items
WHEN OLD.outcome <> '' OR NEW.outcome = ''
BEGIN
    SELECT RAISE(ABORT, 'recovery job item permits only pending-to-terminal projection');
END;
PRAGMA legacy_alter_table = OFF;

CREATE TRIGGER trg_recovery_split_source_only_insert BEFORE INSERT ON backup_asset_recovery_job_items WHEN NEW.source_only <> 0 BEGIN
    SELECT RAISE(ABORT, 'source-only recovery item cannot be inserted');
END;
CREATE TRIGGER trg_recovery_split_source_only_update BEFORE UPDATE ON backup_asset_recovery_job_items WHEN NEW.source_only <> 0 AND (OLD.outcome <> '' OR NOT EXISTS (
    SELECT 1 FROM backup_asset_recovery_jobs j
    JOIN backup_asset_recovery_plans p ON p.id = j.plan_id
    JOIN backup_asset_recovery_split_targets s ON s.plan_id = p.id AND s.target_node_id = p.database_target_node_id AND s.binding_digest = p.binding_digest
    JOIN recovery_points r ON r.id = p.recovery_point_id AND r.repository_id = p.repository_id
    WHERE j.id = NEW.job_id AND p.id = NEW.plan_id AND p.state = 'executed'
      AND p.database_target_node_id <> 0 AND r.composed_source = 1
)) BEGIN
    SELECT RAISE(ABORT, 'source-only recovery item requires an authorized composed split');
END;
