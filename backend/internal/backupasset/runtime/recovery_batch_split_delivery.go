package runtime

import (
	"context"
	"slices"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
)

func (r *Runtime) splitFollowupApplication(ctx context.Context, plan model.BackupAssetRecoveryPlan, delivery GuidedRecoveryDeliveryView, entries []provider.RsyncComposedEntry, inventory backupsource.Inventory, out *task.RecoveryFollowupSource) (GuidedRecoveryDeliveryView, []string, error) {
	split, err := recovery.LoadGuidedSplit(ctx, r.guidedReadDB(), plan, delivery.JobID)
	if err != nil || split == nil || !split.Verified || split.DatabaseNodeID == 0 || split.DatabaseNodeID != plan.DatabaseTargetNodeID || split.DatabaseNodeID == out.NodeID || split.MatchesDatabaseNode == nil || !recoverytarget.MatchPGNetworks(split.ApplicationNetwork, split.DatabaseNetwork) {
		return delivery, nil, task.ErrFollowupScope
	}
	allocation, err := recovery.SplitManifest(entries, split.Plan)
	if err != nil || allocation.Digest != split.AllocationDigest || !splitSourcePlacement(inventory, allocation.Sources) {
		return delivery, nil, task.ErrFollowupScope
	}
	bound, evidence, err := splitServiceEvidence(delivery, out.Directory, split)
	if err != nil {
		return delivery, nil, err
	}
	out.Evidence = evidence
	out.MatchesDatabaseNode = split.MatchesDatabaseNode
	// Capture the immutable credential revisions, not the observed passwords
	// or key material. The task owns the lock lifetime for both transactions.
	yRevision := split.DatabaseCredentialRevision
	out.ValidateSplitSSHTx = func(ctx context.Context, tx *gorm.DB) error {
		return recovery.ValidateSplitBackupSSHTx(ctx, tx, plan, yRevision)
	}
	out.SplitNetwork = &task.RecoveryFollowupNetwork{Application: split.ApplicationNetwork, Database: split.DatabaseNetwork, DatabaseDirectory: split.DatabaseDirectory, AllocationDigest: allocation.Digest}
	return bound, split.Plan.DatabaseVolumes, nil
}

// X does not receive retired PG volumes. Only exclude paths named explicitly
// in the verified allocation; every application upload must still be present.
func (scope *followupScope) excludeRetiredVolumes(retired []string) {
	for _, src := range scope.config.Sources {
		if len(scope.volumes[src.ID]) == 0 {
			continue
		}
		scope.volumes[src.ID] = slices.DeleteFunc(scope.volumes[src.ID], func(relative string) bool {
			_, found := slices.BinarySearch(retired, src.Output+"/"+relative)
			return found
		})
	}
}

func splitSourcePlacement(inventory backupsource.Inventory, assigned map[string]recovery.SplitSource) bool {
	if inventory.Version != 2 || len(assigned) != len(inventory.Sources) {
		return false
	}
	var application, postgres bool
	for _, source := range inventory.Sources {
		placement, ok := assigned[source.ID]
		if !ok || placement.Output != source.Output || !source.Verified {
			return false
		}
		switch source.Kind {
		case backupsource.KindPostgres:
			if placement.Role != "database" {
				return false
			}
			postgres = true
		case backupsource.KindFiles, backupsource.KindSQLite:
			if placement.Role != "application" {
				return false
			}
			application = true
		default:
			return false
		}
	}
	return application && postgres
}

// Construct the combined private service set from the two verified receipts.
// Browser status and caller-supplied IDs are not placement evidence.
func splitServiceEvidence(view GuidedRecoveryDeliveryView, dir string, s *recovery.GuidedSplitView) (GuidedRecoveryDeliveryView, executor.RecoverySourceEvidence, error) {
	var empty executor.RecoverySourceEvidence
	x, y := s.Application, s.Database
	if len(x.ServicesEvidence) == 0 || len(y.ServicesEvidence) == 0 || len(y.PGImported) == 0 || len(y.PGImported) != len(y.PGContainers) || view.DatabaseStatus != "imported" || x.ProjectName != "xirang-"+view.JobID || view.ProjectName != x.ProjectName {
		return view, empty, task.ErrFollowupScope
	}
	database := make(map[string]string, len(y.ServicesEvidence))
	for _, service := range y.ServicesEvidence {
		if !slices.Contains(y.PGContainers, service.ContainerID) || database[service.Service] != "" {
			return view, empty, task.ErrFollowupScope
		}
		database[service.Service] = service.ContainerID
	}
	x.ServicesEvidence = slices.Concat(x.ServicesEvidence, y.ServicesEvidence)
	view.Services = make([]GuidedRecoveryServiceView, len(x.ServicesEvidence))
	for i, service := range x.ServicesEvidence {
		view.Services[i] = GuidedRecoveryServiceView{Name: service.Service, ContainerID: service.ContainerID}
	}
	result, err := bindFollowupServices(view, dir, x, &y)
	if err != nil || len(result.PGDigests) != len(database) {
		return view, empty, task.ErrFollowupScope
	}
	for name := range result.PGDigests {
		if database[name] == "" {
			return view, empty, task.ErrFollowupScope
		}
	}
	result.DatabaseNodeID = s.DatabaseNodeID
	result.DatabaseServiceIDs = database
	result.DatabaseNetworkID = s.DatabaseNetwork.ID
	result.DatabaseNetworkName = s.DatabaseNetwork.Name
	result.DatabaseServices = s.Plan.DatabaseServices
	result.ApplicationBridgeServices = s.Plan.ApplicationBridgeServices
	for _, svc := range x.ServicesEvidence {
		_, expected := slices.BinarySearch(result.ApplicationBridgeServices, svc.Service)
		if expected != (svc.BridgeID != "") || expected && result.ApplicationBridgeID != "" && result.ApplicationBridgeID != svc.BridgeID {
			return view, empty, task.ErrFollowupScope
		}
		if expected {
			result.ApplicationBridgeID = svc.BridgeID
		}
	}
	return view, result, nil
}
