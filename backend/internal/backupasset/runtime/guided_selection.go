package runtime

import (
	"context"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/recovery"
)

// GuidedWholePointCatalog is the existing authorized Catalog read boundary.
type GuidedWholePointCatalog interface {
	GetRecoveryPoint(context.Context, string, catalog.AuthorizationScope) (catalog.RecoveryPointView, error)
	ListEntries(context.Context, string, catalog.AuthorizationScope, catalog.EntryListRequest) (catalog.EntryPage, error)
}

// ResolveGuidedWholePointEntryIDs resolves only the exact point's root-level
// entries. The caller supplies the current authenticated Catalog scope and
// submits the returned IDs through the normal bounded selection freezer, which
// expands directories and revalidates the exact source tuple. An empty point
// returns an empty selection without an error.
func ResolveGuidedWholePointEntryIDs(
	ctx context.Context, reader GuidedWholePointCatalog, scope catalog.AuthorizationScope,
	repositoryID, pointID, generationID string, maxItems int,
) ([]string, error) {
	if reader == nil || backupasset.ValidateOpaqueID(repositoryID) != nil ||
		backupasset.ValidateOpaqueID(pointID) != nil || backupasset.ValidateOpaqueID(generationID) != nil ||
		maxItems <= 0 || maxItems > recovery.MaxRecoverySelectionItems {
		return nil, recovery.ErrInvalidExactSelection
	}
	if err := catalog.ValidateAuthorizationScope(scope); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	point, err := reader.GetRecoveryPoint(ctx, pointID, scope)
	if err != nil {
		return nil, err
	}
	if point.ID != pointID || point.RepositoryID != repositoryID {
		return nil, recovery.ErrRecoverySourceChanged
	}
	pageSize := 200
	if maxItems < pageSize {
		pageSize = maxItems
	}
	var ids []string
	seen := make(map[string]struct{})
	cursor := ""
	for {
		page, err := reader.ListEntries(ctx, pointID, scope, catalog.EntryListRequest{
			CatalogGenerationID: generationID, Limit: pageSize, Cursor: cursor,
		})
		if err != nil {
			return nil, err
		}
		if page.Directory.Validate(pointID, "") != nil || len(page.Items) > pageSize ||
			(len(page.Items) == 0 && page.NextCursor != "") {
			return nil, recovery.ErrRecoverySourceChanged
		}
		for _, item := range page.Items {
			if item.RecoveryPointID != pointID || item.ParentEntryID != nil ||
				backupasset.ValidateAssetRef(backupasset.AssetRef{RecoveryPointID: pointID, EntryID: item.EntryID}) != nil {
				return nil, recovery.ErrRecoverySourceChanged
			}
			if _, exists := seen[item.EntryID]; exists {
				return nil, recovery.ErrRecoverySourceChanged
			}
			if len(ids) == maxItems {
				return nil, recovery.ErrExactSelectionLimit
			}
			seen[item.EntryID] = struct{}{}
			ids = append(ids, item.EntryID)
		}
		if page.NextCursor == "" {
			break
		}
		if len(ids) == maxItems {
			return nil, recovery.ErrExactSelectionLimit
		}
		cursor = page.NextCursor
	}
	return ids, nil
}
