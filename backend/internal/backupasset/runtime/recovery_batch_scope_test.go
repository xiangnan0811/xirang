package runtime

import (
	"errors"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/task"
)

func TestRecoveryBatchRebuildProtection(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	raw, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: []backupsource.Source{
		{ID: "app", Kind: "files", Path: "/old/app", Output: "app", NodeID: 1, Excludes: []string{"cache"}},
		{ID: "db", Kind: "postgres", Database: "orders", Output: "database.dump", NodeID: 2, CredentialID: 3},
		{ID: "state", Kind: "sqlite", Path: "/old/app/state.db", Output: "app/state.db", NodeID: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	sealed, err := backupsource.SealConfig("database.dump", []byte(`{"digest":"`+digest+`","roles":{"database":"orders"}}`))
	if err != nil {
		t.Fatal(err)
	}
	inv := backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{
		{ID: "app", Kind: "files", Output: "app", Verified: true, SealedConfigs: []string{"app/compose.yaml", "app/.env"}},
		{ID: "db", Kind: "postgres", Output: "database.dump", Verified: true, PGRoleEvidence: string(sealed)},
		{ID: "state", Kind: "sqlite", Output: "app/state.db", Verified: true},
	}}
	entries := []provider.RsyncComposedEntry{
		{RelativePath: "app", Type: backupasset.CatalogEntryDirectory},
		{RelativePath: "app/.env", Type: backupasset.CatalogEntryFile, SealedConfig: &backupsource.SealedConfig{}},
		{RelativePath: "app/compose.yaml", Type: backupasset.CatalogEntryFile, SealedConfig: &backupsource.SealedConfig{}},
		{RelativePath: "app/.xirang-volumes", Type: backupasset.CatalogEntryDirectory},
		{RelativePath: "app/.xirang-volumes/uploads", Type: backupasset.CatalogEntryDirectory},
		{RelativePath: "database.dump", Type: backupasset.CatalogEntryFile, ContentDigest: digest},
		{RelativePath: "app/state.db", Type: backupasset.CatalogEntryFile},
	}
	out := task.RecoveryFollowupSource{Directory: "/restored", NodeID: 12}
	out.Evidence.PGDigests = map[string][]string{"db": {digest}}
	delivery := GuidedRecoveryDeliveryView{DatabaseStatus: "imported", ProjectName: "restored", Services: []GuidedRecoveryServiceView{{Name: "db", ContainerID: strings.Repeat("b", 64)}}}
	services := []guidedPreviewService{{name: "db", containerName: "orders-db", databaseName: "orders"}}
	build := func() (followupScope, error) { return rebuildScope(raw, out, inv, entries, delivery, services) }
	mapped, err := build()
	if err != nil {
		t.Fatal(err)
	}
	files, pg, sqlite := mapped.config.Sources[0], mapped.config.Sources[1], mapped.config.Sources[2]
	if files.NodeID != 12 || files.Path != "/restored/app" || len(files.Excludes) != 1 || sqlite.NodeID != 12 || sqlite.Path != "/restored/app/state.db" || sqlite.Kind != "sqlite" || pg.NodeID != 12 || pg.Kind != "postgres" || pg.Database != "orders" || pg.Path != "" || pg.CredentialID != 3 || mapped.pgContainers[3] != "orders-db" || len(mapped.volumes["app"]) != 1 || mapped.volumes["app"][0] != ".xirang-volumes/uploads" || len(mapped.configs["app"]) != 2 {
		t.Fatal("mapped backup lost live scope")
	}
	reject := func() {
		t.Helper()
		if _, err := build(); !errors.Is(err, task.ErrFollowupScope) {
			t.Fatal("unverified scope accepted", err)
		}
	}
	out.Evidence.DatabaseNodeID = 37
	out.Evidence.DatabaseServiceIDs = map[string]string{"db": strings.Repeat("b", 64)}
	split, err := build()
	if err != nil || split.config.Sources[0].NodeID != 12 || split.config.Sources[2].NodeID != 12 || split.config.Sources[1].NodeID != 37 || split.config.Sources[1].Path != "" || split.databaseSources["db"] != "db" {
		t.Fatal("split mapping read the file archive instead of live database", err)
	}
	delete(out.Evidence.DatabaseServiceIDs, "db")
	reject()
	out.Evidence.DatabaseNodeID = 0
	out.Evidence.DatabaseServiceIDs = nil
	delivery.DatabaseStatus = "unknown"
	reject()
	delivery.DatabaseStatus = "imported"
	out.Evidence.PGDigests["db"][0] = strings.Repeat("f", 64)
	reject()
	out.Evidence.PGDigests["db"][0] = digest
	entries[5].ContentDigest = strings.Repeat("b", 64)
	reject()
	entries[5].ContentDigest = digest
	entries[1].SealedConfig = nil
	reject()
	entries[1].SealedConfig = &backupsource.SealedConfig{}
	entries = append(entries, provider.RsyncComposedEntry{RelativePath: "app/.env.production", Type: backupasset.CatalogEntryFile})
	reject()
	entries[len(entries)-1].RelativePath = "app/.xirang-postgres.sql"
	reject()
	entries = entries[:len(entries)-1]
	inv.Sources[0].Output = "other"
	reject()
	inv.Sources[0].Output = "app"
	inv.Sources = inv.Sources[:2]
	reject()
}
