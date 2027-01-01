package recoverytarget

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

func TestPGImportMountedAuxiliaries(t *testing.T) {
	dir := t.TempDir()
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("close root: %v", err)
		}
	}()
	item := pgTestFile(t, dir, "app.dump", pgTestHeader("shared", 16))
	const manifest = `services:
  db:
    image: postgres:17
  web:
    image: example/web
    environment:
      DATABASE_URL: postgresql://business:synthetic@db/shared
  worker:
    image: docker.io/library/redis:7
    volumes: ['persist:/data']
  files:
    image: nginx:alpine
    depends_on: [web]
    volumes: ['./public:/usr/share/nginx/html:ro']
volumes:
  persist: {}
`
	const cache = "docker.io/library/redis:7"
	const proxy = "nginx:alpine"
	// Index, directory and archive names follow the authenticated source layout.
	// Use synthetic identities here; no mutable tags are resolved or pulled.
	for _, tc := range []struct {
		name, original, replacement, cacheRepo, proxyRepo string
		allow                                             bool
	}{
		{"named cache and static proxy", "", "", "redis", "docker.io/library/nginx", true},
		{"writable static files", "/html:ro", "/html", "redis", "nginx", true},
		{"valkey named volume", cache, "valkey/valkey:8", "docker.io/valkey/valkey", "nginx", true},
		{"worker masquerades as cache", cache, "example/redis:7", "example/redis", "nginx", false},
		{"retagged worker", "", "", "example/worker", "nginx", false},
		{"missing registry evidence", "", "", "", "nginx", false},
		{"custom proxy origin", "", "", "redis", "corp.invalid/nginx", false},
		{"unknown proxy configuration", "/usr/share/nginx/html", "/etc/nginx", "redis", "nginx", false},
		{"extra config mount", "persist:/data']", "persist:/data','./public:/config:ro']", "redis", "nginx", false},
		{"explicit PG dependency", "    image: nginx:alpine\n    depends_on: [web]", "    image: nginx:alpine\n    depends_on: [db]", "redis", "nginx", false},
		{"entrypoint environment override", "    image: nginx:alpine", "    image: nginx:alpine\n    environment: {LD_PRELOAD: /usr/share/nginx/html/worker.so}", "redis", "nginx", false},
		{"mounted client alongside proven auxiliaries", "volumes:\n  persist: {}", "  cache:\n    image: example/jobs\n    volumes: ['./connection:/config:ro']\nvolumes:\n  persist: {}", "redis", "nginx", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(manifest, tc.original, tc.replacement, 1)
			cacheRef := cache
			if tc.original == cache {
				cacheRef = tc.replacement
			}
			index := map[string]recoverylaunch.ImageCopy{}
			entries := []recoverylaunch.Entry{{Path: "compose.yaml", Type: recoverylaunch.RegularFile}, {Path: ".xirang-images", Type: recoverylaunch.Directory}, {Path: ".xirang-images/index.json", Type: recoverylaunch.RegularFile}, {Path: ".xirang-volumes", Type: recoverylaunch.Directory}, {Path: ".xirang-volumes/persist", Type: recoverylaunch.Directory}, {Path: "public", Type: recoverylaunch.Directory}, {Path: "connection", Type: recoverylaunch.RegularFile}}
			for i, ref := range []string{"postgres:17", "example/web", cacheRef, proxy, "example/jobs"} {
				if !strings.Contains(raw, "image: "+ref+"\n") {
					continue
				}
				hash := strings.Repeat(string(rune('a'+i)), 64)
				id := recoverylaunch.ImageCopy{ID: "sha256:" + hash, Platform: "linux/amd64"}
				repo := map[string]string{cacheRef: tc.cacheRepo, proxy: tc.proxyRepo}[ref]
				if repo != "" {
					id.Digest = repo + "@sha256:" + strings.Repeat(string(rune('1'+i)), 64)
				}
				index[ref] = id
				entries = append(entries, recoverylaunch.Entry{Path: ".xirang-images/" + hash + ".tar", Type: recoverylaunch.RegularFile})
			}
			result, spec, err := recoverylaunch.CompileProjects(entries, func(name string) ([]byte, error) {
				switch name {
				case "compose.yaml":
					return []byte(raw), nil
				case ".xirang-images/index.json":
					return json.Marshal(index)
				default:
					return nil, os.ErrNotExist
				}
			})
			if err != nil || result.Status != recoverylaunch.Supported || spec == nil {
				t.Fatalf("fixture failed before binding: %s %v", result.Status, err)
			}
			for _, action := range []string{"pg_import", "compose_up"} {
				req := Request{Items: []Item{item}, Launch: &LaunchCommand{Action: action, PGImports: []PGImportCommand{{SHA256: item.SHA256, Scope: "database"}}}}
				if action == "compose_up" {
					req.Launch.PGContainers = []string{strings.Repeat("1", 64)}
				}
				p, err := preparePGImport(req, int(root.Fd()), spec)
				if p != nil {
					p.close()
				}
				if (err == nil) != tc.allow {
					t.Fatalf("unexpected %s decision: %v", action, err)
				}
			}
			if !tc.allow {
				return
			}
			spec.Imported = map[string]bool{"db": true}
			generated, err := recoverylaunch.GeneratedCompose(spec, "/isolated", "project")
			var cfg struct {
				Services map[string]struct {
					Image   string
					Volumes []struct{ Source, Target string }
				}
			}
			if err != nil || json.Unmarshal(generated, &cfg) != nil {
				t.Fatal("invalid generated project")
			}
			for _, want := range []struct{ service, ref, source, target string }{{"worker", cacheRef, "/isolated/.xirang-volumes/persist", "/data"}, {"files", proxy, "/isolated/public", "/usr/share/nginx/html"}} {
				s := cfg.Services[want.service]
				if s.Image != index[want.ref].ID || len(s.Volumes) != 1 || s.Volumes[0].Source != want.source || s.Volumes[0].Target != want.target {
					t.Fatalf("%s lost image identity or data mount", want.service)
				}
			}
		})
	}
}
