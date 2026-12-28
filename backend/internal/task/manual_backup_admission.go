package task

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task/executor"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrManualBackupStepUpRequired       = errors.New("manual backup requires step-up")
	ErrManualBackupForbidden            = errors.New("manual backup forbidden")
	ErrManualBackupAdmissionUnavailable = errors.New("manual backup admission unavailable")
	ErrManualBackupLinkedConflict       = errors.New("linked task changed or is no longer eligible")
)

type manualBackupAdmission struct {
	userID                 uint
	role                   string
	expectedLinkedRevision string
	expectedRevision       string
	expectedPolicyRevision string
}

// authorizeManualBackupTx classifies only the locked persisted task and policy.
// The owner row lock serializes admission with removal of operator ownership.
func authorizeManualBackupTx(tx *gorm.DB, task model.Task, admission manualBackupAdmission) error {
	if admission.userID == 0 || (admission.role != "admin" && admission.role != "operator") {
		return ErrManualBackupForbidden
	}
	if admission.expectedLinkedRevision != "" {
		if admission.role != "admin" {
			return ErrManualBackupForbidden
		}
		if TaskRevision(task) != admission.expectedLinkedRevision || !task.Enabled ||
			ParseStatus(task.Status) == StatusRunning || ParseStatus(task.Status) == StatusRetrying ||
			task.PolicyID != nil || task.Policy != nil || !isLegacyMutableRsyncTask(task) {
			return ErrManualBackupLinkedConflict
		}
		var link model.TaskRepositoryLink
		result := tx.Select("id", "repository_id").Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Where("task_id = ? AND unlinked_at IS NULL AND publication_mode = ?", task.ID, backupasset.PublicationLegacyMutable).
			Limit(1).Find(&link)
		if result.Error != nil {
			return fmt.Errorf("%w: query linked repository: %w", ErrManualBackupAdmissionUnavailable, result.Error)
		}
		if result.RowsAffected != 1 {
			return ErrManualBackupLinkedConflict
		}
	}
	if admission.role == "operator" {
		var owner struct {
			NodeID uint
			UserID uint
		}
		result := tx.Table("node_owners").Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Where("node_id = ? AND user_id = ?", task.NodeID, admission.userID).Limit(1).Find(&owner)
		if result.Error != nil {
			return fmt.Errorf("%w: query owner: %w", ErrManualBackupAdmissionUnavailable, result.Error)
		}
		if result.RowsAffected != 1 {
			return ErrManualBackupForbidden
		}
	}
	if task.DependsOnTaskID != nil && *task.DependsOnTaskID != 0 {
		return ErrManualBackupStepUpRequired
	}
	var downstream model.Task
	result := tx.Select("id").Where("depends_on_task_id = ?", task.ID).Limit(1).Find(&downstream)
	if result.Error != nil {
		return fmt.Errorf("%w: query dependencies: %w", ErrManualBackupAdmissionUnavailable, result.Error)
	}
	if result.RowsAffected != 0 {
		return ErrManualBackupStepUpRequired
	}
	if task.Policy != nil && (task.Policy.PreHook != "" || task.Policy.PostHook != "" || strings.TrimSpace(task.Policy.AppProfile) != "") {
		return ErrManualBackupStepUpRequired
	}
	if !ordinaryManualBackupInputs(task) {
		return ErrManualBackupStepUpRequired
	}
	return nil
}

func ordinaryManualBackupInputs(task model.Task) bool {
	if task.ExecutorType == backupsource.ExecutorType {
		config, err := ParseRsyncPublicationConfigV1(task.ExecutorConfig)
		if err != nil || config.PublicationMode != backupasset.PublicationVersionedFullCopy || task.RsyncSource != "" || task.Policy != nil {
			return false
		}
		_, err = backupsource.Decode(task.BackupSourcesJSON)
		return err == nil && task.RsyncTarget != ""
	}
	source, target := strings.TrimSpace(task.RsyncSource), strings.TrimSpace(task.RsyncTarget)
	if source == "" || strings.HasPrefix(source, "-") || strings.HasPrefix(target, "-") ||
		strings.ContainsAny(source, "\x00\r\n") || strings.ContainsAny(target, "\x00\r\n") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(task.ExecutorType)) {
	case "rsync":
		_, err := ParseRsyncPublicationConfigV1(task.ExecutorConfig)
		return err == nil && target != ""
	case "rclone":
		config, err := ParseRcloneTaskConfigV1(task.ExecutorConfig)
		return err == nil && (target != "" || config.PublicationMode == backupasset.PublicationVersionedPrefix ||
			config.PublicationMode == backupasset.PublicationNativeObjectVersions)
	case "restic":
		if target == "" {
			return false
		}
		raw := strings.TrimSpace(task.ExecutorConfig)
		if raw == "" {
			return true
		}
		fields, err := decodeTaskJSONObject([]byte(raw))
		if err != nil {
			return false
		}
		for key, value := range fields {
			if (key != "repository_password" && key != "exclude_patterns" && key != "repository_version") || (key != "repository_version" && string(value) == "null") {
				return false
			}
		}
		var cfg executor.ResticConfig
		if json.Unmarshal([]byte(raw), &cfg) != nil {
			return false
		}
		return cfg.RepositoryVersion == nil || *cfg.RepositoryVersion == 1 || *cfg.RepositoryVersion == 2
	default:
		return false
	}
}
