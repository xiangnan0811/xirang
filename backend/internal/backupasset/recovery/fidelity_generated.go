package recovery

import (
	"path"
	"slices"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
)

// The repository attaches the same authenticated inventory to every selected
// composed entry. Never infer generation from a reserved-looking filename alone.
func markGuidedGenerated(items []recoverytarget.Item, materialized ordinarySourceMaterialization) error {
	if !materialized.snapshot.composed {
		return nil
	}
	var inventory *backupsource.Inventory
	for _, entry := range materialized.entriesByPlanItem {
		if entry.composed == nil || entry.composed.Inventory == nil || entry.composed.Inventory.Version != 2 {
			return nil
		}
		if inventory != nil && inventory != entry.composed.Inventory {
			return ErrRecoverySourceChanged
		}
		inventory = entry.composed.Inventory
	}
	if inventory == nil || len(inventory.Sources) == 0 {
		return nil
	}
	return markInventoryGenerated(items, inventory)
}

func markInventoryGenerated(items []recoverytarget.Item, inventory *backupsource.Inventory) error {
	generated := map[string]string{backupsource.InventoryPath: "regular"}
	roots := make(map[string]bool, len(inventory.Sources))
	for _, source := range inventory.Sources {
		if !source.Verified || !validTargetRelativeLocator(source.Output) {
			return ErrRecoverySourceChanged
		}
		roots[source.Output] = true
		if source.Kind == backupsource.KindPostgres {
			generated[source.Output] = "regular"
		}
	}
	for _, source := range inventory.Sources {
		// An output prefix outside all source trees is packaging. Directories
		// inside a files source (including SQLite parents) need real attributes.
		if !insideSource(path.Dir(source.Output), roots) {
			for parent := path.Dir(source.Output); parent != "."; parent = path.Dir(parent) {
				if generated[parent] == "directory" {
					break
				}
				generated[parent] = "directory"
			}
		}
		for _, name := range source.Generated {
			kind := managedComposeKind(source.Output, name)
			if source.Kind != backupsource.KindFiles || kind == "" || roots[name] || generated[name] != "" {
				return ErrRecoverySourceChanged
			}
			generated[name] = kind
		}
	}
	for _, source := range inventory.Sources {
		for _, meta := range source.Fidelity {
			if generated[meta.Path] != "" {
				return ErrRecoverySourceChanged
			}
		}
		for _, name := range source.SealedConfigs {
			if generated[name] != "" {
				return ErrRecoverySourceChanged
			}
		}
	}
	for i := range items {
		item := &items[i]
		if kind := generated[item.Path]; kind != "" {
			if item.Type != kind || item.Mode != nil || item.SealedConfig != nil {
				return ErrRecoverySourceChanged
			}
			item.Generated = true
		}
	}
	return nil
}

func insideSource(name string, roots map[string]bool) bool {
	for p := name; p != "."; p = path.Dir(p) {
		if roots[p] {
			return true
		}
	}
	return false
}

// IsManagedImageArchive accepts only the archive recorded by the committed
// Compose producer, which validates the Docker image before publishing it.
// A matching suffix in a user tree or a named volume never grants a budget.
func IsManagedImageArchive(entry provider.RsyncComposedEntry) bool {
	if entry.Inventory == nil || entry.Inventory.Version != 2 || entry.Type != backupasset.CatalogEntryFile ||
		entry.SealedConfig != nil || entry.Mode != nil || !strings.HasSuffix(entry.RelativePath, ".tar") ||
		managedComposeKind(entry.SourceRoot, entry.RelativePath) != "regular" {
		return false
	}
	for _, source := range entry.Inventory.Sources {
		if source.Output != entry.SourceRoot {
			continue
		}
		dir := path.Dir(entry.RelativePath)
		return source.Verified && source.Kind == backupsource.KindFiles && slices.Contains(source.Generated, dir) &&
			slices.Contains(source.Generated, dir+"/index.json") && slices.Contains(source.Generated, entry.RelativePath)
	}
	return false
}

func managedComposeKind(output, name string) string {
	rel, ok := strings.CutPrefix(name, output+"/")
	if !ok || !validTargetRelativeLocator(name) {
		return ""
	}
	// A volume's root and descendants are original data, even when a file
	// inside a volume happens to be named like an image index.
	for {
		part, rest, more := strings.Cut(rel, "/")
		switch part {
		case ".xirang-volumes", ".xirang-images":
			if !more {
				return "directory"
			}
			if part == ".xirang-images" && (rest == "index.json" || rest == "pg-import.json" || rest == "bridge.json" ||
				strings.HasSuffix(rest, ".tar") && validDigest(strings.TrimSuffix(rest, ".tar"))) {
				return "regular"
			}
			return ""
		}
		if !more {
			return ""
		}
		rel = rest
	}
}
