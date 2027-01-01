package task

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/repository"
	gormrepo "xirang/backend/internal/repository/gorm"
)

var ErrFollowupScope = errors.New("recovery followup scope unverified")

// Staging a disabled task lets the repository owner perform filesystem setup
// outside the scheduler transaction. Only the final receipt transfers ownership.
type followupPreparation struct {
	JobID                             string `gorm:"primaryKey"`
	RequesterID, SourceTaskID, TaskID uint
	SourceRevision, TaskRevision      string
}

func (followupPreparation) TableName() string { return "recovery_followup_preparations" }

func applyMappedFollowup(ctx context.Context, db *gorm.DB, runner TaskRunner, source RecoveryFollowupSource, revision string, grant func(context.Context, repository.TaskRepository, uint) error) (RecoveryFollowupView, error) {
	var view RecoveryFollowupView
	var staged followupPreparation
	var activated bool
	ordinary := source.VersionMode != ""
	executorType, rsyncSource, mode := backupsource.ExecutorType, "", backupasset.PublicationVersionedFullCopy
	if ordinary {
		if source.MappedSources != "" || source.VersionMode != backupasset.PublicationVersionedFullCopy && source.VersionMode != backupasset.PublicationVersionedHardlink {
			return view, ErrFollowupScope
		}
		executorType, rsyncSource, mode = "rsync", source.Directory, source.VersionMode
	}
	if !source.Evidence.ValidSplitBinding(source.NodeID) || !source.SplitNetwork.matches(source.Evidence) || source.SplitNetwork != nil && (ordinary || source.MatchesDatabaseNode == nil) {
		return view, ErrFollowupScope
	}
	// A full export may take minutes. Never use a network observation from
	// before the export as the last authorization for a schedule transfer.
	verify := func() (map[uint]time.Time, error) {
		versions, err := source.VerifySources(ctx)
		if err == nil && source.SplitNetwork != nil {
			if source.RecheckSplit == nil || source.ValidateSplitSSHTx == nil {
				return nil, ErrFollowupScope
			}
			err = source.RecheckSplit(ctx)
		}
		return versions, err
	}
	versions, err := verify()
	if err != nil {
		return view, err
	}
	// Both transactions pin the same automation, task, node and credential
	// authority. No remote probe or repository bootstrap holds these locks.
	var opts []*sql.TxOptions
	if db.Name() == "postgres" {
		// Refresh the read snapshot after waiting for another credential writer.
		opts = []*sql.TxOptions{{Isolation: sql.LevelReadCommitted}}
	}
	transition := func(commit bool) error {
		return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := authoritylock.LockAutomation(ctx, tx); err != nil {
				return err
			}
			prior, err := ReadRecoveryFollowup(ctx, tx, source.RequesterID, source.JobID)
			if err != nil {
				return err
			}
			if prior.Replay {
				if prior.Action != "migrate" {
					return backupasset.ErrConflict
				}
				view = prior
				return nil
			}
			repo := gormrepo.NewTaskRepository(tx)
			if err := repo.LockTargetOwnership(ctx); err != nil {
				return err
			}
			var pending followupPreparation
			q := tx.Where("job_id = ?", source.JobID).Limit(1).Find(&pending)
			if q.Error != nil {
				return q.Error
			}
			if commit && pending != staged {
				return backupasset.ErrConflict
			}
			if pending.JobID != "" && (pending.RequesterID != source.RequesterID || pending.SourceTaskID != source.TaskID || pending.SourceRevision != revision || pending.TaskID == 0 || pending.TaskID == source.TaskID) {
				return backupasset.ErrConflict
			}
			if pending.TaskID != 0 {
				if err := repo.LockIDsForUpdate(ctx, []uint{source.TaskID, pending.TaskID}); err != nil {
					return err
				}
			}
			// Match the task writer's ascending node lock order, even when Y has
			// the lower ID. Both nodes are checked again after repository setup.
			nodes := []uint{source.NodeID}
			if source.SplitNetwork != nil {
				nodes = append(nodes, source.Evidence.DatabaseNodeID)
				slices.Sort(nodes)
			}
			for _, id := range nodes {
				if err := repo.LockTaskUpdateReferences(ctx, source.TaskID, id, nil); err != nil {
					return err
				}
			}
			var original model.Task
			if err := tx.First(&original, source.TaskID).Error; err != nil {
				return err
			}
			if TaskRevision(original) != revision || original.ArchivedAt != nil || original.PolicyID != nil || original.DependsOnTaskID != nil || original.ExecutorType != executorType {
				return ErrFollowupScope
			}
			var node model.Node
			if err := tx.Select("id, archived, host, port, username, auth_type, ssh_key_id, tags, base_path, backup_dir").First(&node, source.NodeID).Error; err != nil {
				return err
			}
			if node.Archived || source.MatchesNode == nil || !source.MatchesNode(node) {
				return ErrFollowupScope
			}
			if source.SplitNetwork != nil {
				var secondary model.Node
				if err := tx.Select("id, archived, host, port, username, auth_type, ssh_key_id, tags, base_path, backup_dir").First(&secondary, source.Evidence.DatabaseNodeID).Error; err != nil {
					return err
				}
				if secondary.Archived || secondary.Host == "" || !source.MatchesDatabaseNode(secondary) {
					return ErrFollowupScope
				}
				// Both node rows are already locked. No remote I/O is permitted
				// while holding the SSH credential rows through commit.
				if err := source.ValidateSplitSSHTx(ctx, tx); err != nil {
					return ErrFollowupScope
				}
				source.databaseEndpoint = followupDatabaseEndpoint{Host: secondary.Host, Port: secondary.Port, Username: secondary.Username}
			}
			if ordinary {
				cfg, err := ParseRsyncPublicationConfigV1(original.ExecutorConfig)
				if err != nil || cfg.PublicationMode != mode || original.BackupSourcesJSON != "" || original.Command != "" || node.Host == "" {
					return ErrFollowupScope
				}
			} else if err := checkMappedSources(tx, original, source, versions); err != nil {
				return err
			}
			if pending.TaskID == 0 {
				svc := NewTaskApiService(repo, gormrepo.NewNodeRepository(tx), gormrepo.NewPolicyRepository(tx), nil)
				prepared, err := svc.CreateTask(ctx, CreateTaskInput{NodeID: source.NodeID, Name: fmt.Sprintf("恢复后备份 %d · %s", source.TaskID, source.JobID[:8]), ExecutorType: executorType, RsyncSource: rsyncSource, BackupSourcesJSON: source.MappedSources, Enabled: new(false), CronSpecSet: true, AutoLinkGrant: grant})
				if err != nil {
					return err
				}
				staged = followupPreparation{JobID: source.JobID, RequesterID: source.RequesterID, SourceTaskID: original.ID, TaskID: prepared.ID, SourceRevision: revision, TaskRevision: TaskRevision(prepared)}
				return tx.Create(&staged).Error
			}
			staged = pending
			var next model.Task
			if err := tx.First(&next, pending.TaskID).Error; err != nil {
				return err
			}
			if next.Enabled || next.ArchivedAt != nil || next.CronSpec != "" || next.NextRunAt != nil || next.PolicyID != nil || next.DependsOnTaskID != nil || next.ExecutorType != executorType || next.RsyncSource != rsyncSource || next.Command != "" || next.NodeID != source.NodeID || next.BackupSourcesJSON != source.MappedSources {
				return ErrFollowupScope
			}
			var runs int64
			if err := tx.Model(&model.TaskRun{}).Where("task_id = ?", next.ID).Count(&runs).Error; err != nil {
				return err
			}
			if runs != 0 {
				return ErrFollowupScope
			}
			if next.ExecutorConfig == "" && !commit && TaskRevision(next) == pending.TaskRevision {
				return nil
			}
			cfg, err := ParseRsyncPublicationConfigV1(next.ExecutorConfig)
			if err != nil || cfg.PublicationMode != mode {
				return ErrFollowupScope
			}
			var links int64
			if err := tx.Model(&model.TaskRepositoryLink{}).Where("task_id = ? AND publication_mode = ? AND unlinked_at IS NULL", next.ID, string(cfg.PublicationMode)).Count(&links).Error; err != nil {
				return err
			}
			if links != 1 {
				return ErrFollowupScope
			}
			activated = true
			if !commit {
				return nil
			}
			if err := retireRecoveredSchedule(tx, original); err != nil {
				return err
			}
			q = tx.Model(&model.Task{}).Where("id = ? AND enabled = ? AND archived_at IS NULL", next.ID, false).Updates(map[string]any{"enabled": original.Enabled, "cron_spec": original.CronSpec, "cron_override": true, "skip_next": original.SkipNext})
			if q.Error != nil {
				return q.Error
			}
			if q.RowsAffected != 1 {
				return backupasset.ErrConflict
			}
			if err := grant(ctx, repo, next.ID); err != nil {
				return err
			}
			receipt := RecoveryFollowup{JobID: source.JobID, RequesterID: source.RequesterID, Action: "migrate", SourceTaskID: original.ID, TaskID: next.ID}
			if !ordinary {
				receipt.EncryptedSourceEvidence, err = sealRecoverySourceEvidence(receipt, next, node, source)
				if err != nil {
					return err
				}
			}
			if err := tx.Create(&receipt).Error; err != nil {
				return err
			}
			if err := tx.Delete(&pending).Error; err != nil {
				return err
			}
			view = RecoveryFollowupView{SchemaVersion: 1, Action: "migrate", TaskID: next.ID}
			return nil
		}, opts...)
	}
	if err := transition(false); err != nil || view.Replay {
		return view, err
	}
	if !activated {
		if err := source.Activate(staged.TaskID, staged.TaskRevision); err != nil {
			return view, err
		}
	}
	current, err := verify()
	if err != nil {
		return view, err
	}
	if !maps.Equal(current, versions) {
		return view, ErrFollowupScope
	}
	if err := transition(true); err != nil {
		return RecoveryFollowupView{}, err
	}
	return syncFollowupSchedule(view, runner, source.TaskID)
}

func checkMappedSources(tx *gorm.DB, original model.Task, source RecoveryFollowupSource, versions map[uint]time.Time) error {
	before, err := backupsource.Decode(original.BackupSourcesJSON)
	if err != nil {
		return ErrFollowupScope
	}
	after, err := backupsource.Decode(source.MappedSources)
	if err != nil || after.Version != 2 || len(after.Sources) != len(before.Sources) {
		return ErrFollowupScope
	}
	matched, err := RecoveryCredentialIDs(tx, source.Evidence.PGCredentials)
	if err != nil || len(matched) != len(versions) {
		return ErrFollowupScope
	}
	for i, old := range before.Sources {
		next := after.Sources[i]
		owner := source.NodeID
		if next.Kind == backupsource.KindPostgres && source.Evidence.DatabaseNodeID != 0 {
			owner = source.Evidence.DatabaseNodeID
		}
		if old.ID != next.ID || old.Kind != next.Kind || old.Output != next.Output || old.Database != next.Database || old.PauseWriters || next.PauseWriters || len(old.PauseTargets) != 0 || len(next.PauseTargets) != 0 || !slices.Equal(old.Excludes, next.Excludes) || next.NodeID != owner {
			return ErrFollowupScope
		}
		if next.Kind == backupsource.KindPostgres {
			if versions[next.CredentialID].IsZero() || matched[source.Evidence.PGCredentials[next.CredentialID]] != next.CredentialID {
				return ErrFollowupScope
			}
		} else if next.Path != path.Join(source.Directory, old.Output) {
			return ErrFollowupScope
		}
	}
	for _, id := range slices.Sorted(maps.Keys(versions)) {
		var credential model.AppCredential
		q := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id, type, updated_at").Where("id = ?", id).Limit(1).Find(&credential)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 || credential.Type != "docker-postgres" || !credential.UpdatedAt.Equal(versions[id]) {
			return ErrFollowupScope
		}
	}
	return nil
}
