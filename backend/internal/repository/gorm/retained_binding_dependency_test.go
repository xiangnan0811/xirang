package gorm

import (
	"encoding/json"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/repository/bindingcodec"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestRetainedBindingDependencySharedRestic(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_DATA_ENCRYPTION_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	db, err := gorm.Open(sqlite.Open("file:shared-binding-dependency?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, statement := range []string{
		`CREATE TABLE backup_repositories (id TEXT PRIMARY KEY, provider_kind TEXT, version_mode TEXT)`,
		`CREATE TABLE repository_access_bindings (id TEXT PRIMARY KEY, repository_id TEXT, binding_kind TEXT, encrypted_config TEXT, config_fingerprint TEXT, status TEXT, revoked_at DATETIME, created_at DATETIME, updated_at DATETIME)`,
		`CREATE TABLE recovery_points (id TEXT PRIMARY KEY, repository_id TEXT, semantics TEXT, state TEXT)`,
		`CREATE TABLE tasks (id INTEGER PRIMARY KEY, node_id INTEGER)`,
		`CREATE TABLE task_repository_links (repository_id TEXT, task_id INTEGER, publication_mode TEXT, unlinked_at DATETIME)`,
		`INSERT INTO backup_repositories VALUES ('repo', 'restic', 'native_snapshot')`,
		`INSERT INTO tasks VALUES (1, 10), (2, 20)`,
		`INSERT INTO task_repository_links VALUES ('repo', 1, 'native_snapshot', '2026-01-01'), ('repo', 2, 'native_snapshot', NULL)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	document := bindingcodec.Document{
		Version: bindingcodec.Version, Provider: backupasset.ProviderRestic, IdentityClass: provider.IdentityNativeRepository,
		TaskID: 1, NodeID: 10, IdentitySalt: strings.Repeat("07", provider.IdentitySaltBytes),
		Locator: "repo", Secret: "test-secret", EndpointFacts: []string{"task:1", "node:10"},
		NativeRepositoryID: strings.Repeat("a", 64), AdapterRevision: "test:v1",
	}
	payload, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	binding := model.RepositoryAccessBinding{ID: "binding", RepositoryID: "repo", BindingKind: "task", EncryptedConfig: string(payload), ConfigFingerprint: "fingerprint", Status: "active"}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	for _, state := range []backupasset.RecoveryPointState{
		backupasset.RecoveryPointPreparing, backupasset.RecoveryPointVerifying, backupasset.RecoveryPointCommitted,
		backupasset.RecoveryPointDegraded, backupasset.RecoveryPointExpiring, backupasset.RecoveryPointPurgeBlocked,
		backupasset.RecoveryPointFailed, backupasset.RecoveryPointExpired, backupasset.RecoveryPointRetired,
	} {
		t.Run(string(state), func(t *testing.T) {
			if err := db.Exec(`DELETE FROM recovery_points`).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(`INSERT INTO recovery_points VALUES (?, 'repo', 'native_snapshot', ?)`, "point", state).Error; err != nil {
				t.Fatal(err)
			}
			got, err := retainedBindingDependency(db, []uint{10})
			if err != nil {
				t.Fatal(err)
			}
			want := "point"
			if state == backupasset.RecoveryPointFailed || state == backupasset.RecoveryPointExpired || state == backupasset.RecoveryPointRetired {
				want = ""
			}
			if (got == nil) != (want == "") || (got != nil && (got.PointID != want || got.NodeID != 10 || got.TaskID != 1)) {
				t.Fatalf("state %s: got %v, want %q", state, got, want)
			}
			other, err := retainedBindingDependency(db, []uint{20})
			if err != nil || other != nil {
				t.Fatalf("unrelated node: point=%v err=%v", other, err)
			}
		})
	}
	if err := db.Exec(`UPDATE recovery_points SET state = 'committed'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE tasks SET node_id = 30 WHERE id = 1`).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := retainedBindingDependency(db, []uint{30}); err != nil || got == nil || got.PointID != "point" || got.NodeID != 30 {
		t.Fatalf("moved binding owner: point=%v err=%v", got, err)
	}
	for _, statement := range []string{
		`INSERT INTO backup_repositories VALUES ('other-repo', 'restic', 'native_snapshot')`,
		`INSERT INTO recovery_points VALUES ('other-point', 'other-repo', 'native_snapshot', 'committed')`,
		`INSERT INTO task_repository_links VALUES ('other-repo', 2, 'native_snapshot', NULL)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	invalid := model.RepositoryAccessBinding{ID: "other-binding", RepositoryID: "other-repo", BindingKind: "task", EncryptedConfig: "invalid", ConfigFingerprint: "fingerprint", Status: "active"}
	if err := db.Create(&invalid).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := retainedBindingDependency(db, []uint{30}); err != nil || got == nil || got.PointID != "point" || got.NodeID != 30 {
		t.Fatalf("unrelated malformed binding affected owner: point=%v err=%v", got, err)
	}
	if _, err := retainedBindingDependency(db, []uint{20}); err == nil {
		t.Fatal("malformed candidate binding was accepted")
	}
	if err := db.Model(&model.RepositoryAccessBinding{}).Where("id = ?", binding.ID).Update("status", "revoked").Error; err != nil {
		t.Fatal(err)
	}
	if got, err := retainedBindingDependency(db, []uint{30}); err != nil || got != nil {
		t.Fatalf("revoked binding: point=%v err=%v", got, err)
	}
}
