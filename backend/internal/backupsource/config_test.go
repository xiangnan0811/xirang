package backupsource

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestDecodeRejectsAmbiguousSources(t *testing.T) {
	for _, raw := range []string{
		`{"version":1,"Version":1,"sources":[{"id":"a","kind":"files","path":"/srv","output":"files"}]}`,
		`{"version":1,"version":1,"sources":[{"id":"a","kind":"files","path":"/srv","output":"files"}]}`,
		`{"version":1,"sources":[{"id":"a","kind":"files","Path":"/srv","output":"files"}]}`,
		`{"version":1,"sources":[{"id":"a","kind":"files","path":"/srv","output":"files","credential_id":null}]}`,
		`{"version":1,"sources":[{"id":"a","kind":"files","path":"/srv","output":"files"}]} {}`,
		`{"version":1,"sources":[{"id":"a","kind":"files","path":"/srv","output":"\ud800"}]}`,
	} {
		if _, err := Decode(raw); err == nil {
			t.Errorf("accepted ambiguous config %s", raw)
		}
	}
}

func TestPauseTargetScopeAndCanonicalOrder(t *testing.T) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	src := Source{ID: "app", NodeID: 1, Kind: KindFiles, Path: "/srv", Output: "app", PauseWriters: true, PauseTargets: []string{second, first}}
	encode := func(s Source) (string, error) { return Encode(Config{Version: 2, Sources: []Source{s}}) }
	raw, err := encode(src)
	if err != nil || src.PauseTargets[0] != second {
		t.Fatalf("changed caller's confirmation list: %v", err)
	}
	got, err := Decode(raw)
	if err != nil || !reflect.DeepEqual(got.Sources[0].PauseTargets, []string{first, second}) {
		t.Fatalf("confirmation order was not canonical: %v", err)
	}
	for _, targets := range [][]string{{second, first, second}, {strings.ToUpper(first)}, {first[:63]}, {first + "0"}, {strings.Repeat("g", 64)}} {
		src.PauseTargets = targets
		if _, err := encode(src); err == nil {
			t.Fatal("accepted invalid target list")
		}
	}
	src.PauseTargets = make([]string, 129)
	for i := range src.PauseTargets {
		src.PauseTargets[i] = fmt.Sprintf("%064x", i)
	}
	if _, err := encode(src); err == nil {
		t.Fatal("accepted more than 128 targets")
	}
	src.PauseTargets = src.PauseTargets[:128]
	if _, err := encode(src); err != nil {
		t.Fatal(err)
	}
	src.Kind = KindSQLite
	if _, err := encode(src); err == nil {
		t.Fatal("accepted database writer targets")
	}
	src.Kind, src.PauseWriters = KindFiles, false
	if _, err := encode(src); err == nil {
		t.Fatal("accepted targets without pause authorization")
	}
	for _, invalid := range []string{
		`{"version":1,"sources":[{"id":"app","kind":"files","path":"/srv","output":"app","pause_targets":[]}]}`,
		`{"version":2,"sources":[{"id":"app","kind":"files","node_id":1,"path":"/srv","output":"app","pause_targets":[]}]}`,
	} {
		if _, err := Decode(invalid); err == nil {
			t.Fatal("accepted explicit targets outside pause scope")
		}
	}
}

func TestV2NodeScopedSQLiteAndWriterPolicy(t *testing.T) {
	config, err := Decode(`{"version":2,"sources":[{"id":"app","node_id":1,"kind":"files","pause_writers":true,"path":"/srv","output":"app"},{"id":"db","node_id":2,"kind":"sqlite","path":"/srv/app.db","output":"db"}]}`)
	if err != nil || !config.Sources[0].PauseWriters || len(FileExcludes(config.Sources[0], config.Sources)) != 0 {
		t.Fatalf("unrelated node affected file capture: %v", err)
	}
	config.Sources[1].Output = "app/app.db"
	if _, err := Encode(config); err == nil {
		t.Fatal("cross-node replacement accepted")
	}
	config.Sources[1].NodeID = 1
	if _, err := Encode(config); err != nil || len(FileExcludes(config.Sources[0], config.Sources)) != 4 {
		t.Fatalf("same-node SQLite sidecars not excluded: %v", err)
	}
	config.Sources[1].PauseWriters = true
	if _, err := Encode(config); err == nil {
		t.Fatal("database source accepted writer policy")
	}
	for _, raw := range []string{
		`{"version":1,"sources":[{"id":"app","node_id":0,"kind":"files","path":"/srv","output":"app"}]}`,
		`{"version":2,"sources":[{"id":"app","kind":"files","path":"/srv","output":"app"}]}`,
	} {
		if _, err := Decode(raw); err == nil {
			t.Fatal("accepted version with ambiguous node")
		}
	}
}

func TestSourceOutputsAndSQLiteExcludes(t *testing.T) {
	c := Config{Version: 1, Sources: []Source{
		{ID: "files", Kind: KindFiles, Path: "/srv", Output: "data", Excludes: []string{"cache"}},
		{ID: "db", Kind: KindSQLite, Path: "/srv/x[1]/db.sqlite", Output: "data/x[1]/db.sqlite"},
	}}
	if _, err := Normalize(c); err != nil {
		t.Fatal(err)
	}
	want := []string{"cache", `/srv/x[[]1]/db.sqlite`, `/srv/x[[]1]/db.sqlite-wal`, `/srv/x[[]1]/db.sqlite-shm`, `/srv/x[[]1]/db.sqlite-journal`}
	if got := FileExcludes(c.Sources[0], c.Sources); !reflect.DeepEqual(got, want) {
		t.Fatalf("excludes = %#v, want %#v", got, want)
	}
	c.Sources[1].Output = "data/other.sqlite"
	if _, err := Normalize(c); err == nil {
		t.Fatal("accepted ambiguous overlap")
	}
	c.Sources[1].Output = `data\other.sqlite`
	if _, err := Normalize(c); err == nil {
		t.Fatal("accepted nonportable output")
	}
}

func TestSQLiteExcludesEscapeSourceBasename(t *testing.T) {
	files := Source{Kind: KindFiles, Path: `/srv/app[*]?\data`, Excludes: []string{"/cache*"}}
	db := Source{Kind: KindSQLite, Path: `/srv/app[*]?\data/db[1]*.sqlite`}
	want := []string{
		`/app[[][*]][?][\\]data/cache*`,
		`/app[[][*]][?][\\]data/db[[]1][*].sqlite`,
		`/app[[][*]][?][\\]data/db[[]1][*].sqlite-wal`,
		`/app[[][*]][?][\\]data/db[[]1][*].sqlite-shm`,
		`/app[[][*]][?][\\]data/db[[]1][*].sqlite-journal`,
	}
	if got := FileExcludes(files, []Source{files, db}); !reflect.DeepEqual(got, want) {
		t.Fatalf("excludes = %#v, want %#v", got, want)
	}
}

func TestRootAndPostgresShapes(t *testing.T) {
	c := Config{Version: 1, Sources: []Source{{ID: "all", Kind: KindFiles, Path: "/", Output: "files"}, {ID: "pg", Kind: KindPostgres, Database: "app", CredentialID: 9, Output: "app.sql"}}}
	if _, err := Normalize(c); err != nil {
		t.Fatal(err)
	}
	c.Sources[1].Path = "/unexpected"
	if _, err := Normalize(c); err == nil {
		t.Fatal("accepted postgres path")
	}
}
