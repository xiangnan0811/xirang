//go:build linux

package executor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task/testutil"
)

// These cases use only newly created, network-disabled containers and cached
// images. No Docker context, existing project or caller-supplied ID is used.
func composeVerificationDocker(t *testing.T) func(...string) string {
	t.Helper()
	if os.Getenv("XIRANG_COMPOSED_LOCAL_DOCKER_TEST") != "1" {
		t.Skip("requires isolated local Docker fixtures")
	}
	local, err := os.Stat("/run/docker.sock")
	other, err2 := os.Stat("/var/run/docker.sock")
	if err != nil || err2 != nil || local.Mode()&os.ModeSocket == 0 || !os.SameFile(local, other) {
		t.Fatal("local Docker socket unavailable")
	}
	for _, name := range []string{"DOCKER_CONTEXT", "DOCKER_HOST", "DOCKER_TLS", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "RSYNC_ALLOWED_SOURCE_PREFIXES", "RSYNC_ALLOWED_TARGET_PREFIXES", "DATA_ENCRYPTION_LEGACY_KEY"} {
		t.Setenv(name, "")
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	return func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		raw, err := exec.CommandContext(ctx, "docker", append([]string{"--host=unix:///run/docker.sock"}, args...)...).Output()
		if err != nil {
			t.Fatalf("fixture docker %s: %v", args[0], err)
		}
		return strings.TrimSpace(string(raw))
	}
}

func composeVerificationContainer(t *testing.T, docker func(...string) string, root, project, service string, args ...string) func() {
	t.Helper()
	run := []string{"run", "-d", "--pull=never", "--network=none", "--name", project + "-" + service, "--label", "com.docker.compose.project=" + project, "--label", "com.docker.compose.service=" + service, "--label", "com.docker.compose.project.working_dir=" + root, "--label", "com.docker.compose.project.config_files=" + filepath.Join(root, "compose.yaml")}
	id := docker(append(run, args...)...)
	if !composeFullID.MatchString(id) {
		t.Fatal("invalid Docker identity")
	}
	removed := false
	remove := func() {
		if removed {
			return
		}
		if docker("inspect", "--type=container", "--format", `{{index .Config.Labels "com.docker.compose.project"}} {{.HostConfig.NetworkMode}}`, id) != project+" none" {
			t.Fatal("unexpected fixture identity")
		}
		docker("rm", "-fv", id)
		removed = true
	}
	t.Cleanup(remove)
	return remove
}

func TestComposeDockerDeletedOverrides(t *testing.T) {
	docker := composeVerificationDocker(t)
	root := t.TempDir()
	project := "xr-env-" + strings.ToLower(rand.Text())
	node := model.Node{ID: 1}
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte("services:\n  web:\n    image: alpine:3.22\n    env_file: app.env\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(root, "app.env")
	write := func(body string) {
		if err := os.WriteFile(env, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	launch := func() func() {
		return composeVerificationContainer(t, docker, root, project, "web", "--env-file", env, "alpine:3.22", "/bin/sleep", "240")
	}
	const override = "/offline-override:/usr/bin:/bin"
	verify := func(ready bool) {
		t.Helper()
		app, err := DiscoverCompose(t.Context(), node, root)
		if app == nil || app.Ready != ready || (err == nil) != ready {
			t.Fatalf("unexpected readiness, want %t", ready)
		}
		raw, err := json.Marshal(app)
		if err != nil || strings.Contains(string(raw), override) || strings.Contains(string(raw), "fixture-private") || strings.Contains(string(raw), "PATH") {
			t.Fatal("environment leaked")
		}
	}
	write("PATH=" + override + "\nCUSTOM=fixture-private\n")
	remove := launch()
	verify(true)
	write("CUSTOM=fixture-private\n")
	verify(false)
	src := backupsource.Source{Kind: "files", ID: "app", Output: "app", NodeID: 1, Path: root}
	encoded, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: []backupsource.Source{src}})
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{NodeID: 1, Node: node, BackupSourcesJSON: encoded}
	nodes := func(context.Context, uint) (model.Node, error) { return node, nil }
	if results := ProbeComposedSourcesWithNodes(t.Context(), task, nil, nodes); len(results) != 1 || results[0].Code != "application_incomplete" {
		t.Fatal("deleted override passed preflight")
	}
	if capture, err := PrepareComposedBackupWithNodes(t.Context(), task, nil, nil, nil, nodes); err == nil || capture != nil {
		t.Fatal("deleted override reached capture")
	}
	write("")
	verify(false)
	remove()
	remove = launch()
	verify(true)
	remove()
	write("CUSTOM=\n")
	remove = launch()
	verify(true)
	write("")
	verify(false)
	remove()
	launch()
	verify(true)
}

func TestComposeDockerPG18Storage(t *testing.T) {
	if os.Getenv("XIRANG_COMPOSED_LOCAL_DOCKER_TEST") != "1" {
		t.Skip("requires isolated local Docker fixtures")
	}
	if os.Geteuid() == 0 {
		t.Fatal("requires non-owner SSH reader")
	}
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_KNOWN_HOSTS_PATH", filepath.Join(t.TempDir(), "known_hosts"))
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
	ssh := testutil.StartRsyncSSHServer(t, sshd)
	ssh.ID = 7
	// Enroll the temporary loopback server once, then require the pinned key
	// for both Go SSH inspection and the rsync/OpenSSH metadata reader.
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "true")
	client, err := DialSSHForNodePurpose(t.Context(), ssh, sshutil.PurposeTaskBackup)
	if err != nil {
		t.Fatal(err)
	}
	_ = client.Close()
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	for _, kind := range []string{"volume", "bind"} {
		t.Run(kind, func(t *testing.T) {
			docker := composeVerificationDocker(t)
			root := t.TempDir()
			project := "xr-pg18-" + strings.ToLower(rand.Text())
			name := project + "-db"
			data := filepath.Join(root, "data")
			mount, top, source := "./data", "", data
			if kind == "volume" {
				mount, top, source = "pgdata", "volumes:\n  pgdata: {}\n", project+"-data"
				if docker("volume", "ls", "-q", "--filter", "name=^"+source+"$") != "" {
					t.Fatal("fixture volume occupied")
				}
				docker("volume", "create", "--label", "com.docker.compose.project="+project, "--label", "com.docker.compose.volume=pgdata", source)
				t.Cleanup(func() {
					if docker("volume", "inspect", "--format", `{{index .Labels "com.docker.compose.project"}}`, source) != project {
						t.Fatal("fixture volume identity changed")
					}
					docker("volume", "rm", source)
				})
			} else {
				if err := os.Mkdir(data, 0700); err != nil {
					t.Fatal(err)
				}
				// Only the dedicated mount root must be traversable by the image's
				// postgres UID. Its parent is private to the test runner.
				if err := os.Chmod(data, 0755); err != nil {
					t.Fatal(err)
				}
				before, err := os.Lstat(data)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					after, err := os.Lstat(data)
					if err != nil || !os.SameFile(before, after) {
						t.Fatal("bind fixture replaced")
					}
					docker("run", "--rm", "--pull=never", "--network=none", "--mount", "type=bind,src="+data+",dst=/fixture", "alpine:3.22", "sh", "-ec", `if test -s /fixture/18/docker/PG_VERSION; then test "$(cat /fixture/18/docker/PG_VERSION)" = 18; rm -rf /fixture/18/docker; elif test -d /fixture/18/docker; then rmdir /fixture/18/docker; fi; if test -d /fixture/18; then rmdir /fixture/18; fi`)
				})
			}
			manifest := "services:\n  db:\n    image: postgres:18\n    env_file: pg.env\n    volumes: ['" + mount + ":/var/lib/postgresql']\n" + top
			if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			env := filepath.Join(root, "pg.env")
			if err := os.WriteFile(env, []byte("POSTGRES_PASSWORD="+rand.Text()+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			composeVerificationContainer(t, docker, root, project, "db", "--env-file", env, "--mount", "type="+kind+",src="+source+",dst="+pgParent, "postgres:18")
			id := docker("inspect", "--type=container", "--format", "{{.Id}}", name)
			docker("exec", id, "sh", "-ec", `until [ "$(cat /proc/1/comm)" = postgres ] && pg_isready -q -U postgres; do sleep 0.1; done; test "$PGDATA" = /var/lib/postgresql/18/docker; test "$(cat "$PGDATA/PG_VERSION")" = 18`)
			files := backupsource.Source{ID: "project", Output: "app", Path: root, Kind: "files", NodeID: 7}
			logical := backupsource.Source{ID: "db", Output: "db.dump", Kind: "postgres", NodeID: 7, Database: "postgres", CredentialID: 1}
			sources := []backupsource.Source{files, logical}
			resolve := func(context.Context, uint) (model.AppCredential, error) {
				return model.AppCredential{Type: "docker-postgres", Config: `{"container_name":"` + id + `","user":"postgres"}`}, nil
			}
			inspect := func(reader model.Node, ready bool) *ComposeDiscovery {
				t.Helper()
				a, err := inspectComposedApplication(t.Context(), reader, files, sources, rsyncconfinement.Policy{}, resolve)
				if (err == nil) != ready || a == nil || a.Ready != ready {
					var missing []string
					if a != nil {
						missing = a.Missing
					}
					t.Fatalf("%s: readiness wanted %v, missing %v (%v)", kind, ready, missing, err)
				}
				return a
			}
			local := model.Node{ID: 7}
			app := inspect(local, true)
			p := app.projects[""]
			if len(p.Volumes) != 0 || !slices.Equal(p.ImportedPG, []string{"db"}) || kind == "bind" && !slices.Equal(p.PGDataBindPaths, []string{"data"}) {
				t.Fatal("wrong retirement scope")
			}
			if _, err := inspectComposedApplication(t.Context(), local, files, []backupsource.Source{files}, rsyncconfinement.Policy{}, resolve); err == nil {
				t.Fatal("retired without logical source")
			}
			for _, rel := range []string{"/.foreign", "/18/other", "/18/.hidden", "/18/docker/unrelated"} {
				file := pgParent + rel
				docker("exec", id, "touch", file)
				inspect(local, false)
				docker("exec", id, "rm", file)
			}
			docker("exec", id, "ln", "-s", "absent", pgParent+"/18/link")
			inspect(local, false)
			docker("exec", id, "rm", pgParent+"/18/link")
			if kind == "bind" {
				docker("exec", id, "sh", "-ec", `chown postgres:postgres /var/lib/postgresql/18; chmod 755 /var/lib/postgresql; chmod 700 /var/lib/postgresql/18`)
				if _, err := os.ReadDir(filepath.Join(data, "18")); !os.IsPermission(err) {
					t.Fatal("version directory must be unreadable to the SSH user")
				}
				app = inspect(ssh, true)
				for _, deep := range []bool{false, true} {
					if _, err := checkComposedSource(t.Context(), model.Task{Node: ssh, NodeID: 7}, rsyncconfinement.Policy{}, files, sources, app, deep, resolve); err != nil {
						t.Fatalf("non-owner SSH preflight deep=%v: %v", deep, err)
					}
				}
				docker("exec", id, "touch", pgParent+"/18/.foreign")
				inspect(ssh, false)
				docker("exec", id, "rm", pgParent+"/18/.foreign")
				docker("exec", id, "chmod", "755", pgParent+"/18")
				inspect(ssh, true)
				docker("exec", id, "chmod", "700", pgParent+"/18")
			}
			encoded, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: sources})
			if err != nil {
				t.Fatal(err)
			}
			reader := local
			if kind == "bind" {
				reader = ssh
			}
			task := model.Task{NodeID: 7, Node: reader, BackupSourcesJSON: encoded}
			nodes := func(context.Context, uint) (model.Node, error) { return reader, nil }
			results := ProbeComposedSourcesWithNodes(t.Context(), task, resolve, nodes)
			if len(results) != 2 || results[0].Status != "ready" || results[1].Status != "ready" {
				t.Fatalf("source preflight failed: %v", results)
			}
			capture, err := PrepareComposedBackupWithNodes(t.Context(), task, resolve, nil, nil, nodes)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := capture.Close(); err != nil {
					t.Errorf("close capture: %v", err)
				}
			}()
			for _, rel := range []string{"data", ".xirang-volumes/pgdata"} {
				if _, err := os.Lstat(filepath.Join(capture.Path(), "app", rel)); !os.IsNotExist(err) {
					t.Fatal("physical data included in logical point")
				}
			}
			marker, err := os.ReadFile(filepath.Join(capture.Path(), "app/.xirang-images/pg-import.json"))
			if err != nil || string(marker) != `["db"]` {
				t.Fatal("unbound PG18 capture")
			}
			dump, err := os.ReadFile(filepath.Join(capture.Path(), "db.dump"))
			if err != nil || len(dump) < 5 || string(dump[:5]) != "PGDMP" {
				t.Fatal("expected logical PostgreSQL archive")
			}
		})
	}
}
