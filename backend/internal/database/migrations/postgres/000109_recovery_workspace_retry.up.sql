ALTER TABLE backup_asset_recovery_jobs ADD COLUMN workspace_cleanup_reason TEXT NOT NULL DEFAULT ''
    CHECK (workspace_cleanup_reason IN ('', 'workspace_missing', 'identity_changed', 'marker_missing', 'marker_invalid', 'access', 'timeout', 'unconfirmed'));
ALTER TABLE backup_asset_recovery_jobs ADD COLUMN workspace_cleanup_retry_at TIMESTAMPTZ;
