//go:build linux

package executor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
)

// Opt-in only. The test creates and owns both writers. Never accept a user
// supplied container ID, Docker context, image URL or network.
func TestComposedV2DockerLease(t *testing.T) {
	if os.Getenv("XIRANG_COMPOSED_LOCAL_DOCKER_TEST") != "1" {
		t.Skip("requires a local Docker socket and cached alpine:3.22")
	}
	local, err := os.Stat("/run/docker.sock")
	actual, otherErr := os.Stat("/var/run/docker.sock")
	if err != nil || otherErr != nil || local.Mode()&os.ModeSocket == 0 || !os.SameFile(local, actual) {
		t.Fatal("local Docker socket unavailable")
	}
	for _, key := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH"} {
		t.Setenv(key, "")
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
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
	launch := func() string {
		t.Helper()
		var suffix [12]byte
		rand.Read(suffix[:])
		name := "xirang-lease-" + hex.EncodeToString(suffix[:])
		id := docker("create", "--pull=never", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--user=65534:65534", "--name", name, "alpine:3.22", "sleep", "180")
		if !composeFullID.MatchString(id) {
			t.Fatal("invalid created container identity")
		}
		t.Cleanup(func() {
			state := docker("inspect", "--type=container", "--format", "{{.Name}} {{.State.Paused}}", id)
			if state != "/"+name+" false" && state != "/"+name+" true" {
				t.Fatal("refusing cleanup of unknown resource")
			}
			if strings.HasSuffix(state, " true") {
				docker("unpause", id)
			}
			if docker("rm", "--force", id) != id {
				t.Error("container removal not confirmed")
			}
		})
		docker("start", id)
		if docker("inspect", "--type=container", "--format", "{{.HostConfig.NetworkMode}} {{.State.Running}}", id) != "none true" {
			t.Fatal("isolated writer did not start")
		}
		return id
	}
	writer, previous := launch(), launch()
	paused := func(id string) bool {
		t.Helper()
		state := docker("inspect", "--type=container", "--format", "{{.State.Running}} {{.State.Paused}}", id)
		if state != "true true" && state != "true false" {
			t.Fatal("writer no longer running")
		}
		return state == "true true"
	}
	t.Run("release", func(t *testing.T) {
		release, err := pauseComposedWriters(t.Context(), model.Node{}, []string{writer})
		if err != nil {
			t.Fatal(err)
		}
		wasPaused := paused(writer)
		err = release()
		if !wasPaused || err != nil || paused(writer) {
			t.Fatalf("writer lease failed: %v", err)
		}
	})
	t.Run("partial_failure_preserves_existing_pause", func(t *testing.T) {
		docker("pause", previous)
		if release, err := pauseComposedWriters(t.Context(), model.Node{}, []string{writer, previous}); err == nil {
			_ = release()
			t.Fatal("took ownership of existing pause")
		}
		if paused(writer) || !paused(previous) {
			t.Fatal("rollback changed the wrong writer")
		}
	})
	for _, mode := range []string{"transport_eof", "heartbeat_lost"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd, cleanup, err := composedPython(ctx, model.Node{}, composedWriterSupervisor)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := in.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
					t.Errorf("close supervisor input: %v", err)
				}
			}()
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if err = json.NewEncoder(in).Encode([]string{writer}); err != nil {
				t.Fatal(err)
			}
			var frame [1]byte
			if _, err = io.ReadFull(out, frame[:]); err != nil || frame[0] != 'P' || !paused(writer) {
				t.Fatal("writer lease not established")
			}
			if mode == "transport_eof" {
				if err := in.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err = cmd.Wait(); err == nil || ctx.Err() != nil || cmd.ProcessState.ExitCode() != 76 {
				t.Fatal("lost lease was not reported as unconfirmed")
			}
			if paused(writer) || !paused(previous) {
				t.Fatal("lost lease left wrong pause state")
			}
		})
	}
}
