package recovery

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/secure"
)

func splitManifestFixture(t *testing.T) ([]provider.RsyncComposedEntry, recoverylaunch.SplitPlan) {
	t.Helper()
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	const images = "app/.xirang-images"
	pg := images + "/" + strings.Repeat("1", 64) + ".tar"
	web := images + "/" + strings.Repeat("2", 64) + ".tar"
	plan := recoverylaunch.SplitPlan{ApplicationImages: []string{web, pg}, DatabaseImages: []string{pg}, DatabaseVolumes: []string{"app/.xirang-volumes/old"}}
	plan.DatabaseServices = []recoverylaunch.SplitDatabaseService{{Name: "db", SourceName: "db", ProjectDir: "app", Image: "postgres:17", ImageID: "sha256:" + strings.Repeat("1", 64), Platform: "linux/amd64", Archive: pg}}
	sealed, err := backupsource.SealConfig("db/app.dump", []byte(`{"digest":"`+recoveryExecutionPayloadDigest(23)+`","service":"db","roles":{"database":"app"}}`))
	if err != nil {
		t.Fatal(err)
	}
	inv := &backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{
		{ID: "app", Kind: "files", Output: "app", Verified: true, Generated: []string{images, images + "/index.json", web, pg, "app/.xirang-volumes"}, SealedConfigs: []string{"app/.env"}},
		{ID: "db", Kind: "postgres", Output: "db/app.dump", Verified: true, PGRoleEvidence: string(sealed)},
		{ID: "sqlite", Kind: "sqlite", Output: "app/cache.db", Verified: true},
	}}
	var entries []provider.RsyncComposedEntry
	add := func(name, root string, size int64) {
		e := provider.RsyncComposedEntry{AssetRef: backupasset.AssetRef{RecoveryPointID: strings.Repeat("a", 32), EntryID: fmt.Sprintf("%064x", len(entries)+1)}, RelativePath: name, SourceRoot: root, Inventory: inv, Type: backupasset.CatalogEntryDirectory}
		if size > 0 {
			e.Type = backupasset.CatalogEntryFile
			e.Size = size
			e.ContentDigest = recoveryExecutionPayloadDigest(size)
		}
		entries = append(entries, e)
	}
	add(backupsource.InventoryPath, backupsource.InventoryPath, 15)
	add("db", "db", 0)
	add("db/app.dump", "db/app.dump", 23)
	add("app", "app", 0)
	add("app/.env", "app", 12)
	entries[len(entries)-1].SealedConfig = &backupsource.SealedConfig{Ciphertext: "private-test"}
	add("app/cache.db", "app/cache.db", 18)
	add("app/compose.yaml", "app", 19)
	add(images, "app", 0)
	add(images+"/index.json", "app", 11)
	add(web, "app", 30)
	add(pg, "app", 31)
	add("app/.xirang-volumes", "app", 0)
	add("app/.xirang-volumes/old", "app", 0)
	add("app/.xirang-volumes/old/PG_VERSION", "app", 17)
	return entries, plan
}

func TestSplitManifestExactDestinations(t *testing.T) {
	entries, plan := splitManifestFixture(t)
	a, err := SplitManifest(entries, plan)
	if err != nil {
		t.Fatal(err)
	}
	names := func(items []recoverytarget.Item) []string {
		var result []string
		for _, item := range items {
			result = append(result, item.Path)
		}
		return result
	}
	pg := plan.DatabaseImages[0]
	if !slices.Equal(names(a.Database), []string{"", "app", path.Dir(pg), pg, "db", "db/app.dump"}) {
		t.Fatal("database delivery includes unrelated files or omits required parents")
	}
	if !slices.Equal(names(a.Application), []string{"", "app", "app/.env", "app/.xirang-images", pg, plan.ApplicationImages[0], "app/.xirang-images/index.json", "app/.xirang-volumes", "app/cache.db", "app/compose.yaml"}) {
		t.Fatal("unexpected application delivery")
	}
	if a.Application[2].SealedConfig == nil || a.Sources["db"] != (SplitSource{"database", "db/app.dump"}) || a.Sources["sqlite"].Role != "application" {
		t.Fatal("source allocation lost")
	}
	for _, item := range a.Database {
		if item.SealedConfig != nil || item.Mode != nil || (item.Path != "" && !item.Generated) {
			t.Fatal("Y received application metadata")
		}
	}
	wire, err := json.Marshal(a)
	if err != nil || string(wire) != "{}" {
		t.Fatal("private allocation exposed")
	}
	slices.Reverse(entries)
	reordered, err := SplitManifest(entries, plan)
	if err != nil || reordered.Digest != a.Digest {
		t.Fatal("entry order changed authorization")
	}
	entries[0].Inventory.Sources[0].ID = "other"
	changed, err := SplitManifest(entries, plan)
	if err != nil || changed.Digest == a.Digest {
		t.Fatal("source identity not bound")
	}
}

func TestSplitManifestBridgeEvidenceOnlyOnApplication(t *testing.T) {
	entries, plan := splitManifestFixture(t)
	const name = "app/.xirang-images/bridge.json"
	bridge := provider.RsyncComposedEntry{RelativePath: name, SourceRoot: "app", Type: backupasset.CatalogEntryFile,
		AssetRef:      backupasset.AssetRef{RecoveryPointID: entries[0].AssetRef.RecoveryPointID, EntryID: strings.Repeat("e", 64)},
		ContentDigest: recoveryExecutionPayloadDigest(45), Size: 45, Inventory: entries[0].Inventory}
	entries = append(entries, bridge)
	for _, managed := range []bool{false, true} {
		if managed {
			source := &bridge.Inventory.Sources[0]
			source.Generated = append(source.Generated, name)
		}
		a, err := SplitManifest(entries, plan)
		if err != nil {
			t.Fatal(err)
		}
		matches := func(item recoverytarget.Item) bool { return item.Path == name }
		i := slices.IndexFunc(a.Application, matches)
		if i < 0 || a.Application[i].Generated != managed || slices.ContainsFunc(a.Database, matches) || splitTransferItems(entries, a)[bridge.AssetRef.EntryID].Placement != "application" {
			t.Fatal("bridge evidence misplaced or trusted by filename")
		}
	}
}
func TestSplitManifestRejectsAmbiguousFiles(t *testing.T) {
	for _, name := range []string{"legacy", "wrong point", "different inventory", "missing dump", "missing inventory", "missing client image", "config as image", "unmanaged tar", "duplicate dump bytes", "role mismatch", "link to retired data", "missing managed input", "untrusted PG volume"} {
		t.Run(name, func(t *testing.T) {
			e, p := splitManifestFixture(t)
			switch name {
			case "legacy":
				e[0].Inventory.Version = 1
			case "wrong point":
				e[2].AssetRef.RecoveryPointID = strings.Repeat("b", 32)
			case "different inventory":
				other := *e[2].Inventory
				e[2].Inventory = &other
			case "missing dump":
				e = slices.Delete(e, 2, 3)
			case "missing inventory":
				e = e[1:]
			case "missing client image":
				p.ApplicationImages = p.ApplicationImages[:1]
			case "config as image":
				p.DatabaseImages = []string{"app/.env"}
				p.ApplicationImages = append(p.ApplicationImages, "app/.env")
			case "unmanaged tar":
				e[0].Inventory.Sources[0].Generated = slices.Delete(e[0].Inventory.Sources[0].Generated, 3, 4)
			case "duplicate dump bytes":
				e[6].ContentDigest = e[2].ContentDigest
				e[6].Size = e[2].Size
			case "role mismatch":
				e[2].ContentDigest = strings.Repeat("c", 64)
			case "link to retired data":
				e[6].Type = backupasset.CatalogEntrySymlink
				e[6].Size = 0
				e[6].ContentDigest = ""
				e[6].LinkTarget = ".xirang-volumes/old/PG_VERSION"
			case "missing managed input":
				e[6].ManagedInputsMissing = true
			case "untrusted PG volume":
				p.DatabaseVolumes = []string{"app"}
			}
			if _, err := SplitManifest(e, p); err == nil {
				t.Fatal("unsafe split accepted")
			}
		})
	}
}
