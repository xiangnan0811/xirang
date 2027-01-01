-- Drain old writers before upgrading.
ALTER TABLE backup_asset_recovery_plans ADD COLUMN whole_tree BOOLEAN NOT NULL DEFAULT false CHECK (whole_tree IN (0, 1));
CREATE TABLE task_backup_source_nodes (
    task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    PRIMARY KEY (task_id, node_id)
);
CREATE INDEX idx_task_backup_source_nodes_node ON task_backup_source_nodes(node_id);
CREATE TABLE task_run_source_nodes (
    run_id INTEGER NOT NULL REFERENCES task_runs(id) ON DELETE CASCADE,
    node_id INTEGER NOT NULL,
    pause_writers BOOLEAN NOT NULL DEFAULT false,
    PRIMARY KEY (run_id, node_id)
);
CREATE INDEX idx_task_run_source_nodes_node ON task_run_source_nodes(node_id);
CREATE TABLE task_cache_source_nodes (
    task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    node_id INTEGER NOT NULL,
    run_id INTEGER NOT NULL,
    cache_field TEXT NOT NULL,
    PRIMARY KEY (task_id, cache_field, node_id)
);
CREATE TABLE alert_source_nodes (
    alert_id INTEGER NOT NULL REFERENCES alerts(id) ON DELETE CASCADE,
    node_id INTEGER NOT NULL,
    PRIMARY KEY (alert_id, node_id)
);
CREATE TABLE traffic_sample_source_nodes (
    sample_id INTEGER NOT NULL REFERENCES task_traffic_samples(id) ON DELETE CASCADE,
    node_id INTEGER NOT NULL,
    PRIMARY KEY (sample_id, node_id)
);
CREATE TABLE recovery_followups (
    job_id TEXT NOT NULL PRIMARY KEY,
    requester_id BIGINT NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('migrate', 'create')),
    source_task_id BIGINT NOT NULL,
    task_id BIGINT NOT NULL,
    created_at DATETIME NOT NULL,
    encrypted_source_evidence TEXT NOT NULL DEFAULT ''
);
CREATE TABLE recovery_followup_preparations (
    job_id TEXT NOT NULL PRIMARY KEY,
    requester_id BIGINT NOT NULL,
    source_task_id BIGINT NOT NULL,
    task_id BIGINT NOT NULL,
    source_revision TEXT NOT NULL,
    task_revision TEXT NOT NULL
);
CREATE UNIQUE INDEX idx_recovery_followup_preparations_task ON recovery_followup_preparations(task_id);
CREATE TABLE task_backup_source_nodes_usage (id INTEGER PRIMARY KEY CHECK (id = 1));
CREATE TRIGGER trg_task_backup_source_nodes_usage_no_delete BEFORE DELETE ON task_backup_source_nodes_usage BEGIN
    SELECT RAISE(ABORT, 'source node usage is permanent');
END;
CREATE TRIGGER trg_task_backup_source_nodes_usage_no_update BEFORE UPDATE ON task_backup_source_nodes_usage BEGIN
    SELECT RAISE(ABORT, 'source node usage is permanent');
END;
CREATE TRIGGER trg_task_backup_source_nodes_used AFTER INSERT ON task_backup_source_nodes BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_task_run_source_nodes_used AFTER INSERT ON task_run_source_nodes BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_task_cache_source_nodes_used AFTER INSERT ON task_cache_source_nodes BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_alert_source_nodes_used AFTER INSERT ON alert_source_nodes BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_traffic_sample_source_nodes_used AFTER INSERT ON traffic_sample_source_nodes BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_recovery_followups_used AFTER INSERT ON recovery_followups BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_recovery_followup_preparations_used AFTER INSERT ON recovery_followup_preparations BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_recovery_plans_whole_tree_used AFTER INSERT ON backup_asset_recovery_plans WHEN NEW.whole_tree BEGIN
    INSERT OR IGNORE INTO task_backup_source_nodes_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_recovery_plans_whole_tree_immutable BEFORE UPDATE ON backup_asset_recovery_plans WHEN NEW.whole_tree IS NOT OLD.whole_tree BEGIN
    SELECT RAISE(ABORT, 'recovery plan selection is immutable');
END;
CREATE TRIGGER trg_task_backup_source_nodes_downgrade_insert BEFORE INSERT ON schema_migrations WHEN NEW.version < 110 AND (EXISTS (SELECT 1 FROM task_backup_source_nodes_usage) OR EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE whole_tree) OR EXISTS (SELECT 1 FROM task_backup_source_nodes) OR EXISTS (SELECT 1 FROM task_run_source_nodes) OR EXISTS (SELECT 1 FROM task_cache_source_nodes) OR EXISTS (SELECT 1 FROM alert_source_nodes) OR EXISTS (SELECT 1 FROM traffic_sample_source_nodes) OR EXISTS (SELECT 1 FROM recovery_followups) OR EXISTS (SELECT 1 FROM recovery_followup_preparations)) BEGIN
    SELECT RAISE(ABORT, '000110 downgrade blocked: source nodes used');
END;
CREATE TRIGGER trg_task_backup_source_nodes_downgrade_update BEFORE UPDATE ON schema_migrations WHEN NEW.version < 110 AND (EXISTS (SELECT 1 FROM task_backup_source_nodes_usage) OR EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE whole_tree) OR EXISTS (SELECT 1 FROM task_backup_source_nodes) OR EXISTS (SELECT 1 FROM task_run_source_nodes) OR EXISTS (SELECT 1 FROM task_cache_source_nodes) OR EXISTS (SELECT 1 FROM alert_source_nodes) OR EXISTS (SELECT 1 FROM traffic_sample_source_nodes) OR EXISTS (SELECT 1 FROM recovery_followups) OR EXISTS (SELECT 1 FROM recovery_followup_preparations)) BEGIN
    SELECT RAISE(ABORT, '000110 downgrade blocked: source nodes used');
END;
