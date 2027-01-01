package repository

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

// ComposedSourceView contains only authenticated capture facts and Catalog references.
type ComposedSourceView struct {
	ID         string                       `json:"id"`
	Kind       string                       `json:"kind"`
	Output     string                       `json:"output"`
	StartedAt  *time.Time                   `json:"started_at,omitempty"`
	CapturedAt time.Time                    `json:"captured_at"`
	Verified   bool                         `json:"verified"`
	OutputRef  backupasset.AssetRef         `json:"output_ref"`
	OutputType backupasset.CatalogEntryType `json:"output_type"`
	ParentRef  *backupasset.AssetRef        `json:"parent_ref"`
}

type ComposedSourcesResponse struct {
	SchemaVersion       int                  `json:"schema_version"`
	RecoveryPointID     string               `json:"recovery_point_id"`
	CatalogGenerationID string               `json:"catalog_generation_id"`
	Sources             []ComposedSourceView `json:"sources"`
}

type composedBrowseSnapshot struct {
	point      model.RecoveryPoint
	generation model.CatalogGeneration
	manifest   model.RecoveryPointManifest
	runtime    managedRsyncPublicationRuntime
	request    provider.RsyncCommittedPointReadRequest
}

func (service *Service) ReadComposedSources(ctx context.Context, pointID, generationID string, revalidate func(context.Context) error) ([]ComposedSourceView, error) {
	if service == nil || service.db == nil || service.admission == nil || service.keyring == nil || revalidate == nil || backupasset.ValidateOpaqueID(pointID) != nil || backupasset.ValidateOpaqueID(generationID) != nil {
		return nil, fmt.Errorf("%w: composed source request", backupasset.ErrInvalidState)
	}
	load := func(tx *gorm.DB, mode repositorySourceReadMode) (composedBrowseSnapshot, error) {
		var value composedBrowseSnapshot
		r := mode.query(ctx, tx).Where("id = ?", pointID).Limit(1).Find(&value.point)
		if r.Error != nil {
			return value, r.Error
		}
		if r.RowsAffected != 1 || !value.point.ComposedSource {
			return value, fmt.Errorf("%w: composed point", backupasset.ErrNotFound)
		}
		var err error
		value.runtime, err = loadManagedRsyncPointRuntimeForSource(ctx, tx, value.point, mode)
		if err != nil {
			return value, err
		}
		if value.runtime.repository.Status != string(backupasset.RepositoryOnline) || value.point.PhysicalAvailability != string(backupasset.PhysicalOnline) {
			return value, fmt.Errorf("%w: source unavailable", backupasset.ErrCapabilityUnavailable)
		}
		value.request, _, err = service.managedRsyncCommittedPointReadRequest(ctx, tx, value.runtime, value.point)
		if err != nil {
			return value, err
		}
		r = mode.query(ctx, tx).Where("recovery_point_id = ? AND state = ? AND is_active = ?", pointID, catalog.GenerationComplete, true).Limit(1).Find(&value.generation)
		if r.Error != nil {
			return value, r.Error
		}
		if r.RowsAffected != 1 || value.generation.ID != generationID {
			return value, fmt.Errorf("%w: Catalog generation changed", catalog.ErrCatalogSourceChanged)
		}
		g := value.generation
		if g.SourceFingerprint != value.point.SourceFingerprint || g.ManifestID == nil || g.ExpectedDigest != value.point.ManifestDigest || !isLowerHex64(g.WrittenDigest) || g.ExpectedEntryCount != value.point.EntryCount || g.WrittenEntryCount != value.point.EntryCount {
			return value, invalidRsyncRestoreSourceRef()
		}
		r = mode.query(ctx, tx).Where("id = ? AND recovery_point_id = ? AND is_active = ?", *g.ManifestID, pointID, true).Limit(1).Find(&value.manifest)
		if r.Error != nil {
			return value, r.Error
		}
		m := value.manifest
		if r.RowsAffected != 1 || m.Revision <= 0 || m.DigestAlgorithm != "sha256" || m.Digest != value.point.ManifestDigest || m.Completeness != string(backupasset.ManifestComplete) || m.EntryCount != value.point.EntryCount || m.LogicalBytes != value.point.LogicalBytes {
			return value, invalidRsyncRestoreSourceRef()
		}
		return value, nil
	}
	read := func() (composedBrowseSnapshot, error) {
		var snap composedBrowseSnapshot
		err := service.withRepositorySourceSnapshot(ctx, func(tx *gorm.DB, mode repositorySourceReadMode) error {
			var err error
			snap, err = load(tx, mode)
			return err
		})
		return snap, err
	}
	original, err := read()
	if err != nil {
		return nil, err
	}
	token, err := service.admission.Acquire(ctx, publication.OperationManagedRsyncPointRead)
	if err != nil {
		return nil, err
	}
	defer func() { _ = token.Close() }()
	if token.Mode() != publication.AdmissionManaged && token.Mode() != publication.AdmissionRollbackSafe {
		return nil, fmt.Errorf("%w: managed read", backupasset.ErrForbidden)
	}
	admitted, err := read()
	if err != nil {
		return nil, err
	}
	if err := revalidate(ctx); err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(original, admitted) {
		return nil, fmt.Errorf("%w: source changed", backupasset.ErrConflict)
	}
	manifest, inventory, err := provider.AuthenticatedComposedManifestMetadata(ctx, original.request)
	if err != nil {
		return nil, err
	}
	proof, err := validateComposedSourceProof(manifest, inventory)
	if err != nil {
		return nil, err
	}
	var result []ComposedSourceView
	err = service.withRepositorySourceSnapshot(ctx, func(tx *gorm.DB, mode repositorySourceReadMode) error {
		current, err := load(tx, mode)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(original, current) {
			return fmt.Errorf("%w: source changed", backupasset.ErrConflict)
		}
		material, err := service.keyring.ReadActiveTx(ctx, tx, backupasset.KeyDomainEntryIdentity)
		if err != nil {
			return err
		}
		defer clear(material.Key)
		identities := make([]catalog.EntryIdentity, 0, len(proof.inventory.Sources))
		ids := make([]string, 0, len(proof.inventory.Sources)*2)
		seen := make(map[string]bool)
		for _, source := range proof.inventory.Sources {
			identity, err := catalog.DeriveEntryIdentity(material.Key, pointID, source.Output)
			if err != nil {
				return invalidRsyncRestoreSourceRef()
			}
			identities = append(identities, identity)
			if !seen[identity.EntryID] {
				ids = append(ids, identity.EntryID)
				seen[identity.EntryID] = true
			}
			if identity.ParentEntryID != nil && !seen[*identity.ParentEntryID] {
				ids = append(ids, *identity.ParentEntryID)
				seen[*identity.ParentEntryID] = true
			}
		}
		rows, err := loadComposedSourceCatalogEntries(ctx, tx, mode, generationID, pointID, ids)
		if err != nil {
			return err
		}
		if len(rows) != len(ids) {
			return invalidRsyncRestoreSourceRef()
		}
		byID := make(map[string]model.CatalogEntry, len(rows))
		for _, row := range rows {
			byID[row.EntryID] = row
		}
		result = make([]ComposedSourceView, 0, len(identities))
		for i, identity := range identities {
			item := proof.inventory.Sources[i]
			entry, ok := byID[identity.EntryID]
			locator, locatorErr := decodeContentEntryLocator(entry.EncryptedProviderLocator)
			if !ok || locatorErr != nil || locator.Native != identity.NormalizedPath || entry.NormalizedPath != identity.NormalizedPath || entry.Name != identity.Name || !reflect.DeepEqual(entry.ParentEntryID, identity.ParentEntryID) || entry.SecurityState != "sealed" || entry.Size < 0 {
				return invalidRsyncRestoreSourceRef()
			}
			if entry.FingerprintStrength != string(catalog.FingerprintNone) && entry.FingerprintStrength != string(catalog.FingerprintStrong) || entry.FingerprintStrength == string(catalog.FingerprintNone) && entry.Fingerprint != "" || entry.FingerprintStrength == string(catalog.FingerprintStrong) && !isLowerHex64(entry.Fingerprint) {
				return invalidRsyncRestoreSourceRef()
			}
			ref := backupasset.AssetRef{RecoveryPointID: pointID, EntryID: identity.EntryID}
			declared := []rsyncRestoreDeclaredEntry{{restore: provider.RestoreEntry{AssetRef: ref, Type: backupasset.CatalogEntryType(entry.EntryType), ExpectedSize: entry.Size, ExpectedDigest: entry.Fingerprint}, path: entry.NormalizedPath, name: entry.Name, physicalSize: entry.Size}}
			if _, err := composedEntriesFromProof(proof, declared); err != nil {
				return err
			}
			var parent *backupasset.AssetRef
			if identity.ParentEntryID != nil {
				row, exists := byID[*identity.ParentEntryID]
				parentPath := identity.NormalizedPath[:len(identity.NormalizedPath)-len(identity.Name)-1]
				parentIdentity, identityErr := catalog.DeriveEntryIdentity(material.Key, pointID, parentPath)
				parentLocator, locatorErr := decodeContentEntryLocator(row.EncryptedProviderLocator)
				manifestParent, manifestOK := proof.byPath[parentPath]
				if !exists || identityErr != nil || parentIdentity.EntryID != *identity.ParentEntryID || locatorErr != nil || parentLocator.Native != parentPath || row.NormalizedPath != parentPath || row.Name != parentIdentity.Name || !reflect.DeepEqual(row.ParentEntryID, parentIdentity.ParentEntryID) || row.SecurityState != "sealed" || row.EntryType != string(backupasset.CatalogEntryDirectory) || !manifestOK || manifestParent.Type != backupasset.CatalogEntryDirectory || manifestParent.Size != row.Size {
					return invalidRsyncRestoreSourceRef()
				}
				parent = &backupasset.AssetRef{RecoveryPointID: pointID, EntryID: *identity.ParentEntryID}
			}
			result = append(result, ComposedSourceView{ID: item.ID, Kind: item.Kind, Output: item.Output, StartedAt: item.StartedAt, CapturedAt: item.CapturedAt.UTC(), Verified: true, OutputRef: ref, OutputType: backupasset.CatalogEntryType(entry.EntryType), ParentRef: parent})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func loadComposedSourceCatalogEntries(ctx context.Context, tx *gorm.DB, mode repositorySourceReadMode, generationID, pointID string, ids []string) ([]model.CatalogEntry, error) {
	var rows []model.CatalogEntry
	err := mode.query(ctx, tx).Where("generation_id = ? AND recovery_point_id = ? AND entry_id IN ?", generationID, pointID, ids).Find(&rows).Error
	return rows, err
}
