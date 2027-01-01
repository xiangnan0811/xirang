package runtime

import (
	"path"

	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"
)

func sameSplitPreflight(before, after recovery.GuidedPreflightStatus) bool {
	return after.Status == "ready" && after.RemainingMS > 0 && before.PreflightID == after.PreflightID &&
		before.PlanRevision == after.PlanRevision && before.DatabaseTargetNodeID == after.DatabaseTargetNodeID &&
		before.DatabaseAbsoluteDestination == after.DatabaseAbsoluteDestination
}

func splitBatchScope(item RecoveryBatchItem, plan model.BackupAssetRecoveryPlan, composed bool) bool {
	return composed && plan.TargetNodeID != 0 && plan.DatabaseTargetNodeID != 0 && plan.TargetNodeID != plan.DatabaseTargetNodeID && item.StartAfterRestore != nil && *item.StartAfterRestore && item.Management == "compose" && item.DatabaseScope == "database"
}

// The deployment owner re-probes the frozen endpoints. Never accept a second
// caller-supplied database target or reserve the combined bytes on both hosts.
func (f *batchObservation) bindSplit(id uint, view *recovery.GuidedSplitView) bool {
	if view == nil || !view.Verified || view.DatabaseNodeID != id || id == 0 || id == f.node || !path.IsAbs(view.DatabaseDirectory) || view.DatabaseDirectory == "/" || path.Clean(view.DatabaseDirectory) != view.DatabaseDirectory || view.DatabaseNetwork.ID == "" || view.ApplicationFilesystem == "" || view.DatabaseFilesystem == "" || view.ApplicationBytes == 0 || view.DatabaseBytes == 0 {
		return false
	}
	f.network = view.DatabaseNetwork.ID
	f.filesystem, f.required, f.available = view.ApplicationFilesystem, view.ApplicationBytes, view.ApplicationAvailable
	f.database = &batchObservation{node: id, destination: view.DatabaseDirectory, filesystem: view.DatabaseFilesystem, required: view.DatabaseBytes, available: view.DatabaseAvailable}
	return true
}

func (f *batchObservation) mergePreviewCapacity(p recovery.GuidedLaunchPreview) bool {
	if p.BatchFilesystem == "" {
		return false
	}
	if f.database == nil {
		f.filesystem, f.available = p.BatchFilesystem, p.BatchAvailable
		return true
	}
	if f.filesystem != p.BatchFilesystem || f.database.filesystem != p.DatabaseFilesystem {
		return false
	}
	f.available = min(f.available, p.BatchAvailable)
	f.database.available = min(f.database.available, p.DatabaseAvailable)
	return true
}

func (f *batchObservation) observeService(probe *recovery.GuidedPreviewInput, svc guidedPreviewService, scope string) {
	// X also needs the database client image for the authenticated probe.
	svc.addPreviewImage(probe)
	appendBatchPorts(probe, svc)
	if svc.containerName == "" {
		return
	}
	target := f
	if f.database != nil && svc.importedPG {
		target = f.database
	}
	target.containers = append(target.containers, svc.containerName)
	if scope != "" && svc.databaseName != "" {
		name := svc.databaseName
		if scope == "cluster" {
			name = ""
		}
		target.databases = append(target.databases, batchDatabase{svc.containerName, name})
	}
}
