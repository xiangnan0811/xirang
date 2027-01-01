package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

func TestComposeEvidenceImageScope(t *testing.T) {
	id := "sha256:" + strings.Repeat("a", 64)
	p := composeProject{Images: map[string]recoverylaunch.ImageCopy{"private:one": {ID: id}, "private:two": {ID: id}}, Sizes: map[string]int64{id: 900712}}
	app := ComposeDiscovery{Projects: 2, projects: map[string]composeProject{"first": p, "second": p}}
	app.measureImages()
	if app.ImageBytes == nil || *app.ImageBytes != 1801424 || app.ImageBytesScope != "project_images" || app.Images != 2 || app.ImageStatus != "copy_planned" {
		t.Fatal("expected one archive per project, deduplicating local tags")
	}
	data, err := json.Marshal(app)
	if err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), id) || strings.Contains(string(data), "preserved") {
		t.Fatal("invalid public preflight evidence")
	}
	delete(p.Sizes, id)
	app = ComposeDiscovery{Projects: 1, projects: map[string]composeProject{"first": p}}
	app.measureImages()
	if app.ImageBytes != nil || !slices.Contains(app.Missing, "image") {
		t.Fatal("missing Size was interpreted as zero")
	}
	app = ComposeDiscovery{Projects: 2, projects: map[string]composeProject{}, ImageStatus: "download_required"}
	app.measureImages()
	if app.ImageBytes != nil || app.ImageStatus != "download_required" {
		t.Fatal("unavailable image counted as a local copy")
	}
}

func TestComposeEvidenceEncryptionAndMissing(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "")
	t.Setenv("DATA_ENCRYPTION_LEGACY_KEY", "")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	if composeEncryptionAvailable() {
		t.Fatal("development-only key cannot protect future recovery points")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".xirang-volumes"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte("services:\n  app:\n    image: app:1\n    env_file: private.env\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app, err := DiscoverCompose(context.Background(), model.Node{}, root)
	if err == nil || app == nil || app.Ready || app.ConfigStatus != "unavailable" || !slices.Equal(app.Missing, []string{"encryption", "project", "secret"}) {
		t.Fatal("unverified project, missing env and encryption not distinguished")
	}
	wire, err := json.Marshal(app)
	if err != nil || strings.Contains(string(wire), "private.env") || strings.Contains(string(wire), root) {
		t.Fatal("path disclosure")
	}
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	if !composeEncryptionAvailable() {
		t.Fatal("valid stable key failed isolated envelope round trip")
	}
}

func TestComposeEvidenceAllRunningOrNone(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	app := ComposeDiscovery{Ready: true, Services: 2, serviceIDs: map[string]string{"pg": b, "app": a}}
	if !slices.Equal(app.RecoveryContainerIDs(), []string{a, b}) || app.RecoveryServiceIDs()["pg"] != b {
		t.Fatal("incomplete database receipt binding")
	}
	delete(app.RecoveryServiceIDs(), "pg")
	if len(app.RecoveryContainerIDs()) != 2 {
		t.Fatal("consumer mutated private evidence")
	}
	app.NamedVolumes = 2
	app.projects = map[string]composeProject{"site": {Volumes: map[string]string{"uploads": "host-private"}}, "": {Volumes: map[string]string{"data": "host-private"}}}
	if !slices.Equal(app.RecoveryVolumeKeys(), []string{".xirang-volumes/data", "site/.xirang-volumes/uploads"}) {
		t.Fatal("wrong project-relative volume keys")
	}
	delete(app.serviceIDs, "pg")
	if app.RecoveryContainerIDs() != nil || app.RecoveryServiceIDs() != nil || app.RecoveryVolumeKeys() != nil {
		t.Fatal("partial project qualified for migration")
	}
}
