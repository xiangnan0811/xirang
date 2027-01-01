package backupsource

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMultiSourceNodesReferenceReplacement(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared&_foreign_keys=on"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE tasks (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE nodes (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE app_credentials (id INTEGER PRIMARY KEY, type TEXT NOT NULL)`,
		`CREATE TABLE task_backup_source_credentials (task_id INTEGER NOT NULL REFERENCES tasks(id), credential_id INTEGER NOT NULL REFERENCES app_credentials(id), PRIMARY KEY(task_id, credential_id))`,
		`INSERT INTO tasks VALUES (1)`,
		`INSERT INTO nodes VALUES (1), (2)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	legacy := Config{Version: 1, Sources: []Source{{Kind: KindFiles}}}
	if err := db.Transaction(func(tx *gorm.DB) error { return SyncCredentials(tx, 1, legacy) }); err != nil {
		t.Fatalf("v1 requires source node table: %v", err)
	}
	if err := db.Exec(`CREATE TABLE task_backup_source_nodes (task_id INTEGER NOT NULL REFERENCES tasks(id), node_id INTEGER NOT NULL REFERENCES nodes(id), PRIMARY KEY(task_id, node_id))`).Error; err != nil {
		t.Fatal(err)
	}
	config := Config{Version: 2, Sources: []Source{{Kind: KindFiles, NodeID: 2}, {Kind: KindFiles, NodeID: 1}, {Kind: KindFiles, NodeID: 2}}}
	if err := db.Transaction(func(tx *gorm.DB) error { return SyncCredentials(tx, 1, config) }); err != nil {
		t.Fatal(err)
	}
	assertNodes := func(want []uint) {
		t.Helper()
		var got []uint
		if err := db.Table("task_backup_source_nodes").Where("task_id = ?", 1).Order("node_id").Pluck("node_id", &got).Error; err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("nodes = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("nodes = %v, want %v", got, want)
			}
		}
	}
	assertNodes([]uint{1, 2})
	config.Sources = []Source{{Kind: KindFiles, NodeID: 1}, {Kind: KindFiles, NodeID: 999}}
	if err := db.Transaction(func(tx *gorm.DB) error { return SyncCredentials(tx, 1, config) }); err == nil {
		t.Fatal("accepted a nonexistent source node")
	}
	assertNodes([]uint{1, 2})
	if err := db.Transaction(func(tx *gorm.DB) error { return ClearNodes(tx, 1) }); err != nil {
		t.Fatal(err)
	}
	assertNodes(nil)
}
