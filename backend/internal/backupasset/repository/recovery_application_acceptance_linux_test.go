//go:build linux

package repository

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
	rt "xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	gormrepo "xirang/backend/internal/repository/gorm"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
)

// Both source projects and the point are real. The test bridges the verified
// catalog selection to the private target staging area, without claiming that
// this bridge authorizes a plan or represents a processing receipt.
func TestRecoveryApplicationAcceptance(t *testing.T) {
	if os.Getenv("XIRANG_APPLICATION_ACCEPTANCE") != "1" {
		t.Skip("requires local Docker with Compose, postgres:17-alpine and the synthetic client")
	}
	if os.Geteuid() == 0 {
		t.Fatal("run the fixture as an unprivileged user")
	}
	local, err := os.Stat("/run/docker.sock")
	alias, aliasErr := os.Stat("/var/run/docker.sock")
	if err != nil || aliasErr != nil || local.Mode()&os.ModeSocket == 0 || !os.SameFile(local, alias) {
		t.Fatal("local Docker socket required")
	}
	t.Run("direct", func(t *testing.T) { exerciseApplication(t, false) })
	t.Run("inherited", func(t *testing.T) { exerciseApplication(t, true) })
}

func exerciseApplication(t *testing.T, inherited bool) {
	home := t.TempDir()
	t.Setenv("TMPDIR", home)
	t.Setenv("DOCKER_CONFIG", home)
	t.Setenv("DOCKER_HOST", "unix:///run/docker.sock")
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	var key [32]byte
	rand.Read(key[:])
	t.Setenv("DATA_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(key[:]))
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	var nonce [16]byte
	rand.Read(nonce[:])
	job := hex.EncodeToString(nonce[:])
	project := "xirang-" + job
	t.Logf("isolated project %s", project)
	image := "xr-client-" + job + ":test"
	client := filepath.Join(home, "client.tar")
	build := exec.CommandContext(t.Context(), "go", "build", "-tags=netgo,osusergo,sqlite_omit_load_extension", "-ldflags=-linkmode external -extldflags -static", "-o", filepath.Join(home, "client"), "../../../../web/e2e/composed-sources/recovery_application_acceptance_client.go")
	build.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("client build: %s", output)
	}
	scanEnv := os.Environ()
	t.Setenv("HOME", home)
	if err := os.Chmod(filepath.Join(home, "client"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := exec.CommandContext(t.Context(), "tar", "-cf", client, "-C", home, "client").Run(); err != nil {
		t.Fatal(err)
	}
	runDocker := func(input string, args ...string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/usr/bin/docker", append([]string{"--host=unix:///run/docker.sock"}, args...)...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "DOCKER_CONFIG=" + home}
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	docker := func(input string, args ...string) string {
		t.Helper()
		out, err := runDocker(input, args...)
		if err != nil {
			t.Fatalf("docker %s for %s: %v", args[0], project, err)
		}
		return out
	}
	const pgImage = "postgres:17-alpine"
	pgID := docker("", "image", "inspect", "--format={{.Id}}", pgImage)
	if docker("", "ps", "-aq", "--filter=label=com.docker.compose.project="+project) != "" || docker("", "network", "ls", "-q", "--filter=name=^"+project+"_default$") != "" {
		t.Fatal("project already exists")
	}
	label := "io.xirang.acceptance=" + job
	if docker("", "image", "ls", "-q", "--filter=reference="+image) != "" {
		t.Fatal("source or image already exists")
	}
	owned := func(id string) bool {
		_, err := hex.DecodeString(id)
		return len(id) == 64 && err == nil
	}
	// A failed launch may have no receipt. Limit discovery to the previously
	// vacant random project, then remove only its exact Docker IDs.
	list := func() []string {
		return strings.Fields(docker("", "ps", "-aq", "--no-trunc", "--filter=label=com.docker.compose.project="+project))
	}
	// Register discovery before creation: an interrupted CLI may lose the
	// response even though the local daemon committed the new resource.
	cleanup := func(find, remove []string) {
		ids, err := runDocker("", find...)
		if err != nil {
			t.Errorf("cleanup discovery %s for %s: %v", find[0], project, err)
			return
		}
		for _, id := range strings.Fields(ids) {
			if !owned(strings.TrimPrefix(id, "sha256:")) {
				t.Errorf("invalid cleanup ID for %s", project)
				continue
			}
			if _, err := runDocker("", append(remove, id)...); err != nil {
				t.Errorf("cleanup %s for %s: %v", id, project, err)
			}
		}
	}
	t.Cleanup(func() {
		cleanup([]string{"ps", "-aq", "--no-trunc", "--filter=label=com.docker.compose.project=" + project}, []string{"rm", "-fv"})
		cleanup([]string{"network", "ls", "--no-trunc", "-q", "--filter=label=com.docker.compose.project=" + project, "--filter=name=^" + project + "_default$"}, []string{"network", "rm"})
		cleanup([]string{"image", "ls", "-a", "--no-trunc", "-q", "--filter=label=" + label}, []string{"image", "rm", "--no-prune"})
		if len(list()) > 0 || docker("", "ps", "-aq", "--filter=label="+label) != "" || docker("", "image", "ls", "-q", "--filter=reference="+image) != "" || docker("", "network", "ls", "-q", "--filter=name=^"+project+"_default$") != "" {
			t.Errorf("residual Docker resources for %s", project)
		}
	})
	created := docker("", "image", "import", "--change", "LABEL "+label, "--change", `ENTRYPOINT ["/client"]`, "--change", fmt.Sprintf("USER %d:%d", os.Geteuid(), os.Getegid()), client, image)
	password := rand.Text()
	web, store := filepath.Join(home, "web"), filepath.Join(home, "store")
	sourceProject := func(dir, service, manifest string) string {
		t.Helper()
		name := "xr-" + service + "-" + job
		path := dir
		if service == "web" {
			path = filepath.Join(dir, "data")
		}
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		config := filepath.Join(dir, "compose.yaml")
		if err := os.WriteFile(config, []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
		filter := "--filter=label=com.docker.compose.project=" + name
		if docker("", "ps", "-aq", filter) != "" || docker("", "network", "ls", "-q", "--filter=name=^"+name+"_default$") != "" {
			t.Fatal("source project occupied")
		}
		volume := name + "_pgdata"
		if service == "store" && docker("", "volume", "ls", "-q", "--filter=name=^"+volume+"$") != "" {
			t.Fatal("source volume occupied")
		}
		t.Cleanup(func() {
			cleanup([]string{"ps", "-aq", "--no-trunc", filter}, []string{"rm", "-fv"})
			cleanup([]string{"network", "ls", "--no-trunc", "-q", filter, "--filter=name=^" + name + "_default$"}, []string{"network", "rm"})
			if service == "store" {
				args := []string{"volume", "ls", "-q", filter, "--filter=name=^" + volume + "$"}
				if docker("", args...) == volume {
					docker("", "volume", "rm", volume)
				}
				if docker("", args...) != "" {
					t.Errorf("residual volume for %s", name)
				}
			}
		})
		docker("", "compose", "-p", name, "--env-file", "/dev/null", "-f", config, "create", "--pull", "never", "--no-build")
		id := docker("", "ps", "-aq", "--no-trunc", filter)
		if !owned(id) {
			t.Fatal("source project missing")
		}
		return id
	}
	// Register the database first: cleanup runs in reverse order and the web
	// service also uses this project's network while the source is online.
	source := sourceProject(store, "store", "services:\n  db:\n    image: "+pgImage+"\n    volumes: ['pgdata:/var/lib/postgresql/data']\n    environment:\n      POSTGRES_PASSWORD: "+rand.Text()+"\nvolumes:\n  pgdata: {}\n")
	webID := sourceProject(web, "web", "services:\n  web:\n    image: "+image+"\n    volumes: ['./data:/data']\n    environment:\n      PGHOST: db\n      PGUSER: writer\n      PGDATABASE: app\n      PGPASSWORD: "+password+"\n")
	docker("", "start", source)
	docker("", "exec", source, "sh", "-ec", `until [ "$(cat /proc/1/comm)" = postgres ] && pg_isready -q -U postgres; do sleep 0.1; done; test "$PGDATA" = /var/lib/postgresql/data; test -s "$PGDATA/PG_VERSION"`)
	mount := `{{range .Mounts}}{{if eq .Destination "/var/lib/postgresql/data"}}{{.Name}}{{end}}{{end}}`
	if docker("", "inspect", "--format", mount, source) != "xr-store-"+job+"_pgdata" {
		t.Fatal("missing named source PGDATA")
	}
	query := func(id, role, db, statement string) string {
		return docker(statement, "exec", "-i", id, "psql", "-XqAt", "-v", "ON_ERROR_STOP=1", "-U", role, "-d", db)
	}
	query(source, "postgres", "postgres", `CREATE ROLE writer LOGIN PASSWORD '`+password+`'; CREATE ROLE appowner; CREATE DATABASE app OWNER appowner; CREATE DATABASE unrelated;`)
	grantee := "writer"
	if inherited {
		query(source, "postgres", "postgres", `CREATE ROLE editors; GRANT editors TO writer;`)
		grantee = "editors"
	}
	query(source, "postgres", "app", `SET ROLE appowner; CREATE TABLE notes(id serial PRIMARY KEY,body text); INSERT INTO notes(body) VALUES('history'); GRANT SELECT, INSERT, UPDATE ON notes TO `+grantee+`; GRANT USAGE ON SEQUENCE notes_id_seq TO `+grantee+`;`)
	query(source, "postgres", "unrelated", `CREATE ROLE observer LOGIN; CREATE ROLE observers; GRANT observers TO observer; CREATE TABLE sentinel(value text); INSERT INTO sentinel VALUES('unchanged'); GRANT SELECT ON sentinel TO observers;`)
	checkOther := func() {
		if query(source, "observer", "unrelated", `SELECT value,pg_get_userbyid(relowner),has_table_privilege('observer','sentinel','INSERT'),has_table_privilege('writer','sentinel','SELECT') FROM sentinel,pg_class WHERE oid='sentinel'::regclass;`) != "unchanged|postgres|f|f" {
			t.Fatal("shared database data, owner or grants changed")
		}
	}
	checkOther()
	live := filepath.Join(web, "data", "app.sqlite")
	db, err := sql.Open("sqlite3", live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE accounts(id INTEGER PRIMARY KEY,name TEXT,pass TEXT,writes INTEGER); INSERT INTO accounts VALUES (1,'author','fixture',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(live + "-wal"); err != nil {
		t.Fatal(err)
	}
	docker("", "network", "connect", "xr-store-"+job+"_default", webID)
	docker("", "start", webID)
	if got := docker("", "exec", webID, "/client", "GET", "history"); got != "200 writer/app 0 history" {
		t.Fatalf("source login: %s", got)
	}
	sourcePlatforms := map[string]string{}
	for service, id := range map[string]string{"web": created, "db": pgID} {
		sourcePlatforms[service] = docker("", "image", "inspect", "--format={{.Os}}/{{.Architecture}}", id)
	}
	point := publishApplication(t, home, web, store, live, source)
	checkOther()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	docker("", "stop", source)
	docker("", "rm", "-fv", webID)
	if docker("", "inspect", "--format={{.State.Running}}", source) != "false" {
		t.Fatal("source still running")
	}
	for _, dir := range []string{web, store} {
		if err := os.Rename(dir, dir+"-offline"); err != nil {
			t.Fatal(err)
		}
	}
	docker("", "image", "rm", "--no-prune", created)
	if docker("", "image", "ls", "-aq", "--filter=label="+label) != "" {
		t.Fatal("source image still available")
	}
	shapes := point.selection(t)
	if os.Getenv("ASSET_WORKER_IMAGE") != "" {
		name := "xr-worker-" + job
		t.Cleanup(func() {
			filter := "--filter=label=io.xirang.acceptance=" + name
			cleanup([]string{"ps", "-aq", "--no-trunc", filter, "--filter=name=^/" + name + "$"}, []string{"rm", "-fv"})
			if docker("", "ps", "-aq", filter) != "" {
				t.Errorf("scan cleanup unconfirmed for %s", name)
			}
		})
		point.scan(t, shapes, scanEnv, job)
	} else {
		t.Log("standalone repository test: no worker image selected; no scan evidence")
	}
	copies := map[string]recoverylaunch.ImageCopy{}
	for service, id := range map[string]string{"web": created, "db": pgID} {
		copies[service] = recoverylaunch.ImageCopy{ID: id, Platform: sourcePlatforms[service]}
	}
	req := applicationPublication(t, job, point.tree, shapes, copies)
	imports, err := recovery.PGImportScopes(req.Items, *shapes[0].Inventory, false)
	if err != nil || len(imports) != 1 || imports[0].Scope != "database" {
		t.Fatal("invalid single database scope")
	}
	if len(imports[0].RoleEvidence) == 0 {
		t.Fatal("missing authenticated role evidence")
	}
	req.Launch.PGImports = imports
	req.Launch.PGImports[0].Database = "unrelated"
	bad := applicationRequest(t, req)
	if bad.Launch == nil || bad.Launch.Status != recoverydocker.Rejected || len(list()) != 0 {
		t.Fatalf("wrong database was not rejected before creation: %s", bad.Outcome)
	}
	req.Launch.PGImports[0].Database = ""
	imported := applicationRequest(t, req)
	if imported.Outcome != rt.Ready || imported.Launch == nil || imported.Launch.Status != recoverydocker.OK || len(imported.Launch.PGImported) != 1 || imported.Launch.PGImported[0] != imports[0].SHA256 || len(imported.Launch.PGContainers) != 1 {
		t.Fatalf("PG import: %s (%v)", imported.Outcome, imported.Launch)
	}
	pg := imported.Launch.PGContainers[0]
	if !owned(pg) || !owned(docker("", "inspect", "--format", mount, pg)) || docker("", "inspect", "--format", "{{len .Mounts}} {{len .HostConfig.PortBindings}}", pg) != "1 0" {
		t.Fatal("expected a fresh anonymous PGDATA volume and no published ports")
	}
	if ids := list(); len(ids) != 1 || !owned(pg) || ids[0] != pg {
		t.Fatal("unexpected services before application launch")
	}
	if query(pg, "writer", "app", `SELECT count(*) FROM pg_database WHERE datname='unrelated'`) != "0" {
		t.Fatal("unselected database restored")
	}
	if query(pg, "writer", "app", `SELECT count(*) FROM pg_roles WHERE rolname IN ('observer','observers')`) != "0" {
		t.Fatal("unselected roles restored")
	}
	if query(pg, "writer", "app", `SELECT pg_get_userbyid(relowner),has_table_privilege('notes','DELETE') FROM pg_class WHERE oid='notes'::regclass`) != "appowner|f" {
		t.Fatal("owner or application grants changed")
	}
	if inherited && query(pg, "writer", "app", `SELECT pg_has_role('writer','editors','USAGE')`) != "t" {
		t.Fatal("missing inherited role")
	}
	req.Launch.Action = "compose_up"
	req.Launch.PGContainers = imported.Launch.PGContainers
	started := applicationRequest(t, req)
	if started.Outcome != rt.Ready || started.Launch == nil || started.Launch.Status != recoverydocker.OK || started.Launch.ProjectName != project || len(started.Launch.ServicesEvidence) != 2 {
		t.Fatalf("Compose launch: %s (%v)", started.Outcome, started.Launch)
	}
	var app, network string
	for _, s := range started.Launch.ServicesEvidence {
		if !owned(s.ContainerID) || !owned(s.NetworkID) || network != "" && network != s.NetworkID {
			t.Fatal("invalid service evidence")
		}
		network = s.NetworkID
		switch s.Service {
		case "web":
			if s.ImageID != created {
				t.Fatal("unexpected client image")
			}
			app = s.ContainerID
		case "db":
			if s.ContainerID != pg || s.ImageID != pgID {
				t.Fatal("database was recreated")
			}
		default:
			t.Fatal("unexpected service")
		}
	}
	if app == "" || docker("", "network", "inspect", "--format={{.Internal}}", network) != "true" {
		t.Fatal("missing client or isolated network")
	}
	probe := func(method, note, want string) {
		t.Helper()
		if got := docker("", "exec", app, "/client", method, note); got != want {
			t.Fatalf("%s %s: got %q, want %q", method, note, got, want)
		}
	}
	probe("GET", "history", "200 writer/app 0 history")
	probe("POST", "denied", "401")
	probe("POST", "new", "200 writer/app 1 history,new")
	docker("", "restart", pg)
	docker("", "restart", "--time=1", app)
	probe("GET", "history", "200 writer/app 1 history,new")
	probe("POST", "again", "200 writer/app 2 history,new,again")
	probe("PUT", "updated", "200 writer/app 3 history,new,updated")
	if err := os.Rename(store+"-offline", store); err != nil {
		t.Fatal(err)
	}
	docker("", "start", source)
	docker("", "exec", source, "sh", "-ec", `until pg_isready -q -U postgres; do sleep 0.1; done`)
	checkOther()
}

type applicationPoint struct {
	service *Service
	point   model.RecoveryPoint
	tree    string
	admin   uint
}

func publishApplication(t *testing.T, home, web, store, live, source string) applicationPoint {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	db := openProducerRetentionIntegrationDB(t, "sqlite")
	owner := model.User{Username: "acceptance", Role: "admin", PasswordHash: "disabled"}
	webNode, pgNode := model.Node{Name: "web", BackupDir: "web"}, model.Node{Name: "database", BackupDir: "store"}
	credential := model.AppCredential{Name: "test source", Type: "docker-postgres", Config: fmt.Sprintf(`{"container_name":"%s","user":"postgres"}`, source)}
	for _, v := range []any{&owner, &webNode, &pgNode, &credential} {
		if err := db.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	cfg := backupsource.Config{Version: 2, Sources: []backupsource.Source{
		{NodeID: webNode.ID, ID: "local", Kind: "sqlite", Path: live, Output: "web/data/app.sqlite"},
		{NodeID: webNode.ID, ID: "web", Kind: "files", Path: web, Output: "web", PauseWriters: true},
		{NodeID: pgNode.ID, ID: "store", Kind: "files", Path: store, Output: "store"},
		{NodeID: pgNode.ID, ID: "pg", Kind: "postgres", Database: "app", CredentialID: credential.ID, Output: "app.dump"},
	}}
	raw, err := backupsource.Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	api := task.NewTaskApiService(gormrepo.NewTaskRepository(db), gormrepo.NewNodeRepository(db), gormrepo.NewPolicyRepository(db), nil)
	input := task.CreateTaskInput{Name: "isolated application", NodeID: webNode.ID, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: raw, RsyncTarget: filepath.Join(home, "repository")}
	if _, err := api.CreateTask(ctx, input); !task.IsTaskValidationError(err) {
		t.Fatal("unconfirmed writer pause was not rejected")
	}
	// The client joins two networks. Keep it online and idle during the
	// capture instead of claiming an exclusive pause candidate.
	cfg.Sources[1].PauseWriters = false
	input.BackupSourcesJSON, err = backupsource.Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	probes := executor.ProbeComposedSourcesWithNodes(ctx, model.Task{NodeID: webNode.ID, Node: webNode, ExecutorType: input.ExecutorType, BackupSourcesJSON: input.BackupSourcesJSON}, func(ctx context.Context, id uint) (model.AppCredential, error) {
		var cred model.AppCredential
		err := db.WithContext(ctx).First(&cred, id).Error
		return cred, err
	}, func(ctx context.Context, id uint) (model.Node, error) {
		var node model.Node
		err := db.WithContext(ctx).First(&node, id).Error
		return node, err
	})
	if len(probes) != len(cfg.Sources) {
		t.Fatal("missing composed source probes")
	}
	for i, p := range probes {
		if p.ID != cfg.Sources[i].ID || p.Status != "ready" {
			t.Fatalf("preflight %s: %s", p.ID, p.Code)
		}
		if cfg.Sources[i].Kind == backupsource.KindFiles {
			d := p.Compose
			if d == nil || !d.Ready || d.Images != 1 || d.ConfigFiles != 1 || len(d.PauseCandidates) != 0 {
				t.Fatalf("incomplete or unsafe Compose discovery for %s", p.ID)
			}
		}
	}
	configured, err := api.CreateTask(ctx, input)
	if err != nil || configured.Enabled {
		t.Fatalf("task creation: %v", err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	service.keyring = backupasset.NewKeyring(db, nil)
	service.admission = &rsyncVersioningTransitioner{}
	if err := service.ActivateComposedBackup(ctx, configured.ID, composedRevision(configured), RequestContext{}); err != nil {
		t.Fatalf("activate: %v", err)
	}
	manager, publisher := composedPublicationManager(t, db, service, nil)
	if err := manager.Resume(configured.ID); err != nil {
		t.Fatal(err)
	}
	run, err := manager.TriggerManualBackup(ctx, configured.ID, owner.ID, "admin")
	if err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		var row model.TaskRun
		if err := db.First(&row, run).Error; err != nil {
			t.Fatal(err)
		}
		if row.FinishedAt != nil {
			if row.Status != model.TaskRunStatusSuccess {
				t.Fatalf("backup %s: %s", row.Status, row.LastError)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var point model.RecoveryPoint
	if err := db.Where("producing_task_run_id = ?", run).First(&point).Error; err != nil {
		t.Fatal(err)
	}
	if result, err := publisher.ProcessPoint(ctx, point.ID); err != nil || result.State != backupasset.RecoveryPointCommitted {
		t.Fatalf("commit: %s %v", result.State, err)
	}
	if err := db.First(&point, "id = ?", point.ID).Error; err != nil || !point.ComposedSource || !secure.IsEncrypted(point.EncryptedSourceNamespace) {
		t.Fatalf("namespace evidence missing: %v", err)
	}
	t.Logf("committed task %d, run %d, entries %d", configured.ID, run, point.EntryCount)
	return applicationPoint{service, point, filepath.Join(configured.RsyncTarget, "points", point.ID, "tree"), owner.ID}
}

func (p applicationPoint) selection(t *testing.T) []provider.RsyncComposedEntry {
	t.Helper()
	ctx := t.Context()
	service, point := p.service, p.point
	service.admission = &publicationAdmission{mode: publication.AdmissionManaged, generation: 1}
	if _, err := service.keyring.Ensure(ctx, backupasset.KeyDomainEntryIdentity); err != nil {
		t.Fatal(err)
	}
	lease, err := backupasset.NewLeaseService(service.db, time.Now, backupasset.LeaseConfig{Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	indexer, err := catalog.NewIndexer(catalog.IndexerDependencies{DB: service.db, Factory: service, Lease: lease, IdentityKeys: service.keyring, Now: time.Now, Config: catalog.IndexerConfig{BatchSize: 100, BuildTimeout: time.Minute, MaxEntries: 100, HeartbeatInterval: time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	gen, err := indexer.Build(ctx, catalog.BuildRequest{RepositoryID: point.RepositoryID, RecoveryPointID: point.ID})
	if err != nil {
		t.Fatalf("offline catalog: %v", err)
	}
	ownership, err := catalog.NewOwnership(service.db)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := catalog.NewService(catalog.ServiceDependencies{DB: service.db, Ownership: ownership, Cursor: catalog.NewCursorCodec(service.keyring, time.Now, time.Minute), IdentityKeys: service.keyring, Now: time.Now, ReconcileInterval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	page, err := reader.ListEntries(ctx, point.ID, catalog.AuthorizationScope{Role: "admin", UserID: p.admin}, catalog.EntryListRequest{CatalogGenerationID: gen.ID, Limit: 100})
	if err != nil || page.NextCursor != "" {
		t.Fatalf("whole point catalog: %v", err)
	}
	roots := make([]backupasset.AssetRef, 0, len(page.Items))
	for _, entry := range page.Items {
		roots = append(roots, backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: entry.EntryID})
	}
	validator, err := recovery.NewSourceValidator(service.db)
	if err != nil {
		t.Fatal(err)
	}
	sel, err := validator.FreezeSelection(ctx, recovery.SourceSelectionRequest{RepositoryID: point.RepositoryID, RecoveryPointID: point.ID, CatalogGenerationID: gen.ID, AssetRefs: roots, MaxItems: 100, TargetMode: recovery.TargetModeIsolated})
	if err != nil {
		t.Fatalf("freeze whole point: %v", err)
	}
	refs := sel.AssetRefs
	shapes, err := service.ResolveRsyncComposedSelection(ctx, provider.RsyncComposedSelectionRequest{RequesterID: p.admin, RepositoryID: point.RepositoryID, RecoveryPointID: point.ID, CatalogGenerationID: gen.ID, SelectionDigest: sel.SelectionDigest, SourceRevisionDigest: sel.SourceRevisionDigest, ManifestDigest: point.ManifestDigest, AssetRefs: refs})
	if err != nil {
		t.Fatalf("authenticated selection: %v", err)
	}
	if _, err := recovery.ValidateComposedRecoveryEntries(shapes, refs); err != nil {
		t.Fatalf("plan entries: %v", err)
	}
	if len(shapes) == 0 || shapes[0].Inventory == nil || shapes[0].Inventory.Version != 2 || len(shapes[0].Inventory.Sources) != 4 {
		t.Fatal("incomplete v2 inventory")
	}
	for _, s := range shapes[0].Inventory.Sources {
		if !s.Verified || s.StartedAt == nil || s.StartedAt.After(s.CapturedAt) {
			t.Fatal("invalid capture window")
		}
	}
	if int64(len(shapes)) != int64(point.EntryCount) {
		t.Fatalf("incomplete frozen point: %d of %d", len(shapes), point.EntryCount)
	}
	slices.SortFunc(shapes, func(a, b provider.RsyncComposedEntry) int { return strings.Compare(a.RelativePath, b.RelativePath) })
	return shapes
}

// Feed the selected files and their authenticated digests to the isolated
// scanner over stdin. No access to the checkout or credential store is mounted.
func (p applicationPoint) scan(t *testing.T, shapes []provider.RsyncComposedEntry, env []string, job string) {
	t.Helper()
	var streams []io.Reader
	for _, s := range shapes {
		if s.Type != backupasset.CatalogEntryFile {
			continue
		}
		file, err := os.Open(filepath.Join(p.tree, s.RelativePath))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := file.Close(); err != nil {
				t.Errorf("close scanner input: %v", err)
			}
		}()
		streams = append(streams, strings.NewReader(fmt.Sprintf("%d %s\n", s.Size, s.ContentDigest)), file)
	}
	count := len(streams) / 2
	cmd := exec.CommandContext(t.Context(), "bash", "../../../../web/e2e/composed-sources/recovery_application_acceptance_worker.sh", fmt.Sprint(count), job)
	cmd.Stdin = io.MultiReader(streams...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte(fmt.Sprintf("authenticated files scanned=%d\n", count))) {
		t.Fatalf("point scanner: %v: %s", err, out)
	}
	t.Logf("offline scan: %d authenticated files", count)
}

func applicationRequest(t *testing.T, req rt.Request) rt.Response {
	t.Helper()
	frame, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := rt.Serve(bytes.NewReader(frame), &out); err != nil {
		t.Fatal(err)
	}
	var result rt.Response
	if json.Unmarshal(out.Bytes(), &result) != nil {
		t.Fatal("invalid target frame")
	}
	return result
}

func applicationPublication(t *testing.T, job, tree string, shapes []provider.RsyncComposedEntry, copies map[string]recoverylaunch.ImageCopy) rt.Request {
	t.Helper()
	req := rt.Request{Version: rt.SchemaVersion, JobID: job, Operation: "inspect", Root: t.TempDir(), Name: "restored"}
	seen := applicationRequest(t, req)
	if seen.Outcome != rt.Ready || seen.Identity == nil {
		t.Fatal("target inspection failed")
	}
	req.DirectParent = &seen.Identity.Parent
	req.Operation = "create_workspace"
	req.WorkspaceMarker = []byte(rand.Text())
	if got := applicationRequest(t, req); got.Outcome != rt.Ready {
		t.Fatalf("workspace: %s", got.Outcome)
	}
	req.ExpectedWorkspaceMarkerSHA256 = fmt.Sprintf("%x", sha256.Sum256(req.WorkspaceMarker))
	req.WorkspaceMarker = nil
	req.Operation, req.Expected = "prepare", seen.Identity
	prepared := applicationRequest(t, req)
	if prepared.Outcome != rt.Prepared || prepared.PayloadIdentity == nil {
		t.Fatalf("prepare: %s", prepared.Outcome)
	}
	stage := filepath.Join(req.Root, ".xirang-guided-jobs", job, "payload")
	req.Operation, req.ExpectedPayloadIdentity = "publish", prepared.PayloadIdentity
	req.Items = []rt.Item{{Type: "directory"}}
	var entries []recoverylaunch.Entry
	for _, s := range shapes {
		item := rt.Item{Path: s.RelativePath, Mode: s.Mode, UID: s.UID, GID: s.GID, MtimeNS: s.MtimeNS, HardlinkGroup: s.HardlinkGroup, SealedConfig: s.SealedConfig}
		dst := filepath.Join(stage, item.Path)
		switch s.Type {
		case backupasset.CatalogEntryDirectory:
			item.Type = "directory"
			if err := os.Mkdir(dst, 0700); err != nil {
				t.Fatal(err)
			}
			entries = append(entries, recoverylaunch.Entry{Path: item.Path, Type: recoverylaunch.Directory})
		case backupasset.CatalogEntryFile:
			item.Type, item.SHA256, item.Size = "regular", s.ContentDigest, uint64(s.Size)
			in, err := os.Open(filepath.Join(tree, item.Path))
			if err != nil {
				t.Fatal(err)
			}
			out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				_ = in.Close()
				t.Fatal(err)
			}
			n, copyErr := io.Copy(out, in)
			closeIn, closeOut := in.Close(), out.Close()
			if copyErr != nil || closeIn != nil || closeOut != nil || n != s.Size {
				t.Fatal("incomplete staged entry")
			}
			entries = append(entries, recoverylaunch.Entry{Path: item.Path, Type: recoverylaunch.RegularFile})
		default:
			t.Fatal("unexpected entry type")
		}
		req.Items = append(req.Items, item)
	}
	preview, spec, err := recoverylaunch.CompileProjects(entries, func(name string) ([]byte, error) {
		data, err := os.ReadFile(filepath.Join(tree, name))
		if err != nil {
			return nil, err
		}
		if recoverylaunch.IsManifest(name) {
			return backupsource.OpenSealedConfig(name, data)
		}
		return data, nil
	})
	if err != nil || preview.Status != recoverylaunch.Supported || spec == nil || len(spec.Manifests) != 2 {
		t.Fatal("cross-project preview rejected")
	}
	for _, service := range spec.Services {
		want := copies[service.Name]
		if service.Copy == nil || service.Copy.Archive == "" || service.Copy.ID != want.ID || service.Copy.Platform != want.Platform {
			t.Fatal("missing or mismatched authenticated image copy")
		}
		archive, err := os.Open(filepath.Join(stage, service.Copy.Archive))
		if err != nil {
			t.Fatal(err)
		}
		valid := recoverydocker.ValidateImageCopy(archive, recoverydocker.ImageID(want.ID), want.Platform)
		if archive.Close() != nil || !valid {
			t.Fatalf("invalid %s image archive", service.Name)
		}
	}
	if err := rt.PrepareConfigPublication(&req); err != nil {
		t.Fatal(err)
	}
	published := applicationRequest(t, req)
	if published.Outcome != rt.Published || published.PublishedIdentity == nil {
		t.Fatalf("publish: %s", published.Outcome)
	}
	req.Items, err = rt.PrepareConfigLaunch(req.Items)
	if err != nil {
		t.Fatal(err)
	}
	req.Operation, req.ExpectedPublishedIdentity = "launch", published.PublishedIdentity
	req.ExpectedPayloadIdentity, req.ExpectedWorkspaceMarkerSHA256, req.Configs = nil, "", nil
	req.Launch = &rt.LaunchCommand{Action: "pg_import", ManifestSHA256: preview.ManifestSHA256}
	return req
}
