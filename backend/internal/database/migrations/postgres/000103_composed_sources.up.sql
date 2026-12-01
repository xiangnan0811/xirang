-- Drain old writers before upgrading.
ALTER TABLE tasks ADD COLUMN backup_sources_json TEXT NOT NULL DEFAULT '';
ALTER TABLE recovery_points ADD COLUMN composed_source BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE recovery_points ADD COLUMN encrypted_source_namespace TEXT NOT NULL DEFAULT '';
CREATE TABLE task_backup_source_credentials (
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    credential_id BIGINT NOT NULL REFERENCES app_credentials(id) ON DELETE RESTRICT,
    PRIMARY KEY (task_id, credential_id)
);
CREATE INDEX idx_task_backup_source_credentials_credential ON task_backup_source_credentials(credential_id);
CREATE TABLE composed_sources_usage (id INTEGER PRIMARY KEY CHECK (id = 1));
CREATE FUNCTION composed_sources_usage_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'composed source usage is permanent';
END; $$;
CREATE TRIGGER trg_composed_sources_usage_immutable BEFORE UPDATE OR DELETE ON composed_sources_usage FOR EACH ROW EXECUTE FUNCTION composed_sources_usage_immutable();
CREATE FUNCTION composed_sources_task_used() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.executor_type = 'composed' THEN INSERT INTO composed_sources_usage(id) VALUES (1) ON CONFLICT DO NOTHING; END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_composed_task_used AFTER INSERT OR UPDATE OF executor_type ON tasks FOR EACH ROW EXECUTE FUNCTION composed_sources_task_used();
CREATE FUNCTION composed_sources_point_used() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.composed_source IS DISTINCT FROM NEW.composed_source THEN RAISE EXCEPTION 'composed point identity is immutable'; END IF;
    IF TG_OP = 'INSERT' AND NEW.composed_source THEN INSERT INTO composed_sources_usage(id) VALUES (1) ON CONFLICT DO NOTHING; END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_composed_point_used BEFORE INSERT OR UPDATE OF composed_source ON recovery_points FOR EACH ROW EXECUTE FUNCTION composed_sources_point_used();
CREATE FUNCTION composed_namespace_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.encrypted_source_namespace IS DISTINCT FROM NEW.encrypted_source_namespace AND (OLD.encrypted_source_namespace <> '' OR OLD.state <> 'preparing' OR NOT OLD.composed_source OR NEW.encrypted_source_namespace = '') THEN RAISE EXCEPTION 'composed namespace evidence is immutable'; END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_composed_namespace_immutable BEFORE UPDATE OF encrypted_source_namespace ON recovery_points FOR EACH ROW EXECUTE FUNCTION composed_namespace_immutable();
CREATE FUNCTION composed_sources_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.version < 103 AND EXISTS (SELECT 1 FROM composed_sources_usage) THEN RAISE EXCEPTION '000103 downgrade blocked: composed sources used'; END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_composed_sources_downgrade_admission BEFORE INSERT OR UPDATE ON schema_migrations FOR EACH ROW EXECUTE FUNCTION composed_sources_downgrade_admission();
