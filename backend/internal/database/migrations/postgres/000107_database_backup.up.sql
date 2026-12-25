ALTER TABLE policies ADD COLUMN backup_scope TEXT NOT NULL DEFAULT '' CHECK (backup_scope IN ('', 'database_only', 'database_and_files'));
ALTER TABLE task_runs ADD COLUMN diagnostic_json TEXT NOT NULL DEFAULT '';
CREATE TABLE database_backup_repairs (
    task_id BIGINT NOT NULL PRIMARY KEY,
    node_id BIGINT NOT NULL,
    policy_id BIGINT NOT NULL,
    run_id BIGINT NOT NULL DEFAULT 0,
    old_target TEXT NOT NULL DEFAULT '',
    original_profile TEXT NOT NULL DEFAULT '',
    new_target TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('reserved', 'connecting', 'ready')),
    directory_identity TEXT NOT NULL DEFAULT '',
    was_enabled BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX idx_database_backup_repairs_new_target ON database_backup_repairs(new_target);
CREATE UNIQUE INDEX idx_database_backup_repairs_old_target ON database_backup_repairs(old_target) WHERE old_target <> '';
CREATE TABLE database_backup_artifacts (
    id VARCHAR(32) NOT NULL PRIMARY KEY,
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE RESTRICT,
    run_id BIGINT NOT NULL REFERENCES task_runs(id) ON DELETE RESTRICT,
    node_id BIGINT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    repository_id VARCHAR(32) NOT NULL REFERENCES backup_repositories(id) ON DELETE RESTRICT,
    point_id VARCHAR(32) NOT NULL REFERENCES recovery_points(id) ON DELETE RESTRICT,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX idx_database_backup_artifacts_run ON database_backup_artifacts(run_id);
CREATE UNIQUE INDEX idx_database_backup_artifacts_task_run ON database_backup_artifacts(task_id, run_id);
CREATE UNIQUE INDEX idx_database_backup_artifacts_repository ON database_backup_artifacts(repository_id);
CREATE UNIQUE INDEX idx_database_backup_artifacts_point ON database_backup_artifacts(point_id);
CREATE TABLE database_backup_usage (id INTEGER NOT NULL PRIMARY KEY CHECK (id = 1));
CREATE FUNCTION database_backup_usage_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'database backup usage is permanent';
END; $$;
CREATE TRIGGER trg_database_backup_usage_immutable BEFORE UPDATE OR DELETE ON database_backup_usage FOR EACH ROW EXECUTE FUNCTION database_backup_usage_immutable();
CREATE FUNCTION database_backup_mark_used() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME IN ('database_backup_repairs', 'database_backup_artifacts') THEN
        INSERT INTO database_backup_usage(id) VALUES (1) ON CONFLICT DO NOTHING;
    ELSIF TG_TABLE_NAME = 'policies' THEN
        IF NEW.backup_scope <> '' THEN INSERT INTO database_backup_usage(id) VALUES (1) ON CONFLICT DO NOTHING; END IF;
    ELSIF TG_TABLE_NAME = 'task_runs' THEN
        IF NEW.diagnostic_json <> '' THEN INSERT INTO database_backup_usage(id) VALUES (1) ON CONFLICT DO NOTHING; END IF;
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_database_backup_policy_used AFTER INSERT OR UPDATE ON policies FOR EACH ROW EXECUTE FUNCTION database_backup_mark_used();
CREATE TRIGGER trg_database_backup_diagnostic_used AFTER INSERT OR UPDATE ON task_runs FOR EACH ROW EXECUTE FUNCTION database_backup_mark_used();
CREATE TRIGGER trg_database_backup_repair_used AFTER INSERT ON database_backup_repairs FOR EACH ROW EXECUTE FUNCTION database_backup_mark_used();
CREATE TRIGGER trg_database_backup_artifact_used AFTER INSERT ON database_backup_artifacts FOR EACH ROW EXECUTE FUNCTION database_backup_mark_used();
CREATE FUNCTION database_backup_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.version < 107 AND EXISTS (SELECT 1 FROM database_backup_usage) THEN RAISE EXCEPTION '000107 downgrade blocked: database backup used'; END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_database_backup_downgrade_admission BEFORE INSERT OR UPDATE ON schema_migrations FOR EACH ROW EXECUTE FUNCTION database_backup_downgrade_admission();
