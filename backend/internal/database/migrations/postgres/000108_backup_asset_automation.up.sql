CREATE TABLE backup_asset_automation (
    slot INTEGER NOT NULL PRIMARY KEY CHECK (slot = 1),
    used INTEGER NOT NULL DEFAULT 0 CHECK (used IN (0, 1))
);
INSERT INTO backup_asset_automation (slot) VALUES (1);
CREATE TABLE backup_asset_auto_links (
    task_id BIGINT NOT NULL PRIMARY KEY,
    fingerprint VARCHAR(64) NOT NULL,
    actor_id BIGINT NOT NULL,
    target_identity TEXT NOT NULL DEFAULT ''
);
CREATE FUNCTION backup_asset_automation_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR NEW.slot <> OLD.slot OR NEW.used < OLD.used THEN
        RAISE EXCEPTION 'backup asset automation marker is permanent';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_backup_asset_automation_immutable BEFORE UPDATE OR DELETE ON backup_asset_automation FOR EACH ROW EXECUTE FUNCTION backup_asset_automation_immutable();
CREATE FUNCTION backup_asset_auto_links_mark_used() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE backup_asset_automation SET used = 1 WHERE slot = 1;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_backup_asset_auto_links_used AFTER INSERT ON backup_asset_auto_links FOR EACH ROW EXECUTE FUNCTION backup_asset_auto_links_mark_used();
CREATE FUNCTION backup_asset_automation_downgrade_admission() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.version < 108 AND (COALESCE((SELECT used FROM backup_asset_automation WHERE slot = 1), 1) <> 0 OR EXISTS (SELECT 1 FROM backup_asset_auto_links)) THEN
        RAISE EXCEPTION '000108 downgrade blocked: backup asset automation used';
    END IF;
    RETURN NEW;
END; $$;
CREATE TRIGGER trg_backup_asset_automation_downgrade_admission BEFORE INSERT OR UPDATE ON schema_migrations FOR EACH ROW EXECUTE FUNCTION backup_asset_automation_downgrade_admission();
