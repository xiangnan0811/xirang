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
CREATE TRIGGER trg_backup_asset_automation_no_insert BEFORE INSERT ON backup_asset_automation BEGIN
    SELECT RAISE(ABORT, 'backup asset automation marker is permanent');
END;
CREATE TRIGGER trg_backup_asset_automation_no_delete BEFORE DELETE ON backup_asset_automation BEGIN
    SELECT RAISE(ABORT, 'backup asset automation marker is permanent');
END;
CREATE TRIGGER trg_backup_asset_automation_monotonic BEFORE UPDATE ON backup_asset_automation WHEN NEW.slot <> OLD.slot OR NEW.used < OLD.used BEGIN
    SELECT RAISE(ABORT, 'backup asset automation marker is permanent');
END;
CREATE TRIGGER trg_backup_asset_auto_links_used AFTER INSERT ON backup_asset_auto_links BEGIN
    UPDATE backup_asset_automation SET used = 1 WHERE slot = 1;
END;
CREATE TRIGGER trg_backup_asset_automation_downgrade_insert BEFORE INSERT ON schema_migrations WHEN NEW.version < 108 AND (COALESCE((SELECT used FROM backup_asset_automation WHERE slot = 1), 1) <> 0 OR EXISTS (SELECT 1 FROM backup_asset_auto_links)) BEGIN
    SELECT RAISE(ABORT, '000108 downgrade blocked: backup asset automation used');
END;
CREATE TRIGGER trg_backup_asset_automation_downgrade_update BEFORE UPDATE ON schema_migrations WHEN NEW.version < 108 AND (COALESCE((SELECT used FROM backup_asset_automation WHERE slot = 1), 1) <> 0 OR EXISTS (SELECT 1 FROM backup_asset_auto_links)) BEGIN
    SELECT RAISE(ABORT, '000108 downgrade blocked: backup asset automation used');
END;
