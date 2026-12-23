-- Drain old writers before upgrading. Existing points retain NULL, without backfill.
ALTER TABLE recovery_points ADD COLUMN encrypted_rsync_namespace TEXT;
CREATE TABLE rsync_namespace_usage (id INTEGER PRIMARY KEY CHECK (id = 1));
CREATE FUNCTION rsync_namespace_usage_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'rsync namespace usage is permanent';
END; $$;
CREATE TRIGGER trg_rsync_namespace_usage_immutable BEFORE UPDATE OR DELETE ON rsync_namespace_usage FOR EACH ROW EXECUTE FUNCTION rsync_namespace_usage_immutable();
CREATE FUNCTION rsync_namespace_point_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.encrypted_rsync_namespace IS NOT NULL THEN
            IF NEW.encrypted_rsync_namespace <> '' OR NEW.state <> 'preparing' OR NEW.composed_source OR NEW.semantics <> 'xirang_manifest' OR NOT EXISTS (SELECT 1 FROM backup_repositories WHERE id = NEW.repository_id AND provider_kind = 'rsync') THEN
                RAISE EXCEPTION 'invalid rsync namespace point';
            END IF;
            INSERT INTO rsync_namespace_usage(id) VALUES (1) ON CONFLICT DO NOTHING;
        END IF;
    ELSE
        IF (OLD.encrypted_rsync_namespace IS DISTINCT FROM NEW.encrypted_rsync_namespace AND (OLD.encrypted_rsync_namespace IS NULL OR OLD.encrypted_rsync_namespace <> '' OR NEW.encrypted_rsync_namespace IS NULL OR NEW.encrypted_rsync_namespace = '' OR OLD.state <> 'preparing' OR NEW.state <> 'preparing' OR OLD.composed_source OR OLD.semantics <> 'xirang_manifest' OR NOT EXISTS (SELECT 1 FROM backup_repositories WHERE id = OLD.repository_id AND provider_kind = 'rsync'))) OR (OLD.encrypted_rsync_namespace IS NOT NULL AND (OLD.repository_id IS DISTINCT FROM NEW.repository_id OR OLD.semantics IS DISTINCT FROM NEW.semantics OR OLD.composed_source IS DISTINCT FROM NEW.composed_source)) THEN
            RAISE EXCEPTION 'rsync namespace evidence is immutable';
        END IF;
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_rsync_namespace_point_guard BEFORE INSERT OR UPDATE ON recovery_points FOR EACH ROW EXECUTE FUNCTION rsync_namespace_point_guard();
CREATE FUNCTION rsync_namespace_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.version < 106 AND EXISTS (SELECT 1 FROM rsync_namespace_usage) THEN RAISE EXCEPTION '000106 downgrade blocked: rsync namespace used'; END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_rsync_namespace_downgrade_admission BEFORE INSERT OR UPDATE ON schema_migrations FOR EACH ROW EXECUTE FUNCTION rsync_namespace_downgrade_admission();
