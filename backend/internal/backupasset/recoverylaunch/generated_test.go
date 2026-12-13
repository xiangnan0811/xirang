package recoverylaunch

import (
	"encoding/json"
	"strings"
	"testing"
)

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
