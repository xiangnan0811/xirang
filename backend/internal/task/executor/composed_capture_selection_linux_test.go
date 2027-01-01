package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/task/testutil"
)

func TestComposedCustomOutputMetadata(t *testing.T) {
	if os.Getenv("XIRANG_COMPOSED_LOCAL_DOCKER_TEST") != "1" {
		t.Skip("requires cached alpine:3.22 on isolated local Docker")
	}
	local, err := os.Stat("/run/docker.sock")
	alias, aliasErr := os.Stat("/var/run/docker.sock")
	if err != nil || aliasErr != nil || local.Mode()&os.ModeSocket == 0 || !os.SameFile(local, alias) {
		t.Fatal("local Docker socket unavailable")
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")
	info, err := exec.CommandContext(t.Context(), "docker", "--host=unix:///run/docker.sock", "image", "inspect", "--format", "{{.Id}} {{.Os}}/{{.Architecture}}", "alpine:3.22").Output()
	if err != nil {
		t.Fatal(err)
	}
	id, platform, ok := strings.Cut(strings.TrimSpace(string(info)), " ")
	if !ok {
		t.Fatal("missing cached image identity")
	}
	for _, output := range []string{"ordinary", "team/.xirang-volumes/app"} {
		for _, kind := range []string{"plain", "volume"} {
			t.Run(output+"/"+kind, func(t *testing.T) {
				root, workspace := t.TempDir(), t.TempDir()
				project := composeProject{Images: map[string]recoverylaunch.ImageCopy{"alpine:3.22": {ID: id, Platform: platform}}}
				manifest := "services:\n  app:\n    image: alpine:3.22\n"
				if kind == "volume" {
					manifest += "    volumes: [\"records:/data\"]\nvolumes:\n  records: {}\n"
					project.Volumes = map[string]string{"records": t.TempDir()}
					if err := os.WriteFile(filepath.Join(project.Volumes["records"], "live"), []byte("content"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				config := filepath.Join(root, "compose.yaml")
				if err := os.WriteFile(config, []byte(manifest), 0600); err != nil {
					t.Fatal(err)
				}
				src := backupsource.Source{Kind: "files", ID: "files", NodeID: 1, Path: root, Output: output}
				if _, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: []backupsource.Source{src}}); err != nil {
					t.Fatal(err)
				}
				app := &ComposeDiscovery{Ready: true, projects: map[string]composeProject{"": project}}
				task := model.Task{NodeID: 1, Node: model.Node{ID: 1}}
				b := composedBatch{projects: map[string]*ComposeDiscovery{src.ID: app}, workspace: workspace, capture: &ComposedBackupCapture{namespace: newComposedNamespaceCapture(task)}}
				target := filepath.Join(workspace, "tree", output)
				if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
					t.Fatal(err)
				}
				if err := captureComposedFiles(t.Context(), task, b.policy, src, target, workspace, nil); err != nil {
					t.Fatal(err)
				}
				item := backupsource.InventoryItem{ID: src.ID, Kind: src.Kind, Output: src.Output}
				if err := b.completeSource(t.Context(), task, src, target, &item); err != nil {
					t.Fatal(err)
				}
				verify := func() error {
					return b.verifyFileSelection(t.Context(), task, src, []backupsource.Source{src}, target, item.Fidelity)
				}
				if err := verify(); err != nil {
					t.Fatalf("stable application rejected: %v", err)
				}
				if err := os.Chmod(config, 0400); err != nil {
					t.Fatal(err)
				}
				if err := verify(); err == nil || !strings.Contains(err.Error(), "metadata changed") {
					t.Fatalf("project permission drift not rejected: %v", err)
				}
				if kind == "volume" {
					if err := os.Chmod(config, 0600); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(filepath.Join(project.Volumes["records"], "live"), 0400); err != nil {
						t.Fatal(err)
					}
					if err := verify(); err == nil || !strings.Contains(err.Error(), "volume metadata changed") {
						t.Fatalf("volume permission drift not rejected: %v", err)
					}
				}
			})
		}
	}
}

func TestComposedSelectedFileProbe(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission fixture requires an unprivileged reader")
	}
	for _, mode := range []string{"local", "ssh"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
			t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
			node := model.Node{ID: 7}
			if mode == "ssh" {
				sshd, err := exec.LookPath("sshd")
				if err != nil {
					t.Skip("sshd unavailable")
				}
				t.Setenv("SSH_KNOWN_HOSTS_PATH", filepath.Join(t.TempDir(), "known_hosts"))
				t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
				t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
				node = testutil.StartRsyncSSHServer(t, sshd)
				node.ID = 7
			}
			task := model.Task{NodeID: node.ID, Node: node}
			root := filepath.Join(t.TempDir(), "project [b]")
			if err := os.MkdirAll(filepath.Join(root, "nested"), 0700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(root, "nested", "unreadable file")
			if err := os.WriteFile(file, nil, 0); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "keep"), []byte("ordinary"), 0600); err != nil {
				t.Fatal(err)
			}
			src := backupsource.Source{ID: "project", NodeID: node.ID, Kind: "files", Path: root, Output: "project"}
			sourceCheck := func(app *ComposeDiscovery, deep bool) error {
				_, err := checkComposedSource(t.Context(), task, rsyncconfinement.Policy{}, src, []backupsource.Source{src}, app, deep, nil)
				return err
			}
			if err := sourceCheck(nil, false); err != nil {
				t.Fatalf("listing-only check unexpectedly failed: %v", err)
			}
			if err := sourceCheck(nil, true); err == nil {
				t.Fatal("unreadable zero-length file was accepted")
			}
			src.Excludes = []string{"/nested/unreadable file"}
			if err := sourceCheck(nil, true); err != nil {
				t.Fatalf("excluded unreadable file blocked preflight: %v", err)
			}
			src.Excludes = nil
			if err := os.Chmod(file, 0600); err != nil {
				t.Fatal(err)
			}
			live := t.TempDir()
			app := &ComposeDiscovery{Ready: true, projects: map[string]composeProject{"": {Volumes: map[string]string{"live": live}}}}
			if err := os.WriteFile(filepath.Join(live, "must-read"), []byte("record"), 0); err != nil {
				t.Fatal(err)
			}
			if err := sourceCheck(app, true); err == nil {
				t.Fatal("unreadable volume accepted")
			}
			if err := os.Chmod(filepath.Join(live, "must-read"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := sourceCheck(app, true); err != nil {
				t.Fatalf("readable volume rejected: %v", err)
			}
			if mode != "ssh" {
				return
			}
			pg := backupsource.Source{ID: "pg", Kind: "postgres", NodeID: 7, Database: "app", CredentialID: 2, Output: "app.dump"}
			resolve := func(context.Context, uint) (model.AppCredential, error) {
				return model.AppCredential{Type: "docker-postgres", Config: `{"container_name":"running-db","user":"offline"}`}, nil
			}
			for _, layout := range []string{"data", "data/18/docker"} {
				t.Run(layout, func(t *testing.T) {
					data := filepath.Join(root, "nested", layout)
					if err := os.MkdirAll(data, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(data, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(data, 0700) })
					bare := func() *ComposeDiscovery {
						return &ComposeDiscovery{Ready: true, projects: map[string]composeProject{"nested": {PGDataBindPaths: []string{"data"}, ImportedPG: []string{"db"}, Containers: map[string]composeContainer{"db": {Name: "running-db", ID: strings.Repeat("f", 64), Running: true}}}}}
					}
					if _, err := bindPGSources(t.Context(), node, src, nil, resolve, bare()); err == nil {
						t.Fatal("undeclared database acquired exclusion")
					}
					known, err := bindPGSources(t.Context(), node, src, []backupsource.Source{pg, src}, resolve, bare())
					if err != nil {
						t.Fatal(err)
					}
					if err := sourceCheck(nil, false); err == nil {
						t.Fatal("missing binding bypassed unreadable PGDATA")
					}
					for _, deep := range []bool{false, true} {
						if err := sourceCheck(known, deep); err != nil {
							t.Fatalf("verified PGDATA denied (pause=%t): %v", deep, err)
						}
					}
					sibling := filepath.Join(root, "other", "data")
					if err := os.MkdirAll(sibling, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(sibling, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(sibling, 0700) })
					for _, deep := range []bool{false, true} {
						if err := sourceCheck(known, deep); err == nil {
							t.Fatal("unrelated unreadable sibling ignored")
						}
					}
				})
			}
		})
	}
}
