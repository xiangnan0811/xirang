package recoverytarget

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

func pgTestFile(t *testing.T, dir, name string, content []byte) Item {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	return Item{Type: "regular", Path: name, SHA256: hex.EncodeToString(sum[:]), Size: uint64(len(content))}
}

func pgTestHeader(db string, minor byte) []byte {
	h := []byte{'P', 'G', 'D', 'M', 'P', 1, minor, 0, 4, 8, 1, 1}
	if minor < 15 {
		h = append(h, 0, 0, 0, 0)
	}
	h = append(h, make([]byte, 35)...)
	h = append(h, 0, byte(len(db)), 0, 0, 0)
	return append(h, db...)
}

func TestPGImportBoundProject(t *testing.T) {
	dir := t.TempDir()
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("close root: %v", err)
		}
	}()
	one := pgTestFile(t, dir, "one.dump", pgTestHeader("one", 14))
	two := pgTestFile(t, dir, "two.dump", pgTestHeader("two", 16))
	req := Request{Items: []Item{one, two}, Launch: &LaunchCommand{Action: "pg_import", PGImports: []PGImportCommand{{SHA256: one.SHA256, Scope: "database"}, {SHA256: two.SHA256, Scope: "database"}}}}
	spec := &recoverylaunch.ComposeSpec{Services: []recoverylaunch.ComposeService{
		{Name: "db", Image: "postgres:17", Environment: recoverylaunch.FixedEnvironment{"POSTGRES_DB": "one", "POSTGRES_USER": "app", "POSTGRES_PASSWORD": "local-test"}, Ports: []recoverylaunch.PortBinding{{HostPort: 5432}}, Mounts: []recoverylaunch.DataMount{{Target: "/var/lib/postgresql/data"}}},
		{Name: "app", Image: "example/app", Environment: recoverylaunch.FixedEnvironment{"DATABASE_URL": "postgresql://app:local-test@db/two"}},
		{Name: "worker", Image: "example/worker", Environment: recoverylaunch.FixedEnvironment{"PGHOST": "db", "PGUSER": "app", "PGDATABASE": "one", "PGPASSWORD": "local-test"}},
	}}
	prepare := func() (*preparedPGImport, error) { return preparePGImport(req, int(root.Fd()), spec) }
	pg, err := prepare()
	if err != nil {
		t.Fatal(err)
	}
	defer pg.close()
	appConfig, err := recoverylaunch.GeneratedCompose(spec, "/isolated", "test")
	if err != nil || !bytes.Contains(appConfig, []byte("postgresql://app:local-test@db/two")) || !bytes.Contains(appConfig, []byte(`"PGHOST":"db"`)) {
		t.Fatal("generated connection differs from authenticated probe")
	}
	if len(pg.servers) != 1 || len(pg.servers[0].probes) != 2 || len(pg.servers[0].logins) != 1 || spec.Services[0].Ports != nil || spec.Services[0].Mounts != nil {
		t.Fatal("shared role or isolated storage binding lost")
	}
	reject := func(t *testing.T) {
		t.Helper()
		if p, err := prepare(); err == nil {
			p.close()
			t.Fatal("unsafe import accepted")
		} else if strings.Contains(err.Error(), "local-test") {
			t.Fatal("credential in error")
		}
	}
	req.Launch.Action = "compose_up"
	reject(t)
	req.Launch.PGContainers = []string{strings.Repeat("a", 64), strings.Repeat("b", 64)}
	reject(t)
	req.Launch.PGContainers[1] = req.Launch.PGContainers[0]
	verified, err := prepare()
	if err != nil {
		t.Fatal(err)
	}
	verified.close()
	req.Launch.PGImports[1].Database = "other"
	reject(t)
	req.Launch.PGImports[1].Database = ""
	env := spec.Services[1].Environment
	url := env["DATABASE_URL"]
	for _, value := range []string{"postgresql://app:other@db/two", "postgresql://app:local-test@db/unselected", "postgresql://app@db/two", "postgresql://app:local-test@db/two?host=other"} {
		env["DATABASE_URL"] = value
		reject(t)
	}
	env["DATABASE_URL"] = url
	for _, value := range []string{"postgresql://app:local-test@other/two", "postgresql://app:local-test@db:6450/two", "jdbc:postgresql://db/two", "postgresql://app:local-test@db/two?sslmode=prefer&sslmode=require"} {
		env["DATABASE_URL"] = value
		reject(t)
	}
	env["DATABASE_URL"] = url
	for _, key := range []string{"PGHOSTADDR", "SPRING_DATASOURCE_URL", "PGHOST", "PGSERVICE", "DB_URL"} {
		env[key] = "other"
		reject(t)
		delete(env, key)
	}
	app := spec.Services[2]
	spec.Services[2].Environment = nil
	spec.Services[2].Mounts = []recoverylaunch.DataMount{{Target: "/app/config.yaml", ReadOnly: true}}
	reject(t) // valid PG service password must not cover a missing business client
	spec.Services[2] = app
	if err := os.WriteFile(filepath.Join(dir, "two.dump"), pgTestHeader("six", 16), 0600); err != nil {
		t.Fatal(err)
	}
	reject(t)
	if pg.archives[1].stable() {
		t.Fatal("changed archive still stable")
	}
}

func TestPGImportSameDatabaseClients(t *testing.T) {
	dir := t.TempDir()
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("close root: %v", err)
		}
	}()
	item := pgTestFile(t, dir, "app.dump", pgTestHeader("shared", 16))
	req := Request{Items: []Item{item}, Launch: &LaunchCommand{Action: "pg_import", PGImports: []PGImportCommand{{SHA256: item.SHA256, Scope: "database"}}}}
	const base = `services:
  db:
    image: postgres:17
  web:
    image: example/web
    environment:
      DATABASE_URL: postgresql://business:synthetic@db/shared
  proxy:
    image: example/proxy
    depends_on: [web]
    environment:
      UPSTREAM: http://web:8080
  worker:
    image: example/jobs
`
	const login = `    environment:
      PGHOST: db
      PGDATABASE: shared
      PGUSER: jobs
      PGPASSWORD: private-test
`
	for _, tc := range []struct {
		name, worker string
		allow        bool
	}{
		{"file only without depends_on", "    volumes: ['./settings:/app/connection:ro']\n", false},
		{"directory only without depends_on", "    volumes: ['./state:/app/state']\n", false},
		{"ordinary sidecar", "    environment: {UPSTREAM: 'http://web:8080'}\n", true},
		{"explicit second client with writable data", login + "    volumes: ['./state:/app/state']\n", true},
		{"explicit second client with conflicting password", strings.Replace(login, "PGUSER: jobs", "PGUSER: business", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := []recoverylaunch.Entry{{Path: "compose.yaml", Type: recoverylaunch.RegularFile}, {Path: "settings", Type: recoverylaunch.RegularFile}, {Path: "state", Type: recoverylaunch.Directory}}
			result, spec, err := recoverylaunch.CompileProjects(entries, func(name string) ([]byte, error) {
				if name != "compose.yaml" {
					return nil, os.ErrNotExist
				}
				return []byte(base + tc.worker), nil
			})
			if err != nil || result.Status != recoverylaunch.Supported || spec == nil {
				t.Fatalf("fixture failed before client checks: %s %v", result.Status, err)
			}
			for _, action := range []string{"pg_import", "compose_up"} {
				req.Launch.Action = action
				req.Launch.PGContainers = nil
				if action == "compose_up" {
					req.Launch.PGContainers = []string{strings.Repeat("a", 64)}
				}
				p, err := preparePGImport(req, int(root.Fd()), spec)
				if p != nil {
					p.close()
				}
				if (err == nil) != tc.allow {
					t.Fatalf("%s client decision: %v", action, err)
				}
				if tc.allow {
					spec.Imported = map[string]bool{"db": true}
					cfg, err := recoverylaunch.GeneratedCompose(spec, "/private", "project")
					var got struct {
						Services map[string]struct{ Environment map[string]string }
					}
					if err != nil || json.Unmarshal(cfg, &got) != nil || got.Services["proxy"].Environment["UPSTREAM"] != "http://web:8080" || len(got.Services) != 3 {
						t.Fatal("ordinary non-database service lost from launch")
					}
				}
			}
		})
	}
}

func TestPGImportProjectIdentity(t *testing.T) {
	dir := t.TempDir()
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("close root: %v", err)
		}
	}()
	var spec recoverylaunch.ComposeSpec
	req := Request{Launch: &LaunchCommand{Action: "pg_import"}}
	for _, project := range []string{"one", "two"} {
		file := pgTestFile(t, dir, project+".dump", append(pgTestHeader("app", 16), project...))
		req.Items = append(req.Items, file)
		req.Launch.PGImports = append(req.Launch.PGImports, PGImportCommand{Scope: "database", Service: "db", ProjectPath: project, SHA256: file.SHA256, RoleEvidence: []byte(`{"database":"app","roots":["writer"],"logins":["writer"],"edges":[]}`)})
		spec.Services = append(spec.Services, recoverylaunch.ComposeService{Name: project + "-db", Image: "postgres:17", RequiresPGImport: true, ProjectDir: project, SourceName: "db"}, recoverylaunch.ComposeService{Name: project + "-web", Image: "app", ProjectDir: project, SourceName: "web", Environment: recoverylaunch.FixedEnvironment{"PGHOST": project + "-db", "PGUSER": "writer", "PGDATABASE": "app", "PGPASSWORD": project}})
	}
	raw, err := json.Marshal(req.Launch.PGImports)
	if err != nil || !validPGImportsFrame(raw, req.Launch.PGImports) {
		t.Fatal("verified source binding lost in transport")
	}
	p, err := preparePGImport(req, int(root.Fd()), &spec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	for i, a := range p.archives {
		if a.server.logins["writer"] != req.Launch.PGImports[i].ProjectPath || a.server.service.ProjectDir != req.Launch.PGImports[i].ProjectPath {
			t.Fatal("same-name projects shared a login")
		}
	}
	reject := func() {
		t.Helper()
		if bad, err := preparePGImport(req, int(root.Fd()), &spec); err == nil {
			bad.close()
			t.Fatal("ambiguous or missing service accepted")
		}
	}
	spec.Services[1].Environment["PGHOST"] = "two-db"
	reject()
	spec.Services[1].Environment["PGHOST"] = "one-db"
	req.Launch.PGImports[1].ProjectPath = "one"
	reject()
	req.Launch.PGImports = req.Launch.PGImports[:1]
	reject()
	spec.Services = spec.Services[:2]
	req.Launch.PGImports[0].ProjectPath = ""
	req.Launch.PGImports[0].Service = ""
	reject()
}

func TestPGImportDefaultMetadataBoundary(t *testing.T) {
	const ddl = "DROP DATABASE postgres;\nCREATE DATABASE postgres WITH TEMPLATE = template0;\nALTER DATABASE postgres OWNER TO app;\n\\connect postgres\n"
	if !validPGDefaultDDL([]byte(ddl)) {
		t.Fatal("default database DDL refused")
	}
	for _, bad := range []string{strings.Replace(ddl, "DROP DATABASE postgres;", "", 1), strings.Replace(ddl, "CREATE DATABASE postgres", "CREATE DATABASE other", 1), strings.Replace(ddl, "OWNER TO", "SET", 1), strings.Replace(ddl, `\connect postgres`, `\connect other`, 1)} {
		if validPGDefaultDDL([]byte(bad)) {
			t.Fatal("invalid default database DDL accepted")
		}
	}
	dir := t.TempDir()
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("close root: %v", err)
		}
	}()
	item := pgTestFile(t, dir, "default.dump", pgTestHeader("postgres", 16))
	for _, roles := range [][]byte{nil, []byte(`{"database":"postgres","roots":[],"logins":[],"edges":[]}`)} {
		if a, err := openPGArchive(int(root.Fd()), item, PGImportCommand{Scope: "database", SHA256: item.SHA256, RoleEvidence: roles}); err != errPGMembership {
			if a != nil {
				if err := a.file.Close(); err != nil {
					t.Errorf("close archive: %v", err)
				}
			}
			t.Fatal("unverified default database accepted")
		}
	}
}

func TestPGImportHistoricalBoundary(t *testing.T) {
	dir := t.TempDir()
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("close root: %v", err)
		}
	}()
	item := pgTestFile(t, dir, ".xirang-postgres.sql", []byte("--\n-- PostgreSQL database cluster dump\n--\n"))
	c := PGImportCommand{SHA256: item.SHA256, Scope: "database"}
	if a, err := openPGArchive(int(root.Fd()), item, c); err == nil {
		if err := a.file.Close(); err != nil {
			t.Errorf("close archive: %v", err)
		}
		t.Fatal("cluster imported as database")
	}
	c.Scope = "cluster"
	a, err := openPGArchive(int(root.Fd()), item, c)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.file.Close(); err != nil {
		t.Fatal("close archive:", err)
	}
	imports := []PGImportCommand{c}
	raw, err := json.Marshal(imports)
	if err != nil || !validPGImportsFrame(raw, imports) {
		t.Fatal("valid frame refused")
	}
	for _, invalid := range [][]byte{bytes.Replace(raw, []byte(`"service":""`), []byte(`"service":null`), 1), bytes.Replace(raw, []byte(`"database"`), []byte(`"password"`), 1)} {
		if validPGImportsFrame(invalid, imports) {
			t.Fatal("unexpected field accepted")
		}
	}
	if validPGImports(append(imports, PGImportCommand{SHA256: strings.Repeat("a", 64), Scope: "database"})) {
		t.Fatal("mixed scope accepted")
	}
}

func TestPGImportRoleProjection(t *testing.T) {
	roles, err := pgRoles([]byte(`ALTER DATABASE "one" OWNER TO "app";
ALTER TABLE "a"."b" OWNER TO "owner""quote";
GRANT USAGE ON SCHEMA "a" TO "other role";
ALTER DEFAULT PRIVILEGES FOR ROLE "group" IN SCHEMA "a" GRANT SELECT ON TABLES TO "reader";
REVOKE ALL ON SCHEMA "a" FROM PUBLIC;
GRANT USAGE ON SCHEMA "a" TO pg_monitor;
`))
	if err != nil || !slices.Equal(roles, []string{"app", "group", "other role", `owner"quote`, "reader"}) {
		t.Fatalf("wrong role names %v %v", roles, err)
	}
	if _, err := pgRoles([]byte(`ALTER TABLE x OWNER TO xirang_restore_admin;`)); err == nil {
		t.Fatal("bootstrap role collision")
	}
}

func TestPGImportEngineStreamIsolation(t *testing.T) {
	var result bytes.Buffer
	stream := []byte("\x02\x00\x00\x00\x00\x00\x00\x03bad\x01\x00\x00\x00\x00\x00\x00\x021\n")
	if pgStreams(bytes.NewReader(stream), &result) != nil || result.String() != "1\n" {
		t.Fatal("stderr reached connection probe")
	}
	if pgStreams(bytes.NewReader(stream[:len(stream)-1]), &result) == nil {
		t.Fatal("truncated stream accepted")
	}
}
