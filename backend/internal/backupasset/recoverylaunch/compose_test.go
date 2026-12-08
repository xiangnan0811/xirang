package recoverylaunch

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestCompileComposeKuma(t *testing.T) {
	result, spec := CompileCompose("docker-compose.yml", []byte(kuma), kumaInventory())
	if want := DetectCompose("docker-compose.yml", []byte(kuma), kumaInventory()); !reflect.DeepEqual(result, want) {
		t.Fatalf("classification changed: got %+v, want %+v", result, want)
	}
	if result.Status != Supported || spec == nil {
		t.Fatalf("expected supported Kuma launch: %+v", result)
	}
	want := []ComposeService{{
		Name:          "uptime-kuma",
		ContainerName: "uptime-kuma",
		Image:         "louislam/uptime-kuma:1",
		Restart:       "unless-stopped",
		Ports:         []PortBinding{{HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"}},
		Mounts:        []DataMount{{Service: "uptime-kuma", Source: "data", Target: "/app/data", Type: Directory}},
	}}
	if !reflect.DeepEqual(spec.Services, want) {
		t.Fatal("Kuma launch parameters do not match its verified manifest")
	}
	// The non-secret classification remains a separate projection if the
	// Engine adapter prepares or mutates its private launch data.
	spec.Services[0].Name = "changed"
	spec.Services[0].Ports[0].HostPort = 1
	spec.Services[0].Mounts[0].Source = "changed"
	if result.Services[0].Name != "uptime-kuma" || result.HostPorts[0].Port != 3001 || result.DataMounts[0].Source != "data" {
		t.Fatal("private spec mutation changed the classification")
	}
}

func TestCompileComposeEnvironmentPortsAndMounts(t *testing.T) {
	const manifest = `services:
  alpha:
    image: registry.example:5000/team/app:1.2
    container_name: fixed-alpha
    environment:
      API_TOKEN: FAKE_MAP_SECRET_FOR_TEST_ONLY
      EMPTY: ""
      ENABLED: TRUE
      COUNT: 0x10
      TEXT: "080"
    restart: always
    ports:
      - "127.0.0.1:3001:80/udp"
      - "[::1]:8080:8081"
    volumes:
      - type: bind
        source: ./data/foo
        target: /config
        read_only: true
      - ./data:/app/data:rw
  beta:
    image: example/other@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    environment:
      - PASSWORD=FAKE_LIST_SECRET_FOR_TEST_ONLY
      - DUPLICATE=first
      - DUPLICATE=last=part
      - EMPTY=
    ports:
      - "1234:4567"
`
	want := []ComposeService{
		{
			Name:          "alpha",
			ContainerName: "fixed-alpha",
			Image:         "registry.example:5000/team/app:1.2",
			Environment: FixedEnvironment{
				"API_TOKEN": "FAKE_MAP_SECRET_FOR_TEST_ONLY",
				"EMPTY":     "",
				"ENABLED":   "true",
				"COUNT":     "16",
				"TEXT":      "080",
			},
			Restart: "always",
			Ports: []PortBinding{
				{HostIP: "127.0.0.1", HostPort: 3001, ContainerPort: 80, Protocol: "udp"},
				{HostIP: "::1", HostPort: 8080, ContainerPort: 8081, Protocol: "tcp"},
			},
			Mounts: []DataMount{
				{Service: "alpha", Source: "data/foo", Target: "/config", Type: RegularFile, ReadOnly: true},
				{Service: "alpha", Source: "data", Target: "/app/data", Type: Directory},
			},
		},
		{
			Name:  "beta",
			Image: "example/other@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Environment: FixedEnvironment{
				"PASSWORD":  "FAKE_LIST_SECRET_FOR_TEST_ONLY",
				"DUPLICATE": "last=part",
				"EMPTY":     "",
			},
			Ports: []PortBinding{{HostPort: 1234, ContainerPort: 4567, Protocol: "tcp"}},
		},
	}
	for _, filename := range []string{"compose.yml", "compose.yaml", "docker-compose.yml", "docker-compose.yaml"} {
		t.Run(filename, func(t *testing.T) {
			inventory := []Entry{{filename, RegularFile}, {"data", Directory}, {"data/foo", RegularFile}}
			result, spec := CompileCompose(filename, []byte(manifest), inventory)
			if result.Status != Supported || spec == nil {
				t.Fatalf("expected supported configuration: %+v", result)
			}
			if classification := DetectCompose(filename, []byte(manifest), inventory); !reflect.DeepEqual(result, classification) {
				t.Fatalf("classification changed: got %+v, want %+v", result, classification)
			}
			if !reflect.DeepEqual(spec.Services, want) {
				t.Fatal("compiled parameters do not match the admitted manifest")
			}
			for _, secret := range []string{"FAKE_MAP_SECRET_FOR_TEST_ONLY", "FAKE_LIST_SECRET_FOR_TEST_ONLY", "API_TOKEN", "PASSWORD", "registry.example:5000/team/app:1.2"} {
				if strings.Contains(fmt.Sprintf("%+v", result), secret) {
					t.Fatal("private manifest data leaked through detection")
				}
				encoded, err := json.Marshal(result)
				if err != nil || strings.Contains(string(encoded), secret) {
					t.Fatal("private manifest data leaked through classification JSON")
				}
			}
			for _, value := range []any{spec, *spec, spec.Services, spec.Services[0], spec.Services[0].Environment} {
				for _, format := range []string{"%s", "%v", "%+v", "%#v", "%q"} {
					formatted := fmt.Sprintf(format, value)
					if strings.Contains(formatted, "FAKE_MAP_SECRET_FOR_TEST_ONLY") || strings.Contains(formatted, "API_TOKEN") || strings.Contains(formatted, "registry.example:5000/team/app:1.2") {
						t.Fatal("private launch data leaked through formatting")
					}
				}
				encoded, err := json.Marshal(value)
				if err != nil || strings.Contains(string(encoded), "FAKE_MAP_SECRET_FOR_TEST_ONLY") || strings.Contains(string(encoded), "API_TOKEN") || strings.Contains(string(encoded), "registry.example:5000/team/app:1.2") {
					t.Fatal("private launch data leaked through JSON")
				}
			}
		})
	}
}

func TestCompileComposeRestartPolicies(t *testing.T) {
	for _, policy := range []string{"no", "always", "unless-stopped", "on-failure"} {
		t.Run(policy, func(t *testing.T) {
			manifest := "services:\n  app:\n    image: example/app\n    restart: \"" + policy + "\"\n"
			result, spec := CompileCompose("docker-compose.yml", []byte(manifest), kumaInventory())
			if result.Status != Supported || spec == nil || len(spec.Services) != 1 || spec.Services[0].Restart != policy {
				t.Fatal("supported restart policy was not preserved")
			}
		})
	}
}

func TestCompileComposeNeverReturnsPartialSpec(t *testing.T) {
	const manifest = `services:
  alpha:
    image: example/valid
    environment: [PASSWORD=FAKE_SECRET_FOR_TEST_ONLY]
  beta:
    image: example/valid
    command: sh
`
	for _, test := range []struct {
		name      string
		filename  string
		manifest  string
		inventory []Entry
		status    Status
	}{
		{"unsupported after valid service", "docker-compose.yml", manifest, kumaInventory(), Unsupported},
		{"unproven inventory", "docker-compose.yml", kuma, nil, Unsupported},
		{"unrecognized name", "README.md", kuma, kumaInventory(), Unrecognized},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, spec := CompileCompose(test.filename, []byte(test.manifest), test.inventory)
			if result.Status != test.status || result.Reason == "" || spec != nil {
				t.Fatalf("unexpected classification or partial spec: %+v", result)
			}
			if classification := DetectCompose(test.filename, []byte(test.manifest), test.inventory); !reflect.DeepEqual(result, classification) {
				t.Fatalf("classification changed: got %+v, want %+v", result, classification)
			}
			if strings.Contains(result.Reason, "FAKE_SECRET_FOR_TEST_ONLY") || strings.Contains(result.Reason, "PASSWORD") {
				t.Fatal("private manifest data leaked through rejection")
			}
		})
	}
}
