package processing

import (
	"gorm.io/gorm"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/model"
)

// Protected points expose their bytes only to the exact scan admitted by the
// historical download flow. This check runs before a worker receives input.
func authorizeProtectedDatabaseInput(tx *gorm.DB, descriptor WorkDescriptorV1, jobID string) error {
	if !model.IsProtectedDatabasePoint(tx, descriptor.Source.RecoveryPointID) {
		return nil
	}
	profile, ok := capabilityspec.Lookup(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1, false)
	if !ok || descriptor.Capability != profile.Capability || descriptor.CapabilitySchema != profile.CapabilitySchema || descriptor.OutputProfile != profile.OutputProfile || ValidateProductionWorkDescriptorV1(descriptor, false) != nil {
		return ErrGrantDenied
	}
	var artifact model.DatabaseBackupArtifact
	if result := tx.Where("point_id = ?", descriptor.Source.RecoveryPointID).Limit(1).Find(&artifact); result.Error != nil || result.RowsAffected != 1 {
		return ErrGrantDenied
	}
	var count int64
	if err := tx.Model(&model.BackupAssetProcessingInterest{}).
		Where("job_id = ? AND owner_kind = ? AND owner_key = ? AND active = ?", jobID, InterestSystem, "database-backup:"+artifact.ID, true).
		Count(&count).Error; err != nil || count != 1 {
		return ErrGrantDenied
	}
	return nil
}
