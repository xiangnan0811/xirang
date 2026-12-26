package settings

import (
	"context"
	"fmt"
	"os"
	"strings"

	"xirang/backend/internal/model"
)

// NotifyBackupAssetChange wakes the backup asset reconciler after a committed
// task or authorization change. Repeated notifications coalesce.
func (s *Service) NotifyBackupAssetChange() {
	select {
	case s.backupAssetChanges <- struct{}{}:
	default:
	}
}

// BackupAssetChanges returns the coalesced change notifications for the reconciler.
func (s *Service) BackupAssetChanges() <-chan struct{} {
	return s.backupAssetChanges
}

// BackupAssetIntent reads the requested feature state directly from the database,
// then the environment or the registered default. It does not use the cache:
// a failed read or invalid value must never turn the feature on.
func (s *Service) BackupAssetIntent(ctx context.Context) (bool, string, error) {
	if s == nil || s.db == nil {
		return false, "", ErrInternalSettingUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	const key = "backup_assets.enabled"
	var rows []model.SystemSetting
	if err := s.db.WithContext(ctx).Where("key = ?", key).Limit(1).Find(&rows).Error; err != nil {
		return false, "", fmt.Errorf("read backup asset intent: %w", err)
	}
	def := findDef(key)
	value, source := def.CodeDefault, "default"
	if len(rows) != 0 {
		value, source = rows[0].Value, "db"
	} else if env := strings.TrimSpace(os.Getenv(def.EnvVar)); env != "" {
		value, source = env, "env"
	}
	if err := validateValue(def, value); err != nil {
		return false, source, err
	}
	return strings.EqualFold(value, "true"), source, nil
}
