package repository

import (
	"context"
	"os"
	"path/filepath"
	"strconv"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
)

// ActivateRecoveryRsync prepares only a fresh, disabled successor. The empty
// legacy directory is never imported as a baseline. All versioning checks,
// including the remote sender probe, are the same as for interactive setup.
func (s *Service) ActivateRecoveryRsync(ctx context.Context, job string, id uint, revision string, mode backupasset.TaskPublicationMode, rc RequestContext) error {
	expected, err := strconv.ParseUint(revision, 10, 64)
	req := backupasset.RsyncVersioningPreflightRequest{TaskID: id, ExpectedTaskRevision: expected, RequestedMode: mode}
	if err != nil || req.Validate() != nil || backupasset.ValidateOpaqueID(job) != nil {
		return backupasset.ErrConflict
	}
	db := s.db.WithContext(ctx)
	var next model.Task
	if err := db.Joins("JOIN recovery_followup_preparations p ON p.task_id=tasks.id").Where("p.job_id=? AND p.task_revision=? AND tasks.id=?", job, revision, id).First(&next).Error; err != nil {
		return err
	}
	base, err := composedTargetBase()
	if err != nil || next.Enabled || next.ArchivedAt != nil || next.ExecutorType != "rsync" || uint64(next.UpdatedAt.UnixNano()) != expected || next.ExecutorConfig != "" || filepath.Dir(next.RsyncTarget) != filepath.Join(base, policy.TargetNamespace, "manual", "tasks") || backupasset.ValidateOpaqueID(filepath.Base(next.RsyncTarget)) != nil {
		return backupasset.ErrConflict
	}
	var links int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id=? AND unlinked_at IS NULL", id).Count(&links).Error; err != nil {
		return err
	}
	if links == 0 {
		if err := ensureComposedTargetParent(next.RsyncTarget); err != nil {
			return err
		}
		if err := os.Mkdir(next.RsyncTarget, 0700); err != nil && !os.IsExist(err) {
			return err
		}
		info, err := os.Lstat(next.RsyncTarget)
		if err != nil || !info.IsDir() || !composedOwnedByProcess(info) || info.Mode().Perm() != 0700 {
			return backupasset.ErrConflict
		}
		contents, err := os.ReadDir(next.RsyncTarget)
		if err != nil || len(contents) != 0 {
			return backupasset.ErrConflict
		}
		if _, err := s.Connect(ctx, ConnectRequest{TaskID: id, ExpectedRevision: expected}, rc); err != nil {
			return err
		}
	}
	preflight, err := s.CreateRsyncVersioningPreflightForRequest(ctx, req, rc)
	if err != nil {
		return err
	}
	_, err = s.ActivateRsyncVersioningForRequest(ctx, backupasset.RsyncVersioningActivationRequest{TaskID: id, ExpectedTaskRevision: expected, PreflightID: preflight.PreflightID, MigrationChoice: backupasset.RsyncVersioningFirstNewPoint}, rc)
	return err
}
