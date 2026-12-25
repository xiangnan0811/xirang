package runtime

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	"xirang/backend/internal/model"
)

type historicalIssueContextKey struct{}

func historicalIssueAllowed(ctx context.Context, pointID string) bool {
	return ctx != nil && ctx.Value(historicalIssueContextKey{}) == pointID
}

func historicalProtectedPoint(ctx context.Context, db *gorm.DB, pointID string) (bool, error) {
	if db == nil {
		return false, backupasset.ErrInvalidState
	}
	return model.IsProtectedDatabasePoint(db.WithContext(nonNilRuntimeContext(ctx)), pointID), nil
}

func (runtime *managedProcessingRuntime) requireHistoricalCleanScan(ctx context.Context, asset content.AuthorizedAsset) error {
	if (asset.Name != "database-backup.sql" && asset.Name != "database-backup.rdb") || asset.Path != asset.Name || asset.FingerprintStrength != string(catalog.FingerprintStrong) || asset.EntryFingerprint == "" {
		return backupasset.ErrConflict
	}
	observation, err := runtime.recoverySecurityObservation(ctx, asset)
	if err != nil {
		return err
	}
	if !observation.Complete || observation.ScanState != capabilityspec.ScanNoFinding {
		return backupasset.ErrForbidden
	}
	return nil
}

// IssueHistoricalDatabaseTicket admits only the protected single-file asset and
// returns pending while its catalog or the exact malware scan is in progress.
func (runtime *Runtime) IssueHistoricalDatabaseTicket(ctx context.Context, artifactID string, request content.IssueRequest) (content.IssuedTicket, bool, error) {
	if runtime == nil || runtime.contentAuthorizer == nil || runtime.contentSession == nil || runtime.processingManager == nil || runtime.contentService == nil ||
		backupasset.ValidateOpaqueID(artifactID) != nil || request.Actor.Role != "admin" || request.Actor.UserID == 0 ||
		request.Session.UserID != request.Actor.UserID || request.Session.Role != request.Actor.Role ||
		request.Action != content.DeliveryDownload || request.Renderer != content.RendererAttachment || request.Profile != content.ProfileOriginalV1 ||
		request.Proof == nil || request.Proof.Action != auth.StepUpActionAssetDownload || backupasset.ValidateOpaqueID(request.Proof.ID) != nil || !request.Proof.ExpiresAt.After(time.Now()) {
		return content.IssuedTicket{}, false, backupasset.ErrForbidden
	}
	ctx = nonNilRuntimeContext(ctx)
	live, err := runtime.FeatureLive()
	if err != nil || !live || runtime.contentReady == nil || !runtime.contentReady.Load() {
		return content.IssuedTicket{}, false, content.ErrContentFeatureDisabled
	}
	if err := runtime.contentSession.Validate(ctx, request.Session); err != nil {
		return content.IssuedTicket{}, false, err
	}
	db := runtime.contentAuthorizer.db.WithContext(ctx)
	var artifact model.DatabaseBackupArtifact
	if err := db.Where("id = ?", artifactID).Take(&artifact).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return content.IssuedTicket{}, false, backupasset.ErrNotFound
		}
		return content.IssuedTicket{}, false, err
	}
	var generation model.CatalogGeneration
	result := db.Where("recovery_point_id = ?", artifact.PointID).Order("generation DESC").Limit(1).Find(&generation)
	if result.Error != nil {
		return content.IssuedTicket{}, false, result.Error
	}
	if result.RowsAffected == 0 || generation.State == string(catalog.GenerationBuilding) {
		if runtime.catalogWorker == nil {
			return content.IssuedTicket{}, false, backupasset.ErrCapabilityUnavailable
		}
		runtime.catalogWorker.TryWake()
		return content.IssuedTicket{}, true, nil
	}
	if generation.State != string(catalog.GenerationComplete) || !generation.IsActive || generation.FinishedAt == nil {
		return content.IssuedTicket{}, false, backupasset.ErrCapabilityUnavailable
	}
	var entries []model.CatalogEntry
	if err := db.Where("recovery_point_id = ? AND generation_id = ?", artifact.PointID, generation.ID).Limit(2).Find(&entries).Error; err != nil {
		return content.IssuedTicket{}, false, err
	}
	if len(entries) != 1 || (entries[0].Name != "database-backup.sql" && entries[0].Name != "database-backup.rdb") || entries[0].NormalizedPath != entries[0].Name || entries[0].EntryType != string(backupasset.CatalogEntryFile) || entries[0].FingerprintStrength != string(catalog.FingerprintStrong) || entries[0].Fingerprint == "" || entries[0].Fingerprint != generation.SourceFingerprint {
		return content.IssuedTicket{}, false, backupasset.ErrConflict
	}
	ref := backupasset.AssetRef{RecoveryPointID: artifact.PointID, EntryID: entries[0].EntryID}
	asset, err := runtime.contentAuthorizer.load(ctx, request.Actor, ref, generation.ID)
	if err != nil {
		return content.IssuedTicket{}, false, err
	}
	if asset.RepositoryID != artifact.RepositoryID {
		return content.IssuedTicket{}, false, backupasset.ErrConflict
	}
	if !runtime.processingManager.bundledScannerAvailable() {
		return content.IssuedTicket{}, false, backupasset.ErrCapabilityUnavailable
	}
	pending, err := runtime.processingManager.guidedMalwareAdmission(ctx, asset, "database-backup:"+artifact.ID)
	if err != nil || pending {
		return content.IssuedTicket{}, pending, err
	}
	if err := runtime.processingManager.requireHistoricalCleanScan(ctx, asset); err != nil {
		return content.IssuedTicket{}, false, err
	}
	request.Ref = ref
	request.Resource = content.DeliveryResource{}
	request.PreviewIntent = ""
	ctx = context.WithValue(ctx, historicalIssueContextKey{}, artifact.PointID)
	ticket, err := runtime.contentService.Issue(ctx, request)
	if err != nil {
		return content.IssuedTicket{}, false, fmt.Errorf("issue protected database backup ticket: %w", err)
	}
	return ticket, false, nil
}
