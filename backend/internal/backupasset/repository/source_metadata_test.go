package repository

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
)

func TestComposedMetadataBindsOnlySelectedSource(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	end := start.Add(time.Second)
	manifest := []provider.RsyncComposedManifestEntry{
		{RelativePath: "app", Type: backupasset.CatalogEntryDirectory},
		{RelativePath: "app/config", Type: backupasset.CatalogEntryFile, ContentDigest: strings.Repeat("a", 64), Size: 5, SealedConfig: "bound"},
		{RelativePath: "db", Type: backupasset.CatalogEntryFile, ContentDigest: strings.Repeat("b", 64), Size: 2},
	}
	inventory := backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{
		{ID: "app", Kind: "files", Output: "app", Verified: true, StartedAt: &start, CapturedAt: end, SealedConfigs: []string{"app/config"}, Fidelity: []backupsource.FileMetadata{{Path: "app/config", Mode: 0o640, UID: 123, GID: 234, MtimeNS: 123456}}},
		{ID: "db", Kind: "postgres", Output: "db", Verified: true, StartedAt: &start, CapturedAt: end},
	}}
	validate := func() (*composedSourceProof, error) {
		raw, err := json.Marshal(inventory)
		if err != nil {
			t.Fatal(err)
		}
		return validateComposedSourceProof(manifest, raw)
	}
	proof, err := validate()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := composedEntriesFromProof(proof, []rsyncRestoreDeclaredEntry{{path: "app/config", physicalSize: 5, restore: provider.RestoreEntry{Type: backupasset.CatalogEntryFile}}})
	if err != nil || len(entries) != 1 || entries[0].Inventory == nil || entries[0].Mode == nil || *entries[0].Mode != 0o640 || *entries[0].UID != 123 || entries[0].SealedConfig == nil || entries[0].SealedConfig.Ciphertext != "bound" || entries[0].RelativePath != "app/config" {
		t.Fatalf("lost source evidence: %v", err)
	}
	inventory.Sources[0].PGRoleEvidence = "wrong-source"
	if _, err := validate(); err == nil {
		t.Fatal("accepted role evidence on directory")
	}
	inventory.Sources[0].PGRoleEvidence = ""
	inventory.Sources[0].SealedConfigs[0] = "db"
	if _, err := validate(); err == nil {
		t.Fatal("accepted cross-source configuration")
	}
	inventory.Sources[0].SealedConfigs = nil
	inventory.Sources[0].Fidelity[0].Path = "db"
	if _, err := validate(); err == nil {
		t.Fatal("accepted cross-source attributes")
	}
	inventory.Sources[0].Fidelity = nil
	inventory.Sources[0].CapturedAt = start.Add(-time.Second)
	if _, err := validate(); err == nil {
		t.Fatal("accepted inverted capture window")
	}
	inventory.Version = 1
	if _, err := validate(); err == nil {
		t.Fatal("accepted v2 fields on legacy inventory")
	}
	for i := range inventory.Sources {
		inventory.Sources[i].StartedAt = nil
	}
	if _, err := validate(); err != nil {
		t.Fatalf("legacy inventory rejected: %v", err)
	}
	inventory.Sources[0].Generated = []string{"app/config"}
	if _, err := validate(); err == nil {
		t.Fatal("accepted generated-file exemption on v1 inventory")
	}
}
