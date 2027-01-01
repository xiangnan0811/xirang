package recoverytarget

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/task/executor"
)

func TestPGImportMembershipBoundary(t *testing.T) {
	s := &pgServer{logins: map[string]string{"reader": "local"}, probes: []pgLogin{{"one", "reader"}}}
	d := &pgDependencies{Roots: []string{"team"}, Logins: []string{"reader", "other"}, Edges: [][]string{{"team", "sub"}, {"sub", "reader"}, {"team", "other"}}}
	a := &pgArchive{database: "one", server: s, roles: d}
	p := &preparedPGImport{servers: []*pgServer{s}, archives: []*pgArchive{a}}
	if p.planMemberships() != nil || len(a.grants) != 2 || a.grants[1].Member != "reader" {
		t.Fatal("unexpected role closure")
	}
	p.archives = append(p.archives, &pgArchive{database: "two", server: s, roles: &pgDependencies{Roots: []string{"team"}}})
	if p.planMemberships() == nil {
		t.Fatal("shared group privilege expansion accepted")
	}
	p.archives = p.archives[:1]
	d.Logins = []string{"other"}
	if p.planMemberships() == nil {
		t.Fatal("unproven login accepted")
	}
	for _, raw := range []string{`{"database":"one","roots":["pg_read_all_data"],"logins":[],"edges":[]}`, `{"database":"one","roots":[],"logins":[],"edges":[],"superuser":true}`, `{"database":"other","roots":[],"logins":[],"edges":[]}`} {
		if _, err := decodePGDependencies([]byte(raw), "one"); err == nil {
			t.Fatal("unauthorized role evidence")
		}
	}
}

// Only exercise an already cached image in two new network-disabled containers.
// No fixture DSN, host bind, published port, image pull or existing data.
func TestPGImportGroupOnlyPostgres(t *testing.T) {
	fixture := os.Getenv("TEST_COMPOSED_POSTGRES_CONTAINER")
	if testing.Short() && fixture == "" {
		t.Skip("local PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	const image = "postgres:17-alpine"
	run := func(ctx context.Context, input string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Env = composeEnvironment()
		cmd.Stdin = strings.NewReader(input)
		b, err := cmd.Output()
		return strings.TrimSpace(string(b)), err
	}
	var id string
	var err error
	if fixture != "" {
		// The CI service supplies only the pinned image identity. Neither its
		// data nor its environment is used by these disposable containers.
		id, err = run(ctx, "", "container", "inspect", "--format", "{{.Image}}", "--", fixture)
	} else {
		id, err = run(ctx, "", "image", "inspect", image, "--format", "{{.Id}}")
		if err != nil {
			t.Skip("local PostgreSQL image unavailable")
		}
	}
	if err != nil || !strings.HasPrefix(id, "sha256:") || !lowerHex(strings.TrimPrefix(id, "sha256:"), 64) {
		t.Fatal("dedicated PostgreSQL image unavailable")
	}
	start := func(user string) *pgServer {
		t.Helper()
		cid, err := run(ctx, "", "run", "--pull=never", "--network=none", "--log-driver=none", "-d", "-e", "POSTGRES_USER="+user, "-e", "POSTGRES_DB=postgres", "-e", "POSTGRES_PASSWORD="+rand.Text(), "-e", "POSTGRES_INITDB_ARGS=--auth-host=scram-sha-256 --auth-local=trust", id)
		if err != nil || !lowerHex(cid, 64) {
			t.Fatalf("isolated database startup: %v", err)
		}
		t.Cleanup(func() {
			clean, done := context.WithTimeout(context.Background(), 15*time.Second)
			defer done()
			if _, err := run(clean, "", "rm", "-fv", cid); err != nil {
				t.Errorf("remove owned database: %v", err)
			}
		})
		s := &pgServer{id: cid}
		if s.ready(ctx) != nil {
			t.Fatal("PostgreSQL not ready")
		}
		return s
	}
	sql := func(s *pgServer, user, db, query string) string {
		t.Helper()
		v, err := run(ctx, query, "exec", "-i", "-e", "PGPASSWORD=synthetic-only", s.id, "psql", "-X", "-qAt", "-w", "-v", "ON_ERROR_STOP=1", "-U", user, "-d", db, "-f", "-")
		if err != nil {
			t.Fatalf("fixture SQL failed: %v", err)
		}
		return v
	}
	src := start("postgres")
	sql(src, "postgres", "postgres", `CREATE ROLE owner_app NOLOGIN; CREATE ROLE writers NOLOGIN; CREATE ROLE team NOLOGIN; CREATE ROLE worker LOGIN; CREATE ROLE excluded NOLOGIN; CREATE ROLE excluded_login LOGIN;
 GRANT writers TO team; GRANT team TO worker WITH ADMIN OPTION; GRANT excluded TO excluded_login; GRANT excluded TO worker;
 CREATE DATABASE selected OWNER owner_app; CREATE DATABASE separate;`)
	sql(src, "postgres", "selected", `SET ROLE owner_app; CREATE TABLE records(id integer PRIMARY KEY, body text); INSERT INTO records VALUES(1,'before'); GRANT SELECT, INSERT, UPDATE ON records TO writers;`)
	sql(src, "postgres", "separate", `CREATE TABLE untouched(id integer); INSERT INTO untouched VALUES(42); GRANT SELECT ON untouched TO excluded;`)
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	cfg := `{"version":2,"sources":[{"id":"db","kind":"postgres","node_id":1,"credential_id":1,"database":"selected","output":"app.dump"}]}`
	capture, err := executor.PrepareComposedBackupWithNodes(ctx, model.Task{BackupSourcesJSON: cfg}, func(context.Context, uint) (model.AppCredential, error) {
		return model.AppCredential{Type: "docker-postgres", Config: `{"container_name":"` + src.id + `","user":"postgres"}`}, nil
	}, nil, nil, func(context.Context, uint) (model.Node, error) { return model.Node{ID: 1}, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := capture.Close(); err != nil {
			t.Error(err)
		}
	}()
	data, err := os.ReadFile(filepath.Join(capture.Path(), backupsource.InventoryPath))
	if err != nil {
		t.Fatal(err)
	}
	var inv backupsource.Inventory
	if json.Unmarshal(data, &inv) != nil || len(inv.Sources) != 1 || bytes.Contains(data, []byte("writers")) {
		t.Fatal("role metadata leaked or missing")
	}
	raw, err := backupsource.OpenConfig("app.dump", []byte(inv.Sources[0].PGRoleEvidence))
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Digest string
		Roles  json.RawMessage
	}
	if json.Unmarshal(raw, &evidence) != nil || bytes.Contains(raw, []byte("excluded")) || !bytes.Contains(raw, []byte("writers")) {
		t.Fatal("database role scope incorrect")
	}
	dump, err := os.ReadFile(filepath.Join(capture.Path(), "app.dump"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(dump)
	if evidence.Digest != hex.EncodeToString(sum[:]) {
		t.Fatal("digest mismatch")
	}
	dir, err := os.Open(capture.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := dir.Close(); err != nil {
			t.Errorf("close directory: %v", err)
		}
	}()
	req := Request{Items: []Item{{Type: "regular", Path: "app.dump", SHA256: evidence.Digest, Size: uint64(len(dump))}}, Launch: &LaunchCommand{Action: "pg_import", PGImports: []PGImportCommand{{Scope: "database", SHA256: evidence.Digest, RoleEvidence: evidence.Roles}}}}
	spec := &recoverylaunch.ComposeSpec{Services: []recoverylaunch.ComposeService{{Name: "db", Image: image}, {Name: "app", Image: "example/app", Environment: recoverylaunch.FixedEnvironment{"DATABASE_URL": "postgresql://worker:synthetic-only@db/selected"}}}}
	p, err := preparePGImport(req, int(dir.Fd()), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	target := start(pgAdmin)
	s := p.servers[0]
	s.id = target.id
	if err := p.archives[0].restore(ctx); err != nil {
		t.Fatalf("archive import: %v", err)
	}
	if s.enableLogins(ctx) != nil || s.checkLogins(ctx) != nil {
		t.Fatal("application authentication failed")
	}
	got, err := run(ctx, `SELECT body FROM records WHERE id=1; INSERT INTO records VALUES(2,'inserted'); UPDATE records SET body='after' WHERE id=2 RETURNING body;`, "exec", "-i", "-e", "PGPASSWORD=synthetic-only", s.id, "psql", "-X", "-qAt", "-w", "-v", "ON_ERROR_STOP=1", "-h", "127.0.0.1", "-U", "worker", "-d", "selected", "-f", "-")
	if err != nil || got != "before\nafter" {
		t.Fatalf("group-only read/write: %v %q", err, got)
	}
	if sql(s, pgAdmin, "postgres", `SELECT count(*) FROM pg_roles WHERE rolname IN ('excluded','excluded_login') OR (rolname IN ('worker','writers','team') AND (rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls)); SELECT count(*) FROM pg_database WHERE datname='separate'; SELECT count(*) FROM pg_auth_members WHERE member='worker'::regrole AND (admin_option OR set_option);`) != "0\n0\n0" {
		t.Fatal("unselected or administrative permissions restored")
	}
	if sql(src, "postgres", "separate", `SELECT id,has_table_privilege('excluded_login','untouched','SELECT') FROM untouched;`) != "42|t" {
		t.Fatal("unselected database changed")
	}
	testLegacyPGCluster(t, ctx, src, run, sql)
	testPGDefaultDatabase(t, ctx, src, id, run, sql)
	testSplitPGSessions(t, ctx, id, run, sql)
}
