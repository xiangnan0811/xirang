package recovery

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGuidedPreviewScriptObservesCacheAndPorts(t *testing.T) {
	dir := t.TempDir()
	programs := map[string]string{
		"docker": "#!/bin/sh\ncase \"$*\" in *compose*) echo v2.28.0;; *'container ls'*) [ \"$FAKE_DOCKER_FAIL\" = 1 ] && exit 1; printf '%s\\n' \"$FAKE_DOCKER_IDS\";; *'container inspect'*) printf '%s\\n' \"$FAKE_DOCKER_PORTS\";; *missing*) echo 'Error: No such image: missing:latest' >&2; exit 1;; *broken*) echo 'daemon unavailable' >&2; exit 1;; *) echo sha256:0123456789;; esac\n",
		"ss":     "#!/bin/sh\nprintf '%s\\n' \"$FAKE_SOCKETS\"\n",
		"getent": "#!/bin/sh\nprintf 'test:x:1:1::/nonexistent:/bin/sh\\n'\n",
	}
	for name, program := range programs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(program), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, image, host, sockets   string
		ids, dockerPorts, dockerFail string
		images, ports                *bool
	}{
		{name: "free and cached", image: "nginx:latest", host: "0.0.0.0", images: new(true), ports: new(true)},
		{name: "missing and occupied", image: "missing:latest", host: "0.0.0.0", sockets: "LISTEN 0 128 127.0.0.1:8080 0.0.0.0:*", images: new(false), ports: new(false)},
		{name: "unavailable daemon", image: "broken:latest", host: "127.0.0.1", images: nil, ports: new(true)},
		{name: "other interface", image: "nginx:latest", host: "127.0.0.1", sockets: "LISTEN 0 128 127.0.0.2:8080 0.0.0.0:*", images: new(true), ports: new(true)},
		{name: "ambiguous dual stack", image: "nginx:latest", host: "0.0.0.0", sockets: "LISTEN 0 128 [::]:8080 [::]:*", images: new(true), ports: nil},
		{name: "active connection", image: "nginx:latest", host: "127.0.0.1", sockets: "ESTAB 0 0 127.0.0.1:8080 127.0.0.2:443", images: new(true), ports: nil},
		{name: "docker running without published ports", image: "nginx:latest", host: "0.0.0.0", ids: strings.Repeat("a", 64), images: new(true), ports: new(true)},
		{name: "docker unrelated ports and blank lines", image: "nginx:latest", host: "0.0.0.0", ids: strings.Repeat("a", 64), dockerPorts: "\n3001/tcp|0.0.0.0|8081\n\n3002/tcp|127.0.0.1|8082\n", images: new(true), ports: new(true)},
		{name: "docker NAT occupied with blank lines", image: "nginx:latest", host: "0.0.0.0", ids: strings.Repeat("a", 64), dockerPorts: "\n3001/tcp|0.0.0.0|8080\n\n", images: new(true), ports: new(false)},
		{name: "docker inspection unavailable", image: "nginx:latest", host: "0.0.0.0", dockerFail: "1", images: new(true), ports: nil},
		{name: "docker metadata malformed amid blank lines", image: "nginx:latest", host: "0.0.0.0", ids: strings.Repeat("a", 64), dockerPorts: "\n3001/tcp|0.0.0.0|8081\n\nnot-a-binding\n", images: new(true), ports: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "-c", guidedPreviewScript, "sh", "1", tc.image, "1", tc.host, "8080", "tcp")
			cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=/nonexistent", "LC_ALL=C", "FAKE_SOCKETS=" + tc.sockets, "FAKE_DOCKER_IDS=" + tc.ids, "FAKE_DOCKER_PORTS=" + tc.dockerPorts, "FAKE_DOCKER_FAIL=" + tc.dockerFail}
			output, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			compose, images, ports, err := parseGuidedPreviewOutput(string(output))
			if err != nil || !compose || !equalBoolPointers(images, tc.images) || !equalBoolPointers(ports, tc.ports) {
				t.Fatalf("observation %q: compose=%v images=%v ports=%v error=%v", output, compose, images, ports, err)
			}
		})
	}
}

func TestGuidedPreviewRecognizesSystemComposePlugin(t *testing.T) {
	dir := t.TempDir()
	programs := map[string]string{
		"docker":         "#!/bin/sh\necho \"docker: 'compose' is not a docker command\" >&2\nexit 1\n",
		"getent":         "#!/bin/sh\nprintf 'test:x:1:1::/nonexistent:/bin/sh\\n'\n",
		"docker-compose": "#!/bin/sh\n[ \"$*\" = 'version --short' ] || exit 1\necho 5.8.1\n",
	}
	for name, program := range programs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(program), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.NewReplacer(
		"/usr/local/lib/docker/cli-plugins/docker-compose", filepath.Join(dir, "absent-local"),
		"/usr/local/libexec/docker/cli-plugins/docker-compose", filepath.Join(dir, "absent-localexec"),
		"/usr/lib/docker/cli-plugins/docker-compose", filepath.Join(dir, "docker-compose"),
		"/usr/libexec/docker/cli-plugins/docker-compose", filepath.Join(dir, "absent-libexec"),
	).Replace(guidedPreviewScript)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", script, "sh", "0", "0")
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=/nonexistent", "LC_ALL=C"}
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	compose, _, _, err := parseGuidedPreviewOutput(string(output))
	if err != nil || !compose {
		t.Fatalf("system Compose plugin not detected: %q, %v", output, err)
	}
}

func equalBoolPointers(a, b *bool) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func TestGuidedPreviewDetectsDuplicatePlannedPorts(t *testing.T) {
	first := GuidedPreviewPort{HostIP: "0.0.0.0", HostPort: 8080, Protocol: "tcp"}
	if !guidedPreviewPortConflict([]GuidedPreviewPort{first, {HostIP: "127.0.0.1", HostPort: 8080, Protocol: "tcp"}}) {
		t.Fatal("wildcard and specific bindings conflict")
	}
	if guidedPreviewPortConflict([]GuidedPreviewPort{first, {HostIP: "127.0.0.1", HostPort: 8080, Protocol: "udp"}}) {
		t.Fatal("different protocols are independent")
	}
	if guidedPreviewPortConflict([]GuidedPreviewPort{{HostIP: "127.0.0.1", HostPort: 8080, Protocol: "tcp"}, {HostIP: "127.0.0.2", HostPort: 8080, Protocol: "tcp"}}) {
		t.Fatal("different specific interfaces are independent")
	}
}

func TestGuidedPreviewRejectsUnsafeOperandsAndUnknownCompose(t *testing.T) {
	input := &GuidedPreviewInput{Images: []string{"nginx:latest;touch /tmp/unsafe"}, Ports: []GuidedPreviewPort{}}
	if _, err := guidedPreviewCommand(input); err == nil {
		t.Fatal("accepted shell metacharacters in image reference")
	}
	input.Images = []string{"nginx:latest"}
	input.Ports = []GuidedPreviewPort{{HostIP: "127.0.0.1;true", HostPort: 80, Protocol: "tcp"}}
	if _, err := guidedPreviewCommand(input); err == nil {
		t.Fatal("accepted an invalid host IP")
	}
	if _, _, _, err := parseGuidedPreviewOutput("COMPOSE u\nIMAGES y\nPORTS y\n"); err == nil {
		t.Fatal("treated unknown Compose version as unavailable")
	}
}
