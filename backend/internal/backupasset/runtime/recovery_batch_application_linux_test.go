//go:build linux && followup_acceptance

package runtime

import (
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

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
	rt "xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/testutil"
)

const followupPGImage = "postgres:17-alpine"
const followupNginxImage = "nginx:1.29-alpine"

func (d followupDocker) nginxCopy() recoverylaunch.ImageCopy {
	d.t.Helper()
	var info struct {
		ID           string
		RepoDigests  []string
		Architecture string
	}
	data := d.run("", "image", "inspect", "--format", `{"ID":{{json .Id}},"RepoDigests":{{json .RepoDigests}},"Architecture":{{json .Architecture}}}`, followupNginxImage)
	mustFollowup(d.t, json.Unmarshal([]byte(data), &info))
	for _, digest := range info.RepoDigests {
		if recoverylaunch.AuxiliaryDigestMatches(followupNginxImage, digest) {
			return recoverylaunch.ImageCopy{ID: info.ID, Digest: digest, Platform: "linux/" + info.Architecture}
		}
	}
	d.t.Fatal("local Nginx repository proof unavailable")
	return recoverylaunch.ImageCopy{}
}

type followupDocker struct {
	t    *testing.T
	root string
}

func (d followupDocker) run(input string, args ...string) string {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/docker", append([]string{"--host=unix:///run/docker.sock"}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + d.root, "DOCKER_CONFIG=" + d.root}
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		d.t.Fatalf("docker %s: %v", args[0], err)
	}
	return strings.TrimSpace(string(out))
}
func (d followupDocker) clean(find, remove []string) {
	for _, id := range strings.Fields(d.run("", find...)) {
		if !validRecoveryDowngradeDigest(strings.TrimPrefix(id, "sha256:")) {
			d.t.Error("invalid fixture cleanup identity")
			continue
		}
		d.run("", append(remove, id)...)
	}
	if d.run("", find...) != "" {
		d.t.Error("residual resources for isolated fixture")
	}
}
func (d followupDocker) project(job string) {
	project := "xirang-" + job
	filter := "--filter=label=com.docker.compose.project=" + project
	containers := []string{"ps", "-aq", "--no-trunc", filter}
	networks := []string{"network", "ls", "--no-trunc", "-q", filter, "--filter=name=^" + project + "_default$"}
	if d.run("", containers...) != "" || d.run("", "network", "ls", "-q", "--filter=name=^"+project+"_default$") != "" {
		d.t.Fatal("fixture project occupied")
	}
	d.t.Cleanup(func() { d.clean(networks, []string{"network", "rm"}) })
	d.t.Cleanup(func() { d.clean(containers, []string{"rm", "-fv"}) })
}
func followupJob() string { var id [16]byte; rand.Read(id[:]); return hex.EncodeToString(id[:]) }
func mustFollowup(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Run with XIRANG_FOLLOWUP_ACCEPTANCE=1 and -tags=followup_acceptance.
// Each case uses its own unprivileged namespace, storage and Docker labels.
func TestRecoveryBatchApplicationRoundTrip(t *testing.T) {
	if os.Getenv("XIRANG_FOLLOWUP_ACCEPTANCE") != "1" {
		t.Skip("isolated Docker followup acceptance only")
	}
	if os.Getenv("XIRANG_FOLLOWUP_CHILD") == "" {
		for _, layout := range []string{"named", "empty-bind", "nginx"} {
			t.Run(layout, func(t *testing.T) { runFollowupSandbox(t, layout) })
		}
		return
	}
	tmp := os.TempDir()
	a, err := os.Stat(filepath.Join(tmp, "backup"))
	mustFollowup(t, err)
	b, err := os.Stat("/backup")
	mustFollowup(t, err)
	sock, err := os.Stat("/run/docker.sock")
	mustFollowup(t, err)
	alias, err := os.Stat("/var/run/docker.sock")
	mustFollowup(t, err)
	nets, err := os.ReadFile("/proc/net/dev")
	mustFollowup(t, err)
	if os.Geteuid() == 0 || !os.SameFile(a, b) || !os.SameFile(sock, alias) || sock.Mode()&os.ModeSocket == 0 || strings.Count(string(nets), ":") != 1 || !strings.Contains(string(nets), "lo:") {
		t.Fatal("isolated namespace, private storage and local socket required")
	}
	home := t.TempDir()
	d := followupDocker{t, home}
	for k, v := range map[string]string{"TMPDIR": home, "DOCKER_HOST": "unix:///run/docker.sock", "DOCKER_CONFIG": home, "HOME": home, "RSYNC_ALLOWED_SOURCE_PREFIXES": "", "RSYNC_ALLOWED_TARGET_PREFIXES": "", "SSH_STRICT_HOST_KEY_CHECKING": "true", "SSH_AUTO_ACCEPT_NEW_HOSTS": "true", "SSH_KNOWN_HOSTS_PATH": filepath.Join(home, "known_hosts")} {
		t.Setenv(k, v)
	}
	var key [32]byte
	rand.Read(key[:])
	t.Setenv("DATA_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(key[:]))
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	first, second := followupJob(), followupJob()
	label := "io.xirang.followup=" + first
	image := "xr-followup-" + first + ":test"
	images := []string{"image", "ls", "-a", "--no-trunc", "-q", "--filter=label=" + label}
	if d.run("", images...) != "" || d.run("", "image", "ls", "-q", "--filter=reference="+image) != "" {
		t.Fatal("image occupied")
	}
	t.Cleanup(func() { d.clean(images, []string{"image", "rm", "--no-prune"}) })
	d.run("", "image", "inspect", "--format={{.Id}}", followupPGImage)
	d.run("", "image", "import", "--change", "LABEL "+label, "--change", `ENTRYPOINT ["/client"]`, "--change", fmt.Sprintf("USER %d:%d", os.Geteuid(), os.Getegid()), filepath.Join(tmp, "client.tar"), image)
	node := testutil.StartRsyncSSHServer(t, "/usr/bin/sshd")
	conn, err := executor.DialSSHForNodePurpose(t.Context(), node, sshutil.PurposeTaskBackup)
	mustFollowup(t, err)
	conn.Close()
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	node.Name = "isolated-destination"
	node.BackupDir = "destination"
	fixture := newFollowupApplication(t, node)
	tree, shapes, original := fixture.seedApplication(d, first, image)
	nginx := os.Getenv("XIRANG_FOLLOWUP_CHILD") == "nginx"
	serviceCount := 2
	var proxy recoverylaunch.ImageCopy
	if nginx {
		serviceCount++
		proxy = d.nginxCopy()
	}
	run := func(job, tree string, entries []provider.RsyncComposedEntry) (rt.Request, *rt.LaunchResult, *rt.LaunchResult) {
		d.project(job)
		req := followupPublication(t, job, tree, entries)
		imports, err := recovery.PGImportScopes(req.Items, *entries[0].Inventory, false)
		mustFollowup(t, err)
		if len(imports) != 1 || len(imports[0].RoleEvidence) == 0 {
			t.Fatal("missing single-database ownership proof")
		}
		req.Launch.PGImports = imports
		imported := followupTargetRequest(t, req)
		if imported.Outcome != rt.Ready || imported.Launch == nil || imported.Launch.Status != recoverydocker.OK || len(imported.Launch.PGContainers) != 1 {
			t.Fatalf("isolated PG import failed: %s", imported.Outcome)
		}
		req.Launch.PGContainers = imported.Launch.PGContainers
		req.Launch.Action = "compose_up"
		started := followupTargetRequest(t, req)
		if started.Outcome != rt.Ready || started.Launch == nil || started.Launch.Status != recoverydocker.OK || len(started.Launch.ServicesEvidence) != serviceCount {
			t.Fatalf("application launch failed: %s", started.Outcome)
		}
		if d.run("", "network", "inspect", "--format={{.Internal}}", started.Launch.ServicesEvidence[0].NetworkID) != "true" {
			t.Fatal("non-isolated target")
		}
		return req, imported.Launch, started.Launch
	}
	request, imported, launched := run(first, tree, shapes)
	client := func(launch *rt.LaunchResult) string {
		for _, svc := range launch.ServicesEvidence {
			if svc.Service == "web" {
				return svc.ContainerID
			}
		}
		t.Fatal("application missing")
		return ""
	}
	proxyID := func(launch *rt.LaunchResult) string {
		for _, svc := range launch.ServicesEvidence {
			if svc.Service == "proxy" && svc.ImageID == proxy.ID && svc.RepositoryDigest == proxy.Digest && svc.Metadata != nil && svc.Metadata.Image == followupNginxImage {
				return svc.ContainerID
			}
		}
		t.Fatal("Nginx identity or authenticated repository digest missing")
		return ""
	}
	readPage := func(id, expected string) {
		if got := d.run("", "exec", id, "sh", "-ec", `for i in $(seq 1 80); do if page=$(wget -qO- http://127.0.0.1/); then printf '%s' "$page"; exit 0; fi; sleep .1; done; exit 1`); got != expected {
			t.Fatalf("Nginx returned %q", got)
		}
	}
	if nginx {
		readPage(proxyID(launched), "first-generation")
	}
	app := client(launched)
	probe := func(id, method, note, want string) {
		t.Helper()
		if got := d.run("", "exec", id, "/client", method, note); got != want {
			t.Fatalf("client %s: %q", method, got)
		}
	}
	probe(app, "GET", "history", "200 writer/app 0 history")
	t.Log("first application authenticated; PG history and SQLite baseline visible")
	next := fixture.migrate(t, original, shapes, request, imported, launched)
	if nginx {
		root := filepath.Join(request.Root, request.Name, "web")
		mustFollowup(t, os.WriteFile(filepath.Join(root, "public/index.html"), []byte("second-generation"), 0644))
		readPage(proxyID(launched), "second-generation")
		// The previous delivery is mutable. Its index must never become the
		// authority for a later point, even if the image ID is unchanged.
		mustFollowup(t, os.WriteFile(filepath.Join(root, ".xirang-images/index.json"), []byte(`{}`), 0600))
	}
	probe(app, "POST", "new", "200 writer/app 1 history,new")
	upload := filepath.Join(home, "edited")
	mustFollowup(t, os.WriteFile(upload, []byte("created-after-migration"), 0644))
	d.run("", "cp", upload, app+":/uploads/edited")
	if _, err := os.Stat(filepath.Join(request.Root, request.Name, "web/.xirang-volumes/uploads/edited")); err != nil {
		t.Fatal("live mount was not written", err)
	}
	newTree, selected := fixture.capture(t, next)
	if nginx {
		index, err := os.ReadFile(filepath.Join(newTree, "web/.xirang-images/index.json"))
		mustFollowup(t, err)
		var copies map[string]recoverylaunch.ImageCopy
		mustFollowup(t, json.Unmarshal(index, &copies))
		if copies[followupNginxImage] != proxy {
			t.Fatal("successor point lost tagged Nginx repository proof")
		}
		d.run("", "stop", "-t", "1", proxyID(launched))
		t.Log("new point preserved original Nginx digest after old index removal")
	}
	if _, err := os.Stat(filepath.Join(newTree, "store/.xirang-volumes/pgdata/stale")); !os.IsNotExist(err) {
		t.Fatal("retired PG volume recaptured")
	}
	if _, err := os.Stat(filepath.Join(newTree, "store/.xirang-images/pg-import.json")); err != nil {
		t.Fatal("PG import requirement lost", err)
	}
	t.Log("new managed point committed; selected authenticated output after migration")
	d.run("", "stop", "-t", "1", app, imported.PGContainers[0])
	mustFollowup(t, os.Rename(filepath.Join(request.Root, request.Name), filepath.Join(request.Root, "offline")))
	_, pg2, launch2 := run(second, newTree, selected)
	app2 := client(launch2)
	if nginx {
		newID := proxyID(launch2)
		if newID == proxyID(launched) {
			t.Fatal("old Nginx reused")
		}
		readPage(newID, "second-generation")
		d.run("", "restart", "-t", "1", newID)
		readPage(newID, "second-generation")
		t.Log("second Nginx instance served migrated content after independent restore and restart")
	}
	if pg2.PGContainers[0] == imported.PGContainers[0] || app == app2 {
		t.Fatal("second restore reused the first instance")
	}
	verifyVolume := func() {
		file := filepath.Join(home, followupJob())
		d.run("", "cp", app2+":/uploads/edited", file)
		raw, err := os.ReadFile(file)
		mustFollowup(t, err)
		if string(raw) != "created-after-migration" {
			t.Fatal("live volume change lost")
		}
	}
	probe(app2, "GET", "history", "200 writer/app 1 history,new")
	verifyVolume()
	probe(app2, "POST", "again", "200 writer/app 2 history,new,again")
	d.run("", "restart", pg2.PGContainers[0])
	d.run("", "restart", "-t", "1", app2)
	probe(app2, "GET", "history", "200 writer/app 2 history,new,again")
	verifyVolume()
	t.Log("second independent restore and restart preserved new PG, SQLite and volume data")
}

// The input fixture is a synthetic offline point. The database payloads come
// from native capture. Supply sealed manifests, saved images and a named-volume
// tree without requiring access to the daemon's private storage directory.
func (f *followupApplicationFixture) seedApplication(d followupDocker, job, image string) (string, []provider.RsyncComposedEntry, model.Task) {
	t := d.t
	ctx := t.Context()
	label := "io.xirang.followup.source=" + job
	filter := []string{"ps", "-aq", "--no-trunc", "--filter=label=" + label}
	if d.run("", filter...) != "" {
		t.Fatal("occupied source")
	}
	t.Cleanup(func() { d.clean(filter, []string{"rm", "-fv"}) })
	pg := d.run("", "run", "--pull=never", "-d", "--network=none", "--name=xr-source-"+job, "--label="+label, "-e", "POSTGRES_HOST_AUTH_METHOD=trust", followupPGImage)
	d.run("", "exec", pg, "sh", "-ec", `until [ "$(cat /proc/1/comm)" = postgres ] && pg_isready -q -U postgres;do sleep 0.1;done`)
	pw := rand.Text()
	d.run(`CREATE ROLE writer LOGIN PASSWORD '`+pw+`'; CREATE ROLE appowner; CREATE DATABASE app OWNER appowner;`, "exec", "-i", pg, "psql", "-XqAt", "-v", "ON_ERROR_STOP=1", "-U", "postgres")
	d.run(`SET ROLE appowner; CREATE TABLE notes(id serial PRIMARY KEY,body text); INSERT INTO notes(body) VALUES('history'); GRANT SELECT,INSERT,UPDATE ON notes TO writer; GRANT USAGE,SELECT ON SEQUENCE notes_id_seq TO writer;`, "exec", "-i", pg, "psql", "-XqAt", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "app")
	local := model.Node{Name: "offline-source", BackupDir: "source"}
	mustFollowup(t, f.db.Create(&local).Error)
	old := model.AppCredential{Name: "source-only", Type: "docker-postgres", Config: fmt.Sprintf(`{"container_name":"%s","user":"postgres"}`, pg)}
	mustFollowup(t, f.db.Create(&old).Error)
	sqlite := filepath.Join(d.root, "web", "data", "app.sqlite")
	mustFollowup(t, os.MkdirAll(filepath.Dir(sqlite), 0700))
	conn, err := sql.Open("sqlite3", sqlite)
	mustFollowup(t, err)
	_, err = conn.Exec(`PRAGMA journal_mode=WAL;CREATE TABLE accounts(id INTEGER PRIMARY KEY,name TEXT,pass TEXT,writes INTEGER);INSERT INTO accounts VALUES(1,'author','fixture',0)`)
	mustFollowup(t, err)
	cfg := backupsource.Config{Version: 2, Sources: []backupsource.Source{{NodeID: local.ID, ID: "sqlite", Kind: "sqlite", Path: sqlite, Output: "web/data/app.sqlite"}, {NodeID: local.ID, ID: "pg", Kind: "postgres", Database: "app", Output: "app.dump", CredentialID: old.ID}}}
	raw, err := backupsource.Encode(cfg)
	mustFollowup(t, err)
	capture, err := executor.PrepareComposedBackupWithNodes(ctx, model.Task{NodeID: local.ID, Node: local, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: raw}, func(context.Context, uint) (model.AppCredential, error) { return oldCredential(f, old.ID) }, nil, nil, func(context.Context, uint) (model.Node, error) { return local, nil })
	mustFollowup(t, err)
	t.Cleanup(func() {
		if err := capture.Close(); err != nil {
			t.Error(err)
		}
	})
	mustFollowup(t, conn.Close())
	d.clean(filter, []string{"rm", "-fv"})
	mustFollowup(t, os.Remove(sqlite))
	tree := capture.Path()
	var inventory backupsource.Inventory
	payload, err := os.ReadFile(filepath.Join(tree, backupsource.InventoryPath))
	mustFollowup(t, err)
	mustFollowup(t, json.Unmarshal(payload, &inventory))
	files := map[string]string{"web": "services:\n  web:\n    image: " + image + "\n    volumes: ['./data:/data','uploads:/uploads']\n    environment:\n      PGHOST: db\n      PGUSER: writer\n      PGDATABASE: app\n      PGPASSWORD: " + pw + "\nvolumes:\n  uploads: {}\n", "store": "services:\n  db:\n    image: " + followupPGImage + "\n    volumes: ['pgdata:/var/lib/postgresql/data']\n    environment:\n      POSTGRES_PASSWORD: " + rand.Text() + "\nvolumes:\n  pgdata: {}\n"}
	nginx := os.Getenv("XIRANG_FOLLOWUP_CHILD") == "nginx"
	if nginx {
		files["web"] = strings.Replace(files["web"], "\nvolumes:\n", "\n  proxy:\n    image: "+followupNginxImage+"\n    volumes: ['./public:/usr/share/nginx/html:ro']\nvolumes:\n", 1)
		mustFollowup(t, os.Mkdir(filepath.Join(tree, "web/public"), 0755))
		mustFollowup(t, os.WriteFile(filepath.Join(tree, "web/public/index.html"), []byte("first-generation"), 0644))
	}
	mustFollowup(t, os.MkdirAll(filepath.Join(tree, "web/.xirang-volumes/uploads"), 0700))
	mustFollowup(t, os.WriteFile(filepath.Join(tree, "web/.xirang-volumes/uploads/original"), []byte("initial"), 0600))
	if os.Getenv("XIRANG_FOLLOWUP_CHILD") == "empty-bind" {
		files["store"] = "services:\n  db:\n    image: " + followupPGImage + "\n    volumes: ['./data:/var/lib/postgresql/data']\n    environment:\n      PGDATA: /tmp/test-cluster\n      POSTGRES_PASSWORD: " + rand.Text() + "\n"
		mustFollowup(t, os.MkdirAll(filepath.Join(tree, "store/data"), 0700))
	} else {
		mustFollowup(t, os.MkdirAll(filepath.Join(tree, "store/.xirang-volumes/pgdata"), 0700))
		mustFollowup(t, os.WriteFile(filepath.Join(tree, "store/.xirang-volumes/pgdata/stale"), []byte("stale"), 0600))
	}
	for _, dir := range []string{"web", "store"} {
		ref := image
		if dir == "store" {
			ref = followupPGImage
		}
		id := d.run("", "image", "inspect", "--format={{.Id}}", ref)
		images := filepath.Join(tree, dir, ".xirang-images")
		mustFollowup(t, os.Mkdir(images, 0700))
		d.run("", "image", "save", "-o", filepath.Join(images, strings.TrimPrefix(id, "sha256:")+".tar"), id)
		copies := map[string]recoverylaunch.ImageCopy{ref: {ID: id, Platform: "linux/amd64"}}
		if dir == "web" && nginx {
			copy := d.nginxCopy()
			copies[followupNginxImage] = copy
			d.run("", "image", "save", "-o", filepath.Join(images, strings.TrimPrefix(copy.ID, "sha256:")+".tar"), copy.ID)
		}
		data, err := json.Marshal(copies)
		mustFollowup(t, err)
		mustFollowup(t, os.WriteFile(filepath.Join(images, "index.json"), data, 0600))
		manifest := dir + "/compose.yaml"
		sealed, err := backupsource.SealConfig(manifest, []byte(files[dir]))
		mustFollowup(t, err)
		mustFollowup(t, os.WriteFile(filepath.Join(tree, manifest), sealed, 0600))
		now := time.Now().UTC()
		inventory.Sources = append(inventory.Sources, backupsource.InventoryItem{Kind: "files", ID: dir, Output: dir, StartedAt: &now, CapturedAt: now, Verified: true, SealedConfigs: []string{manifest}})
		cfg.Sources = append(cfg.Sources, backupsource.Source{NodeID: local.ID, ID: dir, Kind: "files", Path: filepath.Join(d.root, dir), Output: dir})
	}
	raw, err = backupsource.Encode(cfg)
	mustFollowup(t, err)
	oldTask := model.Task{Name: "original", NodeID: local.ID, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: raw, Enabled: true, CronSpec: "@every 1h", RsyncTarget: filepath.Join(d.root, "old-repository"), Status: "success"}
	mustFollowup(t, f.db.Create(&oldTask).Error)
	mustFollowup(t, f.db.First(&oldTask, oldTask.ID).Error)
	var shapes []provider.RsyncComposedEntry
	mustFollowup(t, filepath.WalkDir(tree, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(tree, p)
		if err != nil || rel == "." || rel == backupsource.InventoryPath {
			return err
		}
		s := provider.RsyncComposedEntry{RelativePath: rel, Inventory: &inventory, Type: backupasset.CatalogEntryDirectory}
		if rel == "web/public" || rel == "web/public/index.html" {
			info, err := e.Info()
			mustFollowup(t, err)
			s.Mode = new(uint32(info.Mode().Perm()))
			s.UID = new(uint32(os.Getuid()))
			s.GID = new(uint32(os.Getgid()))
			s.MtimeNS = new(info.ModTime().UnixNano())
		}
		if !e.IsDir() {
			s.Type = backupasset.CatalogEntryFile
			in, err := os.Open(p)
			if err != nil {
				return err
			}
			h := sha256.New()
			s.Size, err = io.Copy(h, in)
			closeErr := in.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			s.ContentDigest = hex.EncodeToString(h.Sum(nil))
			if recoverylaunch.IsManifest(rel) {
				sealed, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				s.SealedConfig = &backupsource.SealedConfig{Ciphertext: string(sealed)}
			}
		}
		shapes = append(shapes, s)
		return nil
	}))
	slices.SortFunc(shapes, func(a, b provider.RsyncComposedEntry) int { return strings.Compare(a.RelativePath, b.RelativePath) })
	return tree, shapes, oldTask
}

func oldCredential(f *followupApplicationFixture, id uint) (model.AppCredential, error) {
	var c model.AppCredential
	err := f.db.First(&c, id).Error
	return c, err
}
