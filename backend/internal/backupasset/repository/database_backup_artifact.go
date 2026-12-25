package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
)

const protectedDatabaseName = "database-backup.sql"
const protectedRedisDatabaseName = "database-backup.rdb"
const protectedDatabaseLocator = "database-backup-v1"

// RegisterDatabaseBackupArtifact makes a private Catalog source for the
// original verified run. It never connects a Task or accepts a path.
func (service *Service) RegisterDatabaseBackupArtifact(ctx context.Context, taskID uint) (model.DatabaseBackupArtifact, error) {
	var artifact model.DatabaseBackupArtifact
	if err := service.ensureEnabled(""); err != nil {
		return artifact, err
	}
	if err := service.requireRuntime(); err != nil {
		return artifact, err
	}
	if taskID == 0 {
		return artifact, fmt.Errorf("%w: database backup task", backupasset.ErrInvalidState)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Do not hold the target ownership lock while hashing a potentially large
	// dump. Re-read its generation under lock, and pin bytes again on delivery.
	file, run, entry, err := policy.OpenVerifiedDatabaseCopy(ctx, service.db, taskID)
	if err != nil {
		return artifact, err
	}
	if err := file.Close(); err != nil {
		return artifact, err
	}
	err = service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := policy.LockTargetOwnershipSpace(tx); err != nil {
			return err
		}
		var task model.Task
		if err := tx.Preload("Policy").Preload("Node").Clauses(clause.Locking{Strength: "UPDATE"}).First(&task, taskID).Error; err != nil {
			return err
		}
		name, err := protectedDatabaseFilename(tx, task, run)
		if err != nil {
			return err
		}
		found := tx.Where("run_id = ?", run.ID).Limit(1).Find(&artifact)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected == 1 {
			if artifact.TaskID != taskID || artifact.NodeID != run.NodeIDSnapshot {
				return fmt.Errorf("%w: database artifact identity", backupasset.ErrConflict)
			}
			return nil
		}
		artifact.ID, err = backupasset.NewOpaqueID()
		if err != nil {
			return err
		}
		artifact.RepositoryID, err = backupasset.NewOpaqueID()
		if err != nil {
			return err
		}
		artifact.PointID, err = backupasset.NewOpaqueID()
		if err != nil {
			return err
		}
		artifact.TaskID, artifact.RunID, artifact.NodeID, artifact.CreatedAt = taskID, run.ID, run.NodeIDSnapshot, service.utcNow()
		capabilities, err := json.Marshal(backupasset.CapabilitySet{List: true, OpenSequential: true, OpenRange: true, Download: true})
		if err != nil {
			return err
		}
		now := artifact.CreatedAt
		repository := model.BackupRepository{ID: artifact.RepositoryID, ProviderKind: string(backupasset.ProviderRsync), DisplayName: name, VersionMode: string(backupasset.VersionMutableHead), Status: string(backupasset.RepositoryOnline), CapabilityRevision: 1, CapabilitiesJSON: string(capabilities), ImmutabilityLevel: string(backupasset.ImmutabilityMutable), LastSeenAt: &now, LastReconciledAt: &now, CreatedAt: now, UpdatedAt: now}
		point := model.RecoveryPoint{ID: artifact.PointID, RepositoryID: artifact.RepositoryID, ProducingTaskID: &artifact.TaskID, ProducingTaskNameSnapshot: task.Name, ProducingNodeIDSnapshot: artifact.NodeID, Semantics: string(backupasset.PointMutableHead), State: string(backupasset.RecoveryPointObserved), ObservedAt: &now, SourceFingerprint: entry.SHA256, CapabilityRevision: 1, CapabilitiesJSON: string(capabilities), ImmutabilityLevel: string(backupasset.ImmutabilityMutable), PhysicalAvailability: string(backupasset.PhysicalOnline), HoldState: string(backupasset.HoldNone), CreatedAt: now, UpdatedAt: now}
		if err := tx.Create(&repository).Error; err != nil {
			return err
		}
		if err := tx.Create(&point).Error; err != nil {
			return err
		}
		return tx.Create(&artifact).Error
	})
	if err != nil {
		return model.DatabaseBackupArtifact{}, err
	}
	service.requestCatalogWake()
	return artifact, nil
}

func protectedDatabaseFilename(tx *gorm.DB, task model.Task, run model.TaskRun) (string, error) {
	var repair model.DatabaseBackupRepair
	result := tx.Where("task_id = ?", task.ID).Limit(1).Find(&repair)
	if result.Error != nil {
		return "", result.Error
	}
	bound, _, err := policy.DatabaseCopyEvidence(tx, task, repair)
	if err != nil || bound.ID != run.ID || bound.BackupCaptureManifest != run.BackupCaptureManifest || bound.BackupConfigFingerprint != run.BackupConfigFingerprint {
		return "", backupasset.ErrConflict
	}
	profile := repair.OriginalProfile
	if result.RowsAffected == 0 && task.Policy != nil {
		profile = task.Policy.AppProfile
	}
	if profile == "" {
		if diagnostic := model.DecodeTaskRunDiagnostic(run.DiagnosticJSON); diagnostic != nil {
			profile = diagnostic.AppProfile
		}
	}
	switch profile {
	case "redis", "docker-redis":
		return protectedRedisDatabaseName, nil
	case "mysql", "docker-mysql", "postgres", "docker-postgres":
		return protectedDatabaseName, nil
	default:
		return "", fmt.Errorf("%w: historical database profile unavailable", backupasset.ErrCapabilityUnavailable)
	}
}

func validProtectedDatabaseFilename(name string) bool {
	return name == protectedDatabaseName || name == protectedRedisDatabaseName
}

func (service *Service) protectedDatabaseBinding(ctx context.Context, repositoryID, pointID string) (model.DatabaseBackupArtifact, bool, error) {
	var artifact model.DatabaseBackupArtifact
	result := service.db.WithContext(ctx).Where("repository_id = ?", repositoryID).Limit(1).Find(&artifact)
	if result.Error != nil {
		return artifact, false, result.Error
	}
	if result.RowsAffected == 0 {
		return artifact, false, nil
	}
	if artifact.PointID != pointID {
		return artifact, true, fmt.Errorf("%w: protected point mismatch", backupasset.ErrConflict)
	}
	return artifact, true, nil
}

func (service *Service) openProtectedDatabase(ctx context.Context, artifact model.DatabaseBackupArtifact, source string) (*os.File, model.RsyncCaptureManifestEntry, error) {
	f, run, entry, err := policy.OpenVerifiedDatabaseCopy(ctx, service.db, artifact.TaskID)
	if err != nil {
		return nil, entry, err
	}
	if run.ID != artifact.RunID || run.TaskID != artifact.TaskID || run.NodeIDSnapshot != artifact.NodeID || entry.SHA256 != source {
		_ = f.Close()
		return nil, entry, fmt.Errorf("%w: protected database evidence changed", backupasset.ErrConflict)
	}
	return f, entry, nil
}

func (service *Service) refreshProtectedDatabase(ctx context.Context, artifact model.DatabaseBackupArtifact) error {
	var point model.RecoveryPoint
	if err := service.db.WithContext(ctx).Where("id = ? AND repository_id = ? AND state = ? AND semantics = ?", artifact.PointID, artifact.RepositoryID, backupasset.RecoveryPointObserved, backupasset.PointMutableHead).First(&point).Error; err != nil {
		return err
	}
	file, _, err := service.openProtectedDatabase(ctx, artifact, point.SourceFingerprint)
	if err != nil {
		return err
	}
	return file.Close()
}

type protectedCatalogSession struct {
	service        *Service
	artifact       model.DatabaseBackupArtifact
	source         string
	entry          model.RsyncCaptureManifestEntry
	name           string
	projection     *provider.CatalogProjectionAccumulator
	listed, closed bool
}

func (s *protectedCatalogSession) SourceRevision() string { return s.source }
func (s *protectedCatalogSession) ListCanonical(ctx context.Context, req provider.PageRequest) (provider.CatalogRecordPage, error) {
	if s.closed {
		return provider.CatalogRecordPage{}, provider.ErrCatalogSessionClosed
	}
	if err := ctx.Err(); err != nil {
		return provider.CatalogRecordPage{}, err
	}
	if req.Cursor != "" || req.Limit < 0 || s.listed {
		return provider.CatalogRecordPage{}, provider.ErrCatalogProtocol
	}
	if !validProtectedDatabaseFilename(s.name) {
		return provider.CatalogRecordPage{}, backupasset.ErrConflict
	}
	record := provider.CatalogRecord{NormalizedPath: s.name, Name: s.name, Type: backupasset.CatalogEntryFile, Size: s.entry.Size, Fingerprint: s.entry.SHA256, FingerprintStrength: "strong", ProviderLocator: provider.EntryLocator{Native: protectedDatabaseLocator}}
	if err := s.projection.Write(record); err != nil {
		return provider.CatalogRecordPage{}, err
	}
	s.listed = true
	return provider.CatalogRecordPage{Items: []provider.CatalogRecord{record}}, nil
}
func (s *protectedCatalogSession) Finalize(ctx context.Context) (provider.CatalogReadProof, error) {
	if s.closed {
		return provider.CatalogReadProof{}, provider.ErrCatalogSessionClosed
	}
	if !s.listed {
		return provider.CatalogReadProof{}, provider.ErrCatalogSessionIncomplete
	}
	if err := s.service.refreshProtectedDatabase(ctx, s.artifact); err != nil {
		return provider.CatalogReadProof{}, err
	}
	digest, count, err := s.projection.Finalize()
	if err != nil {
		return provider.CatalogReadProof{}, err
	}
	return provider.CatalogReadProof{Provider: backupasset.ProviderRsync, Mode: provider.CatalogProofMutableObservation, SourceRevision: s.source, Catalog: provider.CatalogProjectionProof{DigestAlgorithm: "sha256", Digest: digest, EntryCount: count, Complete: true}}, nil
}
func (s *protectedCatalogSession) Close() error { s.closed = true; return nil }

func (service *Service) openProtectedCatalog(ctx context.Context, artifact model.DatabaseBackupArtifact, point model.RecoveryPoint) (provider.CatalogReadSession, error) {
	file, entry, err := service.openProtectedDatabase(ctx, artifact, point.SourceFingerprint)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	acc, err := provider.NewCatalogProjectionAccumulator(backupasset.ProviderRsync, artifact.RepositoryID, artifact.PointID, point.SourceFingerprint)
	if err != nil {
		return nil, err
	}
	var repository model.BackupRepository
	if err := service.db.WithContext(ctx).Select("id", "display_name").Where("id = ?", artifact.RepositoryID).Take(&repository).Error; err != nil {
		return nil, err
	}
	if !validProtectedDatabaseFilename(repository.DisplayName) {
		return nil, backupasset.ErrConflict
	}
	return &sealedCatalogReadSession{inner: &protectedCatalogSession{service: service, artifact: artifact, source: point.SourceFingerprint, entry: entry, name: repository.DisplayName, projection: acc}}, nil
}

// Snapshot into an unlinked private file and hash the copy itself. An open
// descriptor alone does not prevent a writer from changing its inode.
func snapshotProtectedDatabase(ctx context.Context, source *os.File, entry model.RsyncCaptureManifestEntry) (*os.File, error) {
	f, err := os.CreateTemp("", "xirang-database-copy-*")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
		}
	}()
	hash := sha256.New()
	for remaining := entry.Size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := io.CopyN(io.MultiWriter(f, hash), source, min(remaining, 1<<20))
		if err != nil {
			return nil, err
		}
		remaining -= n
	}
	if hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
		return nil, fmt.Errorf("%w: protected database changed", backupasset.ErrConflict)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	ok = true
	return f, nil
}

func (service *Service) openProtectedContent(ctx context.Context, request content.SourceRequest, record exactContentRecord, artifact model.DatabaseBackupArtifact, token publication.AdmissionToken) (content.SourceSession, error) {
	if record.locator.Native != protectedDatabaseLocator || !validProtectedDatabaseFilename(record.repository.DisplayName) || record.entry.NormalizedPath != record.repository.DisplayName || record.entry.Name != record.repository.DisplayName || record.entry.FingerprintStrength != "strong" || record.entry.Fingerprint != record.point.SourceFingerprint {
		return nil, fmt.Errorf("%w: protected database entry", backupasset.ErrConflict)
	}
	file, entry, err := service.openProtectedDatabase(ctx, artifact, request.ExpectedSource)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	if entry.Size != record.entry.Size || entry.SHA256 != request.ExpectedEntry {
		return nil, fmt.Errorf("%w: protected database entry changed", backupasset.ErrConflict)
	}
	var snapshot *os.File
	var reader *onceReadCloser
	if request.Mode != content.SourceModeStat {
		snapshot, err = snapshotProtectedDatabase(ctx, file, entry)
		if err != nil {
			return nil, err
		}
		offset, length := int64(0), min(entry.Size, request.MaxBytes)
		if request.Mode == content.SourceModeRange {
			offset, length = request.Range.Offset, request.Range.Length
			if offset > entry.Size || length > entry.Size-offset {
				_ = snapshot.Close()
				return nil, fmt.Errorf("%w: protected range", backupasset.ErrInvalidState)
			}
		}
		reader = newOnceReadCloser(io.NopCloser(io.NewSectionReader(snapshot, offset, length)), false)
	}
	revalidate := func(c context.Context) error {
		current, err := service.loadExactContentRecord(c, request)
		if err != nil {
			return err
		}
		if current.repository.ID != artifact.RepositoryID || current.repository.DisplayName != record.repository.DisplayName || current.point.ID != artifact.PointID || current.point.State != string(backupasset.RecoveryPointObserved) || current.point.Semantics != string(backupasset.PointMutableHead) || current.point.PhysicalAvailability != string(backupasset.PhysicalOnline) || current.locator.Native != protectedDatabaseLocator || current.entry.Size != entry.Size || current.entry.Name != record.repository.DisplayName || current.entry.NormalizedPath != record.repository.DisplayName || current.entry.FingerprintStrength != "strong" {
			return fmt.Errorf("%w: protected binding changed", backupasset.ErrConflict)
		}
		return service.refreshProtectedDatabase(c, artifact)
	}
	var release func() error
	if snapshot != nil {
		release = snapshot.Close
	}
	return &sealedContentSourceSession{stat: content.SourceStat{Size: entry.Size, SourceFingerprint: request.ExpectedSource, EntryFingerprint: request.ExpectedEntry, FingerprintStrong: true}, capabilities: content.SourceCapabilities{Provider: backupasset.ProviderRsync, Sequential: true, Range: true}, reader: reader, token: token, revalidate: revalidate, release: release, cleanupParent: ctx}, nil
}
