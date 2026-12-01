package backupsource

import (
	"reflect"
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
