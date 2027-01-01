package recoverylaunch

import (
	"reflect"
	"strings"
	"testing"
)

func TestCompileProjectsEnvFileResolutionOrder(t *testing.T) {
	files := map[string]string{"compose.yaml": `services:
  web:
    image: app:1
    env_file: [one.env, two.env]
    environment:
      INLINE: explicit
      PROJECT: final
`, ".env": "PROJECT=project\n", "one.env": "DB_HOST=db\nURL=postgres://${DB_HOST}/selected\nPROJECT=file\nP=${PROJECT}\nINLINE=first\nI=${INLINE}\n", "two.env": "FROM_FIRST=${DB_HOST}\nDB_HOST=new\nSECOND=${DB_HOST}\nLITERAL='${DB_HOST}'\n"}
	r, s, err := projectFiles(files)
	if err != nil || r.Status != Supported {
		t.Fatal("valid references rejected")
	}
	want := FixedEnvironment{"DB_HOST": "new", "URL": "postgres://db/selected", "PROJECT": "final", "P": "project", "INLINE": "explicit", "I": "explicit", "FROM_FIRST": "db", "SECOND": "new", "LITERAL": "${DB_HOST}"}
	if !reflect.DeepEqual(s.Services[0].Environment, want) {
		t.Fatal("wrong interpolation scope")
	}
	files["one.env"] = "KEY=${UNKNOWN}\n"
	if r, _, _ := projectFiles(files); r.Status != Unsupported {
		t.Fatal("unknown environment silently substituted")
	}
}

func TestCompileDeliveredProjectsRepeatedNames(t *testing.T) {
	raw := `services:
  web:
    image: app:1
    environment:
      PGHOST: db
      DATABASE_URL: postgres://client:fake@db:5432/selected
  db:
    image: postgres:17
    volumes: [dbdata:/var/lib/postgresql/data]
volumes:
  dbdata: {}
`
	files := map[string]string{}
	for _, dir := range []string{"first/", "second/"} {
		files[dir+"compose.yaml"] = raw
		files[dir+".xirang-volumes/dbdata"] = "<directory>"
	}
	result, all, err := projectFiles(files)
	if err != nil || result.Status != Supported {
		t.Fatal("multi-source compile failed")
	}
	containers := map[string]string{}
	binding := DeliveredProject{Output: "second", ServiceByKey: map[string]string{}}
	for _, service := range all.Services {
		binding.ServiceByKey[ComposeSourceKey(service)] = service.Name
		containers[service.Name] = "restored-" + service.Name
	}
	entries := []Entry{{Path: "compose.yaml", Type: RegularFile}}
	read := func(string) ([]byte, error) { return []byte(raw), nil }
	r, second, err := CompileDeliveredProjects(entries, read, map[string][]string{"p2-db": {strings.Repeat("d", 64)}}, containers, binding)
	if err != nil || r.Status != Supported || len(second.Services) != 2 || second.Services[0].Name != "p2-db" || !second.Services[0].RequiresPGImport || second.Services[1].Name != "p2-web" || second.Services[1].Environment["PGHOST"] != "p2-db" || !strings.Contains(second.Services[1].Environment["DATABASE_URL"], "@p2-db:") {
		t.Fatal("source-local numbering or PG binding drift")
	}
	binding.Output = "third"
	if r, _, _ := CompileDeliveredProjects(entries, read, nil, containers, binding); r.Status != Unsupported {
		t.Fatal("unknown path acquired another project's identity")
	}
}
