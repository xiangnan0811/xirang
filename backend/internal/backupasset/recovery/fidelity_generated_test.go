package recovery

import (
	"errors"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
)

func TestManagedImageArchiveRequiresAuthenticatedGeneration(t *testing.T) {
	for _, tc := range []struct {
		name, dir string
		expected  bool
	}{
		{"project", "project/.xirang-images", true},
		{"nested", "project/nested/.xirang-images", true},
		{"volume", "project/.xirang-volumes/files/.xirang-images", false},
		{"unrelated", "other/.xirang-images", false},
		{"ordinary", "project/data", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := tc.dir + "/" + strings.Repeat("b", 64) + ".tar"
			source := backupsource.InventoryItem{Verified: true, Kind: backupsource.KindFiles, Output: "project", Generated: []string{tc.dir, tc.dir + "/index.json", archive}}
			entry := provider.RsyncComposedEntry{Type: backupasset.CatalogEntryFile, SourceRoot: "project", RelativePath: archive, Inventory: &backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{source}}}
			if IsManagedImageArchive(entry) != tc.expected {
				t.Fatal("unexpected archive policy")
			}
			entry.Inventory.Version = 1
			if IsManagedImageArchive(entry) {
				t.Fatal("legacy point trusted")
			}
			entry.Inventory.Version = 2
			for _, generated := range [][]string{nil, {tc.dir, archive}, {tc.dir, tc.dir + "/index.json"}, {tc.dir + "/index.json", archive}} {
				entry.Inventory.Sources[0].Generated = generated
				if IsManagedImageArchive(entry) {
					t.Fatal("incomplete generation evidence trusted")
				}
			}
			entry.Inventory.Sources[0] = source
			entry.Mode = new(uint32)
			if IsManagedImageArchive(entry) {
				t.Fatal("user metadata treated as generated image")
			}
		})
	}
}

func TestFidelityGeneratedGuidedManifest(t *testing.T) {
	images := "bundle/app/project/.xirang-images"
	volumes := "bundle/app/project/.xirang-volumes"
	archive := images + "/" + strings.Repeat("a", 64) + ".tar"
	inv := &backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{
		{Kind: backupsource.KindFiles, Output: "bundle/app", Verified: true, Generated: []string{images, images + "/index.json", images + "/pg-import.json", archive, volumes}},
		{Kind: backupsource.KindSQLite, Output: "bundle/app/data/app.db", Verified: true},
		{Kind: backupsource.KindPostgres, Output: "db/app.dump", Verified: true},
	}}
	m := ordinarySourceMaterialization{snapshot: ordinarySourceDeclarationSnapshot{guided: true, composed: true}, entriesByPlanItem: make(map[string]ordinarySourceMaterializedEntry)}
	for _, name := range []string{backupsource.InventoryPath, images + "/index.json", images + "/pg-import.json", archive, volumes + "/data/file", "bundle/app/data/app.db", "bundle/app/.xirang-sources.json", "bundle/app/other/.xirang-images/index.json", "db/app.dump"} {
		digest := strings.Repeat("a", 64)
		decl := ordinarySourceDeclaration{planItemID: name, operationKind: RecoveryOperationCreate, targetRelativeLocator: guidedPayloadPrefix + name, displayClass: RecoveryDisplayClassRegular, expectedPostIdentityDigest: digest}
		m.snapshot.declarations = append(m.snapshot.declarations, decl)
		m.entriesByPlanItem[name] = ordinarySourceMaterializedEntry{entry: provider.RestoreEntry{ExpectedDigest: digest}, composed: &provider.RsyncComposedEntry{RelativePath: name, Inventory: inv}}
	}
	manifest, err := guidedManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{backupsource.InventoryPath: true, "bundle": true, "db": true, "db/app.dump": true, images: true, images + "/index.json": true, images + "/pg-import.json": true, archive: true, volumes: true}
	for _, item := range manifest {
		if item.Generated != want[item.Path] {
			t.Errorf("%q generated=%t", item.Path, item.Generated)
		}
		delete(want, item.Path)
	}
	if len(want) != 0 {
		t.Fatalf("missing generated outputs: %v", want)
	}
	inv.Version = 1
	inv.Sources[0].Generated = nil
	legacy, err := guidedManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range legacy {
		if item.Generated {
			t.Fatalf("legacy path %q exempted", item.Path)
		}
	}
}

func TestFidelityGeneratedRejectsContradictoryEvidence(t *testing.T) {
	const index = "app/.xirang-images/index.json"
	for _, tc := range []struct {
		name, claim, kind string
	}{
		{"outside source", "app2/.xirang-images/index.json", "regular"},
		{"ordinary file", "app/app.db", "regular"},
		{"volume data", "app/.xirang-volumes/db/.xirang-images/index.json", "regular"},
		{"unexpected archive", "app/.xirang-images/user.tar", "regular"},
		{"link", index, "symlink"},
		{"wrong type", index, "directory"},
		{"original file", index, "regular"},
		{"sealed input", index, "regular"},
		{"nested sqlite", index, "regular"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := backupsource.InventoryItem{Kind: backupsource.KindFiles, Output: "app", Verified: true, Generated: []string{tc.claim}}
			if tc.name == "original file" {
				source.Fidelity = []backupsource.FileMetadata{{Path: index}}
			}
			if tc.name == "sealed input" {
				source.SealedConfigs = []string{index}
			}
			inv := &backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{source}}
			if tc.name == "nested sqlite" {
				inv.Sources = append(inv.Sources, backupsource.InventoryItem{Kind: backupsource.KindSQLite, Output: index, Verified: true})
			}
			m := ordinarySourceMaterialization{snapshot: ordinarySourceDeclarationSnapshot{composed: true}, entriesByPlanItem: map[string]ordinarySourceMaterializedEntry{tc.claim: {composed: &provider.RsyncComposedEntry{RelativePath: tc.claim, Inventory: inv}}}}
			if err := markGuidedGenerated([]recoverytarget.Item{{Path: tc.claim, Type: tc.kind}}, m); !errors.Is(err, ErrRecoverySourceChanged) {
				t.Fatalf("contradictory evidence accepted: %v", err)
			}
		})
	}
}
