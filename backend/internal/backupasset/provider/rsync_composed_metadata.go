package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/fileaccess"
)

// AuthenticatedComposedManifestMetadata authenticates the persisted manifest
// and inventory without reading the payload files. It is for metadata browsing;
// callers needing live content integrity must use the full committed-tree proof.
func AuthenticatedComposedManifestMetadata(ctx context.Context, request RsyncCommittedPointReadRequest) ([]RsyncComposedManifestEntry, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateRsyncCommittedPointReadRequest(request); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, request.ManifestLimits.Timeout)
	defer cancel()
	tree, err := openRsyncManagedTreeReadOnly(request.ManagedRoot)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tree.Close() }()
	commit, _, err := validateRsyncCommittedPointMarkers(ctx, tree, request)
	if err != nil {
		return nil, nil, err
	}
	raw, err := tree.readFinalMetadataBounded(ctx, request.Attempt.FinalComponent, "manifest.jsonl", request.ManifestLimits.MaxBytes)
	if err != nil {
		return nil, nil, err
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != commit.ManifestDigest {
		return nil, nil, fmt.Errorf("%w: committed manifest changed", backupasset.ErrConflict)
	}
	type wireEntry struct {
		Path          string                `json:"path"`
		Type          rsyncTreeManifestKind `json:"type"`
		Mode          uint32                `json:"mode"`
		UID           uint32                `json:"uid"`
		GID           uint32                `json:"gid"`
		ModTimeNS     int64                 `json:"mtime_ns"`
		Size          uint64                `json:"size"`
		ContentDigest string                `json:"content_sha256,omitempty"`
		LinkTarget    string                `json:"link_target,omitempty"`
	}
	entries := make([]RsyncComposedManifestEntry, 0)
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), request.ManifestLimits.MaxRecordBytes)
	var logicalBytes uint64
	var inventory *RsyncComposedManifestEntry
	last := ""
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		var wire wireEntry
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&wire); err != nil || decoder.Decode(&struct{}{}) != io.EOF || wire.Path == "" || wire.Path <= last || wire.Size > math.MaxInt64 || int64(len(entries)) >= request.ManifestLimits.MaxEntries {
			return nil, nil, fmt.Errorf("%w: invalid committed manifest", backupasset.ErrConflict)
		}
		last = wire.Path
		var kind backupasset.CatalogEntryType
		switch wire.Type {
		case rsyncTreeManifestRegular:
			kind = backupasset.CatalogEntryFile
			if wire.Size > math.MaxUint64-logicalBytes {
				return nil, nil, fmt.Errorf("%w: manifest size", backupasset.ErrConflict)
			}
			logicalBytes += wire.Size
		case rsyncTreeManifestDirectory:
			kind = backupasset.CatalogEntryDirectory
		case rsyncTreeManifestSymlink:
			kind = backupasset.CatalogEntrySymlink
		default:
			return nil, nil, fmt.Errorf("%w: manifest type", backupasset.ErrConflict)
		}
		entry := RsyncComposedManifestEntry{RelativePath: wire.Path, Type: kind, Size: int64(wire.Size), ContentDigest: wire.ContentDigest, LinkTarget: wire.LinkTarget}
		entries = append(entries, entry)
		if wire.Path == backupsource.InventoryPath {
			copy := entry
			inventory = &copy
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, err
	}
	if uint64(len(entries)) != commit.ManifestEntryCount || logicalBytes != commit.LogicalBytes || inventory == nil || inventory.Type != backupasset.CatalogEntryFile || inventory.Size <= 0 || inventory.Size > backupsource.MaxInventoryBytes {
		return nil, nil, fmt.Errorf("%w: invalid composed inventory", backupasset.ErrConflict)
	}
	root, err := tree.finalTreePath(request.Attempt.FinalComponent)
	if err != nil {
		return nil, nil, err
	}
	locator, err := fileaccess.ParseLocator(backupsource.InventoryPath, fileaccess.ProviderPolicy)
	if err != nil {
		return nil, nil, err
	}
	handle, stat, err := fileaccess.NewLocalTree().OpenRegular(ctx, fileaccess.Root{Path: root}, locator, fileaccess.ProviderPolicy)
	if err != nil {
		return nil, nil, err
	}
	body, readErr := io.ReadAll(io.LimitReader(handle, inventory.Size+1))
	closeErr := handle.Close()
	inventoryDigest := sha256.Sum256(body)
	if readErr != nil || closeErr != nil || int64(len(body)) != inventory.Size || stat.Size != inventory.Size || hex.EncodeToString(inventoryDigest[:]) != inventory.ContentDigest {
		return nil, nil, fmt.Errorf("%w: composed inventory changed", backupasset.ErrConflict)
	}
	if _, _, err := validateRsyncCommittedPointMarkers(ctx, tree, request); err != nil {
		return nil, nil, err
	}
	return entries, body, nil
}
