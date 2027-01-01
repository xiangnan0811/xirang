package recovery

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
)

func TestSplitPreviewExplicitMappings(t *testing.T) {
	preview := GuidedLaunchPreview{SchemaVersion: 1}
	data, _ := json.Marshal(preview)
	if strings.Contains(string(data), "application_ports") {
		t.Fatal("single target changed")
	}
	preview.ApplicationPorts = new([]recoverylaunch.SplitPort{})
	preview.ApplicationBridgeServices = new([]string{})
	data, _ = json.Marshal(preview)
	if !strings.Contains(string(data), `"application_ports":[]`) || !strings.Contains(string(data), `"application_bridge_services":[]`) {
		t.Fatal("no-port decision omitted")
	}
	preview.ApplicationPorts = new([]recoverylaunch.SplitPort{{Service: "web", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}})
	data, _ = json.Marshal(preview)
	if !strings.Contains(string(data), `"host_ip":""`) {
		t.Fatal("wildcard host not explicit")
	}
}

func TestSplitPreviewMinimalDockerHost(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"head", "awk"} {
		cmd, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(cmd, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{
		"docker": `case "$*" in
  *'compose version'*) echo 'unknown flag: --short' >&2; exit 125;;
  *'image inspect'*) echo 'Error: No such image: absent' >&2; exit 1;;
  *'container ls'*) echo aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa;;
  *'container inspect'*) echo '80/tcp|127.0.0.1|8080';;
  *) exit 2;;
esac`,
		"ss":             `exit 0`,
		"uname":          `echo x86_64`,
		"docker-compose": `[ "$ROLE" = application ] && [ "$*" = 'version --short' ] || exit 1; echo 5.8.1`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.NewReplacer(
		"/usr/local/lib/docker/cli-plugins/docker-compose", filepath.Join(dir, "absent1"),
		"/usr/local/libexec/docker/cli-plugins/docker-compose", filepath.Join(dir, "absent2"),
		"/usr/lib/docker/cli-plugins/docker-compose", filepath.Join(dir, "docker-compose"),
		"/usr/libexec/docker/cli-plugins/docker-compose", filepath.Join(dir, "absent3"),
	).Replace(guidedPreviewScript)
	for _, role := range []string{"application", "database"} {
		args := []string{"-c", script, "sh"}
		if role == "database" {
			args = append(args, role)
		}
		args = append(args, "1", "sha256:"+strings.Repeat("1", 64))
		if role == "application" {
			args = append(args, "1", "127.0.0.1", "8080", "tcp")
		} else {
			args = append(args, "0")
		}
		cmd := exec.CommandContext(t.Context(), "sh", append(args, "linux/amd64")...)
		cmd.Env = []string{"PATH=" + dir, "ROLE=" + role}
		raw, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var compatible *bool
		compose, cached, ports, err := parseGuidedPlatformOutput(string(raw), &compatible)
		if err != nil || compose != (role == "application") || cached == nil || *cached || compatible == nil || !*compatible || ports == nil || *ports != (role == "database") {
			t.Fatalf("%s preview lost cold cache or port-conflict evidence: %q", role, raw)
		}
	}
}

func TestSplitPreviewDatabaseNeedsNoCompose(t *testing.T) {
	dir := t.TempDir()
	id := "sha256:" + strings.Repeat("a", 64)
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(`#!/bin/sh
case "$*" in *'image inspect'*) echo "$EXPECTED";; *) exit 8;; esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", guidedPreviewScript, "sh", "database", "1", id, "0")
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "EXPECTED=" + id}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	compose, cached, _, err := parseGuidedPreviewOutput(string(out))
	if err != nil || compose || cached == nil || !*cached {
		t.Fatal("database-only preview required Compose or skipped the image")
	}
}

func TestSplitPreviewRecheckRequiresVerifiedNetwork(t *testing.T) {
	job := strings.Repeat("1", 32)
	network := strings.Repeat("n", 25)
	effect := GuidedLaunchEffectReceipt{Effect: GuidedLaunchEffect{Kind: GuidedLaunchComposeUp, EffectID: strings.Repeat("2", 64)}, ProjectName: "xirang-" + job, SplitNetwork: network, ServicesEvidence: []recoverytarget.LaunchServiceEvidence{{Service: "app", ContainerID: strings.Repeat("3", 64), ImageID: "sha256:" + strings.Repeat("4", 64), NetworkID: network, Started: new(true)}}}
	receipts := guidedReceipts{Management: "compose", Effects: []GuidedLaunchEffectReceipt{effect}, Split: &splitDeliveryReceipt{NetworkID: network, Verified: true}}
	if services, err := guidedObservedServices(receipts, job); err != nil || len(services) != 1 || services[0].NetworkID != network {
		t.Fatal("verified overlay lost")
	}
	receipts.Split.Verified = false
	if _, err := guidedObservedServices(receipts, job); err == nil {
		t.Fatal("unverified database treated as ready")
	}
	receipts.Split = nil
	if _, err := guidedObservedServices(receipts, job); err == nil {
		t.Fatal("split receipt replayed as same-host")
	}
}

func TestSplitPreviewObservations(t *testing.T) {
	for _, v := range []struct{ x, y, want *bool }{{new(true), new(true), new(true)}, {nil, new(false), new(false)}, {new(false), new(true), new(false)}, {nil, new(true), nil}, {new(true), nil, nil}, {nil, nil, nil}} {
		got := bothObserved(v.x, v.y)
		if (got == nil) != (v.want == nil) || got != nil && *got != *v.want {
			t.Fatal("split image readiness was guessed")
		}
	}
}
