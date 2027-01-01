package executor

import (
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

func TestComposeRecoveredPGIndependentVolume(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("DATA_ENCRYPTION_LEGACY_KEY", "")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	dir := t.TempDir()
	root := filepath.Join(dir, "db-source")
	old := filepath.Join(root, "sql/.xirang-volumes/state")
	if err := os.MkdirAll(old, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := []byte("services:\n  db:\n    image: postgres:17\n    volumes: [state:/var/lib/postgresql/data]\nvolumes:\n  state: {}\n")
	if err := os.WriteFile(filepath.Join(root, "sql/compose.yaml"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	job := strings.Repeat("f", 32)
	id := strings.Repeat("a", 64)
	image := "sha256:" + strings.Repeat("b", 64)
	digests := []string{strings.Repeat("c", 64), strings.Repeat("d", 64)}
	e := RecoverySourceEvidence{Directory: dir, JobID: job, ProjectName: "xirang-" + job, ServiceIDs: map[string]string{"db": id}, ServiceImages: map[string]string{"db": image}, PGDigests: map[string][]string{"db": digests}}
	binding := recoverylaunch.PGImportBinding(e.ProjectName, "db", "postgres:17", digests)
	pg := managedContainer{ID: id, Name: recoverylaunch.ComposeContainerName(e.ProjectName, recoverylaunch.ComposeService{Name: "db"}), ImageID: image, Hash: binding, PG: binding, Mounts: map[string]managedMount{"/var/lib/postgresql/data": {Volume: strings.Repeat("e", 64)}}}
	verify := func(c managedContainer) (*ComposeDiscovery, error) {
		inventory, err := composeInventory(t.Context(), model.Node{}, root)
		if err != nil {
			t.Fatal(err)
		}
		entries := map[string]recoverylaunch.EntryType{}
		for _, v := range inventory {
			entries[v.Path] = v.Type
		}
		live := &managedProject{Services: map[string]managedContainer{"db": c}, Images: map[string]managedImage{image: {Platform: "linux/amd64", Size: 1024}}, NetworkID: strings.Repeat("8", 64), Internal: true}
		app := &ComposeDiscovery{Projects: 1, configs: map[string][32]byte{}, serviceIDs: map[string]string{}, projects: map[string]composeProject{}}
		return verifyDelivered(t.Context(), model.Node{}, root, inventory, entries, e, app, live)
	}
	app, err := verify(pg)
	if err != nil || !app.Ready || !slices.Equal(app.RecoveryRetiredPGVolumeKeys(), []string{"sql/.xirang-volumes/state"}) || len(app.RecoveryVolumeKeys()) != 0 || len(app.WriterIDs) != 0 {
		t.Fatal("isolated PG treated as a file-backed service")
	}
	output := t.TempDir()
	images := filepath.Join(output, ".xirang-images")
	if err = os.Mkdir(images, 0700); err != nil {
		t.Fatal(err)
	}
	if err = writeImageIndex(images, app.projects["sql"]); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(images, "pg-import.json"))
	if err != nil || string(marker) != `["db"]` {
		t.Fatal("missing independent import requirement")
	}
	data, err := os.ReadFile(filepath.Join(images, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index map[string]recoverylaunch.ImageCopy
	if json.Unmarshal(data, &index) != nil || index["postgres:17"].ID != image {
		t.Fatal("wrong database image")
	}
	withOld := pg
	withOld.WorkDir = dir
	withOld.Config = managedConfig(e)
	if _, err = verify(withOld); err == nil {
		t.Fatal("imported PG accepted with ordinary compose labels")
	}
	badMount := pg
	badMount.Mounts = map[string]managedMount{"/var/lib/postgresql/data": {Source: old}}
	if _, err = verify(badMount); err == nil {
		t.Fatal("accepted stale PG bind")
	}
	if err = os.Remove(old); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Dir(old)); err != nil {
		t.Fatal(err)
	}
	if next, err := verify(pg); err != nil || len(next.RecoveryRetiredPGVolumeKeys()) != 0 {
		t.Fatal("next generation required the obsolete volume")
	}
	slices.Reverse(digests)
	if _, err = verify(pg); err == nil {
		t.Fatal("wrong archive order accepted")
	}
}

func TestComposeRecoveredProjectRejectsIdentityDrift(t *testing.T) {
	e := RecoverySourceEvidence{Directory: "/delivered", JobID: strings.Repeat("1", 32), ServiceIDs: map[string]string{"app": strings.Repeat("2", 64)}, ServiceImages: map[string]string{"app": "sha256:" + strings.Repeat("3", 64)}}
	e.ProjectName = "xirang-" + e.JobID
	original := managedContainer{ID: e.ServiceIDs["app"], ImageID: e.ServiceImages["app"], Config: managedConfig(e), WorkDir: e.Directory}
	p := managedProject{Services: map[string]managedContainer{"app": original}, Images: map[string]managedImage{original.ImageID: {Platform: "linux/amd64", Size: 1024}}, NetworkID: strings.Repeat("4", 64), Config: `{"services":{"app":{}}}`}
	if _, err := p.verify(e); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*managedContainer){func(c *managedContainer) { c.ID = strings.Repeat("5", 64) }, func(c *managedContainer) { c.ImageID = "sha256:" + strings.Repeat("6", 64) }, func(c *managedContainer) { c.WorkDir += "/app" }, func(c *managedContainer) { c.Config = "/delivered/app/compose.yaml" }, func(c *managedContainer) { c.PG = "forged" }} {
		next := original
		change(&next)
		p.Services["app"] = next
		if _, err := p.verify(e); err == nil {
			t.Fatal("accepted changed receipt or management labels")
		}
	}
}
