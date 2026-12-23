// Package rsyncparent protects a managed Rsync parent while a child is unsettled.
package rsyncparent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

// ErrInUse distinguishes an exact dependency from other claim conflicts.
var ErrInUse = fmt.Errorf("%w: recovery point is an unsettled Rsync parent", backupasset.ErrConflict)

// CheckTx must be called after locking parent FOR UPDATE, in the same
// transaction. The separate child query observes publications that committed
// while the caller was waiting for that lock.
func CheckTx(ctx context.Context, tx *gorm.DB, parent model.RecoveryPoint) error {
	var repository model.BackupRepository
	if err := tx.WithContext(ctx).Select("id", "provider_kind").First(&repository, "id = ?", parent.RepositoryID).Error; err != nil {
		return fmt.Errorf("load Rsync parent repository: %w", err)
	}
	if repository.ProviderKind != string(backupasset.ProviderRsync) {
		return nil
	}
	var children []model.RecoveryPoint
	if err := tx.WithContext(ctx).Where("repository_id = ? AND state IN ?", parent.RepositoryID,
		[]string{string(backupasset.RecoveryPointPreparing), string(backupasset.RecoveryPointVerifying)}).Find(&children).Error; err != nil {
		return fmt.Errorf("load unsettled Rsync children: %w", err)
	}
	for _, child := range children {
		attempt, err := decodeAttempt(child)
		if err != nil {
			return fmt.Errorf("%w: invalid unsettled Rsync child evidence", backupasset.ErrInvalidState)
		}
		if attempt.RepositoryID != parent.RepositoryID || attempt.RecoveryPointID != child.ID {
			return fmt.Errorf("%w: unsettled Rsync child identity changed", backupasset.ErrInvalidState)
		}
		if attempt.ParentRecoveryPointID == parent.ID {
			return ErrInUse
		}
	}
	return nil
}

func decodeAttempt(child model.RecoveryPoint) (provider.RsyncTreeAttemptV1, error) {
	payload := child.EncryptedProviderLocator
	if len(payload) == 0 || len(payload) > 24*1024 {
		return provider.RsyncTreeAttemptV1{}, backupasset.ErrInvalidState
	}
	// Reject duplicate envelope members, including tagged_attempt. A later
	// duplicate must not hide the parent named by an earlier one.
	decoder := json.NewDecoder(strings.NewReader(payload))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return provider.RsyncTreeAttemptV1{}, backupasset.ErrInvalidState
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return provider.RsyncTreeAttemptV1{}, err
		}
		name, ok := key.(string)
		if !ok {
			return provider.RsyncTreeAttemptV1{}, backupasset.ErrInvalidState
		}
		if _, exists := fields[name]; exists {
			return provider.RsyncTreeAttemptV1{}, backupasset.ErrInvalidState
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return provider.RsyncTreeAttemptV1{}, err
		}
		fields[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return provider.RsyncTreeAttemptV1{}, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return provider.RsyncTreeAttemptV1{}, backupasset.ErrInvalidState
	}
	var envelope struct {
		Version         int    `json:"version"`
		TaggedAttempt   string `json:"tagged_attempt"`
		Provider        string `json:"provider"`
		RepositoryID    string `json:"repository_id"`
		RecoveryPointID string `json:"recovery_point_id"`
		FinalComponent  string `json:"final_component"`
	}
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil || envelope.Version != 1 {
		return provider.RsyncTreeAttemptV1{}, backupasset.ErrInvalidState
	}
	attempt, err := provider.DecodeRsyncTreeAttemptV1(envelope.TaggedAttempt)
	if err != nil {
		return provider.RsyncTreeAttemptV1{}, err
	}
	if child.State == string(backupasset.RecoveryPointVerifying) && (envelope.Provider != string(backupasset.ProviderRsync) ||
		envelope.RepositoryID != child.RepositoryID || envelope.RecoveryPointID != child.ID || envelope.FinalComponent != child.ID) {
		return provider.RsyncTreeAttemptV1{}, backupasset.ErrInvalidState
	}
	return attempt, nil
}
