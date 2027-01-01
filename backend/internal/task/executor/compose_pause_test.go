package executor

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

func pauseFixture() (*ComposeDiscovery, *recoverylaunch.ComposeSpec) {
	p := composeProject{Project: "sample", Images: map[string]recoverylaunch.ImageCopy{}, Containers: map[string]composeContainer{}}
	app := &ComposeDiscovery{Ready: true, serviceIDs: map[string]string{}, projects: map[string]composeProject{"": p}}
	spec := &recoverylaunch.ComposeSpec{}
	for i, name := range []string{"web", "worker", "ledger", "proxy", "readonly", "idle", "db", "pg", "dup"} {
		image := "registry.invalid/private/" + name + ":1"
		id := strings.Repeat(string(rune('1'+i)), 64)
		p.Images[image] = recoverylaunch.ImageCopy{ID: "sha256:" + id}
		p.Containers[name] = composeContainer{ID: id, Running: name != "idle", Image: image, Exclusive: name != "proxy", Writable: map[string]bool{"/state": name != "readonly"}}
		app.serviceIDs[name] = id
		svc := recoverylaunch.ComposeService{Name: name, SourceName: name, Image: image, Mounts: []recoverylaunch.DataMount{{Source: name, Target: "/state", Type: recoverylaunch.Directory}}}
		switch name {
		case "web":
			svc.DependsOn = []string{"ledger"}
		case "pg":
			svc.RequiresPGImport = true
		case "dup":
			svc.Name = "p2-dup"
		}
		spec.Services = append(spec.Services, svc)
	}
	return app, spec
}

func TestComposePauseCrossSourceDependency(t *testing.T) {
	services := map[string]json.RawMessage{"web": json.RawMessage(`{"depends_on":["custom-ledger"]}`), "custom-ledger": json.RawMessage(`{"image":"private:1"}`)}
	if deps := managedDependencies(services); !deps["custom-ledger"] || deps["web"] {
		t.Fatal("cross-source dependency not recognized")
	}
	services["web"] = json.RawMessage(`{"depends_on":true}`)
	if managedDependencies(services) != nil {
		t.Fatal("invalid dependency proof treated as an independent app")
	}
}

func TestComposePauseRequiresExactSelection(t *testing.T) {
	app, spec := pauseFixture()
	app.offerPauseTargets(1, "/chosen", spec)
	if len(app.WriterIDs) != 0 || len(app.PauseCandidates) != 2 || app.PauseCandidates[0].Service != "web" || app.PauseCandidates[1].Service != "worker" {
		t.Fatal("unexpected eligible identities or implicit pause")
	}
	wire, err := json.Marshal(app)
	if err != nil || strings.Contains(string(wire), "/chosen") || strings.Contains(string(wire), "registry.invalid") || strings.Contains(string(wire), app.serviceIDs["worker"]) {
		t.Fatal("disclosed private runtime details")
	}
	selected := app.PauseCandidates[1].Token
	if !composeFullID.MatchString(selected) || !app.SelectPauseTargets([]string{selected}) || !slices.Equal(app.WriterIDs, []string{app.serviceIDs["worker"]}) {
		t.Fatal("selection included an unconfirmed service")
	}
	for _, tokens := range [][]string{nil, {}, {selected, selected}, {selected, strings.Repeat("a", 64)}, {app.serviceIDs["web"]}} {
		if app.SelectPauseTargets(tokens) || len(app.WriterIDs) != 0 {
			t.Fatal("kept a partial or stale approval")
		}
	}
	if (*ComposeDiscovery)(nil).SelectPauseTargets([]string{selected}) {
		t.Fatal("accepted missing discovery")
	}
}

func TestComposePauseDriftClearsApproval(t *testing.T) {
	original, spec := pauseFixture()
	original.offerPauseTargets(1, "/chosen", spec)
	approved := original.PauseCandidates[0].Token
	for _, scenario := range []string{"node", "root", "project", "container", "image", "mount", "readonly", "shared", "unknown", "role", "ambiguous"} {
		t.Run(scenario, func(t *testing.T) {
			app, spec := pauseFixture()
			p := app.projects[""]
			s := &spec.Services[0]
			c := p.Containers["web"]
			node := uint(1)
			root := "/chosen"
			switch scenario {
			case "node":
				node = 2
			case "root":
				root = "/elsewhere"
			case "project":
				p.Project = "other"
			case "container":
				c.ID = strings.Repeat("a", 64)
				app.serviceIDs["web"] = c.ID
			case "image":
				p.Images[s.Image] = recoverylaunch.ImageCopy{ID: "sha256:" + strings.Repeat("b", 64)}
			case "mount":
				s.Mounts[0].Source = "changed"
			case "readonly":
				s.Mounts[0].ReadOnly = true
			case "shared":
				c.Exclusive = false
			case "unknown":
				app.Ready = false
			case "role":
				s.RequiresPGImport = true
			case "ambiguous":
				s.SourceName = "other"
			}
			p.Containers["web"] = c
			app.projects[""] = p
			app.offerPauseTargets(node, root, spec)
			if app.SelectPauseTargets([]string{approved}) || len(app.WriterIDs) != 0 {
				t.Fatal("reused pause authorization after drift")
			}
		})
	}
}
