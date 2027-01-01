package recoverylaunch

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestSplitComposeProjection(t *testing.T) {
	pg, web := strings.Repeat("a", 64), strings.Repeat("b", 64)
	files := map[string]string{
		"app/compose.yaml":                    "services:\n  web:\n    image: app:1\n    environment:\n      PGHOST: db\n      PGPASSWORD: private-fixture\n",
		"store/compose.yaml":                  "services:\n  db:\n    image: postgres:17\n    environment:\n      POSTGRES_USER: owner\n      POSTGRES_PASSWORD: original-private\n    ports: ['5544:5432']\n    volumes: [pg:/var/lib/postgresql/data]\nvolumes:\n  pg: {}\n",
		"store/.xirang-images/pg-import.json": `["db"]`,
	}
	for dir, id := range map[string]string{"app": web, "store": pg} {
		ref := "app:1"
		if dir == "store" {
			ref = "postgres:17"
		}
		files[dir+"/.xirang-images/index.json"] = `{"` + ref + `":{"id":"sha256:` + id + `","platform":"linux/amd64"}}`
		files[dir+"/.xirang-images/"+id+".tar"] = "fixture"
	}
	result, spec, err := projectFiles(files)
	if err != nil || result.Status != Supported {
		t.Fatal("point invalid")
	}
	plan, ok := PlanSplit(spec)
	if !ok || len(plan.DatabaseServices) != 1 || len(plan.ApplicationPlatforms) != 2 || !slices.Equal(plan.DatabaseVolumes, []string{"store/.xirang-volumes/pg"}) {
		t.Fatal("wrong partition")
	}
	original := files["app/compose.yaml"]
	for _, tc := range []struct{ binding, host, proto string }{{"8080:80", "", "tcp"}, {"0.0.0.0:8080:80", "0.0.0.0", "tcp"}, {"[::]:8080:80", "::", "tcp"}, {"10.0.0.4:8080:80/udp", "10.0.0.4", "udp"}, {"127.0.0.1:8080:80", "127.0.0.1", "tcp"}, {"[::1]:8080:80/udp", "::1", "udp"}} {
		files["app/compose.yaml"] = original + "    ports: ['" + tc.binding + "']\n"
		classification, selected, err := projectFiles(files)
		if err != nil || classification.Status != Supported {
			t.Fatal("same-host compatibility lost", tc.binding)
		}
		if _, ok := PlanSplit(selected); ok {
			t.Fatal("legacy point acquired default gateway without proof")
		}
		marker := "app/.xirang-images/bridge.json"
		ports := selected.Services[1].Ports
		for _, invalid := range []string{BridgeProof("other", "sha256:"+web, ports), BridgeProof("web", "sha256:"+pg, ports), BridgeProof("web", "sha256:"+web, nil)} {
			files[marker] = `{"web":"` + invalid + `"}`
			if r, _, _ := projectFiles(files); r.Status != Unsupported {
				t.Fatal("mismatched source authorized gateway")
			}
		}
		files[marker] = `{"web":"` + BridgeProof("web", "sha256:"+web, ports) + `"}`
		_, selected, err = projectFiles(files)
		delete(files, marker)
		if err != nil {
			t.Fatal(err)
		}
		selectedPlan, ok := PlanSplit(selected)
		want := SplitPort{Service: "web", HostIP: tc.host, HostPort: 8080, ContainerPort: 80, Protocol: tc.proto}
		if !ok || !slices.Equal(selectedPlan.ApplicationBridgeServices, []string{"web"}) || !slices.Equal(selectedPlan.ApplicationPorts, []SplitPort{want}) {
			t.Fatal("incorrect split preflight", tc.binding)
		}
		selected.Imported = map[string]bool{"db": true}
		selected.ExternalNetwork = "existing"
		selected.Services = append(selected.Services, ComposeService{Name: "worker", Image: "app:1"})
		generated, err := GeneratedCompose(selected, "/app", "job")
		if err != nil || strings.Contains(string(generated), "5544") || !strings.Contains(string(generated), `"published":"8080"`) {
			t.Fatal("unsafe split generation", tc.binding)
		}
		var topology struct {
			Services map[string]struct {
				Networks json.RawMessage
				Sysctls  map[string]string
			}
			Networks map[string]struct {
				Name     string
				External bool
			}
		}
		if json.Unmarshal(generated, &topology) != nil || string(topology.Services["worker"].Networks) != `["database"]` || topology.Services["web"].Sysctls["net.ipv4.ip_forward"] != "0" || topology.Networks["default"].External || topology.Networks["default"].Name != "job_default" || !topology.Networks["database"].External {
			t.Fatal("unexpected bridge scope")
		}
		var endpoints map[string]struct{ Priority int }
		if err := json.Unmarshal(topology.Services["web"].Networks, &endpoints); err != nil || len(endpoints) != 2 {
			t.Fatal("invalid application attachments")
		}
		db, ok := endpoints["database"]
		if !ok || endpoints["default"].Priority <= db.Priority {
			t.Fatal("overlay may become the primary network after the last login probe exits")
		}
	}
	files["app/compose.yaml"] = original
	pgpath := "store/.xirang-images/" + pg + ".tar"
	if !slices.Equal(plan.DatabaseImages, []string{pgpath}) || !slices.Equal(plan.ApplicationImages, []string{"app/.xirang-images/" + web + ".tar", pgpath}) {
		t.Fatal("X cold-start probe archive missing or Y overallocated")
	}
	data, err := json.Marshal(plan.DatabaseServices)
	if err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), web) || strings.Contains(string(data), "5544") {
		t.Fatal("database frame leaked application or original secrets")
	}
	db := plan.DatabaseServices[0].Service()
	if db.SourceName != "db" || db.ProjectDir != "store" || db.Copy.Archive != pgpath || len(db.Ports) != 0 || len(db.Mounts) != 0 || db.Environment["POSTGRES_USER"] != "owner" {
		t.Fatal("incorrect Y projection")
	}
	for _, bad := range []string{"archive", "unmanaged", "tag", "physical", "dependency", "platform", "database-only"} {
		_, s, _ := projectFiles(files)
		switch bad {
		case "archive":
			s.Services[0].Copy.Archive = "app/.xirang-images/" + web + ".tar"
		case "unmanaged":
			s.Services[0].RequiresPGImport = false
		case "tag":
			s.Services[1].Copy = nil
		case "physical":
			s.Services[0].Mounts = []DataMount{{Source: "data"}}
		case "dependency":
			s.Services[0].DependsOn = []string{"web"}
		case "platform":
			s.Services[1].Copy.Platform = "windows/amd64"
		case "database-only":
			s.Services = s.Services[:1]
		}
		if _, ok := PlanSplit(s); ok {
			t.Fatal("accepted " + bad)
		}
	}
}
