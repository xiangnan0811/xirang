package repository

import (
	"path"
	"strings"

	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

// A selected manifest is not a legacy project if the complete point contains
// an image bundle. Selection can still deliver files, but must not silently
// restore from a mutable tag when any part of its bundle was left out.
func markMissingManagedInputs(proof *composedSourceProof, result []provider.RsyncComposedEntry) {
	manifests := map[string]int{}
	selected := make(map[string]bool, len(result))
	for i, entry := range result {
		selected[entry.RelativePath] = true
		if recoverylaunch.IsManifest(entry.RelativePath) {
			manifests[path.Join(path.Dir(entry.RelativePath), ".xirang-images")] = i
		}
	}
	if len(manifests) == 0 {
		return
	}
	for name := range proof.byPath {
		if selected[name] {
			continue
		}
		dir := path.Dir(name)
		if strings.HasSuffix(name, "/.xirang-images") || name == ".xirang-images" {
			dir = name
		}
		if i, ok := manifests[dir]; ok {
			result[i].ManagedInputsMissing = true
		}
	}
}
