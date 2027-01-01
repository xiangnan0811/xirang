package recoverylaunch

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGeneratedComposeAfterLastProbe(t *testing.T) {
	spec := &ComposeSpec{ExternalNetwork: "fixture", Imported: map[string]bool{"db": true}, Services: []ComposeService{
		{Name: "worker", Image: "worker:1"},
		{Name: "web", Image: "client:1", DefaultBridge: true, Ports: []PortBinding{{HostIP: "127.0.0.1", HostPort: 19081, ContainerPort: 9090, Protocol: "tcp"}}},
	}}
	generate := func() map[string]json.RawMessage {
		raw, err := GeneratedCompose(spec, "/restore", "approved")
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Services map[string]json.RawMessage
			Networks map[string]struct {
				Name     string
				External bool
			}
		}
		if json.Unmarshal(raw, &cfg) != nil {
			t.Fatal("invalid generated configuration")
		}
		if len(spec.Services) == 1 && (len(cfg.Networks) != 1 || !cfg.Networks["default"].External || cfg.Networks["default"].Name != "fixture") {
			t.Fatal("overlay-only application acquired a bridge")
		}
		return cfg.Services
	}
	services := generate()
	web := services["web"]
	var client struct {
		Networks map[string]struct{ Priority int }
	}
	if err := json.Unmarshal(web, &client); err != nil || len(client.Networks) != 2 || client.Networks["default"].Priority <= client.Networks["database"].Priority {
		t.Fatal("project bridge must be primary")
	}
	old := json.RawMessage(strings.Replace(string(web), `"networks":`+bridgedAttachments, `"networks":["database","default"]`, 1))
	if string(old) == string(web) || !MatchesGeneratedService(web, old) || !MatchesGeneratedService(web, web) {
		t.Fatal("previously verified dual-network delivery lost eligibility")
	}
	for _, changed := range []string{strings.Replace(string(old), "19081", "19082", 1), strings.Replace(string(old), "database", "other", 1), strings.Replace(string(old), "client:1", "other:1", 1), strings.Replace(string(web), `"priority":100`, `"priority":0`, 1)} {
		if MatchesGeneratedService(web, json.RawMessage(changed)) {
			t.Fatal("changed management record accepted")
		}
	}
	spec.Services = spec.Services[:1]
	if strings.Contains(string(generate()["worker"]), `"networks"`) {
		t.Fatal("pure overlay worker cannot select a bridge")
	}
}

func TestGeneratedComposeUsesOnlyCompiledOptions(t *testing.T) {
	manifest := []byte("services:\n  app:\n    image: example/app:1\n    environment:\n      VALUE: private\n    volumes:\n      - './data:/var/data:ro'\n    ports:\n      - '127.0.0.1:8080:80'\n")
	inventory := []Entry{{Path: "compose.yml", Type: RegularFile}, {Path: "data", Type: Directory}}
	result, spec := CompileCompose("compose.yml", manifest, inventory)
	if result.Status != Supported || spec == nil {
		t.Fatalf("manifest unsupported: %+v", result)
	}
	content, err := GeneratedCompose(spec, "/srv/$HOME/recovered", "xirang-0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	var generated struct {
		Services map[string]struct {
			Image         string            `json:"image"`
			ContainerName string            `json:"container_name"`
			Environment   map[string]string `json:"environment"`
			Volumes       []struct {
				Source   string `json:"source"`
				Target   string `json:"target"`
				ReadOnly bool   `json:"read_only"`
				Bind     struct {
					CreateHostPath bool `json:"create_host_path"`
				} `json:"bind"`
			} `json:"volumes"`
		} `json:"services"`
	}
	if err := json.Unmarshal(content, &generated); err != nil {
		t.Fatal(err)
	}
	svc := generated.Services["app"]
	if svc.Image != "example/app:1" || svc.Environment["VALUE"] != "private" || !strings.HasPrefix(svc.ContainerName, "xirang-") {
		t.Fatal("compiled service was not preserved")
	}
	if len(svc.Volumes) != 1 || svc.Volumes[0].Source != "/srv/$$HOME/recovered/data" || svc.Volumes[0].Target != "/var/data" || !svc.Volumes[0].ReadOnly || svc.Volumes[0].Bind.CreateHostPath {
		t.Fatal("unsafe generated bind")
	}
}
