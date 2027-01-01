package repository

import (
	"testing"
	"xirang/backend/internal/backupasset/provider"
)

func TestComposeManagedSelection(t *testing.T) {
	files := []string{"app/compose.yaml", "app/.xirang-images", "app/.xirang-images/index.json", "app/.xirang-images/abc.tar", "app/.xirang-images/pg-import.json", "app/.xirang-images/bridge.json"}
	proof := &composedSourceProof{byPath: map[string]provider.RsyncComposedManifestEntry{}}
	for _, name := range files {
		proof.byPath[name] = provider.RsyncComposedManifestEntry{}
	}
	proof.byPath["other/.xirang-images/index.json"] = provider.RsyncComposedManifestEntry{}
	for n := -1; n < len(files); n++ {
		var selected []provider.RsyncComposedEntry
		for i, name := range files {
			if i != 0 && (n == 0 || i == n) {
				continue
			}
			selected = append(selected, provider.RsyncComposedEntry{RelativePath: name})
		}
		selected = append(selected, provider.RsyncComposedEntry{RelativePath: "legacy/compose.yml"})
		markMissingManagedInputs(proof, selected)
		if selected[0].ManagedInputsMissing != (n >= 0) || selected[len(selected)-1].ManagedInputsMissing {
			t.Fatalf("wrong project selection verdict for omission %d", n)
		}
	}
}
