//go:build linux

package handlers

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/testutil"
)

func TestComposedDockerPreflightEvidence(t *testing.T) {
	if os.Getenv("XIRANG_COMPOSED_LOCAL_DOCKER_TEST") != "1" {
		t.Skip("requires a local Docker socket and cached alpine:3.22")
	}
	local, err := os.Stat("/run/docker.sock")
	alias, aliasErr := os.Stat("/var/run/docker.sock")
	if err != nil || aliasErr != nil || local.Mode()&os.ModeSocket == 0 || !os.SameFile(local, alias) {
		t.Fatal("local Docker socket unavailable")
	}
	for _, key := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "RSYNC_ALLOWED_SOURCE_PREFIXES", "RSYNC_ALLOWED_TARGET_PREFIXES", "DATA_ENCRYPTION_KEY"} {
		t.Setenv(key, "")
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	docker := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", append([]string{"--host=unix:///run/docker.sock"}, args...)...).Output()
		if err != nil {
			t.Fatalf("isolated docker %s: %v", args[0], err)
		}
		return strings.TrimSpace(string(out))
	}
	root := t.TempDir()
	var token [12]byte
	rand.Read(token[:])
	name := "xirang-preflight-" + hex.EncodeToString(token[:])
	manifest := filepath.Join(root, "compose.yaml")
	env := filepath.Join(root, "settings.env")
	for _, dir := range []string{"data", "other"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(manifest, []byte(`services:
  app:
    image: alpine:3.22
    env_file: [settings.env]
    volumes: ["./data:/data"]
  worker:
    image: alpine:3.22
    volumes: ["./other:/other"]
`), 0600); err != nil {
		t.Fatal(err)
	}
	const canary = "disposable-canary-not-a-secret"
	if err = os.WriteFile(env, []byte("TEST_ONLY="+canary+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	imageBytes, err := strconv.ParseInt(docker("image", "inspect", "--format", "{{.Size}}", "alpine:3.22"), 10, 64)
	if err != nil || imageBytes <= 0 {
		t.Fatal("missing cached image size")
	}
	launch := func(service, dir string) (string, func()) {
		t.Helper()
		containerName := name + "-" + service
		args := []string{"create", "--pull=never", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--user=" + strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()), "--name", containerName, "--label", "com.docker.compose.project=" + name, "--label", "com.docker.compose.project.working_dir=" + root, "--label", "com.docker.compose.project.config_files=" + manifest, "--label", "com.docker.compose.service=" + service, "--mount", "type=bind,source=" + filepath.Join(root, dir) + ",target=/" + dir}
		if service == "app" {
			args = append(args, "--env-file", env)
		}
		id := docker(append(args, "alpine:3.22", "sleep", "300")...)
		if _, err = hex.DecodeString(id); len(id) != 64 || err != nil {
			t.Fatal("invalid created identity")
		}
		removed := false
		remove := func() {
			if removed {
				return
			}
			state := docker("inspect", "--type=container", "--format", "{{.Name}} {{.State.Paused}}", id)
			if state != "/"+containerName+" false" && state != "/"+containerName+" true" {
				t.Fatal("unexpected cleanup identity")
			}
			if strings.HasSuffix(state, " true") {
				docker("unpause", id)
			}
			if docker("rm", "--force", id) != id {
				t.Fatal("container cleanup unconfirmed")
			}
			removed = true
		}
		t.Cleanup(remove)
		docker("start", id)
		if docker("inspect", "--type=container", "--format", "{{.HostConfig.NetworkMode}} {{.State.Running}}", id) != "none true" {
			t.Fatal("isolated app unavailable")
		}
		return id, remove
	}
	id, removeApp := launch("app", "data")
	worker, _ := launch("worker", "other")
	paused := func(container string) bool {
		return docker("inspect", "--type=container", "--format", "{{.State.Paused}}", container) == "true"
	}
	db := openTaskHandlerTestDB(t)
	if err = db.AutoMigrate(&model.Node{}, &model.SSHKey{}, &model.Task{}, &model.Policy{}, &model.TaskRepositoryLink{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: name, BackupDir: name}
	if err = db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	cfg := backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "app", Kind: backupsource.KindFiles, NodeID: node.ID, Path: root, Output: "app"}}}
	router := gin.New()
	if err := db.Exec(`CREATE TABLE task_backup_source_credentials (task_id INTEGER NOT NULL,credential_id INTEGER NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	tasks := NewTaskHandler(db, nil)
	router.POST("/tasks/composed/preflight", NewComposedBackupHandler(tasks, nil, func() (bool, error) { return true, nil }).Preflight)
	encode := func() string {
		t.Helper()
		raw, err := backupsource.Encode(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	probe := func(wantReady bool) *executor.ComposeDiscovery {
		t.Helper()
		payload, err := json.Marshal(composedBackupPreflightRequest{NodeID: node.ID, BackupSources: json.RawMessage(encode())})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/tasks/composed/preflight", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		for _, value := range []string{root, name, id, worker, canary, "settings.env", "TEST_ONLY", "writer_ids", "config_paths", "\"encrypted\""} {
			if strings.Contains(rec.Body.String(), value) {
				t.Fatal("preflight disclosed private data or claimed completed encryption")
			}
		}
		var response struct {
			Data composedBackupPreflightResponse `json:"data"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &response) != nil || len(response.Data.Sources) != 1 || response.Data.Sources[0].Compose == nil {
			t.Fatalf("invalid preflight response (HTTP %d)", rec.Code)
		}
		src := response.Data.Sources[0]
		app := src.Compose
		if response.Data.Ready != wantReady || app.Ready != wantReady || (!wantReady && src.Code != "application_incomplete") {
			t.Fatalf("unexpected readiness, code=%s, missing=%v", src.Code, app.Missing)
		}
		if app.ImageBytes == nil || *app.ImageBytes != imageBytes || app.ImageBytesScope != "project_images" || app.ImageStatus != "copy_planned" || app.ConfigFiles != 2 || app.SecretFiles != 1 {
			t.Fatal("incorrect estimate or configuration counts")
		}
		if cfg.Sources[0].PauseWriters && (len(app.PauseCandidates) != 0 || strings.Contains(rec.Body.String(), "pause_candidates")) {
			t.Fatal("selection probe exposed candidate list")
		}
		if paused(id) || paused(worker) {
			t.Fatal("preflight paused application")
		}
		return app
	}
	blocked := probe(false)
	if blocked.EncryptionAvailable || blocked.ConfigStatus != "unavailable" || !slices.Contains(blocked.Missing, "encryption") {
		t.Fatal("missing encryption was not reported")
	}
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	ready := probe(true)
	if !ready.EncryptionAvailable || ready.ConfigStatus != "seal_planned" || len(ready.Missing) != 0 {
		t.Fatal("incorrect encryption plan")
	}
	t.Logf("preflight image_bytes=%d scope=project_images config_files=2 secret_files=1 encryption unavailable -> seal_planned", imageBytes)
	var selected string
	for _, candidate := range ready.PauseCandidates {
		if candidate.Service == "app" {
			selected = candidate.Token
		}
	}
	if len(ready.PauseCandidates) != 2 || len(selected) != 64 {
		t.Fatal("expected both independent services to be eligible")
	}
	run := func(raw string, sourceNode model.Node, wantPause, wantSuccess bool) *executor.ComposedBackupCapture {
		t.Helper()
		observedPause := false
		resolve := func(_ context.Context, n uint) (model.Node, error) {
			if n != sourceNode.ID {
				t.Fatal("wrong node")
			}
			// This resolver is called both before and during actual capture.
			observedPause = observedPause || paused(id)
			if paused(worker) {
				t.Fatal("unselected service was paused")
			}
			return sourceNode, nil
		}
		capture, err := executor.PrepareComposedBackupWithNodes(t.Context(), model.Task{NodeID: sourceNode.ID, Node: sourceNode, BackupSourcesJSON: raw}, nil, nil, nil, resolve)
		if capture != nil {
			t.Cleanup(func() {
				if err := capture.Close(); err != nil {
					t.Error(err)
				}
			})
		}
		if (err == nil) != wantSuccess || (capture != nil) != wantSuccess || observedPause != wantPause || paused(id) || paused(worker) {
			t.Fatalf("selection behavior mismatch: observed pause=%t success=%t error=%v", observedPause, capture != nil, err)
		}
		return capture
	}
	run(encode(), node, false, true)
	cfg.Sources[0].PauseWriters = true
	probe(false)
	run(encode(), node, false, false)
	cfg.Sources[0].PauseTargets = []string{selected}
	probe(true)
	otherNode := node
	otherNode.ID++
	cfg.Sources[0].NodeID = otherNode.ID
	run(encode(), otherNode, false, false)
	cfg.Sources[0].NodeID = node.ID
	saved, err := tasks.service().CreateTask(t.Context(), task.CreateTaskInput{Name: name, NodeID: node.ID, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: encode(), RsyncTarget: filepath.Join(t.TempDir(), "backup"), Enabled: new(false)})
	if err != nil {
		t.Fatal(err)
	}
	// Count actual pause requests during startup, not just the end state after
	// rollback. Forward all commands to the local daemon unchanged.
	t.Run("preflight_before_pause", func(t *testing.T) {
		cli, err := exec.LookPath("docker")
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		marker := filepath.Join(bin, "pause")
		t.Setenv("TEST_REAL_DOCKER", cli)
		t.Setenv("TEST_PAUSE_MARKER", marker)
		if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
if [ "$3" = pause ]; then echo pause >> "$TEST_PAUSE_MARKER"; fi
exec "$TEST_REAL_DOCKER" "$@"
`), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
		badDB := filepath.Join(t.TempDir(), "invalid.sqlite")
		if err := os.WriteFile(badDB, []byte("invalid database"), 0600); err != nil {
			t.Fatal(err)
		}
		if os.Geteuid() != 0 {
			for _, mode := range []string{"local", "ssh"} {
				t.Run(mode+"_unreadable_child", func(t *testing.T) {
					other := model.Node{ID: node.ID + 1}
					if mode == "ssh" {
						sshd, err := exec.LookPath("sshd")
						if err != nil {
							t.Skip("sshd unavailable")
						}
						t.Setenv("SSH_KNOWN_HOSTS_PATH", filepath.Join(t.TempDir(), "known_hosts"))
						t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
						t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
						other = testutil.StartRsyncSSHServer(t, sshd)
						other.ID = node.ID + 1
					}
					source := t.TempDir()
					if err := os.Mkdir(filepath.Join(source, "nested"), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(source, "nested", "unreadable"), []byte("data"), 0); err != nil {
						t.Fatal(err)
					}
					secondary := backupsource.Source{NodeID: other.ID, ID: "other", Kind: "files", Path: source, Output: "other"}
					additional := backupsource.Config{Version: 2, Sources: []backupsource.Source{cfg.Sources[0], secondary}}
					raw, err := backupsource.Encode(additional)
					if err != nil {
						t.Fatal(err)
					}
					reader := func(_ context.Context, n uint) (model.Node, error) {
						if n == node.ID {
							return node, nil
						}
						return other, nil
					}
					entity := model.Task{NodeID: node.ID, Node: node, BackupSourcesJSON: raw}
					probes := executor.ProbeComposedSourcesWithNodes(t.Context(), entity, nil, reader)
					if len(probes) != 2 || probes[0].Status != "ready" || probes[1].Code != "source_unavailable" {
						t.Fatal("readability failure not attributed to secondary source")
					}
					result, err := executor.PrepareComposedBackupWithNodes(t.Context(), entity, nil, nil, nil, reader)
					if result != nil {
						_ = result.Close()
						t.Fatal("incomplete point")
					}
					if err == nil || !strings.Contains(err.Error(), `"other": pre-pause check failed`) {
						t.Fatalf("unexpected failure %v", err)
					}
					if _, err = os.Stat(marker); !os.IsNotExist(err) || paused(id) || paused(worker) {
						t.Fatal("paused before checking unreadable child")
					}
				})
			}
		}
		for _, secondary := range []backupsource.Source{
			{NodeID: node.ID + 1, ID: "removed", Kind: "files", Path: filepath.Join(t.TempDir(), "missing"), Output: "other"},
			{NodeID: node.ID + 1, ID: "invalid", Kind: "sqlite", Path: badDB, Output: "snapshot.sqlite"},
			{NodeID: node.ID + 1, ID: "revoked", Kind: "postgres", CredentialID: 42, Database: "app", Output: "app.dump"},
		} {
			additional := backupsource.Config{Version: 2, Sources: []backupsource.Source{cfg.Sources[0], secondary}}
			raw, err := backupsource.Encode(additional)
			if err != nil {
				t.Fatal(err)
			}
			reader := func(_ context.Context, n uint) (model.Node, error) { return model.Node{ID: n}, nil }
			result, err := executor.PrepareComposedBackupWithNodes(t.Context(), model.Task{NodeID: node.ID, Node: node, BackupSourcesJSON: raw}, nil, nil, nil, reader)
			if result != nil {
				_ = result.Close()
				t.Fatal("unavailable source produced a point")
			}
			if err == nil || secondary.ID != "removed" && !strings.Contains(err.Error(), "pre-pause check failed") {
				t.Fatalf("unexpected outcome %s: %v", secondary.ID, err)
			}
			if _, err = os.Stat(marker); !os.IsNotExist(err) || paused(id) || paused(worker) {
				t.Fatal("healthy application paused before all sources were verified")
			}
		}
	})
	capture := run(saved.BackupSourcesJSON, node, true, true)
	if docker("inspect", "--type=container", "--format", "{{.State.Running}} {{.State.Paused}}", id) != "true false" {
		t.Fatal("capture did not restore writer")
	}
	for _, key := range []string{"app/compose.yaml", "app/settings.env"} {
		ciphertext, err := os.ReadFile(filepath.Join(capture.Path(), key))
		if err != nil {
			t.Fatal(err)
		}
		plain, err := backupsource.OpenConfig(key, ciphertext)
		original, readErr := os.ReadFile(filepath.Join(root, filepath.Base(key)))
		if err != nil || readErr != nil || bytes.Equal(ciphertext, original) || bytes.Contains(ciphertext, []byte(canary)) || !bytes.Equal(plain, original) {
			t.Fatal("config seal or round trip failed")
		}
	}
	removeApp()
	id, _ = launch("app", "data")
	probe(false)
	run(saved.BackupSourcesJSON, node, false, false)
	t.Log("default and legacy unconfirmed never paused; selected only app; changed node and replacement container rejected")
}
