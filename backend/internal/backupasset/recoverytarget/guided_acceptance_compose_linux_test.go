//go:build linux

package recoverytarget

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recoverydocker"
)

// TestGuidedAcceptanceCompose requires an isolated local daemon with nginx
// already cached and outbound networking blocked. It creates only unique test
// resources and removes only exact Docker IDs returned by their creation.
func TestGuidedAcceptanceCompose(t *testing.T) {
	if os.Getenv("XIRANG_GUIDED_ACCEPTANCE_DOCKER") != "1" {
		t.Skip("set XIRANG_GUIDED_ACCEPTANCE_DOCKER=1 on an isolated local Docker daemon")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
	}, DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	docker := func(method, endpoint string, body io.Reader) (int, []byte, error) {
		req, err := http.NewRequest(method, "http://docker/v1.44"+endpoint, body)
		if err != nil {
			return 0, nil, err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		return resp.StatusCode, data, err
	}
	status, body, err := docker(http.MethodGet, "/images/nginx:1.29-alpine/json", nil)
	var image struct {
		ID string `json:"Id"`
	}
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &image) != nil || len(image.ID) != 71 || image.ID[:7] != "sha256:" || !lowerHex(image.ID[7:], 64) {
		t.Fatalf("preloaded nginx image unavailable: HTTP %d, %v", status, err)
	}
	binary, plugin := composeBinary()
	if binary == "" {
		t.Fatal("Compose v2 or newer is required")
	}
	configDir := t.TempDir()
	cleanup := func(kind, id string) {
		if !lowerHex(id, 64) {
			t.Errorf("refusing cleanup of invalid %s ID", kind)
			return
		}
		endpoint := "/" + kind + "/" + id
		if kind == "containers" {
			endpoint += "?force=1"
		}
		code, _, err := docker(http.MethodDelete, endpoint, nil)
		if err != nil || code != http.StatusNoContent && code != http.StatusNotFound {
			t.Errorf("cleanup %s %s: HTTP %d, %v", kind, id, code, err)
		}
	}
	type fixture struct {
		request Request
		project string
		dir     string
	}
	newFixture := func(t *testing.T, withEnv, collision bool) fixture {
		t.Helper()
		req, dir := launchFixture(t, false)
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			t.Fatal(err)
		}
		req.JobID = hex.EncodeToString(random[:])
		project := "xirang-" + req.JobID
		manifest := "services:\n  app:\n    image: nginx:1.29-alpine\n"
		if collision {
			manifest += "    container_name: " + project + "-collision\n"
		}
		data := []byte(manifest)
		digest := sha256.Sum256(data)
		if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		for i := range req.Items {
			if req.Items[i].Path == "docker-compose.yml" {
				req.Items[i].Size = uint64(len(data))
				req.Items[i].SHA256 = hex.EncodeToString(digest[:])
			}
		}
		if withEnv {
			env := []byte("COMPOSE_PROJECT_NAME=must-not-be-used\n")
			if err := os.WriteFile(filepath.Join(dir, ".env"), env, 0o600); err != nil {
				t.Fatal(err)
			}
			h := sha256.Sum256(env)
			req.Items = append(req.Items, Item{Path: ".env", Type: "regular", Size: uint64(len(env)), SHA256: hex.EncodeToString(h[:])})
		}
		req.Launch = &LaunchCommand{Action: "compose_up", ManifestSHA256: hex.EncodeToString(digest[:])}
		return fixture{request: req, project: project, dir: dir}
	}
	for _, withEnv := range []bool{false, true} {
		name := "bare_commands"
		if withEnv {
			name = "explicit_commands_with_env_file"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, withEnv, false)
			started := time.Now()
			result := Execute(f.request)
			if result.Outcome != Ready || result.Launch == nil || result.Launch.Status != recoverydocker.OK || result.Launch.ProjectName != f.project || len(result.Launch.ServicesEvidence) != 1 {
				t.Fatalf("compose launch has no complete receipt; investigate project %s: %+v", f.project, result)
			}
			evidence := result.Launch.ServicesEvidence[0]
			if !lowerHex(evidence.ContainerID, 64) || !lowerHex(evidence.NetworkID, 64) {
				t.Fatalf("invalid launch IDs for project %s: %+v", f.project, evidence)
			}
			t.Cleanup(func() { cleanup("networks", evidence.NetworkID) })
			t.Cleanup(func() { cleanup("containers", evidence.ContainerID) })
			if evidence.Service != "app" || evidence.ImageID != image.ID {
				t.Fatalf("invalid launch evidence for project %s: %+v", f.project, evidence)
			}
			env, err := os.ReadFile(filepath.Join(f.dir, ".env"))
			if err != nil {
				t.Fatalf("read project environment: %v", err)
			}
			wantEnv := "COMPOSE_PROJECT_NAME=" + f.project + "\nCOMPOSE_FILE=.xirang-compose-" + f.request.JobID + ".json\n"
			if withEnv {
				wantEnv = "COMPOSE_PROJECT_NAME=must-not-be-used\n"
			}
			if string(env) != wantEnv {
				t.Fatalf("project environment changed: %q", env)
			}
			if !withEnv {
				info, err := os.Stat(filepath.Join(f.dir, ".env"))
				if err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("generated environment mode: %v, %v", info, err)
				}
			}
			compose := func(action string) []byte {
				t.Helper()
				args := []string{}
				if !plugin {
					args = append(args, "--config", configDir, "compose")
				}
				if withEnv {
					args = append(args, "--project-name", f.project, "--file", filepath.Join(f.dir, ".xirang-compose-"+f.request.JobID+".json"), "--env-file", "/dev/null")
				}
				args = append(args, action)
				if action == "ps" {
					args = append(args, "--quiet")
				}
				ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, binary, args...)
				cmd.Dir = f.dir
				cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + configDir, "DOCKER_CONFIG=" + configDir, "DOCKER_HOST=unix:///var/run/docker.sock"}
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("compose %s: %v: %s", action, err, output)
				}
				return output
			}
			// Verify the command resolves the newly created container before any
			// mutating Compose command can target the selected project.
			ps := compose("ps")
			if strings.TrimSpace(string(ps)) != evidence.ContainerID {
				t.Fatalf("compose ps did not select the recorded container %s: %s", evidence.ContainerID, ps)
			}
			compose("logs")
			compose("restart")
			code, data, inspectErr := docker(http.MethodGet, "/containers/"+evidence.ContainerID+"/json", nil)
			var observed struct {
				ID    string `json:"Id"`
				Image string `json:"Image"`
				State struct {
					Running bool `json:"Running"`
				} `json:"State"`
			}
			if inspectErr != nil || code != http.StatusOK || json.Unmarshal(data, &observed) != nil || observed.ID != evidence.ContainerID || observed.Image != image.ID || !observed.State.Running {
				t.Fatalf("restart did not retain the recorded running container: HTTP %d, %v", code, inspectErr)
			}
			compose("down")
			for kind, id := range map[string]string{"containers": evidence.ContainerID, "networks": evidence.NetworkID} {
				endpoint := "/" + kind + "/" + id
				if kind == "containers" {
					endpoint += "/json"
				}
				code, _, err := docker(http.MethodGet, endpoint, nil)
				if err != nil || code != http.StatusNotFound {
					t.Fatalf("compose down retained %s %s: HTTP %d, %v", kind, id, code, err)
				}
			}
			t.Logf("compose launch and project commands completed in %s", time.Since(started))
		})
	}
	t.Run("name_collision_preserved", func(t *testing.T) {
		f := newFixture(t, false, true)
		name := f.project + "-collision"
		payload, err := json.Marshal(map[string]any{"Image": image.ID, "HostConfig": map[string]string{"NetworkMode": "none"}})
		if err != nil {
			t.Fatal(err)
		}
		code, data, err := docker(http.MethodPost, "/containers/create?name="+url.QueryEscape(name), bytes.NewReader(payload))
		var created struct {
			ID string `json:"Id"`
		}
		if err != nil || code != http.StatusCreated || json.Unmarshal(data, &created) != nil || !lowerHex(created.ID, 64) {
			t.Fatalf("collision fixture creation outcome unknown for %s: HTTP %d, %v", name, code, err)
		}
		t.Cleanup(func() { cleanup("containers", created.ID) })
		result := Execute(f.request)
		if result.Outcome != Ready || result.Launch == nil || result.Launch.Status != recoverydocker.Conflict {
			t.Fatalf("existing container was not rejected: %+v", result)
		}
		code, data, err = docker(http.MethodGet, "/containers/"+created.ID+"/json", nil)
		var observed struct {
			ID    string `json:"Id"`
			State struct {
				Running bool `json:"Running"`
			} `json:"State"`
		}
		if err != nil || code != http.StatusOK || json.Unmarshal(data, &observed) != nil || observed.ID != created.ID || observed.State.Running {
			t.Fatalf("existing container changed: HTTP %d, %v", code, err)
		}
		if _, err := os.Lstat(filepath.Join(f.dir, ".xirang-compose-"+f.request.JobID+".json")); !os.IsNotExist(err) {
			t.Fatalf("configuration was created despite collision: %v", err)
		}
	})
}
