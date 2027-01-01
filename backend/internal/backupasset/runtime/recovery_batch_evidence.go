package runtime

import (
	"context"
	"encoding/json"
	"strings"

	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
)

// Read the private effect proofs only after the delivery owner and successful
// transition have been verified. No container metadata is accepted from HTTP.
func (r *Runtime) followupApplication(ctx context.Context, owner uint, delivery GuidedRecoveryDeliveryView, dir string) (executor.RecoverySourceEvidence, error) {
	var empty executor.RecoverySourceEvidence
	var row model.BackupAssetRecoveryDelivery
	found := r.guidedReadDB().WithContext(ctx).Where("job_id = ? AND requester_id = ? AND phase = ?", delivery.JobID, owner, "succeeded").Limit(1).Find(&row)
	if found.Error != nil {
		return empty, recovery.ErrRecoveryAPIUnavailable
	}
	if found.RowsAffected != 1 || row.EncryptedDestination != delivery.Destination || !recovery.GuidedFidelityConfirmed(row) {
		return empty, task.ErrFollowupScope
	}
	facts := recovery.GuidedReceiptSummary(row)
	if facts == nil || !facts.Published || facts.AppStarted == nil || !*facts.AppStarted || facts.FidelityLimited || facts.ProjectName != delivery.ProjectName || facts.Management != "compose" || facts.DatabaseStatus != delivery.DatabaseStatus {
		return empty, task.ErrFollowupScope
	}
	var receipts struct {
		Effects  []recovery.GuidedLaunchEffectReceipt `json:"effects"`
		Database *recovery.GuidedLaunchEffectReceipt  `json:"database"`
	}
	if json.Unmarshal([]byte(row.EncryptedExecutionReceipts), &receipts) != nil || len(receipts.Effects) != 1 {
		return empty, task.ErrFollowupScope
	}
	return bindFollowupServices(delivery, dir, receipts.Effects[0], receipts.Database)
}

func bindFollowupServices(delivery GuidedRecoveryDeliveryView, dir string, app recovery.GuidedLaunchEffectReceipt, pg *recovery.GuidedLaunchEffectReceipt) (executor.RecoverySourceEvidence, error) {
	var empty executor.RecoverySourceEvidence
	if app.Effect.Kind != recovery.GuidedLaunchComposeUp || app.ProjectName != "xirang-"+delivery.JobID || app.ProjectName != delivery.ProjectName || len(app.ServicesEvidence) == 0 || len(app.ServicesEvidence) != len(delivery.Services) {
		return empty, task.ErrFollowupScope
	}
	result := executor.RecoverySourceEvidence{JobID: delivery.JobID, ProjectName: app.ProjectName, Directory: dir, ServiceIDs: map[string]string{}, ServiceImages: map[string]string{}, PGDigests: map[string][]string{}}
	byID := map[string]string{}
	for _, service := range app.ServicesEvidence {
		image, ok := strings.CutPrefix(service.ImageID, "sha256:")
		if !ok || !validRecoveryDowngradeDigest(image) || !validRecoveryDowngradeDigest(service.ContainerID) || service.Started == nil || !*service.Started || service.Service == "" || byID[service.ContainerID] != "" || result.ServiceIDs[service.Service] != "" {
			return empty, task.ErrFollowupScope
		}
		byID[service.ContainerID] = service.Service
		result.ServiceIDs[service.Service] = service.ContainerID
		result.ServiceImages[service.Service] = service.ImageID
		if !service.ValidRepositoryDigest() {
			return empty, task.ErrFollowupScope
		}
		if service.RepositoryDigest != "" {
			if result.ServiceRepositoryDigests == nil {
				result.ServiceRepositoryDigests = map[string]string{}
			}
			result.ServiceRepositoryDigests[service.Service] = service.RepositoryDigest
		}
	}
	for _, svc := range delivery.Services {
		if byID[svc.ContainerID] != svc.Name {
			return empty, task.ErrFollowupScope
		}
	}
	if pg == nil {
		if delivery.DatabaseStatus != "not_requested" {
			return empty, task.ErrFollowupScope
		}
		return result, nil
	}
	if delivery.DatabaseStatus != "imported" || len(pg.PGImported) == 0 || len(pg.PGContainers) != len(pg.PGImported) {
		return empty, task.ErrFollowupScope
	}
	for i, digest := range pg.PGImported {
		name := byID[pg.PGContainers[i]]
		if name == "" || !validRecoveryDowngradeDigest(digest) {
			return empty, task.ErrFollowupScope
		}
		result.PGDigests[name] = append(result.PGDigests[name], digest)
	}
	return result, nil
}
