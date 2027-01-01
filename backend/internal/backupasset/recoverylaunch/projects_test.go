package recoverylaunch

import (
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"strings"
	"testing"
)

func projectFiles(files map[string]string) (Result, *ComposeSpec, error) {
	var entries []Entry
	dirs := map[string]bool{}
	for file, content := range files {
		kind := RegularFile
		if content == "<directory>" {
			kind = Directory
		}
		entries = append(entries, Entry{Path: file, Type: kind})
		for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	for dir := range dirs {
		entries = append(entries, Entry{Path: dir, Type: Directory})
	}
	return CompileProjects(entries, func(name string) ([]byte, error) {
		v, ok := files[name]
		if !ok {
			return nil, fmt.Errorf("unselected input")
		}
		return []byte(v), nil
	})
}

func TestCompileProjectsAuthenticatedEnvironmentAndDependencies(t *testing.T) {
	files := map[string]string{
		"a/compose.yaml": `services:
  app:
    image: example/app:${TAG:-stable}
    env_file: [first.env, second.env]
    environment:
      DATABASE_URL: postgres://user:private@old-db:5432/app?schema=old-db
      MODE: ${MODE:?missing}
    volumes: ["./data:/data:ro"]
    depends_on: [cache]
  cache:
    image: redis:7
`, "a/.env": "MODE=production\n", "a/first.env": "MODE=development\nSECRET='p$w'\nX=first\n", "a/second.env": "X=last\n", "a/data": "<directory>",
		"b/docker-compose.yml": `services:
  db:
    image: postgres:16
    container_name: old-db
    volumes: [pg:/var/lib/postgresql/data]
volumes:
  pg:
`, "b/.xirang-volumes/pg": "<directory>"}
	r, s, err := projectFiles(files)
	if err != nil || r.Status != Supported || s == nil || len(s.Services) != 3 {
		t.Fatalf("compile: %v %v", r, err)
	}
	app := s.Services[2]
	if app.Name != "app" || app.Image != "example/app:stable" || !reflect.DeepEqual(app.DependsOn, []string{"cache", "db"}) || app.Environment["DATABASE_URL"] != "postgres://user:private@db:5432/app?schema=old-db" || app.Environment["MODE"] != "production" || app.Environment["SECRET"] != "p$w" || app.Environment["X"] != "last" {
		t.Fatal("environment precedence or host mapping failed")
	}
	if app.Mounts[0].Source != "a/data" || !app.Mounts[0].ReadOnly || s.Services[1].Mounts[0].Source != "b/.xirang-volumes/pg" {
		t.Fatal("mount not relative to selected project")
	}
	data, _ := json.Marshal(s)
	if strings.Contains(fmt.Sprintf("%+v %s %v", s, data, r), "private") {
		t.Fatal("public projection leaks environment")
	}
	s.Imported = map[string]bool{"db": true}
	data, err = GeneratedCompose(s, "/restore", "job")
	if err != nil || strings.Contains(string(data), "postgres:16") || !strings.Contains(string(data), `"depends_on":["cache"]`) || !strings.Contains(string(data), `"name":"job_default","external":true`) || !strings.Contains(string(data), "p$$w") {
		t.Fatal("generated configuration can replace database or interpolate again")
	}
	files["b/docker-compose.yml"] += "\n"
	changed, _, _ := projectFiles(files)
	if changed.ManifestSHA256 == r.ManifestSHA256 {
		t.Fatal("second manifest not bound")
	}
}
func TestCompileProjectsRejectsIncompleteInputs(t *testing.T) {
	t.Setenv("UNRECOVERED", "ambient")
	for _, extra := range []string{"env_file: ../other.env", "environment: {VAR: '${UNRECOVERED}'}", "env_file: absent.env", "depends_on: [app]", "depends_on: [absent]", "volumes: [lost:/data]", "volumes: ['./../data:/data']", "privileged: true", "platform: windows/amd64", "environment: {VALUE: a, VALUE: b}"} {
		r, s, _ := projectFiles(map[string]string{"compose.yaml": "services:\n  app:\n    image: example:1\n    " + extra + "\n"})
		if r.Status != Unsupported || s != nil {
			t.Fatalf("accepted %q", extra)
		}
	}
}
func TestCompileProjectsEvidenceCategories(t *testing.T) {
	for extra, want := range map[string]string{"depends_on: [missing]": "dependency", "env_file: missing.env": "secret", "volumes: ['./absent:/data']": "mount", "platform: windows/amd64": "architecture", "privileged: true": "config"} {
		r, s, err := projectFiles(map[string]string{"compose.yaml": "services:\n  app:\n    image: app:1\n    " + extra + "\n"})
		if err != nil || r.Status != Unsupported || s != nil || r.Missing != want {
			t.Fatalf("%q: %v %v", extra, r, err)
		}
	}
}

func TestCompileProjectsRetiredPGVolume(t *testing.T) {
	id := strings.Repeat("a", 64)
	files := map[string]string{"compose.yaml": "services:\n  db:\n    image: postgres:17\n    volumes: [state:/var/lib/postgresql/data]\nvolumes:\n  state: {}\n", ".xirang-images/index.json": `{"postgres:17":{"id":"sha256:` + id + `","platform":"linux/amd64"}}`, ".xirang-images/" + id + ".tar": "image", ".xirang-images/pg-import.json": `["db"]`}
	r, s, err := projectFiles(files)
	if err != nil || r.Status != Supported || !s.Services[0].RequiresPGImport || len(s.Services[0].Mounts) > 0 {
		t.Fatal("logical database point lost import constraint")
	}
	delete(files, ".xirang-images/pg-import.json")
	if r, _, _ := projectFiles(files); r.Status != Unsupported {
		t.Fatal("unproven missing PG volume accepted")
	}
	files[".xirang-images/pg-import.json"] = `["db"]`
	files["compose.yaml"] = strings.ReplaceAll(files["compose.yaml"], "/var/lib/postgresql/data", "/etc/app")
	if r, _, _ := projectFiles(files); r.Status != Unsupported {
		t.Fatal("retired non-PGDATA mount")
	}
}

func TestCompileDeliveredProjectsUsesVerifiedExternalAlias(t *testing.T) {
	entries := []Entry{{Path: "compose.yaml", Type: RegularFile}, {Path: ".xirang-images", Type: Directory}, {Path: ".xirang-images/index.json", Type: RegularFile}}
	read := func(name string) ([]byte, error) {
		if name != "compose.yaml" {
			t.Fatal("read a prior image index")
		}
		return []byte("services:\n  app:\n    image: local/app:1\n    environment:\n      DB_HOST: original-db\n"), nil
	}
	r, s, err := CompileDeliveredProjects(entries, read, nil, map[string]string{"app": "restored-app", "db": "original-db"})
	if err != nil || r.Status != Supported || len(s.Services) != 1 || s.Services[0].Environment["DB_HOST"] != "db" || !reflect.DeepEqual(s.Services[0].DependsOn, []string{"db"}) {
		t.Fatal("cross-source alias diverged from the recovered project")
	}
}

func TestCompileDeliveredProjectsEmptyPGBind(t *testing.T) {
	read := func(string) ([]byte, error) {
		return []byte("services:\n  db:\n    image: postgres:17\n    volumes: ['./data:/var/lib/postgresql/data']\n"), nil
	}
	entries := []Entry{{Path: "compose.yaml", Type: RegularFile}, {Path: "data", Type: Directory}}
	imported := map[string][]string{"db": {strings.Repeat("b", 64)}}
	r, s, err := CompileDeliveredProjects(entries, read, imported, nil)
	if err != nil || r.Status != Supported || !s.Services[0].RequiresPGImport || len(s.Services[0].Mounts) != 0 || len(s.Services[0].RetiredPGVolumes) != 0 {
		t.Fatal("empty PG bind was not separated from the independent instance")
	}
	if r, s, _ := CompileDeliveredProjects(entries[:1], read, imported, nil); r.Status != Supported || !s.Services[0].RequiresPGImport {
		t.Fatal("excluded PG bind must stay bound to import")
	}
	for _, invalid := range [][]Entry{append(entries, Entry{Path: "data/PG_VERSION", Type: RegularFile}), {entries[0], {Path: "data", Type: Symlink}}} {
		if r, s, _ := CompileDeliveredProjects(invalid, read, imported, nil); r.Status != Unsupported || s != nil {
			t.Fatal("unsafe original PG bind accepted")
		}
	}
}

func TestCompileProjectsImageBinding(t *testing.T) {
	id := strings.Repeat("a", 64)
	digest := strings.Repeat("b", 64)
	ref := "app@sha256:" + digest
	files := map[string]string{"compose.yaml": "services:\n  app:\n    image: " + ref + "\n    platform: linux/amd64\n", ".xirang-images/index.json": `{"` + ref + `":{"id":"sha256:` + id + `","digest":"` + ref + `","platform":"linux/amd64"}}`, ".xirang-images/" + id + ".tar": "archive"}
	r, s, err := projectFiles(files)
	if err != nil || r.Status != Supported || s.Services[0].Copy.ID != "sha256:"+id {
		t.Fatal("image copy missing")
	}
	data, err := GeneratedCompose(s, "/restore", "job")
	if err != nil || !strings.Contains(string(data), `"pull_policy":"never"`) || !strings.Contains(string(data), `"image":"sha256:`+id+`"`) {
		t.Fatal("mutable image selected")
	}
	files["compose.yaml"] = strings.ReplaceAll(files["compose.yaml"], "amd64", "arm64")
	if r, _, _ := projectFiles(files); r.Status != Unsupported {
		t.Fatal("wrong architecture accepted")
	}
	files["compose.yaml"] = strings.ReplaceAll(files["compose.yaml"], "arm64", "amd64")
	delete(files, ".xirang-images/"+id+".tar")
	if r, _, _ := projectFiles(files); r.Status != Unsupported {
		t.Fatal("missing copy accepted")
	}
}
