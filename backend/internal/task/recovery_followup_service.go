package task

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/repository"
	gormrepo "xirang/backend/internal/repository/gorm"
	"xirang/backend/internal/task/executor"
)

// RecoveryFollowup is the unique receipt for one completed guided job. Never
// derive replay from a task's current name, schedule or editable source path.
type RecoveryFollowup struct {
	JobID                   string `gorm:"primaryKey"`
	RequesterID             uint
	Action                  string
	SourceTaskID            uint
	TaskID                  uint
	CreatedAt               time.Time
	EncryptedSourceEvidence string `json:"-"`
}

func (RecoveryFollowup) TableName() string { return "recovery_followups" }

type RecoveryFollowupView struct {
	SchemaVersion   int    `json:"schema_version"`
	Action          string `json:"action"`
	TaskID          uint   `json:"task_id,omitempty"`
	Replay          bool   `json:"replay"`
	SchedulePending bool   `json:"schedule_pending,omitempty"`
	sourceID        uint
}

// RecoveryFollowupSource comes only from the owner-scoped, successful
// publication. No client-supplied path, node, command or credential is copied.
type RecoveryFollowupSource struct {
	JobID                       string
	RequesterID, TaskID, NodeID uint
	Directory                   string
	WholePoint                  bool
	MatchesNode                 func(model.Node) bool
	MatchesDatabaseNode         func(model.Node) bool
	SplitNetwork                *RecoveryFollowupNetwork `json:"-"`
	databaseEndpoint            followupDatabaseEndpoint
	MappedSources               string
	VersionMode                 backupasset.TaskPublicationMode
	Evidence                    executor.RecoverySourceEvidence `json:"-"`
	VerifySources               func(context.Context) (map[uint]time.Time, error)
	RecheckSplit                func(context.Context) error
	ValidateSplitSSHTx          func(context.Context, *gorm.DB) error
	Activate                    func(uint, string) error
}

func ReadRecoveryFollowup(ctx context.Context, db *gorm.DB, owner uint, jobID string) (RecoveryFollowupView, error) {
	var row RecoveryFollowup
	q := db.WithContext(ctx).Where("job_id = ? AND requester_id = ?", jobID, owner).Limit(1).Find(&row)
	if q.Error != nil {
		return RecoveryFollowupView{}, q.Error
	}
	if q.RowsAffected == 0 {
		return RecoveryFollowupView{SchemaVersion: 1, Action: "unconfirmed"}, nil
	}
	return RecoveryFollowupView{SchemaVersion: 1, Action: row.Action, TaskID: row.TaskID, Replay: true, sourceID: row.SourceTaskID}, nil
}

// ApplyRecoveryFollowup creates an independent managed target. A migrated
// schedule changes hands at commit; the old repository and history stay put.
func ApplyRecoveryFollowup(ctx context.Context, db *gorm.DB, runner TaskRunner, source RecoveryFollowupSource, action, revision string, grant func(context.Context, repository.TaskRepository, uint) error) (RecoveryFollowupView, error) {
	var view RecoveryFollowupView
	if db == nil || source.RequesterID == 0 || source.NodeID == 0 || source.TaskID == 0 || backupasset.ValidateOpaqueID(source.JobID) != nil || !path.IsAbs(source.Directory) || path.Clean(source.Directory) != source.Directory || source.Directory == "/" || strings.TrimSpace(source.Directory) != source.Directory || grant == nil || (action != "create" && action != "migrate") {
		return view, backupasset.ErrConflict
	}
	if source.MappedSources != "" || source.VersionMode != "" {
		if action != "migrate" || !source.WholePoint || source.Activate == nil || source.VerifySources == nil {
			return view, ErrFollowupScope
		}
		return applyMappedFollowup(ctx, db, runner, source, revision, grant)
	}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := authoritylock.LockAutomation(ctx, tx); err != nil {
			return err
		}
		prior, err := ReadRecoveryFollowup(ctx, tx, source.RequesterID, source.JobID)
		if err != nil {
			return err
		}
		if prior.Replay {
			if prior.Action != action {
				return backupasset.ErrConflict
			}
			view = prior
			return nil
		}
		repo := gormrepo.NewTaskRepository(tx)
		if err := repo.LockTargetOwnership(ctx); err != nil {
			return err
		}
		if err := repo.LockTaskUpdateReferences(ctx, source.TaskID, source.NodeID, nil); err != nil {
			return err
		}
		var original model.Task
		found := tx.Select("id, executor_type, executor_config, backup_sources_json, enabled, cron_spec, policy_id, depends_on_task_id, updated_at, archived_at").Where("id = ?", source.TaskID).Limit(1).Find(&original)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 1 || TaskRevision(original) != revision {
			return backupasset.ErrConflict
		}
		var node model.Node
		found = tx.Select("id, archived, host, port, username, auth_type, ssh_key_id, tags, base_path, backup_dir").Where("id = ?", source.NodeID).Limit(1).Find(&node)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 1 || node.Archived || source.MatchesNode == nil || !source.MatchesNode(node) {
			return backupasset.ErrConflict
		}
		var pending int64
		if err := tx.Model(&followupPreparation{}).Where("job_id = ?", source.JobID).Count(&pending).Error; err != nil {
			return err
		}
		if pending != 0 || action == "migrate" && (original.ExecutorType != "rsync" || original.BackupSourcesJSON != "") || action == "create" && original.ExecutorType != "rsync" && original.ExecutorType != backupsource.ExecutorType {
			return ErrFollowupScope
		}
		enabled := true
		input := CreateTaskInput{NodeID: source.NodeID, Name: fmt.Sprintf("恢复目录备份 %d · %s", source.TaskID, source.JobID[:8]), RsyncSource: source.Directory, ExecutorType: "rsync", Enabled: &enabled, CronSpecSet: true, AutoLinkGrant: grant}
		if action == "migrate" {
			publication, parseErr := ParseRsyncPublicationConfigV1(original.ExecutorConfig)
			if parseErr != nil || publication.PublicationMode != backupasset.PublicationLegacyMutable {
				return ErrFollowupScope
			}
			if !source.WholePoint || original.ArchivedAt != nil || original.PolicyID != nil || original.DependsOnTaskID != nil {
				return backupasset.ErrConflict
			}
			if err := retireRecoveredSchedule(tx, original); err != nil {
				return err
			}
			enabled = original.Enabled
			input.CronSpec = original.CronSpec
		}
		// Keep the inner service free of process-local effects until the outer
		// transaction has committed both the successor and the receipt.
		svc := NewTaskApiService(repo, gormrepo.NewNodeRepository(tx), gormrepo.NewPolicyRepository(tx), nil)
		successor, err := svc.CreateTask(ctx, input)
		if err != nil {
			return err
		}
		receipt := RecoveryFollowup{JobID: source.JobID, RequesterID: source.RequesterID, SourceTaskID: original.ID, Action: action, TaskID: successor.ID}
		if err := tx.Create(&receipt).Error; err != nil {
			return err
		}
		view = RecoveryFollowupView{SchemaVersion: 1, Action: action, TaskID: successor.ID}
		return nil
	})
	if err != nil {
		return RecoveryFollowupView{}, err
	}
	return syncFollowupSchedule(view, runner, source.TaskID)
}

func syncFollowupSchedule(view RecoveryFollowupView, runner TaskRunner, originalID uint) (RecoveryFollowupView, error) {
	if !view.Replay && runner != nil && view.Action == "migrate" {
		// SyncSchedule re-reads durable state, including any concurrent edits.
		oldErr := runner.SyncSchedule(model.Task{ID: originalID})
		newErr := runner.SyncSchedule(model.Task{ID: view.TaskID})
		if errors.Join(oldErr, newErr) != nil {
			return view, ErrTaskScheduleSyncUnavailable
		}
	}
	return view, nil
}

func retireRecoveredSchedule(tx *gorm.DB, t model.Task) error {
	var count int64
	if err := tx.Model(&model.TaskRun{}).Where("task_id = ? AND status IN ?", t.ID, model.TaskRunActiveStatuses()).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return backupasset.ErrConflict
	}
	if err := tx.Model(&model.Task{}).Where("depends_on_task_id = ? AND archived_at IS NULL", t.ID).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return backupasset.ErrConflict
	}
	if err := cancelQueuedCronOccurrencesTx(tx, t.ID, "备份计划已迁移，原定时执行已取消"); err != nil {
		return err
	}
	q := tx.Model(&model.Task{}).Where("id = ? AND updated_at = ? AND archived_at IS NULL", t.ID, t.UpdatedAt).Updates(map[string]any{"enabled": false, "cron_spec": "", "cron_override": true, "next_run_at": nil, "skip_next": false})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected != 1 {
		return backupasset.ErrConflict
	}
	return nil
}
