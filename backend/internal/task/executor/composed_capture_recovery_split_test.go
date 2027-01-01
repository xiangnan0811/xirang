package executor

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

func splitRecoveryFixture() (RecoverySourceEvidence, backupsource.Config, splitContainerEvidence) {
	image := "sha256:" + strings.Repeat("d", 64)
	project := "xirang-" + strings.Repeat("7", 32)
	pg := recoverylaunch.SplitDatabaseService{Name: "p1-db", SourceName: "db", ProjectDir: "site", ImageID: image, Image: "postgres:17-alpine", Platform: "linux/amd64", Archive: "site/.xirang-images/" + image[7:] + ".tar"}
	id := strings.Repeat("a", 64)
	container := recoverylaunch.ComposeContainerName(project, pg.Service())
	e := RecoverySourceEvidence{JobID: project[7:], ProjectName: project, Directory: "/delivery", DatabaseNodeID: 4, DatabaseNetworkID: strings.Repeat("o", 25), DatabaseNetworkName: "internal", ServiceIDs: map[string]string{"p1-db": id, "p1-web": strings.Repeat("b", 64)}, ServiceImages: map[string]string{"p1-db": image, "p1-web": "sha256:" + strings.Repeat("e", 64)}, DatabaseServiceIDs: map[string]string{"p1-db": id}, DatabaseServices: []recoverylaunch.SplitDatabaseService{pg}, DatabaseSources: map[string]string{"orders": "p1-db"}, PGDigests: map[string][]string{"p1-db": {strings.Repeat("f", 64)}}, PGCredentials: map[uint]string{3: container}}
	cfg := backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "app", Kind: "files", NodeID: 8, Path: "/delivery/site", Output: "site"}, {ID: "orders", Kind: "postgres", NodeID: 4, CredentialID: 3, Database: "orders", Output: "orders.dump"}}}
	row := splitContainerEvidence{ID: id, Name: "/" + container, Image: image, Service: pg.Name, Project: project, Running: true, Networks: map[string]struct{ NetworkID string }{"internal": {e.DatabaseNetworkID}}, Binding: recoverylaunch.PGImportBinding(project, pg.Name, pg.Image, e.PGDigests[pg.Name])}
	return e, cfg, row
}

func TestSplitRecoveryLiveIdentity(t *testing.T) {
	e, _, row := splitRecoveryFixture()
	if !e.matchesSplitContainers([]splitContainerEvidence{row}) {
		t.Fatal("bound Y instance rejected")
	}
	for name, change := range map[string]func(*splitContainerEvidence){
		"different service": func(r *splitContainerEvidence) { r.Service = "p2-db" }, "replacement": func(r *splitContainerEvidence) { r.ID = strings.Repeat("8", 64) }, "same tag": func(r *splitContainerEvidence) { r.Image = "sha256:" + strings.Repeat("9", 64) }, "other alias": func(r *splitContainerEvidence) { r.Name = "/other" }, "exposed port": func(r *splitContainerEvidence) { r.Ports = map[string]json.RawMessage{"5432/tcp": nil} }, "wrong network": func(r *splitContainerEvidence) { r.Networks = nil }, "stopped": func(r *splitContainerEvidence) { r.Running = false }, "new import": func(r *splitContainerEvidence) { r.Binding = "other" }, "wrong project": func(r *splitContainerEvidence) { r.Project = "foreign" },
	} {
		bad := row
		change(&bad)
		if e.matchesSplitContainers([]splitContainerEvidence{bad}) {
			t.Fatal(name)
		}
	}
}

func TestSplitRecoveryDispatchesBySource(t *testing.T) {
	e, cfg, row := splitRecoveryFixture()
	ctx := WithRecoverySourceEvidence(t.Context(), e)
	owner := model.Task{NodeID: 8}
	if err := validateRecoverySources(ctx, owner, cfg); err != nil {
		t.Fatal(err)
	}
	for i, source := range cfg.Sources {
		reader, err := composedReader(ctx, owner, source, func(_ context.Context, id uint) (model.Node, error) { return model.Node{ID: id}, nil })
		if err != nil || reader.Node.ID != []uint{8, 4}[i] {
			t.Fatalf("source read on wrong node %v", err)
		}
		cfg.Sources[i].NodeID = 12 - source.NodeID
		if validateRecoverySources(ctx, owner, cfg) == nil {
			t.Fatal("unapproved fallback")
		}
		cfg.Sources[i] = source
	}
	app := &ComposeDiscovery{pgSources: map[string]composePGSource{"orders": {ID: row.ID, ProjectPath: "site", Service: "db", CredentialTarget: e.PGCredentials[3]}}}
	projects := map[string]*ComposeDiscovery{"app": app}
	if !matchesSplitPGProof(ctx, cfg, projects) {
		t.Fatal("real PG ID not linked")
	}
	resolve := func(context.Context, uint) (model.AppCredential, error) {
		return model.AppCredential{Type: "docker-postgres", Config: `{"container_name":"` + e.PGCredentials[3] + `","user":"fixture"}`}, nil
	}
	reader := model.Task{Node: model.Node{ID: e.DatabaseNodeID}}
	probe, err := composedProbeRequest(withComposePGProof(ctx, projects), reader, cfg.Sources[1], resolve)
	if err != nil || !probe.Probe || !probe.VerifyExport || probe.Container != row.ID || probe.Database != "orders" || probe.User != "fixture" {
		t.Fatal("split migration did not test full export using the actual database identity", err)
	}
	if _, err := composedProbeRequest(ctx, reader, cfg.Sources[1], resolve); err == nil {
		t.Fatal("accepted only a credential name without the live Y instance")
	}
	if _, err := composedProbeRequest(withComposePGProof(ctx, projects), owner, cfg.Sources[1], resolve); err == nil {
		t.Fatal("export probe accepted the wrong reader node")
	}
	ordinary, err := composedProbeRequest(t.Context(), reader, cfg.Sources[1], resolve)
	if err != nil || !ordinary.Probe || ordinary.VerifyExport {
		t.Fatal("ordinary login probe unexpectedly required a full dump", err)
	}
	actual, err := composedDatabaseRequestFor(withComposePGProof(ctx, projects), cfg.Sources[1], resolve)
	if err != nil || actual.Container != row.ID || actual.Database != "orders" {
		t.Fatal("capture did not use immutable PG container ID", err)
	}
	app.pgSources["orders"] = composePGSource{ID: e.ServiceIDs["p1-web"], Service: "db", CredentialTarget: e.PGCredentials[3]}
	if matchesSplitPGProof(ctx, cfg, projects) {
		t.Fatal("wrong local container accepted")
	}
	bad := e.clone()
	bad.DatabaseNodeID = 0
	if validateRecoverySources(WithRecoverySourceEvidence(ctx, bad), owner, cfg) == nil {
		t.Fatal("partial receipt interpreted as legacy")
	}
}
