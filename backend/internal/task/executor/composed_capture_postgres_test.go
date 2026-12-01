package executor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

// The explicitly configured database is only read. pg_dump and pg_restore must
// come from a compatible PostgreSQL installation on the test machine.
func TestComposedPostgresArchive(t *testing.T) {
	host := os.Getenv("XIRANG_COMPOSED_TEST_PG_HOST")
	if host == "" {
		t.Skip("PostgreSQL fixture not configured")
	}
	database := os.Getenv("XIRANG_COMPOSED_TEST_PG_DATABASE")
	user := os.Getenv("XIRANG_COMPOSED_TEST_PG_USER")
	if database == "" || user == "" {
		t.Fatal("PostgreSQL fixture requires database and user")
	}
	for _, binary := range []string{"python3", "pg_dump", "pg_restore"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s unavailable", binary)
		}
	}
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	cfg := backupsource.Config{Version: 1, Sources: []backupsource.Source{{ID: "pg", Kind: "postgres", Database: database, CredentialID: 1, Output: "database.dump"}}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	credentialConfig, err := json.Marshal(map[string]string{"host": host, "port": os.Getenv("XIRANG_COMPOSED_TEST_PG_PORT"), "user": user, "password": os.Getenv("XIRANG_COMPOSED_TEST_PG_PASSWORD")})
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(context.Context, uint) (model.AppCredential, error) {
		return model.AppCredential{Type: "postgres", Config: string(credentialConfig)}, nil
	}
	capture, err := PrepareComposedBackup(context.Background(), model.Task{BackupSourcesJSON: string(raw)}, resolve, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := capture.Close(); err != nil {
			t.Errorf("close capture: %v", err)
		}
	}()
	archive := filepath.Join(capture.Path(), "database.dump")
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Errorf("close archive: %v", err)
		}
	}()
	header := make([]byte, 5)
	if _, err = f.Read(header); err != nil || string(header) != "PGDMP" {
		t.Fatalf("invalid custom archive header %q: %v", header, err)
	}
	if err := exec.Command("pg_restore", "--list", archive).Run(); err != nil {
		t.Fatalf("archive cannot be read by pg_restore: %v", err)
	}
}

// TEST_COMPOSED_POSTGRES_CONTAINER names a disposable PostgreSQL fixture.
// The test owns only its randomly named source and restore databases.
func TestComposedCapturePostgres(t *testing.T) {
	container := os.Getenv("TEST_COMPOSED_POSTGRES_CONTAINER")
	if container == "" {
		t.Skip("Docker PostgreSQL fixture not configured")
	}
	if strings.HasPrefix(container, "-") || strings.ContainsRune(container, '\x00') {
		t.Fatal("invalid container name")
	}
	for _, binary := range []string{"docker", "python3", "rsync"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Fatalf("required fixture tool %s: %v", binary, err)
		}
	}
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	suffix := hex.EncodeToString(random[:])
	sourceDB, restoreDB := "xirang_src_"+suffix, "xirang_restore_"+suffix
	docker := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", container}, args...)...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	psql := func(database, statement string) (string, error) {
		return docker("psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", database, "-At", "-c", statement)
	}
	for _, name := range []string{sourceDB, restoreDB} {
		if out, err := psql("postgres", "CREATE DATABASE "+name); err != nil {
			t.Fatalf("create fixture database: %v: %s", err, out)
		}
		name := name
		t.Cleanup(func() {
			if out, err := psql("postgres", "DROP DATABASE "+name); err != nil {
				t.Errorf("drop fixture database %s: %v: %s", name, err, out)
			}
		})
	}
	if out, err := psql(sourceDB, "CREATE TABLE capture_fixture (value text NOT NULL); INSERT INTO capture_fixture VALUES ('restored row');"); err != nil {
		t.Fatalf("populate fixture: %v: %s", err, out)
	}
	files := t.TempDir()
	if err := os.WriteFile(filepath.Join(files, "document.txt"), []byte("captured document"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := backupsource.Config{Version: 1, Sources: []backupsource.Source{
		{ID: "files", Kind: "files", Path: files, Output: "files"},
		{ID: "postgres", Kind: "postgres", Database: sourceDB, CredentialID: 1, Output: "database.dump"},
	}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	credentialConfig, err := json.Marshal(map[string]string{"container_name": container, "user": "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(context.Context, uint) (model.AppCredential, error) {
		return model.AppCredential{Type: "docker-postgres", Config: string(credentialConfig)}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	capture, err := PrepareComposedBackup(ctx, model.Task{BackupSourcesJSON: string(raw)}, resolve, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := capture.Close(); err != nil {
			t.Errorf("close capture: %v", err)
		}
	}()
	if contents, err := os.ReadFile(filepath.Join(capture.Path(), "files", "document.txt")); err != nil || string(contents) != "captured document" {
		t.Fatalf("captured document: %q: %v", contents, err)
	}
	archive, err := os.Open(filepath.Join(capture.Path(), "database.dump"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := archive.Close(); err != nil {
			t.Errorf("close archive: %v", err)
		}
	}()
	restoreCtx, restoreCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer restoreCancel()
	restore := exec.CommandContext(restoreCtx, "docker", "exec", "-i", container, "pg_restore", "--exit-on-error", "--no-owner", "--username=postgres", "--dbname="+restoreDB)
	restore.Stdin = archive
	if out, err := restore.CombinedOutput(); err != nil {
		t.Fatalf("restore PostgreSQL archive: %v: %s", err, out)
	}
	row, err := psql(restoreDB, "SELECT value FROM capture_fixture")
	if err != nil || strings.TrimSpace(row) != "restored row" {
		t.Fatalf("restored row %q: %v", row, err)
	}
}
