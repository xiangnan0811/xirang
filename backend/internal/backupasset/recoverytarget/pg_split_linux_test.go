package recoverytarget

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

func splitEvidenceFixture() (pgDockerInfo, []pgDockerNode, pgDockerNetwork) {
	var info pgDockerInfo
	info.ID = "x-engine"
	info.OSType = "linux"
	info.Swarm.NodeID = strings.Repeat("x", 25)
	info.Swarm.Cluster.ID = strings.Repeat("c", 25)
	info.Swarm.ControlAvailable = true
	info.Swarm.LocalNodeState = "active"
	nodes := make([]pgDockerNode, 2)
	for i := range nodes {
		n := &nodes[i]
		n.ID = strings.Repeat([]string{"x", "y"}[i], 25)
		n.Spec.Role = "manager"
		n.Spec.Availability = "active"
		n.Status.State = "ready"
		n.Status.Addr = []string{"10.1.2.1", "10.1.2.2"}[i]
		n.ManagerStatus.Reachability = "reachable"
		n.Description.Platform.OS = "linux"
		n.Description.Platform.Architecture = "x86_64"
	}
	var overlay pgDockerNetwork
	if err := json.Unmarshal([]byte(`{"Id":"abcdefghijklmnopqrstuvwxyz" ,"Name":"private","Driver":"overlay","Scope":"swarm","Internal":true,"Attachable":true,"IPAM":{"Driver":"default","Config":[{"Subnet":"10.0.1.0/24","Gateway":"10.0.1.1"}]},"Options":{"encrypted":"","com.docker.network.driver.overlay.vxlanid_list":"4097"}}`), &overlay); err != nil {
		panic(err)
	}
	overlay.ID = strings.Repeat("n", 25)
	return info, nodes, overlay
}

func pgTestNetworks(t *testing.T) (PGNetwork, PGNetwork) {
	t.Helper()
	info, nodes, net := splitEvidenceFixture()
	x, ok := pgNetworkProof(info, nodes, net)
	if !ok {
		t.Fatal("qualified X refused")
	}
	info.ID = "y-engine"
	info.Swarm.NodeID = nodes[1].ID
	nodes[0], nodes[1] = nodes[1], nodes[0]
	y, ok := pgNetworkProof(info, nodes, net)
	if !ok || !MatchPGNetworks(x, y) || MatchPGNetworks(x, x) {
		t.Fatal("distinct managers not proven")
	}
	return x, y
}

func TestSplitPGNetworkEvidence(t *testing.T) {
	x, y := pgTestNetworks(t)
	for _, tc := range []string{"worker", "not ready", "windows", "three nodes", "inactive", "unreachable", "not encrypted", "false option", "public", "bridge", "ingress", "not attachable", "public IPAM", "disjoint identity", "vxlan drift", "engine alias", "wrong peer"} {
		t.Run(tc, func(t *testing.T) {
			info, nodes, net := splitEvidenceFixture()
			switch tc {
			case "worker":
				nodes[1].Spec.Role = "worker"
			case "not ready":
				nodes[0].Status.State = "down"
			case "windows":
				nodes[1].Description.Platform.OS = "windows"
			case "three nodes":
				nodes = append(nodes, nodes[1])
			case "inactive":
				info.Swarm.LocalNodeState = "inactive"
			case "unreachable":
				nodes[1].ManagerStatus.Reachability = "unreachable"
			case "not encrypted":
				delete(net.Options, "encrypted")
			case "false option":
				net.Options["encrypted"] = "false"
			case "public":
				net.Internal = false
			case "bridge":
				net.Driver = "bridge"
			case "ingress":
				net.Ingress = true
			case "not attachable":
				net.Attachable = false
			case "public IPAM":
				net.IPAM.Config[0].Subnet = "203.0.113.0/24"
			case "disjoint identity":
				net.ID = strings.Repeat("d", 25)
			case "vxlan drift":
				net.Options["com.docker.network.driver.overlay.vxlanid_list"] = "42"
			case "engine alias":
				info.ID = "y-engine"
			case "wrong peer":
				nodes[1].ID = strings.Repeat("z", 25)
			}
			if got, ok := pgNetworkProof(info, nodes, net); ok && MatchPGNetworks(got, y) {
				t.Fatal("unverified network accepted")
			}
		})
	}
	_, _, n := splitEvidenceFixture()
	local := strings.Repeat("1", 64)
	other := strings.Repeat("2", 64)
	if !pgLocalEndpoints(n, nil, nil) || pgLocalEndpoints(n, nil, []string{other}) || pgLocalEndpoints(n, []string{local}, []string{local, other}) {
		t.Fatal("stopped or unrelated workload admitted")
	}
	n.Containers = map[string]struct{ Name string }{other: {Name: "sidecar"}}
	if pgLocalEndpoints(n, []string{local}, []string{local}) {
		t.Fatal("unexpected overlay endpoint accepted")
	}
	n.Containers = map[string]struct{ Name string }{"lb-" + n.Name: {Name: n.Name + "-endpoint"}, local: {Name: "database"}}
	if !pgLocalEndpoints(n, []string{local}, []string{local}) {
		t.Fatal("internal overlay sandbox counted as unrelated workload")
	}
	n.Containers = nil
	n.Services = map[string]json.RawMessage{"third": nil}
	if pgLocalEndpoints(n, nil, nil) {
		t.Fatal("unexpected service accepted")
	}
	if x.Platform != "linux/amd64" {
		t.Fatal("platform absent")
	}
}

func TestSplitPGTransitionalTasks(t *testing.T) {
	_, _, n := splitEvidenceFixture()
	for _, tc := range []struct {
		raw      string
		occupied bool
	}{
		{`{"Status":{"State":"pending"},"Spec":{"Networks":[{"Target":"private"}]}}`, true},
		{`{"Status":{"State":"running"},"DesiredState":"shutdown","NetworksAttachments":[{"Network":{"ID":"` + n.ID + `"}}]}`, true},
		{`{"Status":{"State":"running"},"NetworksAttachments":[{"Network":{"Spec":{"Name":"private"}}}]}`, true},
		{`{"Status":{"State":"shutdown"},"Spec":{"Networks":[{"Target":"private"}]}}`, false},
		{`{"Status":{"State":"running"},"Spec":{"Networks":[{"Target":"unrelated"}]}}`, false},
	} {
		var task pgSwarmTask
		if json.Unmarshal([]byte(tc.raw), &task) != nil || task.usesNetwork(n) != tc.occupied {
			t.Fatalf("wrong task eligibility for %s", tc.raw)
		}
	}
}

func TestSplitPGClientFormatting(t *testing.T) {
	c := PGClient{Service: "db", Database: "app", User: "synthetic-user", Password: "synthetic-secret"}
	split := PGSplit{Clients: []PGClient{c}}
	for _, s := range []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", split), fmt.Sprintf("%#v", split)} {
		if strings.Contains(s, c.Password) || strings.Contains(s, c.User) {
			t.Fatal("private credential entered diagnostic output")
		}
	}
	raw, err := json.Marshal(split)
	var decoded PGSplit
	if err != nil || json.Unmarshal(raw, &decoded) != nil || len(decoded.Clients) != 1 || decoded.Clients[0] != c {
		t.Fatal("private helper credential no longer round-trips")
	}
}

func TestSplitPGRejectUnrewrittenSecondaryURI(t *testing.T) {
	const base = `services:
  db:
    image: postgres:17
  web:
    image: example/app
    environment:
      PGHOST: db
      PGDATABASE: app
      PGUSER: writer
      PGPASSWORD: test-password
      UPSTREAM: http://cache:8080
  cache:
    image: example/cache
`
	for _, multi := range []bool{false, true} {
		for _, dual := range []bool{false, true} {
			name := fmt.Sprintf("multi=%t/dual=%t", multi, dual)
			t.Run(name, func(t *testing.T) {
				paths := []string{"compose.yaml"}
				if multi {
					paths = []string{"one/compose.yaml", "two/compose.yaml"}
				}
				var entries []recoverylaunch.Entry
				for _, path := range paths {
					if parent, _, ok := strings.Cut(path, "/"); ok {
						entries = append(entries, recoverylaunch.Entry{Path: parent, Type: recoverylaunch.Directory})
					}
					entries = append(entries, recoverylaunch.Entry{Path: path, Type: recoverylaunch.RegularFile})
				}
				result, spec, err := recoverylaunch.CompileProjects(entries, func(file string) ([]byte, error) {
					manifest := base
					if dual && file == paths[len(paths)-1] {
						manifest = strings.Replace(base, "      PGHOST: db", "      PGHOST: db\n      SQLALCHEMY_DATABASE_URI: postgresql+psycopg://writer:test-password@db/app", 1)
					}
					return []byte(manifest), nil
				})
				if err != nil || result.Status != recoverylaunch.Supported {
					t.Fatalf("unexpected compile rejection: %v %s", err, result.Status)
				}
				if clients, err := pgClients(spec, false); err != nil || len(clients) != len(paths) {
					t.Fatal("same-host launch lost its original reachable names")
				}
				split, err := SplitPGClients(spec)
				if dual {
					if err == nil || split != nil || strings.Contains(err.Error(), "test-password") {
						t.Fatal("accepted an unverified second connection or disclosed credentials")
					}
					return
				}
				if err != nil || len(split) != len(paths) {
					t.Fatal("ordinary upstream was treated as a database")
				}
				p := &preparedPGImport{remote: true, split: &PGSplit{}}
				if p.applySplitClients(spec, "restore") != nil {
					t.Fatal("valid clients could not be rebound")
				}
				for _, svc := range spec.Services {
					if host := svc.Environment["PGHOST"]; host != "" && (!strings.HasPrefix(host, "xr-pg-") || !strings.HasPrefix(svc.Environment["UPSTREAM"], "http://")) {
						t.Fatal("non-PG upstream or verified database host changed unexpectedly")
					}
				}
			})
		}
	}
}

func TestSplitPGApplicationProof(t *testing.T) {
	x, y := pgTestNetworks(t)
	img := "sha256:" + strings.Repeat("1", 64)
	pg := recoverylaunch.ComposeService{Name: "data", SourceName: "db", ProjectDir: "app", Image: "postgres:17", Copy: &recoverylaunch.ImageCopy{ID: img, Archive: "postgres.tar"}}
	spec := &recoverylaunch.ComposeSpec{Services: []recoverylaunch.ComposeService{pg, {Name: "web", Environment: recoverylaunch.FixedEnvironment{"DATABASE_URL": "postgresql://reader:one%2Ftwo@data:5432/db?sslmode=disable"}}, {Name: "worker", Environment: recoverylaunch.FixedEnvironment{"PGHOST": "data", "PGUSER": "writer", "PGDATABASE": "db", "PGPASSWORD": "job-pass"}}}}
	clients, err := SplitPGClients(spec)
	if err != nil || len(clients) != 2 || clients[0].Password != "one/two" {
		t.Fatal("missing application proof")
	}
	command := &LaunchCommand{Action: "pg_verify", PGSplit: &PGSplit{Application: x, Database: y, Identities: []string{strings.Repeat("b", 64)}}, PGContainers: []string{strings.Repeat("c", 64)}, PGImports: []PGImportCommand{{Scope: "database", ProjectPath: "app", Service: "db", SHA256: strings.Repeat("d", 64), RoleEvidence: []byte(`{"database":"db","roots":["reader","writer"],"logins":["reader","writer"],"edges":[]}`)}}}
	frame, _ := json.Marshal(command.PGSplit)
	if !validPGSplitFrame(frame, command) {
		t.Fatal("dual-endpoint frame refused")
	}
	if validPGSplitFrame(append(frame[:len(frame)-1], []byte(`,"network":"substitute"}`)...), command) {
		t.Fatal("unbound network selector accepted")
	}
	p, err := preparePGImport(Request{Launch: command}, -1, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if p.archives[0].file != nil || len(p.servers[0].probes) != 2 || p.identities()[0] != command.PGSplit.Identities[0] {
		t.Fatal("X attempted file import or missed a client")
	}
	if p.applySplitClients(spec, "job-a") != nil {
		t.Fatal("client rewrite failed")
	}
	alias := recoverylaunch.SplitAlias("job-a", "data")
	if alias == recoverylaunch.SplitAlias("job-b", "data") || spec.Services[1].Environment["DATABASE_URL"] != "postgresql://reader:one%2Ftwo@"+alias+":5432/db?sslmode=disable" || spec.Services[2].Environment["PGHOST"] != alias {
		t.Fatal("wrong endpoint or metadata drift")
	}
	command.PGSplit.Clients = clients
	if validPGSplit(command) {
		t.Fatal("credential redelivery to X accepted")
	}
	command.PGSplit.Clients = nil
	command.PGSplit.ApplicationContainers = []string{strings.Repeat("2", 64)}
	if !validPGSplit(command) {
		t.Fatal("authorized follow-up unavailable")
	}
	command.Action = "compose_up"
	if validPGSplit(command) {
		t.Fatal("application already running before launch")
	}
	command.PGSplit.ApplicationContainers = nil
	command.PGSplit.Identities = nil
	if validPGSplit(command) {
		t.Fatal("unconfirmed Y identity accepted")
	}
	command.Action = "pg_import"
	command.PGContainers = nil
	command.PGSplit.Clients = clients
	command.DatabaseServices = []recoverylaunch.SplitDatabaseService{{Name: "data", SourceName: "db", ProjectDir: "app", Image: pg.Image, ImageID: img, Platform: "linux/amd64", Archive: "app/.xirang-images/" + img[7:] + ".tar"}}
	if !validPGSplit(command) {
		t.Fatal("missing Y credential projection")
	}
	command.DatabaseServices[0].ProjectDir = "other"
	if validPGSplit(command) {
		t.Fatal("cross-project substitution")
	}
	command.DatabaseServices[0].ProjectDir = "app"
	clients[0].User = "unexpected"
	if validPGSplit(command) {
		t.Fatal("unproven login")
	}
	clients[0].User = "reader"
	command.PGImports[0].Scope = "cluster"
	if validPGSplit(command) {
		t.Fatal("unselected cluster import accepted")
	}
}

func TestSplitPGContainerIsolation(t *testing.T) {
	var c pgIsolatedContainer
	if err := json.Unmarshal([]byte(`{"Id":"container","Image":"image","State":{"Running":true},"NetworkSettings":{"Networks":{"private":{"NetworkID":"net","EndpointID":"endpoint","IPAddress":"10.0.1.2","Aliases":["job-db"]}}}}`), &c); err != nil {
		t.Fatal(err)
	}
	ok := func() bool { return c.attached("container", "image", "net", "job-db") }
	if !ok() {
		t.Fatal("isolated network endpoint refused")
	}
	c.HostConfig.PortBindings = map[string]any{"5432/tcp": true}
	if ok() {
		t.Fatal("published database accepted")
	}
	c.HostConfig.PortBindings = nil
	c.NetworkSettings.Networks["public"] = c.NetworkSettings.Networks["private"]
	if ok() {
		t.Fatal("extra network accepted")
	}
	if CheckPGNetwork(canceledContext(), PGNetwork{}, nil) {
		t.Fatal("unavailable daemon accepted")
	}
}

func canceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// Exercise the actual isolated Engine client and server without granting a
// local bridge the encrypted cross-host preflight status it cannot establish.
func testSplitPGSessions(t *testing.T, ctx context.Context, image string, run func(context.Context, string, ...string) (string, error), sql func(*pgServer, string, string, string) string) {
	t.Helper()
	project := "xr-test-" + strings.ToLower(rand.Text())
	network, err := run(ctx, "", "network", "create", "--internal", project)
	if err != nil {
		t.Fatal("isolated test network unavailable")
	}
	var clientID string
	svc := recoverylaunch.ComposeService{Name: "db", SourceName: "db", Image: "postgres:17", Copy: &recoverylaunch.ImageCopy{ID: image}}
	s := &pgServer{service: svc, alias: recoverylaunch.SplitAlias(project, svc.Name), logins: map[string]string{}}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if clientID != "" && !removePGProbe(cleanup, clientID) {
			t.Error("probe cleanup failed")
		}
		if s.id != "" {
			if _, err := run(cleanup, "", "rm", "-fv", s.id); err != nil {
				t.Error("server cleanup failed")
			}
		}
		if _, err := run(cleanup, "", "network", "rm", network); err != nil {
			t.Error("network cleanup failed")
		}
	}()
	x, y := pgTestNetworks(t)
	p := &preparedPGImport{split: &PGSplit{Application: x, Database: y}, servers: []*pgServer{s}, archives: []*pgArchive{{server: s, database: "postgres", digest: strings.Repeat("3", 64)}}}
	stopped, err := run(ctx, "", "create", "--pull=never", "--network", project, "--log-driver=none", image)
	if err != nil {
		t.Fatal("create-only fixture unavailable")
	}
	local := pgDockerNetwork{Name: project, ID: network}
	unexpected := pgCheckLocalInventory(ctx, local, nil)
	approved := pgCheckLocalInventory(ctx, local, []string{stopped})
	if _, err := run(ctx, "", "rm", "-fv", stopped); err != nil {
		t.Fatal("create-only cleanup failed")
	}
	if unexpected || !approved {
		t.Fatal("stopped member was not bound to exact pre-start inventory")
	}
	if s.create(ctx, project, network, image, p.binding(project, s)) != nil || s.ready(ctx) != nil {
		t.Fatal("isolated Y startup failed")
	}
	sql(s, pgAdmin, "postgres", `CREATE ROLE reader LOGIN; CREATE ROLE writer LOGIN; CREATE TABLE records(id INT); INSERT INTO records VALUES(1); GRANT SELECT ON TABLE records TO reader; GRANT SELECT, INSERT ON TABLE records TO writer;`)
	if s.addLogin("postgres", "reader", "synthetic-a") != nil || s.addLogin("postgres", "writer", "synthetic-b") != nil || s.enableLogins(ctx) != nil {
		t.Fatal("fixture role authentication failed")
	}
	s.identity = p.sessionIdentity(project, s, s.marker)
	if !pgCheckLocalInventory(ctx, local, []string{s.id}) {
		t.Fatal("isolated Y failed initial inventory")
	}
	clientID, err = newPGProbe(ctx, image, network)
	if err != nil || !startPGProbe(ctx, clientID, image, network) {
		t.Fatal("private X probe startup failed")
	}
	client := &pgServer{id: clientID}
	if !p.checkSessions(ctx, client, s, project, s.alias) {
		t.Fatal("authorized database session did not match Y identity")
	}
	// The probe and approved Y database share this disposable network. An
	// unrelated endpoint can join without changing the server's identity.
	if !pgCheckLocalInventory(ctx, local, []string{s.id, clientID}) {
		t.Fatal("expected network inventory lost")
	}
	unexpectedID, err := run(ctx, "", "run", "--rm", "-d", "--pull=never", "--network", project, "--log-driver=none", "--entrypoint", "sleep", image, "120")
	if err != nil {
		t.Fatal("could not add independent network endpoint")
	}
	loginStillOK := p.checkSessions(ctx, client, s, project, s.alias)
	acceptedDrift := pgCheckLocalInventory(ctx, local, []string{s.id, clientID})
	if _, err := run(ctx, "", "rm", "-fv", unexpectedID); err != nil {
		t.Fatal("temporary endpoint cleanup failed")
	}
	if !loginStillOK || acceptedDrift {
		t.Fatal("successful login must not mask an independent late network member")
	}
	s.logins["writer"] = "wrong"
	if p.checkSessions(ctx, client, s, project, s.alias) {
		t.Fatal("reader masked failed writer login")
	}
	s.logins["writer"] = "synthetic-b"
	s.identity = p.sessionIdentity(project, s, "xirang-unrelated-instance")
	if p.checkSessions(ctx, client, s, project, s.alias) {
		t.Fatal("valid password accepted against wrong instance")
	}
	if _, err := run(ctx, "", "restart", s.id); err != nil || s.ready(ctx) != nil {
		t.Fatal("isolated PG restart failed")
	}
	s.identity = p.sessionIdentity(project, s, s.marker)
	if !p.checkSessions(ctx, client, s, project, s.alias) {
		t.Fatal("original Y identity lost after restart")
	}
	for _, status := range []recoverydocker.Status{recoverydocker.OK, recoverydocker.NotReady} {
		if finishPGProbe(canceledContext(), clientID, status) != recoverydocker.Unknown {
			t.Fatal("missing cleanup confirmation treated as final")
		}
	}
	if finishPGProbe(ctx, clientID, recoverydocker.NotReady) != recoverydocker.NotReady {
		t.Fatal("confirmed cleanup changed definite probe failure")
	}
	if _, err := run(ctx, "", "inspect", "--format", "{{.Id}}", clientID); err == nil {
		t.Fatal("probe remained after verification")
	}
	clientID = ""
}
