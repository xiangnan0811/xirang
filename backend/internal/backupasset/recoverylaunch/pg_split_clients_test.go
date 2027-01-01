package recoverylaunch

import (
	"maps"
	"strings"
	"testing"
)

func TestSplitPGFieldCoverage(t *testing.T) {
	for _, scenario := range []struct {
		key, value string
		reject     bool
	}{
		{"SQLALCHEMY_DATABASE_URI", "postgresql+psycopg://reader:synthetic@db/app", true},
		{"OTHER_DATABASE_URL", "postgres+asyncpg://reader:synthetic@db:5432/app", true},
		{"ANALYTICS_HOST", "db", true}, {"OTHER_ADDR", "db:5432", true},
		{"CACHE_URL", "redis://cache:6379/1", false}, {"UPSTREAM_HOST", "metrics", false}, {"API_BASE", "https://example.invalid/db?source=db", false},
	} {
		t.Run(scenario.key, func(t *testing.T) {
			env := FixedEnvironment{"PGHOST": "db", "PGPASSWORD": "synthetic", scenario.key: scenario.value}
			before := maps.Clone(env)
			err := ValidateSplitPGReferences(ComposeService{Environment: env}, map[string]bool{"db": false}, "db")
			if (err != nil) != scenario.reject || !maps.Equal(env, before) {
				t.Fatal("wrong preflight decision or mutated source")
			}
			err = RewriteSplitPGClient(env, "private", "db")
			if scenario.reject {
				if err == nil || strings.Contains(err.Error(), "synthetic") || !maps.Equal(env, before) {
					t.Fatal("incomplete rewrite or disclosure")
				}
				return
			}
			if err != nil || env["PGHOST"] != SplitAlias("private", "db") || env[scenario.key] != scenario.value {
				t.Fatal("unrelated upstream was changed")
			}
		})
	}
}

func TestSplitPGDuplicateProjectReferenceCoverage(t *testing.T) {
	files := map[string]string{}
	for _, dir := range []string{"one", "two"} {
		files[dir+"/compose.yaml"] = `services:
  db:
    image: postgres:17
    container_name: ` + dir + `-db
  app:
    image: web:1
    environment:
      PGHOST: db
      SQLALCHEMY_DATABASE_URI: postgresql+psycopg://reader:synthetic@` + dir + `-db/app
`
	}
	result, spec, err := projectFiles(files)
	if err != nil || result.Status != Supported {
		t.Fatal("same-host project no longer supported")
	}
	hosts := map[string]bool{"p1-db": true, "p2-db": true}
	config, err := GeneratedCompose(spec, "/srv/test", "local")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, app := range spec.Services {
		if app.SourceName != "app" {
			continue
		}
		count++
		host := app.Environment["PGHOST"]
		if len(app.DependsOn) != 1 || app.DependsOn[0] != host || !strings.Contains(string(config), "@"+host+"/app") {
			t.Fatal("normalized reference is missing")
		}
		if ValidateSplitPGReferences(app, hosts, host) == nil || RewriteSplitPGClient(app.Environment, "private", host) == nil {
			t.Fatal("a second host field escaped dependency deduplication")
		}
	}
	if count != 2 {
		t.Fatal("both projects must be checked")
	}
}
