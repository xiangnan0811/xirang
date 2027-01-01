package recovery

import (
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/secure"
)

func TestPGImportRoleBinding(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	item := recoverytarget.Item{Type: "regular", Path: "selected.dump", SHA256: strings.Repeat("1", 64), Size: 32}
	roles := `{"database":"selected","roots":["writers"],"logins":["app"],"edges":[["writers","app"]]}`
	payload := []byte(`{"digest":"` + item.SHA256 + `","project_path":"apps/store","service":"db","roles":` + roles + `}`)
	sealed, err := backupsource.SealConfig(item.Path, payload)
	if err != nil {
		t.Fatal(err)
	}
	inv := backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{{ID: "db", Kind: "postgres", Verified: true, Output: item.Path, PGRoleEvidence: string(sealed)}, {ID: "other", Kind: "postgres", Verified: true, Output: "ignored", PGRoleEvidence: "invalid"}}}
	got, err := PGImportScopes([]recoverytarget.Item{item}, inv, false)
	if err != nil || len(got) != 1 || string(got[0].RoleEvidence) != roles || got[0].ProjectPath != "apps/store" || got[0].Service != "db" {
		t.Fatal("selected evidence not authenticated independently")
	}
	for _, bad := range []string{string(payload), string(sealed[:len(sealed)-3])} {
		inv.Sources[0].PGRoleEvidence = bad
		if _, err = PGImportScopes([]recoverytarget.Item{item}, inv, false); err != errPGRoleEvidence {
			t.Fatal("unverified role evidence accepted")
		}
	}
	inv.Sources[0].PGRoleEvidence = string(sealed)
	item.SHA256 = strings.Repeat("2", 64)
	if _, err = PGImportScopes([]recoverytarget.Item{item}, inv, false); err != errPGRoleEvidence {
		t.Fatal("role evidence reused for another dump")
	}
}

func TestPGImportScopes(t *testing.T) {
	first := recoverytarget.Item{Type: "regular", Path: "one.dump", Size: 15, SHA256: strings.Repeat("1", 64)}
	second := recoverytarget.Item{Type: "regular", Path: "two.dump", Size: 20, SHA256: strings.Repeat("2", 64)}
	cluster := recoverytarget.Item{Type: "regular", Path: "archive/.xirang-docker-postgres.sql", Size: 22, SHA256: strings.Repeat("3", 64)}
	inv := backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{{ID: "one", Kind: "postgres", Verified: true, Output: first.Path}, {ID: "two", Kind: "postgres", Verified: true, Output: second.Path}}}
	got, err := PGImportScopes([]recoverytarget.Item{second, first}, inv, false)
	if err != nil || len(got) != 2 || got[0].SHA256 != second.SHA256 || got[1].SHA256 != first.SHA256 || got[0].Scope != "database" {
		t.Fatalf("wrong binding %v %v", got, err)
	}
	selected, err := PGImportScopes([]recoverytarget.Item{first}, inv, false)
	if err != nil || len(selected) != 1 || selected[0].SHA256 != first.SHA256 {
		t.Fatal("selection expanded or rejected")
	}
	var empty backupsource.Inventory
	got, err = PGImportScopes([]recoverytarget.Item{cluster}, empty, true)
	if err != nil || len(got) != 1 || got[0].Scope != "cluster" || got[0].SHA256 != cluster.SHA256 {
		t.Fatalf("explicit cluster %v %v", got, err)
	}
	alias := first
	alias.Path = "different"
	for _, tc := range []struct {
		name      string
		items     []recoverytarget.Item
		inventory backupsource.Inventory
		cluster   bool
	}{
		{"hash ambiguity", []recoverytarget.Item{first, second, alias}, inv, false},
		{"implicit cluster", []recoverytarget.Item{cluster}, empty, false},
		{"mixed scopes", []recoverytarget.Item{first, second, cluster}, inv, true},
		{"substitution", []recoverytarget.Item{cluster}, inv, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := PGImportScopes(tc.items, tc.inventory, tc.cluster); err == nil || got != nil {
				t.Fatal("unexpected authorization")
			}
		})
	}
}
