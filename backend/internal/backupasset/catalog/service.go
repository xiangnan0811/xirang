package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

const (
	defaultCatalogPageLimit = 100
	maxCatalogPageLimit     = 200
	maxBreadcrumbDepth      = 256
)

type ServiceDependencies struct {
	DB                       *gorm.DB
	Ownership                *Ownership
	Cursor                   *CursorCodec
	IdentityKeys             IdentityKeySource
	Now                      func() time.Time
	ReconcileInterval        time.Duration
	FeatureEnabled           func() (bool, error)
	ComparisonFeatureEnabled func(context.Context) (bool, error)
	RecoveryConfig           func() (backupasset.RecoveryConfig, error)
}

type Service struct {
	db                       *gorm.DB
	ownership                *Ownership
	cursor                   *CursorCodec
	identityKeys             IdentityKeySource
	now                      func() time.Time
	featureEnabled           func() (bool, error)
	comparisonFeatureEnabled func(context.Context) (bool, error)
	recoveryConfig           func() (backupasset.RecoveryConfig, error)
}

type RecoveryPointListRequest struct {
	Limit  int
	Cursor string
	Sort   RecoveryPointSort
}

type RecoveryPointPage struct {
	Items      []RecoveryPointView `json:"items"`
	NextCursor string              `json:"next_cursor,omitempty"`
}

type RecoveryPointView struct {
	backupasset.RecoveryPointDTO
	ProducingTaskName string    `json:"producing_task_name"`
	ProducingNodeID   uint      `json:"producing_node_id"`
	ProducingNodeName string    `json:"producing_node_name"`
	Catalog           StatusDTO `json:"catalog"`
	ComposedSource    bool      `json:"composed_source,omitempty"`
	SourceProofStored bool      `json:"source_proof_stored"`
	RecoveryMaxItems  int       `json:"recovery_max_items,omitempty"`
	RecoveryMaxBytes  int64     `json:"recovery_max_bytes,omitempty"`
	RecoveryEnabled   *bool     `json:"recovery_enabled,omitempty"`
}

type RepositorySummaryDTO struct {
	RecoveryPointCount   int64                  `json:"recovery_point_count"`
	CompleteCatalogCount int64                  `json:"complete_catalog_count"`
	Coverage             CoverageStatus         `json:"coverage"`
	ContentAvailability  ContentAvailabilityDTO `json:"content_availability"`
	Permissions          PermissionsDTO         `json:"permissions"`
}

type EntryListRequest struct {
	ParentEntryID       string
	CatalogGenerationID string
	OnlyEntryID         string
	Limit               int
	Cursor              string
	Sort                EntrySort
}

type EntryPage struct {
	Items      []EntryDTO          `json:"items"`
	NextCursor string              `json:"next_cursor,omitempty"`
	Directory  DirectoryContextDTO `json:"directory" binding:"required"`
}

type recoveryPointSortControl struct {
	ID          string
	CapturedAt  *time.Time
	CommittedAt *time.Time
	CreatedAt   time.Time
}

func NewService(dependencies ServiceDependencies) (*Service, error) {
	if dependencies.IdentityKeys == nil && dependencies.Cursor != nil {
		dependencies.IdentityKeys = dependencies.Cursor.keys
	}
	if dependencies.DB == nil || dependencies.Ownership == nil || dependencies.Cursor == nil ||
		dependencies.IdentityKeys == nil || dependencies.ReconcileInterval <= 0 {
		return nil, fmt.Errorf("%w: invalid Catalog service dependencies", backupasset.ErrInvalidState)
	}
	if dependencies.Now == nil {
		dependencies.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		db: dependencies.DB, ownership: dependencies.Ownership, cursor: dependencies.Cursor, identityKeys: dependencies.IdentityKeys,
		now: dependencies.Now, featureEnabled: dependencies.FeatureEnabled, comparisonFeatureEnabled: dependencies.ComparisonFeatureEnabled,
		recoveryConfig: dependencies.RecoveryConfig,
	}, nil
}

func (service *Service) RepositorySummary(
	ctx context.Context,
	repositoryID string,
	scope AuthorizationScope,
) (RepositorySummaryDTO, error) {
	if err := service.validateRequestScope(repositoryID, scope); err != nil {
		return RepositorySummaryDTO{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var candidateIDs []string
	if err := model.WithoutProtectedDatabasePoints(service.db.WithContext(ctx).Table("recovery_points AS points"), "points.id").Select("points.id").
		Where("points.repository_id = ?", repositoryID).
		Where(`((points.semantics = ? AND points.state = ?) OR
			(points.semantics IN ? AND points.state IN ?))`,
			backupasset.PointMutableHead, backupasset.RecoveryPointObserved,
			[]string{string(backupasset.PointNativeSnapshot), string(backupasset.PointXirangManifest), string(backupasset.PointImportedBaseline)},
			[]string{string(backupasset.RecoveryPointCommitted), string(backupasset.RecoveryPointDegraded)}).
		Order("points.id ASC").Limit(maxOwnershipCandidateIDs + 1).Scan(&candidateIDs).Error; err != nil {
		return RepositorySummaryDTO{}, fmt.Errorf("load repository Catalog summary controls: %w", err)
	}
	if len(candidateIDs) > maxOwnershipCandidateIDs {
		return RepositorySummaryDTO{}, fmt.Errorf("%w: repository Catalog summary", ErrOwnershipProjectionLimit)
	}
	authorizedIDs, err := service.ownership.AuthorizedPointIDs(ctx, scope, candidateIDs)
	if err != nil {
		return RepositorySummaryDTO{}, err
	}
	var repository model.BackupRepository
	if err := service.db.WithContext(ctx).Select("id", "status").Where("id = ?", repositoryID).Take(&repository).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return RepositorySummaryDTO{}, fmt.Errorf("%w: repository", backupasset.ErrNotFound)
	} else if err != nil {
		return RepositorySummaryDTO{}, fmt.Errorf("load repository Catalog summary status: %w", err)
	}
	result := RepositorySummaryDTO{
		RecoveryPointCount: int64(len(authorizedIDs)), Coverage: CoverageUnavailable,
		Permissions: PermissionsDTO{List: true},
	}
	if repository.Status == string(backupasset.RepositoryOnline) {
		result.ContentAvailability.Available = true
	} else {
		code := backupasset.CapabilityProviderUnavailable
		if repository.Status == string(backupasset.RepositoryOffline) {
			code = backupasset.CapabilityRepositoryOffline
		} else if repository.Status == string(backupasset.RepositoryDisconnected) {
			code = backupasset.CapabilityRepositoryDisconnected
		}
		result.ContentAvailability.Reason = &backupasset.CapabilityReason{Code: code}
	}
	for _, pointID := range authorizedIDs {
		point, _, loadErr := service.loadPointAndRepository(ctx, pointID)
		if loadErr != nil {
			return RepositorySummaryDTO{}, loadErr
		}
		status, statusErr := service.projectStatus(ctx, point, repository)
		if statusErr != nil {
			return RepositorySummaryDTO{}, statusErr
		}
		if status.Coverage.Status == CoverageComplete {
			result.CompleteCatalogCount++
		}
	}
	if result.RecoveryPointCount > 0 {
		switch {
		case result.CompleteCatalogCount == result.RecoveryPointCount:
			result.Coverage = CoverageComplete
		case result.CompleteCatalogCount > 0:
			result.Coverage = CoveragePartial
		default:
			result.Coverage = CoverageUnavailable
		}
	}
	return result, nil
}

func (service *Service) ListRecoveryPoints(
	ctx context.Context,
	repositoryID string,
	scope AuthorizationScope,
	request RecoveryPointListRequest,
) (RecoveryPointPage, error) {
	if err := service.validateRequestScope(repositoryID, scope); err != nil {
		return RecoveryPointPage{}, err
	}
	limit, err := normalizeCatalogPageLimit(request.Limit)
	if err != nil {
		return RecoveryPointPage{}, err
	}
	if request.Sort == "" {
		request.Sort = RecoveryPointSortCapturedDesc
	}
	if !validRecoveryPointSort(request.Sort) {
		return RecoveryPointPage{}, fmt.Errorf("%w: recovery point sort", ErrInvalidCatalogContract)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cursorScope := CursorScope{
		Endpoint: CursorEndpointRecoveryPoints, Direction: CursorForward, UserID: scope.UserID, Role: scope.Role,
		Sort: string(request.Sort), RepositoryID: repositoryID,
	}
	var anchor *recoveryPointSortControl
	if strings.TrimSpace(request.Cursor) != "" {
		decoded, decodeErr := service.cursor.Decode(ctx, request.Cursor, cursorScope)
		if decodeErr != nil {
			return RecoveryPointPage{}, decodeErr
		}
		visible, authorizeErr := service.ownership.AuthorizedPointIDs(ctx, scope, []string{decoded.Anchor.RecoveryPointID})
		if authorizeErr != nil {
			return RecoveryPointPage{}, authorizeErr
		}
		if len(visible) != 1 {
			return RecoveryPointPage{}, fmt.Errorf("%w: recovery point cursor anchor", ErrStaleCursor)
		}
		loaded, loadErr := service.loadRecoveryPointSortControl(ctx, repositoryID, visible[0])
		if loadErr != nil {
			return RecoveryPointPage{}, loadErr
		}
		anchor = &loaded
	}

	scanBudget := min(maxOwnershipCandidateIDs, max(200, limit*20))
	visibleIDs := make([]string, 0, limit+1)
	scanned := 0
	hasCandidateMore := true
	for len(visibleIDs) < limit+1 && hasCandidateMore {
		remaining := scanBudget - scanned
		if remaining <= 0 {
			return RecoveryPointPage{}, fmt.Errorf("%w: recovery point scan budget", ErrOwnershipProjectionLimit)
		}
		chunkSize := min(remaining, max(50, limit*2))
		candidates, more, queryErr := service.listRecoveryPointControls(ctx, repositoryID, request.Sort, anchor, chunkSize)
		if queryErr != nil {
			return RecoveryPointPage{}, queryErr
		}
		hasCandidateMore = more
		if len(candidates) == 0 {
			break
		}
		scanned += len(candidates)
		candidateIDs := make([]string, 0, len(candidates))
		for _, candidate := range candidates {
			candidateIDs = append(candidateIDs, candidate.ID)
		}
		authorized, authorizeErr := service.ownership.AuthorizedPointIDs(ctx, scope, candidateIDs)
		if authorizeErr != nil {
			return RecoveryPointPage{}, authorizeErr
		}
		visibleIDs = append(visibleIDs, authorized...)
		last := candidates[len(candidates)-1]
		anchor = &last
		if scanned >= scanBudget && hasCandidateMore && len(visibleIDs) < limit+1 {
			return RecoveryPointPage{}, fmt.Errorf("%w: recovery point scan budget", ErrOwnershipProjectionLimit)
		}
	}
	hasMore := len(visibleIDs) > limit
	if hasMore {
		visibleIDs = visibleIDs[:limit]
	}
	page := RecoveryPointPage{Items: make([]RecoveryPointView, 0, len(visibleIDs))}
	for _, pointID := range visibleIDs {
		view, viewErr := service.loadAuthorizedRecoveryPoint(ctx, pointID)
		if viewErr != nil {
			return RecoveryPointPage{}, viewErr
		}
		page.Items = append(page.Items, view)
	}
	if hasMore && len(visibleIDs) > 0 {
		cursorScope.Anchor.RecoveryPointID = visibleIDs[len(visibleIDs)-1]
		page.NextCursor, err = service.cursor.Encode(ctx, cursorScope)
		if err != nil {
			return RecoveryPointPage{}, err
		}
	}
	return page, nil
}

func (service *Service) GetRecoveryPoint(ctx context.Context, pointID string, scope AuthorizationScope) (RecoveryPointView, error) {
	if err := service.validatePointScope(pointID, scope); err != nil {
		return RecoveryPointView{}, err
	}
	visible, err := service.ownership.AuthorizedPointIDs(ctx, scope, []string{pointID})
	if err != nil {
		return RecoveryPointView{}, err
	}
	if len(visible) != 1 {
		return RecoveryPointView{}, fmt.Errorf("%w: recovery point", backupasset.ErrNotFound)
	}
	point, err := service.loadAuthorizedRecoveryPoint(ctx, pointID)
	if err == nil && service.recoveryConfig != nil && scope.Role == "admin" {
		// A settings outage must not hide browsable files or imply readiness.
		if config, configErr := service.recoveryConfig(); configErr == nil {
			point.RecoveryEnabled = &config.Enabled
			point.RecoveryMaxItems = config.MaxSelectionItems
			point.RecoveryMaxBytes = config.MaxLogicalBytes
		}
	}
	return point, err
}

func (service *Service) GetCatalogStatus(ctx context.Context, pointID string, scope AuthorizationScope) (StatusDTO, error) {
	point, repository, err := service.authorizedPublicPoint(ctx, pointID, scope)
	if err != nil {
		return StatusDTO{}, err
	}
	return service.projectStatus(ctx, point, repository)
}

func (service *Service) ListEntries(
	ctx context.Context,
	pointID string,
	scope AuthorizationScope,
	request EntryListRequest,
) (EntryPage, error) {
	point, repository, generation, err := service.authorizedActivePoint(ctx, pointID, scope)
	if err != nil {
		if request.CatalogGenerationID != "" && errors.Is(err, ErrCatalogUnavailable) {
			return EntryPage{}, fmt.Errorf("%w: Catalog generation changed", ErrCatalogSourceChanged)
		}
		return EntryPage{}, err
	}
	if request.CatalogGenerationID != "" && backupasset.ValidateOpaqueID(request.CatalogGenerationID) != nil ||
		request.OnlyEntryID != "" && (request.CatalogGenerationID == "" || request.Cursor != "" || backupasset.ValidateAssetRef(backupasset.AssetRef{RecoveryPointID: pointID, EntryID: request.OnlyEntryID}) != nil) {
		return EntryPage{}, fmt.Errorf("%w: entry filter", ErrInvalidCatalogContract)
	}
	if request.CatalogGenerationID != "" && request.CatalogGenerationID != generation.ID {
		return EntryPage{}, fmt.Errorf("%w: Catalog generation changed", ErrCatalogSourceChanged)
	}
	limit, err := normalizeCatalogPageLimit(request.Limit)
	if err != nil {
		return EntryPage{}, err
	}
	if request.Sort == "" {
		request.Sort = EntrySortNameAsc
	}
	if !validEntrySort(request.Sort) {
		return EntryPage{}, fmt.Errorf("%w: entry sort", ErrInvalidCatalogContract)
	}
	cursorScope := CursorScope{
		Endpoint: CursorEndpointEntries, Direction: CursorForward, UserID: scope.UserID, Role: scope.Role,
		Sort: string(request.Sort), RepositoryID: repository.ID, RecoveryPointID: point.ID,
		GenerationID: generation.ID, ParentEntryID: request.ParentEntryID,
	}
	var decodedCursor *CursorScope
	if strings.TrimSpace(request.Cursor) != "" {
		decoded, decodeErr := service.cursor.decodeAuthenticated(ctx, request.Cursor)
		if decodeErr != nil {
			return EntryPage{}, decodeErr
		}
		preDirectoryScope := cursorScope
		preDirectoryScope.ProjectionDigest = decoded.ProjectionDigest
		if !cursorClaimsMatch(cursorClaims(decoded), cursorClaims(preDirectoryScope)) {
			return EntryPage{}, fmt.Errorf("%w: entry cursor scope changed", ErrStaleCursor)
		}
		decodedCursor = &decoded
	}
	directory, err := service.loadDirectoryContext(ctx, generation.ID, point.ID, request.ParentEntryID)
	if err != nil {
		if decodedCursor != nil && errors.Is(err, backupasset.ErrNotFound) {
			return EntryPage{}, fmt.Errorf("%w: entry cursor directory changed", ErrStaleCursor)
		}
		return EntryPage{}, err
	}
	if request.ParentEntryID != "" {
		if backupasset.ValidateAssetRef(backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: request.ParentEntryID}) != nil {
			return EntryPage{}, fmt.Errorf("%w: parent entry", backupasset.ErrNotFound)
		}
	}
	directoryDigest, err := catalogDirectoryDigest(directory)
	if err != nil {
		return EntryPage{}, err
	}
	cursorScope.ProjectionDigest = directoryDigest
	var anchor *model.CatalogEntry
	if decodedCursor != nil {
		if !cursorClaimsMatch(cursorClaims(*decodedCursor), cursorClaims(cursorScope)) {
			return EntryPage{}, fmt.Errorf("%w: entry cursor directory changed", ErrStaleCursor)
		}
		loaded, loadErr := service.loadCatalogEntry(ctx, generation.ID, point.ID, decodedCursor.Anchor.EntryID)
		if loadErr != nil || !sameOptionalString(loaded.ParentEntryID, request.ParentEntryID) {
			return EntryPage{}, fmt.Errorf("%w: entry cursor anchor", ErrStaleCursor)
		}
		anchor = &loaded
	}
	query := service.db.WithContext(ctx).Where("generation_id = ? AND recovery_point_id = ?", generation.ID, point.ID)
	if request.ParentEntryID == "" {
		query = query.Where("parent_entry_id IS NULL")
	} else {
		query = query.Where("parent_entry_id = ?", request.ParentEntryID)
	}
	if request.OnlyEntryID != "" {
		query = query.Where("entry_id = ? AND entry_type = ?", request.OnlyEntryID, backupasset.CatalogEntryFile)
	}
	query = service.applyEntrySort(query, request.Sort, anchor)
	var rows []model.CatalogEntry
	if err := query.Limit(limit + 1).Find(&rows).Error; err != nil {
		return EntryPage{}, fmt.Errorf("list Catalog entries: %w", err)
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	page := EntryPage{Items: make([]EntryDTO, 0, len(rows)), Directory: directory}
	for _, row := range rows {
		dto, mapErr := catalogEntryDTO(row, false)
		if mapErr != nil {
			return EntryPage{}, mapErr
		}
		page.Items = append(page.Items, dto)
	}
	if hasMore && len(rows) > 0 {
		cursorScope.Anchor.EntryID = rows[len(rows)-1].EntryID
		page.NextCursor, err = service.cursor.Encode(ctx, cursorScope)
		if err != nil {
			return EntryPage{}, err
		}
	}
	if request.CatalogGenerationID != "" {
		_, _, current, checkErr := service.authorizedActivePoint(ctx, pointID, scope)
		if errors.Is(checkErr, ErrCatalogUnavailable) || checkErr == nil && current.ID != request.CatalogGenerationID {
			return EntryPage{}, fmt.Errorf("%w: Catalog generation changed", ErrCatalogSourceChanged)
		}
		if checkErr != nil {
			return EntryPage{}, checkErr
		}
	}
	if request.OnlyEntryID != "" && len(rows) != 1 {
		return EntryPage{}, fmt.Errorf("%w: Catalog entry", backupasset.ErrNotFound)
	}
	return page, nil
}

func (service *Service) GetEntry(ctx context.Context, pointID, entryID string, scope AuthorizationScope) (EntryDTO, error) {
	if backupasset.ValidateAssetRef(backupasset.AssetRef{RecoveryPointID: pointID, EntryID: entryID}) != nil {
		return EntryDTO{}, fmt.Errorf("%w: Catalog entry", backupasset.ErrNotFound)
	}
	point, _, generation, err := service.authorizedActivePoint(ctx, pointID, scope)
	if err != nil {
		return EntryDTO{}, err
	}
	entry, err := service.loadCatalogEntry(ctx, generation.ID, point.ID, entryID)
	if err != nil {
		return EntryDTO{}, fmt.Errorf("%w: Catalog entry", backupasset.ErrNotFound)
	}
	dto, err := catalogEntryDTO(entry, true)
	if err != nil {
		return EntryDTO{}, err
	}
	breadcrumb, err := service.loadBreadcrumb(ctx, generation.ID, point.ID, entry.ParentEntryID)
	if err != nil {
		return EntryDTO{}, err
	}
	dto.Breadcrumb = breadcrumb
	return dto, nil
}

func (service *Service) ListEntryVersions(ctx context.Context, pointID, entryID string, scope AuthorizationScope) (EntryVersionPage, error) {
	if backupasset.ValidateAssetRef(backupasset.AssetRef{RecoveryPointID: pointID, EntryID: entryID}) != nil {
		return EntryVersionPage{}, fmt.Errorf("%w: Catalog entry", backupasset.ErrNotFound)
	}
	point, _, generation, err := service.authorizedActivePoint(ctx, pointID, scope)
	if err != nil {
		return EntryVersionPage{}, err
	}
	entry, err := service.loadCatalogEntry(ctx, generation.ID, point.ID, entryID)
	if err != nil {
		return EntryVersionPage{}, fmt.Errorf("%w: Catalog entry", backupasset.ErrNotFound)
	}
	query := model.WithoutProtectedDatabasePoints(service.db.WithContext(ctx).
		Table("catalog_entries AS entries"), "points.id").
		Select("entries.recovery_point_id AS recovery_point_id, entries.entry_id AS entry_id, points.captured_at AS captured_at, entries.size AS size, entries.entry_type AS entry_type").
		Joins("JOIN catalog_generations AS gens ON gens.id = entries.generation_id AND gens.is_active = ? AND gens.state = ?", true, GenerationComplete).
		Joins("JOIN recovery_points AS points ON points.id = entries.recovery_point_id").
		Where("entries.normalized_path = ? AND points.repository_id = ?", entry.NormalizedPath, point.RepositoryID)
	if point.ProducingTaskID == nil {
		query = query.Where("points.producing_task_id IS NULL")
	} else {
		query = query.Where("points.producing_task_id = ?", *point.ProducingTaskID)
	}
	query = query.Where(`
		(points.semantics = ? AND points.state = ?) OR
		(points.semantics IN ? AND points.state IN ?)
	`,
		backupasset.PointMutableHead, backupasset.RecoveryPointObserved,
		[]backupasset.PointVersionSemantics{backupasset.PointNativeSnapshot, backupasset.PointXirangManifest, backupasset.PointImportedBaseline},
		[]backupasset.RecoveryPointState{backupasset.RecoveryPointCommitted, backupasset.RecoveryPointDegraded},
	).Order("points.captured_at IS NULL ASC, points.captured_at DESC, points.id DESC, entries.entry_id ASC").
		Limit(maxCatalogPageLimit)
	var rows []EntryVersionDTO
	if err := query.Scan(&rows).Error; err != nil {
		return EntryVersionPage{}, fmt.Errorf("list Catalog entry versions: %w", err)
	}
	pointIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		pointIDs = append(pointIDs, row.RecoveryPointID)
	}
	visible, err := service.ownership.AuthorizedPointIDs(ctx, scope, pointIDs)
	if err != nil {
		return EntryVersionPage{}, err
	}
	allowed := make(map[string]bool, len(visible))
	for _, id := range visible {
		allowed[id] = true
	}
	items := make([]EntryVersionDTO, 0, len(rows))
	for _, row := range rows {
		if !allowed[row.RecoveryPointID] {
			continue
		}
		if err := row.Validate(); err != nil {
			return EntryVersionPage{}, err
		}
		items = append(items, row)
	}
	return EntryVersionPage{Items: items}, nil
}

func (service *Service) authorizedPublicPoint(
	ctx context.Context,
	pointID string,
	scope AuthorizationScope,
) (model.RecoveryPoint, model.BackupRepository, error) {
	if err := service.validatePointScope(pointID, scope); err != nil {
		return model.RecoveryPoint{}, model.BackupRepository{}, err
	}
	if model.IsProtectedDatabasePoint(service.db.WithContext(ctx), pointID) {
		return model.RecoveryPoint{}, model.BackupRepository{}, fmt.Errorf("%w: recovery point", backupasset.ErrNotFound)
	}
	visible, err := service.ownership.AuthorizedPointIDs(ctx, scope, []string{pointID})
	if err != nil {
		return model.RecoveryPoint{}, model.BackupRepository{}, err
	}
	if len(visible) != 1 {
		return model.RecoveryPoint{}, model.BackupRepository{}, fmt.Errorf("%w: recovery point", backupasset.ErrNotFound)
	}
	point, repository, err := service.loadPointAndRepository(ctx, pointID)
	if err != nil {
		return model.RecoveryPoint{}, model.BackupRepository{}, err
	}
	if !publicCatalogPoint(point) {
		return model.RecoveryPoint{}, model.BackupRepository{}, fmt.Errorf("%w: recovery point", backupasset.ErrNotFound)
	}
	return point, repository, nil
}

func (service *Service) authorizedActivePoint(
	ctx context.Context,
	pointID string,
	scope AuthorizationScope,
) (model.RecoveryPoint, model.BackupRepository, model.CatalogGeneration, error) {
	point, repository, err := service.authorizedPublicPoint(ctx, pointID, scope)
	if err != nil {
		return model.RecoveryPoint{}, model.BackupRepository{}, model.CatalogGeneration{}, err
	}
	var generation model.CatalogGeneration
	err = service.db.WithContext(ctx).Where("recovery_point_id = ? AND state = ? AND is_active = ?", point.ID, GenerationComplete, true).
		First(&generation).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.RecoveryPoint{}, model.BackupRepository{}, model.CatalogGeneration{}, fmt.Errorf("%w: active generation", ErrCatalogUnavailable)
	}
	if err != nil {
		return model.RecoveryPoint{}, model.BackupRepository{}, model.CatalogGeneration{}, fmt.Errorf("load active Catalog generation: %w", err)
	}
	return point, repository, generation, nil
}

func (service *Service) loadAuthorizedRecoveryPoint(ctx context.Context, pointID string) (RecoveryPointView, error) {
	if model.IsProtectedDatabasePoint(service.db.WithContext(ctx), pointID) {
		return RecoveryPointView{}, fmt.Errorf("%w: recovery point", backupasset.ErrNotFound)
	}
	point, repository, err := service.loadPointAndRepository(ctx, pointID)
	if err != nil {
		return RecoveryPointView{}, err
	}
	if !publicCatalogPoint(point) {
		return RecoveryPointView{}, fmt.Errorf("%w: recovery point", backupasset.ErrNotFound)
	}
	dto, err := backupasset.ToRecoveryPointDTO(point, backupasset.VersionMode(repository.VersionMode))
	if err != nil {
		return RecoveryPointView{}, fmt.Errorf("project Catalog recovery point: %w", err)
	}
	status, err := service.projectStatus(ctx, point, repository)
	if err != nil {
		return RecoveryPointView{}, err
	}
	dto.Capabilities.Restore = dto.Capabilities.Restore && repository.ProviderKind == string(backupasset.ProviderRsync)
	return RecoveryPointView{
		RecoveryPointDTO: dto, ProducingTaskName: point.ProducingTaskNameSnapshot,
		ProducingNodeID: point.ProducingNodeIDSnapshot, ProducingNodeName: point.ProducingNodeNameSnapshot,
		Catalog: status, ComposedSource: point.ComposedSource,
		// Presence only. Decryption, binding and eligibility remain recovery checks.
		SourceProofStored: (point.ComposedSource && point.EncryptedSourceNamespace != "") ||
			(!point.ComposedSource && point.EncryptedRsyncNamespace != nil && *point.EncryptedRsyncNamespace != ""),
	}, nil
}

func (service *Service) loadPointAndRepository(ctx context.Context, pointID string) (model.RecoveryPoint, model.BackupRepository, error) {
	var point model.RecoveryPoint
	if err := service.db.WithContext(ctx).First(&point, "id = ?", pointID).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return model.RecoveryPoint{}, model.BackupRepository{}, fmt.Errorf("%w: recovery point", backupasset.ErrNotFound)
	} else if err != nil {
		return model.RecoveryPoint{}, model.BackupRepository{}, fmt.Errorf("load Catalog recovery point: %w", err)
	}
	var repository model.BackupRepository
	if err := service.db.WithContext(ctx).First(&repository, "id = ?", point.RepositoryID).Error; err != nil {
		return model.RecoveryPoint{}, model.BackupRepository{}, fmt.Errorf("load Catalog repository: %w", err)
	}
	return point, repository, nil
}

func (service *Service) projectStatus(ctx context.Context, point model.RecoveryPoint, repository model.BackupRepository) (StatusDTO, error) {
	// Read both generations from the same statement snapshot. Activation can
	// otherwise occur between the active and latest reads.
	var rows []model.CatalogGeneration
	if err := service.db.WithContext(ctx).
		Where("recovery_point_id = ? AND (is_active = ? OR id = (SELECT id FROM catalog_generations WHERE recovery_point_id = ? ORDER BY generation DESC, id DESC LIMIT 1))", point.ID, true, point.ID).
		Order("generation DESC, id DESC").Find(&rows).Error; err != nil {
		return StatusDTO{}, fmt.Errorf("load Catalog generations: %w", err)
	}
	var active, latest *model.CatalogGeneration
	if len(rows) > 0 {
		latest = &rows[0]
	}
	for index := range rows {
		if rows[index].IsActive {
			active = &rows[index]
			break
		}
	}
	status := StatusDTO{
		Coverage:            CoverageDTO{Status: CoverageUnavailable},
		Staleness:           StalenessDTO{Status: StalenessUnknown},
		ContentAvailability: contentAvailability(point, repository),
		Permissions:         PermissionsDTO{List: true},
	}
	if active != nil {
		dto, err := generationDTO(*active)
		if err != nil {
			return StatusDTO{}, err
		}
		if dto.State != GenerationComplete {
			return StatusDTO{}, fmt.Errorf("%w: active generation state", ErrUnknownInternalState)
		}
		status.Generation = &dto
		status.Coverage.Status = CoverageComplete
		status.Coverage.IndexedEntries = active.WrittenEntryCount
		status.Coverage.ManifestDigest = active.ExpectedDigest
		status.Coverage.ObservedAt = generationObservedAt(*active)
		if active.ManifestID != nil {
			expected := active.ExpectedEntryCount
			status.Coverage.ExpectedEntries = &expected
		}
		status.Staleness = service.projectStaleness(point, *active)
	}
	if latest != nil && (active == nil || latest.ID != active.ID) {
		dto, err := generationDTO(*latest)
		if err != nil {
			return StatusDTO{}, err
		}
		status.LatestBuild = &dto
		if active == nil {
			status.Coverage.Status = coverageFromGeneration(dto.State)
			status.Coverage.IndexedEntries = latest.WrittenEntryCount
			status.Coverage.ObservedAt = generationObservedAt(*latest)
		}
	}
	if err := status.Validate(); err != nil {
		return StatusDTO{}, err
	}
	return status, nil
}

// projectStaleness reports source drift, not clock age. A mutable head's
// observed_at is rewritten by every refresh and its root fingerprint does not
// move for an in-place child change, so an aged timestamp is never by itself
// evidence that the projection is stale. StalenessStale therefore requires a
// fingerprint mismatch; an unchanged fingerprint stays Fresh so preview and
// Files never rebuild or CAS-invalidate a current generation on a timer.
func (service *Service) projectStaleness(point model.RecoveryPoint, generation model.CatalogGeneration) StalenessDTO {
	if backupasset.PointVersionSemantics(point.Semantics) != backupasset.PointMutableHead {
		return StalenessDTO{Status: StalenessFresh, ObservedAt: utcPointer(point.CommittedAt)}
	}
	if point.ObservedAt == nil || point.ObservedAt.IsZero() {
		return StalenessDTO{Status: StalenessUnknown}
	}
	observed := point.ObservedAt.UTC()
	if generation.SourceFingerprint != point.SourceFingerprint {
		return StalenessDTO{
			Status: StalenessStale, ObservedAt: &observed,
			Reason: &backupasset.CapabilityReason{Code: backupasset.CapabilityMutableSourceChanged},
		}
	}
	return StalenessDTO{Status: StalenessFresh, ObservedAt: &observed}
}

func contentAvailability(point model.RecoveryPoint, repository model.BackupRepository) ContentAvailabilityDTO {
	if backupasset.RepositoryStatus(repository.Status) == backupasset.RepositoryOnline &&
		backupasset.PhysicalAvailability(point.PhysicalAvailability) == backupasset.PhysicalOnline {
		return ContentAvailabilityDTO{Available: true}
	}
	code := backupasset.CapabilityProviderUnavailable
	switch backupasset.RepositoryStatus(repository.Status) {
	case backupasset.RepositoryOffline:
		code = backupasset.CapabilityRepositoryOffline
	case backupasset.RepositoryDisconnected:
		code = backupasset.CapabilityRepositoryDisconnected
	}
	return ContentAvailabilityDTO{Reason: &backupasset.CapabilityReason{Code: code}}
}

func generationDTO(generation model.CatalogGeneration) (GenerationDTO, error) {
	state, err := ParseGenerationState(generation.State)
	if err != nil {
		return GenerationDTO{}, err
	}
	errorCode, err := ParseGenerationErrorCode(generation.ErrorCode)
	if err != nil {
		return GenerationDTO{}, err
	}
	dto := GenerationDTO{
		ID: generation.ID, Sequence: generation.Generation, State: state, StartedAt: generation.StartedAt.UTC(),
		FinishedAt: utcPointer(generation.FinishedAt), ErrorCode: errorCode, CorrelationID: generation.CorrelationID,
	}
	if err := dto.validate(); err != nil {
		return GenerationDTO{}, err
	}
	return dto, nil
}

func coverageFromGeneration(state GenerationState) CoverageStatus {
	switch state {
	case GenerationBuilding, GenerationSuperseded:
		return CoverageBuilding
	case GenerationPartial:
		return CoveragePartial
	case GenerationFailed:
		return CoverageFailed
	default:
		return CoverageUnavailable
	}
}

func generationObservedAt(generation model.CatalogGeneration) time.Time {
	if generation.FinishedAt != nil {
		return generation.FinishedAt.UTC()
	}
	return generation.StartedAt.UTC()
}

func (service *Service) listRecoveryPointControls(
	ctx context.Context,
	repositoryID string,
	sort RecoveryPointSort,
	anchor *recoveryPointSortControl,
	limit int,
) ([]recoveryPointSortControl, bool, error) {
	query := model.WithoutProtectedDatabasePoints(service.db.WithContext(ctx).Table("recovery_points AS points"), "points.id").
		Select("points.id", "points.captured_at", "points.committed_at", "points.created_at").
		Where("points.repository_id = ?", repositoryID).
		Where(`((points.semantics = ? AND points.state = ?) OR
			(points.semantics IN ? AND points.state IN ?))`,
			backupasset.PointMutableHead, backupasset.RecoveryPointObserved,
			[]string{string(backupasset.PointNativeSnapshot), string(backupasset.PointXirangManifest), string(backupasset.PointImportedBaseline)},
			[]string{string(backupasset.RecoveryPointCommitted), string(backupasset.RecoveryPointDegraded)})
	if anchor != nil {
		anchorTime := recoveryPointSortTime(*anchor, sort)
		switch sort {
		case RecoveryPointSortCapturedDesc:
			query = query.Where(`COALESCE(points.captured_at, points.committed_at, points.created_at) < ? OR
				(COALESCE(points.captured_at, points.committed_at, points.created_at) = ? AND points.id < ?)`, anchorTime, anchorTime, anchor.ID)
		case RecoveryPointSortCapturedAsc:
			query = query.Where(`COALESCE(points.captured_at, points.committed_at, points.created_at) > ? OR
				(COALESCE(points.captured_at, points.committed_at, points.created_at) = ? AND points.id > ?)`, anchorTime, anchorTime, anchor.ID)
		case RecoveryPointSortCreatedDesc:
			query = query.Where("points.created_at < ? OR (points.created_at = ? AND points.id < ?)", anchor.CreatedAt, anchor.CreatedAt, anchor.ID)
		}
	}
	switch sort {
	case RecoveryPointSortCapturedDesc:
		query = query.Order("COALESCE(points.captured_at, points.committed_at, points.created_at) DESC, points.id DESC")
	case RecoveryPointSortCapturedAsc:
		query = query.Order("COALESCE(points.captured_at, points.committed_at, points.created_at) ASC, points.id ASC")
	case RecoveryPointSortCreatedDesc:
		query = query.Order("points.created_at DESC, points.id DESC")
	}
	var rows []recoveryPointSortControl
	if err := query.Limit(limit + 1).Scan(&rows).Error; err != nil {
		return nil, false, fmt.Errorf("list Catalog recovery point controls: %w", err)
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	return rows, hasMore, nil
}

func (service *Service) loadRecoveryPointSortControl(ctx context.Context, repositoryID, pointID string) (recoveryPointSortControl, error) {
	if model.IsProtectedDatabasePoint(service.db.WithContext(ctx), pointID) {
		return recoveryPointSortControl{}, fmt.Errorf("%w: recovery point cursor anchor", ErrStaleCursor)
	}
	var control recoveryPointSortControl
	if err := service.db.WithContext(ctx).Table("recovery_points AS points").
		Select("points.id", "points.captured_at", "points.committed_at", "points.created_at").
		Where("points.id = ? AND points.repository_id = ?", pointID, repositoryID).Take(&control).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return recoveryPointSortControl{}, fmt.Errorf("%w: recovery point cursor anchor", ErrStaleCursor)
	} else if err != nil {
		return recoveryPointSortControl{}, fmt.Errorf("load recovery point cursor anchor: %w", err)
	}
	return control, nil
}

func recoveryPointSortTime(control recoveryPointSortControl, sort RecoveryPointSort) time.Time {
	if sort == RecoveryPointSortCreatedDesc {
		return control.CreatedAt.UTC()
	}
	if control.CapturedAt != nil {
		return control.CapturedAt.UTC()
	}
	if control.CommittedAt != nil {
		return control.CommittedAt.UTC()
	}
	return control.CreatedAt.UTC()
}

func (service *Service) applyEntrySort(query *gorm.DB, sort EntrySort, anchor *model.CatalogEntry) *gorm.DB {
	name := "name COLLATE BINARY"
	if service.db.Name() == "postgres" {
		name = `name COLLATE "C"`
	}
	if anchor != nil {
		switch sort {
		case EntrySortNameAsc:
			query = query.Where(fmt.Sprintf("(%s > ?) OR (%s = ? AND entry_id > ?)", name, name), anchor.Name, anchor.Name, anchor.EntryID)
		case EntrySortNameDesc:
			query = query.Where(fmt.Sprintf("(%s < ?) OR (%s = ? AND entry_id < ?)", name, name), anchor.Name, anchor.Name, anchor.EntryID)
		case EntrySortSizeDesc:
			query = query.Where(fmt.Sprintf("size < ? OR (size = ? AND ((%s > ?) OR (%s = ? AND entry_id > ?)))", name, name),
				anchor.Size, anchor.Size, anchor.Name, anchor.Name, anchor.EntryID)
		case EntrySortModifiedDesc:
			if anchor.ModifiedAt == nil {
				query = query.Where(fmt.Sprintf("modified_at IS NULL AND ((%s > ?) OR (%s = ? AND entry_id > ?))", name, name),
					anchor.Name, anchor.Name, anchor.EntryID)
			} else {
				query = query.Where(fmt.Sprintf(`modified_at IS NULL OR modified_at < ? OR
					(modified_at = ? AND ((%s > ?) OR (%s = ? AND entry_id > ?)))`, name, name),
					anchor.ModifiedAt, anchor.ModifiedAt, anchor.Name, anchor.Name, anchor.EntryID)
			}
		}
	}
	switch sort {
	case EntrySortNameAsc:
		return query.Order(name + " ASC, entry_id ASC")
	case EntrySortNameDesc:
		return query.Order(name + " DESC, entry_id DESC")
	case EntrySortSizeDesc:
		return query.Order("size DESC, " + name + " ASC, entry_id ASC")
	case EntrySortModifiedDesc:
		return query.Order("modified_at IS NULL ASC, modified_at DESC, " + name + " ASC, entry_id ASC")
	default:
		return query
	}
}

func (service *Service) loadCatalogEntry(ctx context.Context, generationID, pointID, entryID string) (model.CatalogEntry, error) {
	var entry model.CatalogEntry
	err := service.db.WithContext(ctx).Where("generation_id = ? AND recovery_point_id = ? AND entry_id = ?", generationID, pointID, entryID).
		Take(&entry).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.CatalogEntry{}, fmt.Errorf("%w: Catalog entry", backupasset.ErrNotFound)
	}
	if err != nil {
		return model.CatalogEntry{}, fmt.Errorf("load Catalog entry: %w", err)
	}
	return entry, nil
}

func (service *Service) loadBreadcrumb(ctx context.Context, generationID, pointID string, parentID *string) ([]BreadcrumbDTO, error) {
	reversed := make([]BreadcrumbDTO, 0)
	seen := make(map[string]struct{})
	for parentID != nil {
		if len(reversed) >= maxBreadcrumbDepth {
			return nil, fmt.Errorf("%w: Catalog breadcrumb depth", ErrInvalidCatalogContract)
		}
		if _, exists := seen[*parentID]; exists {
			return nil, fmt.Errorf("%w: Catalog breadcrumb cycle", ErrInvalidCatalogContract)
		}
		seen[*parentID] = struct{}{}
		entry, err := service.loadCatalogEntry(ctx, generationID, pointID, *parentID)
		if err != nil {
			return nil, fmt.Errorf("%w: Catalog breadcrumb ancestor", ErrInvalidCatalogContract)
		}
		if entry.EntryType != string(backupasset.CatalogEntryDirectory) {
			return nil, fmt.Errorf("%w: Catalog breadcrumb ancestor type", ErrInvalidCatalogContract)
		}
		reversed = append(reversed, BreadcrumbDTO{RecoveryPointID: pointID, EntryID: entry.EntryID, Name: entry.Name})
		parentID = entry.ParentEntryID
	}
	result := make([]BreadcrumbDTO, len(reversed))
	for index := range reversed {
		result[len(reversed)-1-index] = reversed[index]
	}
	return result, nil
}

func (service *Service) loadDirectoryContext(ctx context.Context, generationID, pointID, currentEntryID string) (DirectoryContextDTO, error) {
	directory := DirectoryContextDTO{Breadcrumb: []BreadcrumbDTO{}}
	if currentEntryID == "" {
		return directory, nil
	}
	if backupasset.ValidateAssetRef(backupasset.AssetRef{RecoveryPointID: pointID, EntryID: currentEntryID}) != nil {
		return DirectoryContextDTO{}, fmt.Errorf("%w: parent entry", backupasset.ErrNotFound)
	}
	current, err := service.loadCatalogEntry(ctx, generationID, pointID, currentEntryID)
	if err != nil {
		if errors.Is(err, backupasset.ErrNotFound) {
			return DirectoryContextDTO{}, fmt.Errorf("%w: parent entry", backupasset.ErrNotFound)
		}
		return DirectoryContextDTO{}, err
	}
	if current.EntryType != string(backupasset.CatalogEntryDirectory) {
		return DirectoryContextDTO{}, fmt.Errorf("%w: parent entry", backupasset.ErrNotFound)
	}
	directory.Current = &DirectoryEntryDTO{RecoveryPointID: pointID, EntryID: current.EntryID, Name: current.Name}
	directory.Breadcrumb, err = service.loadBreadcrumb(ctx, generationID, pointID, &current.EntryID)
	if err != nil {
		return DirectoryContextDTO{}, err
	}
	if current.ParentEntryID != nil {
		if len(directory.Breadcrumb) < 2 || directory.Breadcrumb[len(directory.Breadcrumb)-2].EntryID != *current.ParentEntryID {
			return DirectoryContextDTO{}, fmt.Errorf("%w: Catalog directory parent contradiction", ErrInvalidCatalogContract)
		}
		directory.Parent = &DirectoryRefDTO{RecoveryPointID: pointID, EntryID: *current.ParentEntryID}
	}
	if err := directory.Validate(pointID, currentEntryID); err != nil {
		return DirectoryContextDTO{}, err
	}
	return directory, nil
}

func catalogDirectoryDigest(directory DirectoryContextDTO) (string, error) {
	payload, err := json.Marshal(directory)
	if err != nil {
		return "", fmt.Errorf("%w: marshal directory context", ErrInvalidCatalogContract)
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte("xirang.catalog.directory-context.v1"))
	_, _ = digest.Write([]byte{0})
	_, _ = digest.Write(payload)
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func catalogEntryDTO(entry model.CatalogEntry, includeBreadcrumb bool) (EntryDTO, error) {
	entryType := backupasset.CatalogEntryType(entry.EntryType)
	if !validCatalogEntryType(entryType) {
		return EntryDTO{}, fmt.Errorf("%w: Catalog entry type", ErrUnknownInternalState)
	}
	strength, err := ParseFingerprintStrength(entry.FingerprintStrength)
	if err != nil {
		return EntryDTO{}, err
	}
	dto := EntryDTO{
		RecoveryPointID: entry.RecoveryPointID, EntryID: entry.EntryID, ParentEntryID: entry.ParentEntryID,
		Name: entry.Name, EntryType: entryType, Size: entry.Size, ModifiedAt: utcPointer(entry.ModifiedAt),
		Mode: entry.Mode, Owner: entry.Owner, MIMEType: entry.MimeType, FingerprintStrength: strength,
	}
	if includeBreadcrumb {
		dto.Breadcrumb = []BreadcrumbDTO{}
	}
	if err := dto.Validate(); err != nil {
		return EntryDTO{}, err
	}
	return dto, nil
}

func publicCatalogPoint(point model.RecoveryPoint) bool {
	switch backupasset.PointVersionSemantics(point.Semantics) {
	case backupasset.PointMutableHead:
		return backupasset.RecoveryPointState(point.State) == backupasset.RecoveryPointObserved
	case backupasset.PointNativeSnapshot, backupasset.PointXirangManifest, backupasset.PointImportedBaseline:
		state := backupasset.RecoveryPointState(point.State)
		return state == backupasset.RecoveryPointCommitted || state == backupasset.RecoveryPointDegraded
	default:
		return false
	}
}

func normalizeCatalogPageLimit(limit int) (int, error) {
	if limit < 0 {
		return 0, fmt.Errorf("%w: Catalog page limit", ErrInvalidCatalogContract)
	}
	if limit == 0 {
		limit = defaultCatalogPageLimit
	}
	if limit > maxCatalogPageLimit {
		limit = maxCatalogPageLimit
	}
	return limit, nil
}

func (service *Service) validateRequestScope(repositoryID string, scope AuthorizationScope) error {
	if err := service.ensureFeatureEnabled(); err != nil {
		return err
	}
	if service == nil || service.db == nil || service.ownership == nil || service.cursor == nil ||
		backupasset.ValidateOpaqueID(repositoryID) != nil {
		return fmt.Errorf("%w: invalid Catalog repository request", backupasset.ErrNotFound)
	}
	return ValidateAuthorizationScope(scope)
}

func (service *Service) validatePointScope(pointID string, scope AuthorizationScope) error {
	if err := service.ensureFeatureEnabled(); err != nil {
		return err
	}
	if service == nil || service.db == nil || service.ownership == nil || service.cursor == nil ||
		backupasset.ValidateOpaqueID(pointID) != nil {
		return fmt.Errorf("%w: invalid Catalog point request", backupasset.ErrNotFound)
	}
	return ValidateAuthorizationScope(scope)
}

func (service *Service) ensureFeatureEnabled() error {
	if service == nil {
		return fmt.Errorf("%w: Catalog service unavailable", backupasset.ErrInvalidState)
	}
	if service.featureEnabled == nil {
		return nil
	}
	enabled, err := service.featureEnabled()
	if err != nil {
		return err
	}
	if !enabled {
		return ErrFeatureDisabled
	}
	return nil
}

func (service *Service) ensureComparisonFeatureEnabled(ctx context.Context) error {
	if service == nil {
		return backupasset.ErrInvalidState
	}
	if service.comparisonFeatureEnabled == nil {
		return service.ensureFeatureEnabled()
	}
	enabled, err := service.comparisonFeatureEnabled(ctx)
	if err != nil {
		return fmt.Errorf("%w: comparison readiness: %w", ErrCatalogUnavailable, err)
	}
	if !enabled {
		return ErrFeatureDisabled
	}
	return nil
}

func sameOptionalString(value *string, expected string) bool {
	if expected == "" {
		return value == nil
	}
	return value != nil && *value == expected
}

func utcPointer(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	utc := value.UTC()
	return &utc
}
