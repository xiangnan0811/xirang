ALTER TABLE policies ADD COLUMN backup_scope TEXT NOT NULL DEFAULT '' CHECK (backup_scope IN ('', 'database_only', 'database_and_files'));
ALTER TABLE task_runs ADD COLUMN diagnostic_json TEXT NOT NULL DEFAULT '';
CREATE TABLE database_backup_repairs (
    task_id INTEGER NOT NULL PRIMARY KEY,
    node_id INTEGER NOT NULL,
    policy_id INTEGER NOT NULL,
    run_id INTEGER NOT NULL DEFAULT 0,
    old_target TEXT NOT NULL DEFAULT '',
    original_profile TEXT NOT NULL DEFAULT '',
    new_target TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('reserved', 'connecting', 'ready')),
    directory_identity TEXT NOT NULL DEFAULT '',
    was_enabled BOOLEAN NOT NULL,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL
);
CREATE UNIQUE INDEX idx_database_backup_repairs_new_target ON database_backup_repairs(new_target);
CREATE UNIQUE INDEX idx_database_backup_repairs_old_target ON database_backup_repairs(old_target) WHERE old_target <> '';
CREATE TABLE database_backup_artifacts (
    id TEXT NOT NULL PRIMARY KEY,
    task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE RESTRICT,
    run_id INTEGER NOT NULL REFERENCES task_runs(id) ON DELETE RESTRICT,
    node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    repository_id TEXT NOT NULL REFERENCES backup_repositories(id) ON DELETE RESTRICT,
    point_id TEXT NOT NULL REFERENCES recovery_points(id) ON DELETE RESTRICT,
    created_at DATETIME NOT NULL
);
CREATE UNIQUE INDEX idx_database_backup_artifacts_run ON database_backup_artifacts(run_id);
CREATE UNIQUE INDEX idx_database_backup_artifacts_task_run ON database_backup_artifacts(task_id, run_id);
CREATE UNIQUE INDEX idx_database_backup_artifacts_repository ON database_backup_artifacts(repository_id);
CREATE UNIQUE INDEX idx_database_backup_artifacts_point ON database_backup_artifacts(point_id);
CREATE TABLE database_backup_usage (id INTEGER NOT NULL PRIMARY KEY CHECK (id = 1));
CREATE TRIGGER trg_database_backup_usage_no_delete BEFORE DELETE ON database_backup_usage BEGIN
    SELECT RAISE(ABORT, 'database backup usage is permanent');
END;
CREATE TRIGGER trg_database_backup_usage_no_update BEFORE UPDATE ON database_backup_usage BEGIN
    SELECT RAISE(ABORT, 'database backup usage is permanent');
END;
CREATE TRIGGER trg_database_backup_policy_insert AFTER INSERT ON policies WHEN NEW.backup_scope <> '' BEGIN
    INSERT OR IGNORE INTO database_backup_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_database_backup_policy_update AFTER UPDATE OF backup_scope ON policies WHEN NEW.backup_scope <> '' BEGIN
    INSERT OR IGNORE INTO database_backup_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_database_backup_diagnostic_insert AFTER INSERT ON task_runs WHEN NEW.diagnostic_json <> '' BEGIN
    INSERT OR IGNORE INTO database_backup_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_database_backup_diagnostic_update AFTER UPDATE OF diagnostic_json ON task_runs WHEN NEW.diagnostic_json <> '' BEGIN
    INSERT OR IGNORE INTO database_backup_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_database_backup_repair_insert AFTER INSERT ON database_backup_repairs BEGIN
    INSERT OR IGNORE INTO database_backup_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_database_backup_artifact_insert AFTER INSERT ON database_backup_artifacts BEGIN
    INSERT OR IGNORE INTO database_backup_usage(id) VALUES (1);
END;
CREATE TRIGGER trg_database_backup_downgrade_insert BEFORE INSERT ON schema_migrations WHEN NEW.version < 107 AND EXISTS (SELECT 1 FROM database_backup_usage) BEGIN
    SELECT RAISE(ABORT, '000107 downgrade blocked: database backup used');
END;
CREATE TRIGGER trg_database_backup_downgrade_update BEFORE UPDATE ON schema_migrations WHEN NEW.version < 107 AND EXISTS (SELECT 1 FROM database_backup_usage) BEGIN
    SELECT RAISE(ABORT, '000107 downgrade blocked: database backup used');
END;
