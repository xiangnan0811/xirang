package runtime

import (
	"strings"
	"testing"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
)

func TestGuidedLaunchDiscoveryMissingBundle(t *testing.T) {
	f := newGuidedDiscoveryFixture()
	f.entries[2].ManagedInputsMissing = true
	result, err := f.detect(f.entries[0].AssetRef.EntryID)
	if err != nil || result.Status != recoverylaunch.Unsupported || result.ManifestDigest != "" || f.openCount != 0 {
		t.Fatal("partial selection permitted tag fallback")
	}
}
func TestComposeManagedPreviewSelectedLogicalDatabase(t *testing.T) {
	entries := []provider.RsyncComposedEntry{{Inventory: &backupsource.Inventory{Sources: []backupsource.InventoryItem{{Kind: "postgres", Output: "selected.dump", Verified: true}}}}}
	selected := map[string]*provider.RsyncComposedEntry{"other.dump": {Type: backupasset.CatalogEntryFile, Size: 12}}
	if selectedPostgresExport(entries, selected) {
		t.Fatal("unselected export suppressed a port")
	}
	selected["selected.dump"] = selected["other.dump"]
	if !selectedPostgresExport(entries, selected) {
		t.Fatal("selected historical export kept obsolete PG host ports")
	}
}

func TestComposeManagedBridgeNeedsCaptureProof(t *testing.T) {
	const name = "web/.xirang-images/bridge.json"
	spec := &recoverylaunch.ComposeSpec{Services: []recoverylaunch.ComposeService{{ProjectDir: "web", DefaultBridge: true}}}
	inventory := &backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{{Output: "web", Kind: backupsource.KindFiles, Verified: true}}}
	entries := map[string]*provider.RsyncComposedEntry{name: {Type: backupasset.CatalogEntryFile, Inventory: inventory}}
	if registeredSplitBridges(spec, entries) {
		t.Fatal("unregistered user file conferred egress")
	}
	inventory.Sources[0].Generated = []string{name}
	if !registeredSplitBridges(spec, entries) {
		t.Fatal("authenticated proof lost")
	}
	inventory.Sources[0].Output = "other"
	if registeredSplitBridges(spec, entries) {
		t.Fatal("unrelated project authorized bridge")
	}
}

func TestComposeManagedPreviewInputs(t *testing.T) {
	id := "sha256:" + strings.Repeat("a", 64)
	input := &recovery.GuidedPreviewInput{}
	guidedPreviewService{imageID: id, image: "app:latest", platform: "linux/amd64"}.addPreviewImage(input)
	guidedPreviewService{image: "legacy:1"}.addPreviewImage(input)
	if len(input.Images) != 2 || input.Images[0] != id || input.Images[1] != "legacy:1" || input.Bundled != 1 || len(input.Platforms) != 1 || input.Platforms[0] != "linux/amd64" {
		t.Fatal("mixed cache probe lost immutable identity")
	}
}
