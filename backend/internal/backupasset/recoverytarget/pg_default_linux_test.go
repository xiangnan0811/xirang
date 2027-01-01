package recoverytarget

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task/executor"
)

func testPGDefaultDatabase(t *testing.T, ctx context.Context, src *pgServer, image string, run func(context.Context, string, ...string) (string, error), sql func(*pgServer, string, string, string) string) {
	t.Helper()
	sql(src, "postgres", "postgres", `CREATE ROLE business LOGIN; CREATE ROLE jobs LOGIN; ALTER DATABASE postgres OWNER TO owner_app;
 REVOKE CONNECT ON DATABASE postgres FROM PUBLIC; GRANT CONNECT ON DATABASE postgres TO business, jobs;
 ALTER DATABASE postgres SET work_mem='7MB'; ALTER ROLE business IN DATABASE postgres SET statement_timeout='15s';
 SET ROLE owner_app; CREATE TABLE records(id integer PRIMARY KEY, body text); INSERT INTO records VALUES(1,'default-history'); GRANT SELECT, INSERT, UPDATE ON records TO business; GRANT SELECT, UPDATE ON records TO jobs;`)
	cfg := `{"version":2,"sources":[{"id":"default","kind":"postgres","node_id":1,"credential_id":1,"database":"postgres","output":"default.dump"},{"id":"selected","kind":"postgres","node_id":1,"credential_id":1,"database":"selected","output":"second.dump"}]}`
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
	if json.Unmarshal(data, &inv) != nil || len(inv.Sources) != 2 {
		t.Fatal("incomplete synthetic inventory")
	}
	req := Request{Launch: &LaunchCommand{Action: "pg_import"}}
	for _, entry := range inv.Sources {
		raw, err := backupsource.OpenSealedConfig(entry.Output, []byte(entry.PGRoleEvidence))
		if err != nil {
			t.Fatal(err)
		}
		var evidence struct {
			Digest string
			Roles  json.RawMessage
		}
		if json.Unmarshal(raw, &evidence) != nil {
			t.Fatal("invalid database metadata")
		}
		info, err := os.Stat(filepath.Join(capture.Path(), entry.Output))
		if err != nil {
			t.Fatal(err)
		}
		req.Items = append(req.Items, Item{Type: "regular", Path: entry.Output, Size: uint64(info.Size()), SHA256: evidence.Digest})
		req.Launch.PGImports = append(req.Launch.PGImports, PGImportCommand{Scope: "database", SHA256: evidence.Digest, RoleEvidence: evidence.Roles})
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
	spec := &recoverylaunch.ComposeSpec{Services: []recoverylaunch.ComposeService{
		{Name: "db", Image: "postgres:17", Restart: "unless-stopped", Copy: &recoverylaunch.ImageCopy{ID: image}},
		{Name: "web", Image: "example/web", Environment: recoverylaunch.FixedEnvironment{"PGHOST": "db", "PGUSER": "business", "PGDATABASE": "postgres", "PGPASSWORD": "synthetic-only"}},
		{Name: "other", Image: "example/other", Environment: recoverylaunch.FixedEnvironment{"PGHOST": "db", "PGUSER": "worker", "PGDATABASE": "selected", "PGPASSWORD": "synthetic-only"}},
		{Name: "worker", Image: "example/worker", Environment: recoverylaunch.FixedEnvironment{"PGHOST": "db", "PGUSER": "jobs", "PGDATABASE": "postgres", "PGPASSWORD": "jobs-only"}},
		{Name: "proxy", Image: "example/proxy", DependsOn: []string{"web"}},
	}}
	p, err := preparePGImport(req, int(dir.Fd()), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	project := "xirang-" + strings.ToLower(rand.Text())
	network := project + "_default"
	s := p.servers[0]
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		if s.id != "" {
			if _, err := run(cleanup, "", "rm", "-fv", s.id); err != nil {
				t.Error("isolated container cleanup failed")
			}
		}
		if _, err := run(cleanup, "", "network", "rm", network); err != nil {
			t.Error("isolated network cleanup failed")
		}
	})
	if status := p.run(ctx, project, func() bool { return true }); status != recoverydocker.OK {
		t.Fatalf("default database import %v", status)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if status := p.verify(canceled, project); status != recoverydocker.Unknown {
		t.Fatalf("probe loss after actual writes recorded as %v", status)
	}
	if v, err := run(ctx, "", "inspect", "--format", "{{.HostConfig.RestartPolicy.Name}}", s.id); err != nil || v != "unless-stopped" {
		t.Fatal("database restart policy lost")
	}
	if got := sql(s, pgAdmin, "postgres", `SELECT datdba::regrole,has_database_privilege('worker',oid,'CONNECT'),has_database_privilege('business',oid,'CONNECT') FROM pg_database WHERE datname='postgres';`); got != "owner_app|f|t" {
		t.Fatal("owner or default database ACL changed")
	}
	// Execute the actual client with the application's emitted environment on
	// the project's internal network, never via the database's local socket.
	client := func(idx int, query string) (string, error) {
		args := []string{"run", "--rm", "--pull=never", "--network", network, "--log-driver=none", "-i"}
		for key, value := range spec.Services[idx].Environment {
			args = append(args, "-e", key+"="+value)
		}
		args = append(args, image, "psql", "-X", "-qAt", "-w", "-v", "ON_ERROR_STOP=1", "-f", "-")
		return run(ctx, query, args...)
	}
	if got, err := client(1, `SELECT current_database(),current_user,current_setting('work_mem'),current_setting('statement_timeout'),body FROM records WHERE id=1; INSERT INTO records VALUES(2,'payload');`); err != nil || got != "postgres|business|7MB|15s|default-history" {
		t.Fatalf("default client read or insert failed %q %v", got, err)
	}
	if got, err := client(3, `UPDATE records SET body='processed' WHERE id=2 AND body='payload' RETURNING current_database(),current_user,body;`); err != nil || got != "postgres|jobs|processed" {
		t.Fatal("same-database worker could not update the web client's row as its own role")
	}
	spec.Services[3].Environment["PGPASSWORD"] = spec.Services[1].Environment["PGPASSWORD"]
	if _, err := client(3, `SELECT 1;`); err == nil {
		t.Fatal("worker accepted web credentials")
	}
	spec.Services[3].Environment["PGPASSWORD"] = "jobs-only"
	if got, err := client(2, `SELECT body FROM records WHERE id=1;`); err != nil || got != "before" {
		t.Fatal("second client reached wrong database")
	}
	spec.Services[2].Environment["PGDATABASE"] = "postgres"
	if _, err := client(2, `SELECT 1;`); err == nil {
		t.Fatal("other database user connected without CONNECT")
	}
	spec.Services[2].Environment["PGDATABASE"] = "selected"
	if _, err := run(ctx, "", "restart", s.id); err != nil || s.ready(ctx) != nil || p.verify(ctx, project) != recoverydocker.OK {
		t.Fatal("restarted database no longer verifiable")
	}
	if got, err := client(1, `UPDATE records SET body='after' WHERE id=2 AND body='processed' RETURNING body;`); err != nil || got != "after" {
		t.Fatal("default database write did not survive restart")
	}
	if got, err := client(3, `SELECT current_user,body FROM records WHERE id=2;`); err != nil || got != "jobs|after" {
		t.Fatal("worker did not reconnect to the same database after restart")
	}
	if sql(src, "postgres", "postgres", `SELECT body FROM records;`) != "default-history" || sql(src, "postgres", "selected", `SELECT body FROM records;`) != "before" {
		t.Fatal("source data changed")
	}
	sql(s, pgAdmin, "postgres", `GRANT CONNECT ON DATABASE postgres TO PUBLIC;`)
	if p.verify(ctx, project) != recoverydocker.Unknown {
		t.Fatal("ACL drift accepted before startup")
	}
}
