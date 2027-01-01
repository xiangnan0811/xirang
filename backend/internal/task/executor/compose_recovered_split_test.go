package executor

import (
	"context"
	"strings"
	"testing"

	"xirang/backend/internal/model"
)

func TestSplitComposeRecoveryBinding(t *testing.T) {
	e, cfg, row := splitRecoveryFixture()
	appID := e.ServiceIDs["p1-web"]
	image := e.ServiceImages["p1-web"]
	live := managedProject{Services: map[string]managedContainer{"p1-web": {ID: appID, ImageID: image, WorkDir: e.Directory, Config: managedConfig(e)}}, Images: map[string]managedImage{image: {Platform: "linux/amd64", Size: 512}}, Internal: true, NetworkID: e.DatabaseNetworkID, Config: `{"services":{"p1-web":{}},"networks":{"default":{"name":"internal","external":true}}}`}
	if _, err := live.verify(e); err != nil {
		t.Fatal("application-only delivery refused")
	}
	live.NetworkID = strings.Repeat("p", 25)
	if _, err := live.verify(e); err == nil {
		t.Fatal("accepted replaced overlay")
	}
	live.NetworkID = e.DatabaseNetworkID
	live.Services["p1-db"] = managedContainer{ID: row.ID}
	if _, err := live.verify(e); err == nil {
		t.Fatal("database on application node accepted")
	}
	app := &ComposeDiscovery{Ready: true, projects: map[string]composeProject{"": {ImportedPG: []string{"db"}, Containers: map[string]composeContainer{"db": {Running: true, ID: row.ID, Name: e.PGCredentials[3]}}}}}
	resolve := func(context.Context, uint) (model.AppCredential, error) {
		return model.AppCredential{Type: "docker-postgres", Config: `{"container_name":"` + e.PGCredentials[3] + `","user":"test"}`}, nil
	}
	ctx := WithRecoverySourceEvidence(t.Context(), e)
	got, err := bindPGSources(ctx, model.Node{ID: 8}, cfg.Sources[0], cfg.Sources, resolve, app)
	if err != nil || !matchesSplitPGProof(ctx, cfg, map[string]*ComposeDiscovery{"app": got}) {
		t.Fatal("Y instance not bound to original logical source")
	}
	cfg.Sources[1].NodeID = 8
	app.pgSources = nil
	if _, err = bindPGSources(ctx, model.Node{ID: 8}, cfg.Sources[0], cfg.Sources, resolve, app); err == nil {
		t.Fatal("logical dump fell back to application node")
	}
}
