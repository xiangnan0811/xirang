-- Drain old writers before upgrading.
ALTER TABLE tasks ADD COLUMN backup_sources_json TEXT NOT NULL DEFAULT '';
ALTER TABLE recovery_points ADD COLUMN composed_source INTEGER NOT NULL DEFAULT 0 CHECK (composed_source IN (0, 1));
ALTER TABLE recovery_points ADD COLUMN encrypted_source_namespace TEXT NOT NULL DEFAULT '';
CREATE TABLE task_backup_source_credentials (
    task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    credential_id INTEGER NOT NULL REFERENCES app_credentials(id) ON DELETE RESTRICT,
    PRIMARY KEY (task_id, credential_id)
);
CREATE INDEX idx_task_backup_source_credentials_credential ON task_backup_source_credentials(credential_id);
CREATE TABLE composed_sources_usage (id INTEGER PRIMARY KEY CHECK (id = 1));
CREATE TRIGGER trg_composed_sources_usage_no_delete BEFORE DELETE ON composed_sources_usage BEGIN
    SELECT RAISE(ABORT, 'composed source usage is permanent');
END;
CREATE TRIGGER trg_composed_sources_usage_no_update BEFORE UPDATE ON composed_sources_usage BEGIN
    SELECT RAISE(ABORT, 'composed source usage is permanent');
END;
CREATE TRIGGER trg_composed_task_used_insert AFTER INSERT ON tasks WHEN NEW.executor_type = 'composed' BEGIN
    INSERT OR IGNORE INTO composed_sources_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_composed_task_used_update AFTER UPDATE OF executor_type ON tasks WHEN NEW.executor_type = 'composed' BEGIN
    INSERT OR IGNORE INTO composed_sources_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_composed_point_used_insert AFTER INSERT ON recovery_points WHEN NEW.composed_source = 1 BEGIN
    INSERT OR IGNORE INTO composed_sources_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_composed_point_immutable BEFORE UPDATE OF composed_source ON recovery_points WHEN OLD.composed_source IS NOT NEW.composed_source BEGIN
    SELECT RAISE(ABORT, 'composed point identity is immutable');
END;
CREATE TRIGGER trg_composed_namespace_immutable BEFORE UPDATE OF encrypted_source_namespace ON recovery_points WHEN OLD.encrypted_source_namespace IS NOT NEW.encrypted_source_namespace AND (OLD.encrypted_source_namespace <> '' OR OLD.state <> 'preparing' OR OLD.composed_source <> 1 OR NEW.encrypted_source_namespace = '') BEGIN
    SELECT RAISE(ABORT, 'composed namespace evidence is immutable');
END;
CREATE TRIGGER trg_composed_sources_downgrade_insert BEFORE INSERT ON schema_migrations WHEN NEW.version < 103 AND EXISTS (SELECT 1 FROM composed_sources_usage) BEGIN
    SELECT RAISE(ABORT, '000103 downgrade blocked: composed sources used');
END;
CREATE TRIGGER trg_composed_sources_downgrade_update BEFORE UPDATE ON schema_migrations WHEN NEW.version < 103 AND EXISTS (SELECT 1 FROM composed_sources_usage) BEGIN
    SELECT RAISE(ABORT, '000103 downgrade blocked: composed sources used');
END;
