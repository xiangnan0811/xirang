//go:build linux

package recoverytarget

import (
	"os"
	"path/filepath"
	"testing"
)

func TestComposeDiscoveryUsesPluginWhenDockerCannotFindIt(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "docker")
	plugin := filepath.Join(dir, "docker-compose")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"[ \"$1\" = version ] && [ \"$2\" = --short ] || exit 1\n" +
		"[ \"$DOCKER_CONFIG\" = /dev/null ] && [ \"$DOCKER_HOST\" = unix:///var/run/docker.sock ] || exit 1\n" +
		"[ \"${COMPOSE_FILE-unset}\" = unset ] || exit 1\n" +
		"printf 'v5.8.1\\n'\n"
	if err := os.WriteFile(plugin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COMPOSE_FILE", "untrusted.yml")
	binary, direct := findComposeBinary([]composeCandidate{{path: cli}, {path: plugin, plugin: true}})
	if binary != plugin || !direct {
		t.Fatalf("failed to select usable plugin: %q, %v", binary, direct)
	}
}

func TestComposeDiscoveryUsesIsolatedDockerCLI(t *testing.T) {
	cli := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\n" +
		"[ \"$1\" = --config ] && [ \"$2\" = /dev/null ] && [ \"$3\" = compose ] && [ \"$4\" = version ] && [ \"$5\" = --short ] || exit 1\n" +
		"printf 'v2.30.1\\n'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	binary, direct := findComposeBinary([]composeCandidate{{path: cli}})
	if binary != cli || direct {
		t.Fatalf("failed to select compatible CLI: %q, %v", binary, direct)
	}
}
