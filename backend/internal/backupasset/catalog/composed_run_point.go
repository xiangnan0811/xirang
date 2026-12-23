package catalog

import (
	"context"
	"errors"
	"fmt"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

// BrowsableComposedPointForRun returns the unique, authorized, indexed composed
// recovery point produced by this exact task run, if one is available.
func (service *Service) BrowsableComposedPointForRun(ctx context.Context, scope AuthorizationScope, taskID, runID uint) (string, error) {
	return service.browsablePointForRun(ctx, scope, taskID, runID, true)
}

// BrowsableRsyncPointForRun excludes mutable copies, which may already belong to a later run.
func (service *Service) BrowsableRsyncPointForRun(ctx context.Context, scope AuthorizationScope, taskID, runID uint) (string, error) {
	return service.browsablePointForRun(ctx, scope, taskID, runID, false)
}

func (service *Service) browsablePointForRun(ctx context.Context, scope AuthorizationScope, taskID, runID uint, composed bool) (string, error) {
	if err := ValidateAuthorizationScope(scope); err != nil {
		return "", nil
	}
	if err := service.ensureFeatureEnabled(); err != nil {
		if errors.Is(err, ErrFeatureDisabled) {
			return "", nil
		}
		return "", err
	}
	if service.db == nil || service.ownership == nil || service.cursor == nil {
		return "", fmt.Errorf("%w: Catalog service unavailable", backupasset.ErrInvalidState)
	}
	if taskID == 0 || runID == 0 {
		return "", nil
	}

	var controls []pointOwnershipControl
	if err := service.db.WithContext(ctx).Table("recovery_points AS points").
		Select(`points.id, points.repository_id, points.producing_task_id, points.producing_task_run_id,
			points.producing_node_id_snapshot, points.semantics, points.state, points.lineage_json`).
		Joins("JOIN tasks AS producing_tasks ON producing_tasks.id = points.producing_task_id").
		Where("points.producing_task_id = ? AND points.producing_task_run_id = ? AND points.composed_source = ?", taskID, runID, composed).
		Where("points.semantics = ? AND points.state = ? AND points.physical_availability = ?", backupasset.PointXirangManifest, backupasset.RecoveryPointCommitted, backupasset.PhysicalOnline).
		Limit(2).Scan(&controls).Error; err != nil {
		return "", fmt.Errorf("find recovery point for run: %w", err)
	}
	if len(controls) != 1 {
		return "", nil
	}
	// Exact-run links require proven lineage even for admins. Public catalog
	// authorization retains its existing, broader historical visibility.
	matched, err := service.exactRunLineage(ctx, controls[0], composed)
	if err != nil {
		return "", err
	}
	if !matched {
		return "", nil
	}
	status, err := service.GetCatalogStatus(ctx, controls[0].ID, scope)
	if errors.Is(err, backupasset.ErrNotFound) || errors.Is(err, backupasset.ErrForbidden) || errors.Is(err, ErrFeatureDisabled) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if status.Generation == nil || status.Coverage.Status != CoverageComplete || !status.Permissions.List || !status.ContentAvailability.Available {
		return "", nil
	}
	return controls[0].ID, nil
}

// Archived composed tasks retain an unlinked repository link whose task_id is
// cleared. Its immutable lineage and snapshots remain the historical evidence.
func (service *Service) exactRunLineage(ctx context.Context, point pointOwnershipControl, composed bool) (bool, error) {
	if point.ProducingTaskID == nil || point.ProducingTaskRunID == nil {
		return false, nil
	}
	lineage, err := backupasset.DecodePublicationLineage(point.LineageJSON)
	if err != nil || lineage.TaskID != *point.ProducingTaskID || lineage.TaskRunID != *point.ProducingTaskRunID ||
		(lineage.PublicationMode != string(backupasset.PublicationVersionedFullCopy) && (composed || lineage.PublicationMode != string(backupasset.PublicationVersionedHardlink))) {
		return false, nil
	}
	var run model.TaskRun
	if err := service.db.WithContext(ctx).Table("task_runs").Select("id", "task_id", "node_id_snapshot").Where("id = ?", lineage.TaskRunID).Take(&run).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("load Catalog producing run: %w", err)
	}
	if run.TaskID != lineage.TaskID || point.ProducingNodeIDSnapshot == 0 || run.NodeIDSnapshot != point.ProducingNodeIDSnapshot {
		return false, nil
	}
	var link model.TaskRepositoryLink
	if err := service.db.WithContext(ctx).Table("task_repository_links").
		Select("id", "task_id", "repository_id", "node_id_snapshot", "unlinked_at", "publication_mode").
		Where("id = ?", lineage.TaskRepositoryLinkID).Take(&link).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("load Catalog producing link: %w", err)
	}
	// A hardlink repository publishes its seed as a full copy.
	fullSeed := !composed && link.PublicationMode == string(backupasset.PublicationVersionedHardlink) &&
		lineage.PublicationMode == string(backupasset.PublicationVersionedFullCopy)
	if (link.TaskID == nil && link.UnlinkedAt == nil) || (link.TaskID != nil && *link.TaskID != lineage.TaskID) ||
		link.RepositoryID != point.RepositoryID || link.NodeIDSnapshot != point.ProducingNodeIDSnapshot ||
		(link.PublicationMode != lineage.PublicationMode && !fullSeed) {
		return false, nil
	}
	return true, nil
}
