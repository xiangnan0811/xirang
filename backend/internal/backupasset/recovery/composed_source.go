package recovery

import (
	"path"
	"strings"
	"unicode/utf8"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
)

// Linux resolves at most 40 symbolic links during a single path lookup.
const composedRecoveryMaxLinkDepth = 40

// ValidateComposedRecoveryEntries validates an authenticated exact manifest
// projection before it can become plan evidence or target write authority.
func ValidateComposedRecoveryEntries(entries []provider.RsyncComposedEntry, refs []backupasset.AssetRef) ([]RecoveryPlanSourceItemEvidence, error) {
	if len(refs) == 0 || len(entries) != len(refs) || len(refs) > exactSelectionMaxItems {
		return nil, ErrRecoverySourceChanged
	}
	byRef := make(map[backupasset.AssetRef]provider.RsyncComposedEntry, len(entries))
	byPath := make(map[string]provider.RsyncComposedEntry, len(entries))
	for _, entry := range entries {
		if backupasset.ValidateAssetRef(entry.AssetRef) != nil || !validTargetRelativeLocator(entry.RelativePath) ||
			!validTargetRelativeLocator(entry.SourceRoot) || entry.Size < 0 ||
			(entry.RelativePath != entry.SourceRoot && !strings.HasPrefix(entry.RelativePath, entry.SourceRoot+"/")) {
			return nil, ErrRecoverySourceChanged
		}
		if _, exists := byRef[entry.AssetRef]; exists {
			return nil, ErrRecoverySourceChanged
		}
		if _, exists := byPath[entry.RelativePath]; exists {
			return nil, ErrRecoverySourceChanged
		}
		switch entry.Type {
		case backupasset.CatalogEntryFile:
			if !validDigest(entry.ContentDigest) || entry.LinkTarget != "" {
				return nil, ErrRecoverySourceChanged
			}
		case backupasset.CatalogEntryDirectory:
			if entry.ContentDigest != "" || entry.LinkTarget != "" {
				return nil, ErrRecoverySourceChanged
			}
		case backupasset.CatalogEntrySymlink:
			if entry.ContentDigest != "" || entry.LinkTarget == "" || len(entry.LinkTarget) > 4096 ||
				!utf8.ValidString(entry.LinkTarget) || strings.ContainsRune(entry.LinkTarget, '\x00') ||
				strings.Contains(entry.LinkTarget, `\`) || path.IsAbs(entry.LinkTarget) || hasWindowsVolumePrefix(entry.LinkTarget) {
				return nil, ErrRecoverySourceChanged
			}
		default:
			return nil, ErrRecoverySourceChanged
		}
		byRef[entry.AssetRef] = entry
		byPath[entry.RelativePath] = entry
	}
	// Selected entries require their private parents to exist as directories.
	// Conflicting selected objects cannot supply those implicit directories.
	directories := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.Type == backupasset.CatalogEntryDirectory {
			directories[entry.RelativePath] = struct{}{}
		}
		for parent := path.Dir(entry.RelativePath); parent != "."; parent = path.Dir(parent) {
			if selected, found := byPath[parent]; found && selected.Type != backupasset.CatalogEntryDirectory {
				return nil, ErrRecoverySourceChanged
			}
			directories[parent] = struct{}{}
		}
	}
	result := make([]RecoveryPlanSourceItemEvidence, len(refs))
	linkTargets := make(map[string]string)
	seen := make(map[backupasset.AssetRef]struct{}, len(refs))
	for i, ref := range refs {
		entry, exists := byRef[ref]
		if !exists {
			return nil, ErrRecoverySourceChanged
		}
		if _, duplicate := seen[ref]; duplicate {
			return nil, ErrRecoverySourceChanged
		}
		seen[ref] = struct{}{}
		item := RecoveryPlanSourceItemEvidence{AssetRef: ref, TargetRelativeLocator: entry.RelativePath}
		switch entry.Type {
		case backupasset.CatalogEntryFile:
			item.DisplayClass, item.Bytes, item.ContentDigest = RecoveryDisplayClassRegular, entry.Size, entry.ContentDigest
		case backupasset.CatalogEntryDirectory:
			item.DisplayClass = RecoveryDisplayClassDirectory
			item.ContentDigest = recoveryStructuralIdentityDigest(TargetEntryDirectory, "")
		case backupasset.CatalogEntrySymlink:
			resolved := path.Dir(entry.RelativePath)
			components := strings.Split(entry.LinkTarget, "/")
			for i, component := range components {
				resolved = path.Clean(path.Join(resolved, component))
				if resolved != entry.SourceRoot && !strings.HasPrefix(resolved, entry.SourceRoot+"/") {
					return nil, ErrRecoverySourceChanged
				}
				if i < len(components)-1 {
					if _, known := directories[resolved]; !known {
						return nil, ErrRecoverySourceChanged
					}
				}
			}
			if resolved != entry.SourceRoot && !strings.HasPrefix(resolved, entry.SourceRoot+"/") {
				return nil, ErrRecoverySourceChanged
			}
			target, found := byPath[resolved]
			if !found || target.SourceRoot != entry.SourceRoot {
				return nil, ErrRecoverySourceChanged
			}
			linkTargets[entry.RelativePath] = resolved
			item.DisplayClass = RecoveryDisplayClassLink
			item.ContentDigest = recoveryStructuralIdentityDigest(TargetEntrySymlink, entry.LinkTarget)
		}
		result[i] = item
	}
	// Each link was parsed once above. Follow only direct selected-link edges;
	// links used as path components were already rejected as non-directories.
	visited := make(map[string]int, len(linkTargets))
	visit := 0
	for start := range linkTargets {
		visit++
		current := start
		for depth := 0; ; depth++ {
			next, isLink := linkTargets[current]
			if !isLink {
				break
			}
			if depth >= composedRecoveryMaxLinkDepth || visited[current] == visit {
				return nil, ErrRecoverySourceChanged
			}
			visited[current] = visit
			current = next
		}
	}
	return result, nil
}
