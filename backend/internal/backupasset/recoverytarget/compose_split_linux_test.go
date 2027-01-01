package recoverytarget

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

func splitComposeFixture(t *testing.T) (*LaunchCommand, *recoverylaunch.ComposeSpec) {
	x, y := pgTestNetworks(t)
	id := strings.Repeat("a", 64)
	db := recoverylaunch.SplitDatabaseService{Name: "db", SourceName: "db", ProjectDir: "store", Image: "postgres:17", ImageID: "sha256:" + id, Archive: "store/.xirang-images/" + id + ".tar", Platform: "linux/amd64"}
	cmd := &LaunchCommand{Action: "pg_import", ManifestSHA256: hashText("bundle"), PGSplit: &PGSplit{Application: x, Database: y, Clients: []PGClient{{Service: "db", User: "reader", Database: "orders", Password: "selected"}}}, DatabaseServices: []recoverylaunch.SplitDatabaseService{db}, PGImports: []PGImportCommand{{Scope: "database", SHA256: hashText("dump"), Service: "db", ProjectPath: "store", RoleEvidence: []byte(`{"database":"orders","roots":["reader"],"logins":["reader"],"edges":[]}`)}}}
	app := recoverylaunch.ComposeService{Name: "app", SourceName: "app", ProjectDir: "web", Image: "client:1", Copy: &recoverylaunch.ImageCopy{ID: "sha256:" + strings.Repeat("b", 64), Archive: "web/.xirang-images/" + strings.Repeat("b", 64) + ".tar", Platform: "linux/amd64"}, Environment: recoverylaunch.FixedEnvironment{"PGHOST": "db", "PGUSER": "reader", "PGPASSWORD": "selected", "PGDATABASE": "orders"}, DependsOn: []string{"db"}, Restart: "unless-stopped"}
	return cmd, &recoverylaunch.ComposeSpec{Services: []recoverylaunch.ComposeService{db.Service(), app}}
}
func TestSplitComposeFrame(t *testing.T) {
	cmd, spec := splitComposeFixture(t)
	req, _ := launchFixture(t, false)
	req.Launch = cmd
	wire := func() []byte {
		data, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	accept := func(raw []byte) bool { got, ok := decodeRequest(raw); return ok && ValidateRequest(got) }
	if !accept(wire()) {
		t.Fatal("valid Y command refused")
	}
	if accept([]byte(strings.Replace(string(wire()), `"archive":`, `"unapproved":true,"archive":`, 1))) {
		t.Fatal("unknown nested field")
	}
	files := map[string]Item{cmd.DatabaseServices[0].Archive: {Type: "regular"}, "orders.dump": {Type: "regular", SHA256: cmd.PGImports[0].SHA256}}
	y := splitDatabaseSpec(cmd, files)
	if y == nil || len(y.Services) != 1 || y.Services[0].Name != "db" {
		t.Fatal("wrong PG-only inventory")
	}
	files["app.env"] = Item{Type: "regular"}
	if splitDatabaseSpec(cmd, files) != nil {
		t.Fatal("Y received app configuration")
	}
	delete(files, "app.env")
	delete(files, cmd.DatabaseServices[0].Archive)
	if splitDatabaseSpec(cmd, files) != nil {
		t.Fatal("missing PG archive accepted")
	}
	cmd.Action = "pg_verify"
	cmd.PGSplit.Clients = nil
	cmd.PGContainers = []string{launchContainerID}
	cmd.PGSplit.Identities = []string{strings.Repeat("8", 64)}
	if accept(wire()) {
		t.Fatal("X accepted database projection")
	}
	cmd.DatabaseServices = nil
	if !accept(wire()) {
		t.Fatal("verified X frame rejected")
	}
	pg, err := preparePGImport(Request{Launch: cmd}, -1, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.close()
	if !projectSplitApplication(pg, spec, "project", cmd.PGSplit.Application.Name) || len(spec.Services) != 1 || spec.Services[0].Name != "app" {
		t.Fatal("not application-only")
	}
	config, err := recoverylaunch.GeneratedCompose(spec, "/app", "project")
	if err != nil {
		t.Fatal(err)
	}
	var project struct {
		Services map[string]struct {
			Environment map[string]string
			Depends     []string `json:"depends_on"`
			Restart     string
		}
		Networks map[string]struct {
			Name     string
			External bool
		}
	}
	if json.Unmarshal(config, &project) != nil || len(project.Services) != 1 || !project.Networks["default"].External || project.Networks["default"].Name != cmd.PGSplit.Application.Name || len(project.Services["app"].Depends) != 0 || project.Services["app"].Environment["PGHOST"] != recoverylaunch.SplitAlias("project", "db") || project.Services["app"].Restart != "unless-stopped" {
		t.Fatal("wrong restart binding")
	}
	cmd.Action = "compose_up"
	if !accept(wire()) {
		t.Fatal("verified launch rejected")
	}
	cmd.PGSplit.Identities = nil
	if accept(wire()) {
		t.Fatal("accepted missing database identity")
	}
	cmd.PGSplit = nil
	cmd.Action = "pg_verify"
	if accept(wire()) {
		t.Fatal("verification became host-local")
	}
}

type coldProbeEngine struct {
	launchFake
	loads []string
}

func (c *coldProbeEngine) RestoreImage(_ context.Context, id recoverydocker.ImageID, r io.ReadSeeker) recoverydocker.Status {
	data, err := io.ReadAll(r)
	if err != nil || string(data) != "offline PG copy" {
		return recoverydocker.Rejected
	}
	c.loads = append(c.loads, string(id))
	return recoverydocker.OK
}
func (c *coldProbeEngine) HasImage(_ context.Context, id recoverydocker.ImageID) bool {
	return slices.Contains(c.loads, string(id))
}

func TestSplitComposeColdProbe(t *testing.T) {
	_, spec := splitComposeFixture(t)
	root := t.TempDir()
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := dir.Close(); err != nil {
			t.Errorf("close directory: %v", err)
		}
	}()
	copy := spec.Services[0].Copy
	if err = os.MkdirAll(root+"/store/.xirang-images", 0700); err != nil {
		t.Fatal(err)
	}
	body := "offline PG copy"
	if err = os.WriteFile(root+"/"+copy.Archive, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	in := &composeInputs{fd: int(dir.Fd()), pinned: map[string]unix.Stat_t{}, items: map[string]Item{copy.Archive: {Type: "regular", SHA256: hashText(body), Size: uint64(len(body))}}}
	engine := &coldProbeEngine{}
	stable := func() bool { return true }
	app := spec.Services[1].Copy
	if err = os.MkdirAll(root+"/web/.xirang-images", 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(root+"/"+app.Archive, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	in.items[app.Archive] = in.items[copy.Archive]
	if failed := restoreLaunchImages(t.Context(), engine, spec, in, false, stable); failed != nil || !slices.Equal(engine.loads, []string{copy.ID, app.ID}) {
		t.Fatal("cold preparation did not include application and probe")
	}
	if failed := restoreLaunchImages(t.Context(), engine, spec, nil, true, stable); failed != nil || len(engine.loads) != 2 {
		t.Fatal("compose_up reopened an archive")
	}
	engine.loads = engine.loads[:1]
	if failed := restoreLaunchImages(t.Context(), engine, spec, nil, true, stable); failed == nil || len(engine.loads) != 1 {
		t.Fatal("evicted image pulled or reloaded after verification")
	}
	if err = os.WriteFile(root+"/"+copy.Archive, []byte("tampered image!"), 0600); err != nil {
		t.Fatal(err)
	}
	in.pinned = map[string]unix.Stat_t{}
	if failed := restoreLaunchImages(t.Context(), engine, spec, in, false, stable); failed == nil || len(engine.loads) != 1 {
		t.Fatal("probe started from changed image")
	}
}

type stoppedSplitProject struct {
	containers []recoverydocker.ComposeServiceEvidence
	starts     []string
	replace    bool
}

func (p *stoppedSplitProject) OverlayEvidence(_ context.Context, _ string, _, _ []string, _, _ string, created bool) ([]recoverydocker.ComposeServiceEvidence, recoverydocker.Status) {
	out := slices.Clone(p.containers)
	for i := range out {
		out[i].Started = new(!created)
	}
	if !created && p.replace {
		out[0].ContainerID = recoverydocker.ContainerID(strings.Repeat("8", 64))
	}
	return out, recoverydocker.OK
}
func (p *stoppedSplitProject) Start(_ context.Context, id recoverydocker.ContainerID) recoverydocker.Status {
	p.starts = append(p.starts, string(id))
	return recoverydocker.Running
}
func TestSplitComposePortAuthorization(t *testing.T) {
	cmd, spec := splitComposeFixture(t)
	cmd.Action = "compose_up"
	cmd.DatabaseServices = nil
	cmd.PGSplit.Clients = nil
	cmd.PGSplit.Identities = []string{strings.Repeat("a", 64)}
	cmd.PGContainers = []string{launchContainerID}
	binding := recoverylaunch.PortBinding{HostIP: "127.0.0.1", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}
	spec.Services[1].Ports = []recoverylaunch.PortBinding{binding}
	spec.Services[1].DefaultBridge = true
	if authorizedSplitProjection(cmd, spec) {
		t.Fatal("accepted application exposure without the authorized port list")
	}
	approved := recoverylaunch.SplitPort{Service: "app", HostIP: binding.HostIP, HostPort: binding.HostPort, ContainerPort: binding.ContainerPort, Protocol: binding.Protocol}
	cmd.ApplicationPorts = []recoverylaunch.SplitPort{approved}
	req, _ := launchFixture(t, false)
	req.Launch = cmd
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if parsed, ok := decodeRequest(raw); !ok || !ValidateRequest(parsed) || !authorizedSplitProjection(parsed.Launch, spec) {
		t.Fatal("frozen application port assignment rejected")
	}
	if _, ok := decodeRequest([]byte(strings.Replace(string(raw), `"host_ip":"127.0.0.1",`, "", 1))); ok {
		t.Fatal("missing host_ip accepted as wildcard")
	}
	for _, change := range []func(*recoverylaunch.SplitPort){func(p *recoverylaunch.SplitPort) { p.HostIP = "" }, func(p *recoverylaunch.SplitPort) { p.HostIP = "0.0.0.0" }, func(p *recoverylaunch.SplitPort) { p.HostPort++ }, func(p *recoverylaunch.SplitPort) { p.ContainerPort++ }, func(p *recoverylaunch.SplitPort) { p.Protocol = "udp" }, func(p *recoverylaunch.SplitPort) { p.Service = "other" }} {
		port := approved
		change(&port)
		cmd.ApplicationPorts[0] = port
		if authorizedSplitProjection(cmd, spec) {
			t.Fatal("accepted changed plan mapping")
		}
	}
	cmd.Action = "pg_verify"
	if validLaunchCommand(cmd) {
		t.Fatal("database probe accepted application ports")
	}
	other := recoverylaunch.PortBinding{HostIP: "::1", HostPort: 8888, ContainerPort: 53, Protocol: "udp"}
	want := []recoverylaunch.PortBinding{binding, other}
	got := []recoverydocker.Port{recoverydocker.Port(other), recoverydocker.Port(binding)}
	if !sameSplitPorts(want, got) {
		t.Fatal("Docker map ordering changed identity")
	}
	got[1].HostIP = ""
	if sameSplitPorts(want, got) {
		t.Fatal("widened address accepted")
	}
	got[1] = got[0]
	if sameSplitPorts(want, got) {
		t.Fatal("duplicate binding hid missing mapping")
	}
}

func TestSplitComposeStartGate(t *testing.T) {
	for _, scenario := range []string{"ok", "network drift", "image drift", "wrong endpoint", "pg on x", "replacement", "file drift", "extra published port"} {
		t.Run(scenario, func(t *testing.T) {
			cmd, spec := splitComposeFixture(t)
			network := cmd.PGSplit.Application
			app := spec.Services[1]
			worker := app
			worker.Name = "worker"
			spec.Services = []recoverylaunch.ComposeService{app, worker}
			docker := &stoppedSplitProject{replace: scenario == "replacement"}
			ids := []string{strings.Repeat("1", 64), strings.Repeat("2", 64)}
			for i, s := range spec.Services {
				docker.containers = append(docker.containers, recoverydocker.ComposeServiceEvidence{Service: s.Name, ContainerID: recoverydocker.ContainerID(ids[i]), ImageID: recoverydocker.ImageID(s.Copy.ID), NetworkID: recoverydocker.NetworkID(network.ID)})
			}
			switch scenario {
			case "extra published port":
				docker.containers[1].Ports = []recoverydocker.Port{{HostIP: "0.0.0.0", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}}
			case "image drift":
				docker.containers[1].ImageID = recoverydocker.ImageID("sha256:" + strings.Repeat("9", 64))
			case "wrong endpoint":
				docker.containers[1].NetworkID = "other"
			case "pg on x":
				spec.Services[1].Image = "postgres:17"
			}
			response := startVerifiedApplication(t.Context(), docker, spec, "project", nil, nil, network, func() bool { return scenario != "file drift" }, func(_ context.Context, n PGNetwork, observed []string) bool {
				return n == network && slices.Equal(ids, observed) && scenario != "network drift"
			})
			if scenario == "ok" {
				if response.Launch == nil || len(response.Launch.ServicesEvidence) != 2 || !slices.Equal(ids, docker.starts) {
					t.Fatal("wrong order or receipt")
				}
			} else if response.Outcome != Unknown || scenario != "replacement" && len(docker.starts) > 0 {
				t.Fatal("unsafe startup or false success")
			}
		})
	}
}
