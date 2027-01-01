package executor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

func TestComposeUnreadableDirectoryNeverImplicitlyExcluded(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("requires unprivileged directory traversal")
	}
	root := t.TempDir()
	name := filepath.Join(root, "private")
	if err := os.Mkdir(name, 0000); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chmod(name, 0700); err != nil {
			t.Errorf("restore directory permissions: %v", err)
		}
	}()
	denied := map[string]bool{}
	items, err := inspectComposeInventory(t.Context(), model.Node{}, root, denied)
	if err != nil || !denied["private"] || len(items) != 1 || items[0].Type != recoverylaunch.Directory {
		t.Fatal("discovery lost the inaccessible child identity")
	}
	if _, err = composeInventory(t.Context(), model.Node{}, root); err == nil {
		t.Fatal("ordinary inventory ignored inaccessible files")
	}
	if _, err = DiscoverCompose(t.Context(), model.Node{}, root); err == nil {
		t.Fatal("unproven path silently dropped")
	}
}

func TestComposePhysicalPGProof(t *testing.T) {
	const target = "/var/lib/postgresql/data"
	id := strings.Repeat("d", 64)
	node := model.Node{ID: 7}
	src := backupsource.Source{ID: "application", Output: "application", Path: "/selected", Kind: "files", NodeID: 7}
	logical := backupsource.Source{ID: "selected", Output: "db.dump", Database: "only-selected", Kind: "postgres", NodeID: 7, CredentialID: 4}
	for _, named := range []bool{true, false} {
		mount := recoverylaunch.DataMount{Source: "data", Target: target, Type: recoverylaunch.Directory}
		actual := "/selected/site/data"
		if named {
			mount.Source = ".xirang-volumes/dbdata"
			actual = "dbdata"
		}
		c := composeContainer{ID: id, Name: "live-db", Running: true, PGData: target, PGDataVerified: true, Mounts: map[string]string{target: actual}}
		s := recoverylaunch.ComposeService{Image: "postgres:17", SourceName: "db", Mounts: []recoverylaunch.DataMount{mount}}
		p := composeProject{Containers: map[string]composeContainer{"db": c}, Volumes: map[string]string{"uploads": "/live/uploads"}}
		if named {
			p.Volumes["dbdata"] = "/pg-volume"
		}
		shared := c
		shared.PGDataVerified = false
		if retirePhysicalMount(&p, s, shared, src.Path, "site") {
			t.Fatal("unproven PG storage retired")
		}
		if !retirePhysicalMount(&p, s, c, src.Path, "site") || len(p.Volumes) != 1 || p.Volumes["uploads"] == "" || !named && !slices.Equal(p.PGDataBindPaths, []string{"data"}) {
			t.Fatal("wrong physical exclusion")
		}
		for _, test := range []struct {
			name    string
			sources []backupsource.Source
			target  string
			want    bool
		}{{"missing", nil, "live-db", false}, {"wrong", []backupsource.Source{logical}, "wrong", false}, {"prefix", []backupsource.Source{logical}, id[:12], false}, {"one selected database", []backupsource.Source{logical}, "live-db", true}, {"exact id", []backupsource.Source{logical}, id, true}} {
			app := &ComposeDiscovery{Ready: true, projects: map[string]composeProject{"site": p}}
			resolve := func(context.Context, uint) (model.AppCredential, error) {
				return model.AppCredential{Type: "docker-postgres", Config: `{"container_name":"` + test.target + `","user":"offline"}`}, nil
			}
			got, err := bindPGSources(t.Context(), node, src, test.sources, resolve, app)
			if (err == nil) != test.want || got.Ready != test.want {
				t.Fatalf("wrong binding %s", test.name)
			}
			if test.want {
				ctx := withComposePGProof(t.Context(), map[string]*ComposeDiscovery{src.ID: got})
				cid, project, service, ok := composePGProof(ctx, logical.ID)
				if !ok || cid != id || project != "application/site" || service != "db" || composePGCredentialMatches(ctx, logical.ID, "changed") {
					t.Fatal("logical archive lost source binding")
				}
				if _, _, _, ok = composePGProof(ctx, "unselected"); ok {
					t.Fatal("unselected database acquired authorization")
				}
			}
		}
	}
}

func TestComposeSealPreflightAliasesAndLimits(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("DATA_ENCRYPTION_LEGACY_KEY", "")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, n int) {
		if err := os.WriteFile(filepath.Join(root, name), make([]byte, n), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("compose.yml", 121)
	write("nested/.env", 11)
	if err := os.Link(filepath.Join(root, "nested/.env"), filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	measure := func() (*ComposeDiscovery, error) {
		items, err := composeInventory(t.Context(), model.Node{}, root)
		if err != nil {
			t.Fatal(err)
		}
		app := &ComposeDiscovery{Projects: 1, configs: map[string][32]byte{}, ConfigPaths: []string{"compose.yml"}}
		return app, app.measureSealedScope(t.Context(), model.Node{}, backupsource.Source{Path: root, Output: "files"}, items)
	}
	app, err := measure()
	if err != nil || app.ConfigFiles != 3 || app.SecretFiles != 2 || !slices.Equal(app.ConfigPaths, []string{"alias", "compose.yml", "nested/.env"}) {
		t.Fatal("unreferenced env or alias not covered")
	}
	write("nested/.env", 1<<20+1)
	if _, err = measure(); err == nil {
		t.Fatal("oversized plaintext accepted")
	}
	write("nested/.env", 1<<20)
	if _, err = measure(); err != nil {
		t.Fatal("exact single-file limit rejected")
	}
	for i := range 18 {
		if err = os.Link(filepath.Join(root, "nested/.env"), filepath.Join(root, "alias-"+string(rune('a'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = measure(); err == nil {
		t.Fatal("aggregate encrypted byte limit ignored")
	}
}
