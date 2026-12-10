package provider

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/fileaccess"
)

// RsyncComposedManifestEntry is private evidence derived from the authenticated
// committed-tree manifest. It carries no physical source locator.
type RsyncComposedManifestEntry struct {
	RelativePath  string                       `json:"-"`
	Type          backupasset.CatalogEntryType `json:"-"`
	Size          int64                        `json:"-"`
	ContentDigest string                       `json:"-"`
	LinkTarget    string                       `json:"-"`
}

func (RsyncComposedManifestEntry) String() string         { return "RsyncComposedManifestEntry{redacted}" }
func (entry RsyncComposedManifestEntry) GoString() string { return entry.String() }

// AuthenticatedComposedManifest checks the committed marker and complete tree,
// then returns its entries and the exact inventory bytes bound by that manifest.
// Callers must independently bind every entry to the selected Catalog and point.
func AuthenticatedComposedManifest(ctx context.Context, request RsyncCommittedPointReadRequest) ([]RsyncComposedManifestEntry, []byte, error) {
	if err := validateRsyncCommittedPointReadRequest(request); err != nil {
		return nil, nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	proof, err := validateRsyncCommittedPointTree(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	entries := make([]RsyncComposedManifestEntry, 0, len(proof.entries))
	var inventory *rsyncTreeManifestEntry
	for i := range proof.entries {
		entry := &proof.entries[i]
		var kind backupasset.CatalogEntryType
		switch entry.Kind {
		case rsyncTreeManifestRegular:
			kind = backupasset.CatalogEntryFile
		case rsyncTreeManifestDirectory:
			kind = backupasset.CatalogEntryDirectory
		case rsyncTreeManifestSymlink:
			kind = backupasset.CatalogEntrySymlink
		default:
			return nil, nil, fmt.Errorf("%w: invalid composed manifest entry", backupasset.ErrConflict)
		}
		if entry.Size > uint64(^uint64(0)>>1) {
			return nil, nil, fmt.Errorf("%w: composed manifest size", backupasset.ErrConflict)
		}
		entries = append(entries, RsyncComposedManifestEntry{
			RelativePath: entry.RelativePath, Type: kind, Size: int64(entry.Size),
			ContentDigest: entry.ContentDigest, LinkTarget: entry.LinkTarget,
		})
		if entry.RelativePath == backupsource.InventoryPath {
			inventory = entry
		}
	}
	const maxInventoryBytes = 2 << 20
	if inventory == nil || inventory.Kind != rsyncTreeManifestRegular || inventory.Size == 0 || inventory.Size > maxInventoryBytes {
		return nil, nil, fmt.Errorf("%w: invalid composed inventory", backupasset.ErrConflict)
	}
	locator, err := fileaccess.ParseLocator(backupsource.InventoryPath, fileaccess.ProviderPolicy)
	if err != nil {
		return nil, nil, err
	}
	tree := fileaccess.NewLocalTree()
	handle, stat, err := tree.OpenRegular(ctx, fileaccess.Root{Path: proof.root}, locator, fileaccess.ProviderPolicy)
	if err != nil {
		return nil, nil, err
	}
	body, readErr := io.ReadAll(io.LimitReader(handle, int64(inventory.Size)+1))
	closeErr := handle.Close()
	sum := sha256.Sum256(body)
	if readErr != nil || closeErr != nil || int64(len(body)) != int64(inventory.Size) || stat.Size != int64(inventory.Size) || fmt.Sprintf("%x", sum) != inventory.ContentDigest {
		return nil, nil, fmt.Errorf("%w: composed inventory changed", backupasset.ErrConflict)
	}
	if _, err := validateRsyncCommittedPointTree(ctx, request); err != nil {
		return nil, nil, err
	}
	return entries, body, nil
}
