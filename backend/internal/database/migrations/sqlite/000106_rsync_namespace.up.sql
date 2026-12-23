-- Drain old writers before upgrading. Existing points retain NULL, without backfill.
ALTER TABLE recovery_points ADD COLUMN encrypted_rsync_namespace TEXT;
CREATE TABLE rsync_namespace_usage (id INTEGER PRIMARY KEY CHECK (id = 1));
CREATE TRIGGER trg_rsync_namespace_usage_no_delete BEFORE DELETE ON rsync_namespace_usage BEGIN
    SELECT RAISE(ABORT, 'rsync namespace usage is permanent');
END;
CREATE TRIGGER trg_rsync_namespace_usage_no_update BEFORE UPDATE ON rsync_namespace_usage BEGIN
    SELECT RAISE(ABORT, 'rsync namespace usage is permanent');
END;
CREATE TRIGGER trg_rsync_namespace_insert BEFORE INSERT ON recovery_points WHEN NEW.encrypted_rsync_namespace IS NOT NULL AND (NEW.encrypted_rsync_namespace <> '' OR NEW.state <> 'preparing' OR NEW.composed_source <> 0 OR NEW.semantics <> 'xirang_manifest' OR NOT EXISTS (SELECT 1 FROM backup_repositories WHERE id = NEW.repository_id AND provider_kind = 'rsync')) BEGIN
    SELECT RAISE(ABORT, 'invalid rsync namespace point');
END;
CREATE TRIGGER trg_rsync_namespace_used AFTER INSERT ON recovery_points WHEN NEW.encrypted_rsync_namespace IS NOT NULL BEGIN
    INSERT OR IGNORE INTO rsync_namespace_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_rsync_namespace_immutable BEFORE UPDATE ON recovery_points WHEN (OLD.encrypted_rsync_namespace IS NOT NEW.encrypted_rsync_namespace AND (OLD.encrypted_rsync_namespace IS NULL OR OLD.encrypted_rsync_namespace <> '' OR NEW.encrypted_rsync_namespace IS NULL OR NEW.encrypted_rsync_namespace = '' OR OLD.state <> 'preparing' OR NEW.state <> 'preparing' OR OLD.composed_source <> 0 OR OLD.semantics <> 'xirang_manifest' OR NOT EXISTS (SELECT 1 FROM backup_repositories WHERE id = OLD.repository_id AND provider_kind = 'rsync'))) OR (OLD.encrypted_rsync_namespace IS NOT NULL AND (OLD.repository_id IS NOT NEW.repository_id OR OLD.semantics IS NOT NEW.semantics OR OLD.composed_source IS NOT NEW.composed_source)) BEGIN
    SELECT RAISE(ABORT, 'rsync namespace evidence is immutable');
END;
CREATE TRIGGER trg_rsync_namespace_downgrade_insert BEFORE INSERT ON schema_migrations WHEN NEW.version < 106 AND EXISTS (SELECT 1 FROM rsync_namespace_usage) BEGIN
    SELECT RAISE(ABORT, '000106 downgrade blocked: rsync namespace used');
END;
CREATE TRIGGER trg_rsync_namespace_downgrade_update BEFORE UPDATE ON schema_migrations WHEN NEW.version < 106 AND EXISTS (SELECT 1 FROM rsync_namespace_usage) BEGIN
    SELECT RAISE(ABORT, '000106 downgrade blocked: rsync namespace used');
END;
