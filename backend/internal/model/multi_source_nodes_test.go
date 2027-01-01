package model

import (
	"slices"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMultiSourceNodesVisibilityWithoutReferenceTable(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE tasks (id INTEGER PRIMARY KEY, node_id INTEGER NOT NULL, executor_type TEXT NOT NULL, backup_sources_json TEXT NOT NULL)`,
		`CREATE TABLE node_owners (node_id INTEGER NOT NULL, user_id INTEGER NOT NULL, PRIMARY KEY(node_id,user_id))`,
		`INSERT INTO tasks VALUES (1, 1, 'composed', '{"version":1,"sources":[{"id":"files","kind":"files","path":"/srv/a","output":"a"}]}')`,
		`INSERT INTO tasks VALUES (2, 1, 'composed', '{"version":2,"sources":[{"id":"files","kind":"files","node_id":2,"path":"/srv/b","output":"b"}]}')`,
		`INSERT INTO tasks VALUES (3, 1, 'composed', 'broken')`,
		`INSERT INTO node_owners VALUES (1, 7)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	hidden, err := TaskIDsWithUnownedSources(db, []uint{1})
	if err != nil || len(hidden) != 2 || !slices.Contains(hidden, uint(2)) || !slices.Contains(hidden, uint(3)) {
		t.Fatalf("hidden=%v err=%v", hidden, err)
	}
	var first uint
	if err := db.Table("tasks").Where("node_id IN ? AND id NOT IN ?", []uint{1}, hidden).Order("id DESC").Limit(1).Pluck("id", &first).Error; err != nil || first != 1 {
		t.Fatalf("filtered page first=%d err=%v", first, err)
	}
	var multi Task
	if err := db.Select("id", "node_id", "executor_type", "backup_sources_json").First(&multi, 2).Error; err != nil {
		t.Fatal(err)
	}
	allowed, err := TaskNodesOwned(db, multi, 7, false)
	if err != nil || allowed {
		t.Fatalf("partial ownership allowed=%v err=%v", allowed, err)
	}
	if err := db.Exec(`INSERT INTO node_owners VALUES (2, 7)`).Error; err != nil {
		t.Fatal(err)
	}
	allowed, err = TaskNodesOwned(db, multi, 7, false)
	if err != nil || !allowed {
		t.Fatalf("complete ownership allowed=%v err=%v", allowed, err)
	}
}
