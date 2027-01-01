-- Drain old writers before upgrading.
ALTER TABLE backup_asset_recovery_plans ADD COLUMN whole_tree BOOLEAN NOT NULL DEFAULT false;
CREATE TABLE task_backup_source_nodes (
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    node_id BIGINT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    PRIMARY KEY (task_id, node_id)
);
CREATE INDEX idx_task_backup_source_nodes_node ON task_backup_source_nodes(node_id);
CREATE TABLE task_run_source_nodes (
    run_id BIGINT NOT NULL REFERENCES task_runs(id) ON DELETE CASCADE,
    node_id BIGINT NOT NULL,
    pause_writers BOOLEAN NOT NULL DEFAULT false,
    PRIMARY KEY (run_id, node_id)
);
CREATE INDEX idx_task_run_source_nodes_node ON task_run_source_nodes(node_id);
CREATE TABLE task_cache_source_nodes (
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    node_id BIGINT NOT NULL,
    run_id BIGINT NOT NULL,
    cache_field TEXT NOT NULL,
    PRIMARY KEY (task_id, cache_field, node_id)
);
CREATE TABLE alert_source_nodes (
    alert_id BIGINT NOT NULL REFERENCES alerts(id) ON DELETE CASCADE,
    node_id BIGINT NOT NULL,
    PRIMARY KEY (alert_id, node_id)
);
CREATE TABLE traffic_sample_source_nodes (
    sample_id BIGINT NOT NULL REFERENCES task_traffic_samples(id) ON DELETE CASCADE,
    node_id BIGINT NOT NULL,
    PRIMARY KEY (sample_id, node_id)
);
CREATE TABLE recovery_followups (
    job_id VARCHAR(32) NOT NULL PRIMARY KEY,
    requester_id BIGINT NOT NULL,
    action VARCHAR(16) NOT NULL CHECK (action IN ('migrate', 'create')),
    source_task_id BIGINT NOT NULL,
    task_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    encrypted_source_evidence TEXT NOT NULL DEFAULT ''
);
CREATE TABLE recovery_followup_preparations (
    job_id VARCHAR(32) NOT NULL PRIMARY KEY,
    requester_id BIGINT NOT NULL,
    source_task_id BIGINT NOT NULL,
    task_id BIGINT NOT NULL,
    source_revision TEXT NOT NULL,
    task_revision TEXT NOT NULL
);
CREATE UNIQUE INDEX idx_recovery_followup_preparations_task ON recovery_followup_preparations(task_id);
CREATE TABLE task_backup_source_nodes_usage (id INTEGER PRIMARY KEY CHECK (id = 1));
CREATE FUNCTION task_backup_source_nodes_usage_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'source node usage is permanent';
END; $$;
CREATE TRIGGER trg_task_backup_source_nodes_usage_immutable BEFORE UPDATE OR DELETE ON task_backup_source_nodes_usage FOR EACH ROW EXECUTE FUNCTION task_backup_source_nodes_usage_immutable();
CREATE FUNCTION task_backup_source_nodes_mark_used() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO task_backup_source_nodes_usage(id) VALUES (1) ON CONFLICT DO NOTHING;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_task_backup_source_nodes_used AFTER INSERT ON task_backup_source_nodes FOR EACH ROW EXECUTE FUNCTION task_backup_source_nodes_mark_used();
CREATE TRIGGER trg_task_run_source_nodes_used AFTER INSERT ON task_run_source_nodes FOR EACH ROW EXECUTE FUNCTION task_backup_source_nodes_mark_used();
CREATE TRIGGER trg_task_cache_source_nodes_used AFTER INSERT ON task_cache_source_nodes FOR EACH ROW EXECUTE FUNCTION task_backup_source_nodes_mark_used();
CREATE TRIGGER trg_alert_source_nodes_used AFTER INSERT ON alert_source_nodes FOR EACH ROW EXECUTE FUNCTION task_backup_source_nodes_mark_used();
CREATE TRIGGER trg_traffic_sample_source_nodes_used AFTER INSERT ON traffic_sample_source_nodes FOR EACH ROW EXECUTE FUNCTION task_backup_source_nodes_mark_used();
CREATE TRIGGER trg_recovery_followups_used AFTER INSERT ON recovery_followups FOR EACH ROW EXECUTE FUNCTION task_backup_source_nodes_mark_used();
CREATE TRIGGER trg_recovery_followup_preparations_used AFTER INSERT ON recovery_followup_preparations FOR EACH ROW EXECUTE FUNCTION task_backup_source_nodes_mark_used();
CREATE FUNCTION recovery_plans_whole_tree_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.whole_tree THEN
            INSERT INTO task_backup_source_nodes_usage(id) VALUES (1) ON CONFLICT DO NOTHING;
        END IF;
    ELSIF NEW.whole_tree IS DISTINCT FROM OLD.whole_tree THEN
        RAISE EXCEPTION 'recovery plan selection is immutable';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_recovery_plans_whole_tree_guard AFTER INSERT OR UPDATE ON backup_asset_recovery_plans FOR EACH ROW EXECUTE FUNCTION recovery_plans_whole_tree_guard();
CREATE FUNCTION task_backup_source_nodes_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.version < 110 AND (EXISTS (SELECT 1 FROM task_backup_source_nodes_usage) OR EXISTS (SELECT 1 FROM backup_asset_recovery_plans WHERE whole_tree) OR EXISTS (SELECT 1 FROM task_backup_source_nodes) OR EXISTS (SELECT 1 FROM task_run_source_nodes) OR EXISTS (SELECT 1 FROM task_cache_source_nodes) OR EXISTS (SELECT 1 FROM alert_source_nodes) OR EXISTS (SELECT 1 FROM traffic_sample_source_nodes) OR EXISTS (SELECT 1 FROM recovery_followups) OR EXISTS (SELECT 1 FROM recovery_followup_preparations)) THEN RAISE EXCEPTION '000110 downgrade blocked: source nodes used'; END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_task_backup_source_nodes_downgrade_admission BEFORE INSERT OR UPDATE ON schema_migrations FOR EACH ROW EXECUTE FUNCTION task_backup_source_nodes_downgrade_admission();
