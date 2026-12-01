package backupsource

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestCredentialReferenceReplacementIsTransactional(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared&_foreign_keys=on"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`CREATE TABLE tasks (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE app_credentials (id INTEGER PRIMARY KEY, type TEXT NOT NULL)`,
		`CREATE TABLE task_backup_source_credentials (task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, credential_id INTEGER NOT NULL REFERENCES app_credentials(id) ON DELETE RESTRICT, PRIMARY KEY(task_id, credential_id))`,
		`INSERT INTO tasks VALUES (1)`,
		`INSERT INTO app_credentials VALUES (1, 'postgres'), (2, 'mysql')`,
	} {
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	config := Config{Version: 1, Sources: []Source{{ID: "pg", Kind: KindPostgres, Database: "app", Output: "app.sql", CredentialID: 1}}}
	if err := db.Transaction(func(tx *gorm.DB) error { return SyncCredentials(tx, 1, config) }); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`DELETE FROM app_credentials WHERE id = 1`).Error; err == nil {
		t.Fatal("referenced credential deleted")
	}
	config.Sources[0].CredentialID = 2
	if err := db.Transaction(func(tx *gorm.DB) error { return SyncCredentials(tx, 1, config) }); err == nil {
		t.Fatal("accepted non-postgres credential")
	}
	var id uint
	if err := db.Raw(`SELECT credential_id FROM task_backup_source_credentials WHERE task_id = 1`).Scan(&id).Error; err != nil || id != 1 {
		t.Fatalf("old reference lost: id=%d err=%v", id, err)
	}
}
