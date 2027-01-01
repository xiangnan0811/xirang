//go:build !linux

package executor

import (
	"errors"
	"xirang/backend/internal/backupsource"
)

func (*ComposedBackupCapture) mergeSourceEvidence(*composedNamespaceCapture, backupsource.Source) error {
	return errors.New("composed source namespace proof unavailable")
}
