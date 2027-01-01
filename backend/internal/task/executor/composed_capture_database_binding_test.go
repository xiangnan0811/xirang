package executor

import (
	"context"
	"strings"
	"testing"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

func TestComposedDatabaseInstanceBinding(t *testing.T) {
	src := backupsource.Source{ID: "selected", Kind: backupsource.KindPostgres, Database: "app", CredentialID: 1}
	target := "original"
	resolve := func(context.Context, uint) (model.AppCredential, error) {
		return model.AppCredential{Type: "docker-postgres", Config: `{"container_name":"` + target + `","user":"reader"}`}, nil
	}
	proof := composePGSource{ID: strings.Repeat("a", 64), Service: "db", ProjectPath: "project", CredentialTarget: target}
	app := &ComposeDiscovery{pgSources: map[string]composePGSource{src.ID: proof}}
	ctx := withComposePGProof(t.Context(), map[string]*ComposeDiscovery{"project": app})
	req, err := composedDatabaseRequestFor(ctx, src, resolve)
	if err != nil || req.Container != proof.ID || req.Database != "app" {
		t.Fatal("source container was not pinned before the dump")
	}
	target = "other"
	if _, err := composedDatabaseRequestFor(ctx, src, resolve); err == nil {
		t.Fatal("replaced source credential accepted")
	}
	target = "original"
	duplicate := withComposePGProof(t.Context(), map[string]*ComposeDiscovery{"project": app, "other": app})
	if _, err := composedDatabaseRequestFor(duplicate, src, resolve); err == nil {
		t.Fatal("ambiguous source instance accepted")
	}
}
