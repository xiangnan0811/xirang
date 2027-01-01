package task

import (
	"context"
	"encoding/json"

	"gorm.io/gorm"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task/executor"
)

// RecoveryCredentialIDs resolves the complete candidate set. When committing
// a schedule change the caller holds LockAutomation, including against inserts.
func RecoveryCredentialIDs(db *gorm.DB, containers map[uint]string) (map[string]uint, error) {
	if len(containers) == 0 {
		return nil, nil
	}
	wanted := make(map[string]uint, len(containers))
	for _, name := range containers {
		if name == "" {
			return nil, ErrFollowupScope
		}
		wanted[name] = 0
	}
	var candidates []model.AppCredential
	if err := db.Select("id, config").Where("type = ?", "docker-postgres").Find(&candidates).Error; err != nil {
		return nil, ErrFollowupScope
	}
	for _, c := range candidates {
		var target struct {
			Container string `json:"container_name"`
		}
		if json.Unmarshal([]byte(c.Config), &target) != nil {
			return nil, ErrFollowupScope
		}
		if prior, ok := wanted[target.Container]; ok {
			if prior != 0 {
				return nil, ErrFollowupScope
			}
			wanted[target.Container] = c.ID
		}
	}
	for _, id := range wanted {
		if id == 0 {
			return nil, ErrFollowupScope
		}
	}
	return wanted, nil
}

// The encrypted snapshot binds the exact database name and credential ID in
// Config, the imported service's immutable ID in Application, and the live
// container name here. Credential secrets and login rotations are not pinned.
func recoveryCredentialMatches(c model.AppCredential, container string) bool {
	var target struct {
		Container string `json:"container_name"`
	}
	return container != "" && c.Type == "docker-postgres" && json.Unmarshal([]byte(c.Config), &target) == nil && target.Container == container
}

func (m *Manager) recoveryCredentialLoader(e executor.RecoverySourceEvidence) func(context.Context, uint) (model.AppCredential, error) {
	if e.JobID == "" {
		return m.loadComposedCredential
	}
	return func(ctx context.Context, id uint) (model.AppCredential, error) {
		c, err := m.loadComposedCredential(ctx, id)
		if err != nil {
			return model.AppCredential{}, err
		}
		if !recoveryCredentialMatches(c, e.PGCredentials[id]) {
			return model.AppCredential{}, ErrFollowupScope
		}
		return c, nil
	}
}

func verifyRecoveryCredentials(ctx context.Context, db *gorm.DB, snap followupEvidence) error {
	cfg, err := backupsource.Decode(snap.Config)
	if err != nil {
		return ErrFollowupScope
	}
	seen := map[uint]bool{}
	for _, src := range cfg.Sources {
		if src.Kind != backupsource.KindPostgres || seen[src.CredentialID] {
			continue
		}
		var c model.AppCredential
		if err := db.WithContext(ctx).Select("id,type,config").First(&c, src.CredentialID).Error; err != nil || !recoveryCredentialMatches(c, snap.Application.PGCredentials[src.CredentialID]) {
			return ErrFollowupScope
		}
		seen[src.CredentialID] = true
	}
	if len(seen) != len(snap.Application.PGCredentials) {
		return ErrFollowupScope
	}
	return nil
}
