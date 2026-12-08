package recoverylaunch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const kuma = `services:
  uptime-kuma:
    image: louislam/uptime-kuma:1
    container_name: uptime-kuma
    volumes:
      - ./data:/app/data
    ports:
      - "3001:3001"
    restart: unless-stopped
`

func kumaInventory() []Entry {
	return []Entry{{"docker-compose.yml", RegularFile}, {"data", Directory}, {"data/foo", RegularFile}}
}

func TestDetectComposeKuma(t *testing.T) {
	got := DetectCompose("docker-compose.yml", []byte(kuma), kumaInventory())
	if got.Status != Supported || got.Method != DockerCompose || got.Reason != "" {
		t.Fatalf("unexpected detection: %+v", got)
	}
	digest := sha256.Sum256([]byte(kuma))
	if got.ManifestSHA256 != hex.EncodeToString(digest[:]) {
		t.Errorf("digest = %q", got.ManifestSHA256)
	}
	if len(got.Services) != 1 || got.Services[0] != (Service{Name: "uptime-kuma", ContainerName: "uptime-kuma"}) {
		t.Errorf("services = %+v", got.Services)
	}
	if len(got.HostPorts) != 1 || got.HostPorts[0] != (HostPort{Service: "uptime-kuma", Port: 3001, Protocol: "tcp"}) {
		t.Errorf("ports = %+v", got.HostPorts)
	}
	if len(got.DataMounts) != 1 || got.DataMounts[0] != (DataMount{Service: "uptime-kuma", Source: "data", Target: "/app/data", Type: Directory}) {
		t.Errorf("mounts = %+v", got.DataMounts)
	}
}

func TestKumaRequiresLocallyProbeablePublishedPort(t *testing.T) {
	for _, tc := range []struct {
		name, ports string
		status      Status
	}{
		{"no mapped port", "", Unsupported},
		{"LAN only", "    ports: [\"192.168.1.10:3001:3001\"]\n", Unsupported},
		{"UDP only", "    ports: [\"3001:3001/udp\"]\n", Unsupported},
		{"wrong container port", "    ports: [\"3001:3000\"]\n", Unsupported},
		{"loopback", "    ports: [\"127.0.0.1:3100:3001\"]\n", Supported},
		{"wildcard", "    ports: [\"3001:3001\"]\n", Supported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := []byte("services:\n  app:\n    image: docker.io/louislam/uptime-kuma:1\n" + tc.ports)
			result := DetectCompose("docker-compose.yml", manifest, kumaInventory())
			compiled, spec := CompileCompose("docker-compose.yml", manifest, kumaInventory())
			if result.Status != tc.status || !reflect.DeepEqual(result, compiled) || (spec != nil) != (tc.status == Supported) {
				t.Fatalf("classification=%+v compiled=%+v", result, compiled)
			}
		})
	}
}

func TestDetectComposeSupportedForms(t *testing.T) {
	manifest := `version: "3.8"
services:
  alpha:
    image: example/app:latest
    environment:
      TZ: Asia/Shanghai
      ENABLED: true
      COUNT: 2
      API_TOKEN: private-map-value
    volumes:
      - type: bind
        source: ./data/foo
        target: /config
        read_only: true
    ports:
      - "127.0.0.1:3001:80/udp"
      - "[::1]:8080:8080"
    restart: "no"
  beta:
    image: example/other
    environment:
      - TZ=UTC
      - PASSWORD=private-list-value
`
	for _, filename := range []string{"compose.yml", "compose.yaml", "docker-compose.yml", "docker-compose.yaml"} {
		entries := []Entry{{filename, RegularFile}, {"data", Directory}, {"data/foo", RegularFile}}
		got := DetectCompose(filename, []byte(manifest), entries)
		if got.Status != Supported {
			t.Fatalf("%s: %+v", filename, got)
		}
		if evidence := fmt.Sprintf("%+v", got); strings.Contains(evidence, "private-map-value") || strings.Contains(evidence, "private-list-value") || strings.Contains(evidence, "API_TOKEN") || strings.Contains(evidence, "PASSWORD") {
			t.Fatalf("environment leaked in result: %s", evidence)
		}
		if len(got.Services) != 2 || got.Services[0].Name != "alpha" || got.Services[1].Name != "beta" {
			t.Fatalf("services: %+v", got.Services)
		}
		if len(got.HostPorts) != 2 || got.HostPorts[0] != (HostPort{Service: "alpha", HostIP: "127.0.0.1", Port: 3001, Protocol: "udp"}) || got.HostPorts[1].HostIP != "::1" {
			t.Fatalf("ports: %+v", got.HostPorts)
		}
		if len(got.DataMounts) != 1 || got.DataMounts[0].Type != RegularFile || !got.DataMounts[0].ReadOnly {
			t.Fatalf("mounts: %+v", got.DataMounts)
		}
	}
}

func TestDetectComposeRejectsUnsupportedOptions(t *testing.T) {
	cases := map[string]string{
		"build":             "    build: .\n",
		"host network":      "    network_mode: host\n",
		"ipc":               "    ipc: host\n",
		"pid":               "    pid: host\n",
		"privileged":        "    privileged: true\n",
		"command":           "    command: sh\n",
		"hook":              "    post_start: []\n",
		"extends":           "    extends: other\n",
		"secret":            "    secrets: [password]\n",
		"env file":          "    env_file: .env\n",
		"unknown":           "    user: root\n",
		"interpolation":     "    environment: [TZ=${TZ}]\n",
		"ambient env":       "    environment: [TZ]\n",
		"dynamic host port": "    ports: [\"3001\"]\n",
		"range port":        "    ports: [\"3000-3001:3000-3001\"]\n",
		"named volume":      "    volumes: [\"data:/data\"]\n",
		"absolute volume":   "    volumes: [\"/var/run/docker.sock:/var/run/docker.sock\"]\n",
		"device target":     "    volumes: [\"./data:/dev/test\"]\n",
		"socket target":     "    volumes: [\"./data:/run/docker.sock\"]\n",
		"traversal":         "    volumes: [\"./../data:/data\"]\n",
		"missing mount":     "    volumes: [\"./missing:/data\"]\n",
		"duplicate key":     "    image: other\n",
	}
	for name, option := range cases {
		t.Run(name, func(t *testing.T) {
			manifest := "services:\n  app:\n    image: example/app\n" + option
			got := DetectCompose("docker-compose.yml", []byte(manifest), kumaInventory())
			compiled, spec := CompileCompose("docker-compose.yml", []byte(manifest), kumaInventory())
			if !reflect.DeepEqual(compiled, got) || spec != nil {
				t.Fatal("unsupported configuration changed classification or returned a spec")
			}
			if got.Status != Unsupported || got.Reason == "" || got.Method != "" || got.ManifestSHA256 != "" || len(got.Services) != 0 {
				t.Fatalf("got %+v", got)
			}
			if strings.Contains(got.Reason, "secret-value") {
				t.Fatal("reason leaked manifest content")
			}
		})
	}
}

func TestDetectComposeRequiresVerifiedSafeInventory(t *testing.T) {
	cases := map[string][]Entry{
		"no inventory":     nil,
		"missing manifest": {{"data", Directory}, {"data/foo", RegularFile}},
		"manifest symlink": {{"docker-compose.yml", Symlink}, {"data", Directory}},
		"missing mount":    {{"docker-compose.yml", RegularFile}},
		"mount symlink":    {{"docker-compose.yml", RegularFile}, {"data", Symlink}},
		"nested symlink":   {{"docker-compose.yml", RegularFile}, {"data", Directory}, {"data/link", Symlink}},
		"missing parent":   {{"docker-compose.yml", RegularFile}, {"data/foo", RegularFile}},
		"parent symlink":   {{"docker-compose.yml", RegularFile}, {"data", Symlink}, {"data/foo", RegularFile}},
		"traversal":        {{"docker-compose.yml", RegularFile}, {"data", Directory}, {"../escape", RegularFile}},
		"duplicate":        {{"docker-compose.yml", RegularFile}, {"data", Directory}, {"data", Directory}},
		"device":           {{"docker-compose.yml", RegularFile}, {"data", Directory}, {"data/device", EntryType("device")}},
	}
	for name, inventory := range cases {
		t.Run(name, func(t *testing.T) {
			got := DetectCompose("docker-compose.yml", []byte(kuma), inventory)
			compiled, spec := CompileCompose("docker-compose.yml", []byte(kuma), inventory)
			if !reflect.DeepEqual(compiled, got) || spec != nil {
				t.Fatal("unsafe inventory changed classification or returned a spec")
			}
			if got.Status != Unsupported || got.Reason == "" {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestDetectComposeRejectsUnsafeDocuments(t *testing.T) {
	cases := []string{
		"include: other.yml\n" + kuma,
		"volumes: {data: {external: true}}\n" + kuma,
		"services: &services {app: {image: example}}\nother: *services\n",
		"services: {app: {image: example}}\n---\nservices: {evil: {image: example}}\n",
		"services: {app: {image: example, image: other}}\n",
		"services: {app: {image: 'user:password@registry/app'}}\n",
		"services: {app: {image: \"${IMAGE}\"}}\n",
		"services: {app: {image: 'example/app:'}}\n",
		"services: {app: {image: 'example/app::latest'}}\n",
		"services: {app: {image: 'registry:bad/example/app'}}\n",
		"services: {app: {image: 'example/app/'}}\n",
		"services: {app: {image: example, ports: !reset ['3001:3001']}}\n",
		"services: !override {app: {image: example}}\n",
		"services: {}\n",
		"not: [valid",
		strings.Repeat("x", maxManifestBytes+1),
	}
	for _, manifest := range cases {
		got := DetectCompose("docker-compose.yml", []byte(manifest), kumaInventory())
		compiled, spec := CompileCompose("docker-compose.yml", []byte(manifest), kumaInventory())
		if !reflect.DeepEqual(compiled, got) || spec != nil {
			t.Fatal("unsafe document changed classification or returned a spec")
		}
		if got.Status != Unsupported || got.Reason == "" {
			t.Fatalf("got %+v", got)
		}
	}
	got := DetectCompose("README.md", []byte(kuma), kumaInventory())
	if got.Status != Unrecognized || got.Reason == "" {
		t.Fatalf("got %+v", got)
	}
}
