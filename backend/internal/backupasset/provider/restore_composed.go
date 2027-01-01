package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/fileaccess"
)

func (*RsyncRecoveryTree) String() string        { return "RsyncRecoveryTree{redacted}" }
func (tree *RsyncRecoveryTree) GoString() string { return tree.String() }

// RsyncComposedManifestEntry is private evidence derived from the authenticated
// committed-tree manifest. It carries no physical source locator.
type RsyncComposedManifestEntry struct {
	RelativePath  string                       `json:"-"`
	Type          backupasset.CatalogEntryType `json:"-"`
	Size          int64                        `json:"-"`
	ContentDigest string                       `json:"-"`
	LinkTarget    string                       `json:"-"`
	SealedConfig  string                       `json:"-"`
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
	return readAuthenticatedComposedManifest(ctx, proof, func() error {
		_, err := validateRsyncCommittedPointTree(ctx, request)
		return err
	})
}

// ComposedManifest binds the inventory and sealed files to the same live
// directory held by this recovery. Do not return the provider's private entries.
func (tree *RsyncRecoveryTree) ComposedManifest(ctx context.Context) ([]RsyncComposedManifestEntry, []byte, error) {
	if err := tree.Revalidate(ctx); err != nil {
		return nil, nil, err
	}
	return readAuthenticatedComposedManifest(ctx, tree.committedProof(), func() error { return tree.Revalidate(ctx) })
}

func readAuthenticatedComposedManifest(ctx context.Context, proof rsyncCommittedTreeProof, verify func() error) ([]RsyncComposedManifestEntry, []byte, error) {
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
	if inventory == nil || inventory.Kind != rsyncTreeManifestRegular || inventory.Size == 0 || inventory.Size > backupsource.MaxInventoryBytes {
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
	if err := readComposedConfigs(ctx, proof.root, entries, body); err != nil {
		return nil, nil, err
	}
	if err := verify(); err != nil {
		return nil, nil, err
	}
	return entries, body, nil
}

// Only the complete committed-tree proof may load private configuration bytes.
// The metadata-only listing path never opens a configuration file.
func readComposedConfigs(ctx context.Context, root string, entries []RsyncComposedManifestEntry, body []byte) error {
	var inventory struct {
		Version int `json:"version"`
		Sources []struct {
			SealedConfigs []string `json:"sealed_configs"`
		} `json:"sources"`
	}
	invalid := fmt.Errorf("%w: invalid sealed configuration", backupasset.ErrConflict)
	if err := json.Unmarshal(body, &inventory); err != nil {
		return invalid
	}
	var paths map[string]bool
	for _, source := range inventory.Sources {
		for _, name := range source.SealedConfigs {
			if inventory.Version != 2 || paths[name] || len(paths) >= len(entries) {
				return invalid
			}
			if paths == nil {
				paths = make(map[string]bool)
			}
			paths[name] = true
		}
	}
	if len(paths) == 0 {
		return nil
	}
	remaining := int64(backupsource.MaxSealedTotalBytes)
	for i := range entries {
		entry := &entries[i]
		if !paths[entry.RelativePath] {
			continue
		}
		if entry.Type != backupasset.CatalogEntryFile || entry.Size <= 0 || entry.Size > backupsource.MaxSealedConfigBytes || entry.Size > remaining {
			return invalid
		}
		locator, err := fileaccess.ParseLocator(entry.RelativePath, fileaccess.ProviderPolicy)
		if err != nil {
			return invalid
		}
		handle, stat, err := fileaccess.NewLocalTree().OpenRegular(ctx, fileaccess.Root{Path: root}, locator, fileaccess.ProviderPolicy)
		if err != nil {
			return err
		}
		contents, readErr := io.ReadAll(io.LimitReader(handle, entry.Size+1))
		closeErr := handle.Close()
		if readErr != nil || closeErr != nil || stat.Size != entry.Size || int64(len(contents)) != entry.Size || fmt.Sprintf("%x", sha256.Sum256(contents)) != entry.ContentDigest {
			return invalid
		}
		entry.SealedConfig = string(contents)
		remaining -= entry.Size
		delete(paths, entry.RelativePath)
	}
	if len(paths) != 0 {
		return invalid
	}
	return nil
}
