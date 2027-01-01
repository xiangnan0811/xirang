//go:build linux

package executor

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/secure"
)

func TestComposedRecoveryReceiptBindsExactSources(t *testing.T) {
	job := strings.Repeat("a", 32)
	id := strings.Repeat("b", 64)
	evidence := RecoverySourceEvidence{JobID: job, ProjectName: "xirang-" + job, Directory: "/restored", ServiceIDs: map[string]string{"app": id}, ServiceImages: map[string]string{"app": "sha256:" + strings.Repeat("c", 64)}}
	task := model.Task{NodeID: 2}
	source := backupsource.Source{ID: "files", Kind: backupsource.KindFiles, NodeID: 2, Path: "/restored/web", Output: "web"}
	cfg := backupsource.Config{Version: 2, Sources: []backupsource.Source{source}}
	ctx := WithRecoverySourceEvidence(t.Context(), evidence)
	evidence.ServiceIDs["app"] = "changed"
	if err := validateRecoverySources(ctx, task, cfg); err != nil {
		t.Fatal(err)
	}
	app := &ComposeDiscovery{Ready: true, EncryptionAvailable: true, Services: 1, serviceIDs: map[string]string{"app": id}}
	projects := map[string]*ComposeDiscovery{"files": app}
	if err := matchRecoveryServices(ctx, projects); err != nil {
		t.Fatal(err)
	}
	app.serviceIDs["app"] = strings.Repeat("d", 64)
	if matchRecoveryServices(ctx, projects) == nil {
		t.Fatal("accepted replacement container")
	}
	app.serviceIDs["app"] = id
	if matchRecoveryServices(ctx, nil) == nil {
		t.Fatal("accepted missing application")
	}
	projects["duplicate"] = app
	if matchRecoveryServices(ctx, projects) == nil {
		t.Fatal("accepted duplicate service across sources")
	}
	for _, change := range []func(*RecoverySourceEvidence){
		func(e *RecoverySourceEvidence) { e.ProjectName = "other" },
		func(e *RecoverySourceEvidence) { e.Directory = "/restored/web" },
		func(e *RecoverySourceEvidence) { e.ServiceImages = nil },
		func(e *RecoverySourceEvidence) { e.PGDigests = map[string][]string{"app": {strings.Repeat("d", 64)}} },
	} {
		ev, _ := RecoverySourceEvidenceFromContext(ctx)
		change(&ev)
		if validateRecoverySources(WithRecoverySourceEvidence(t.Context(), ev), task, cfg) == nil {
			t.Fatal("unbound recovery scope accepted")
		}
	}
	cfg.Sources[0].NodeID = 3
	if validateRecoverySources(ctx, task, cfg) == nil {
		t.Fatal("accepted different source node")
	}
}

func TestComposedRecoveryRecapturesOnlyLiveContent(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync unavailable")
	}
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	ctx := t.Context()
	workspace := t.TempDir()
	base := filepath.Join(workspace, "source[1]")
	write := func(relative, body string) {
		t.Helper()
		file := filepath.Join(base, relative)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const project = "web[*]?"
	const live = project + "/.xirang-volumes/data"
	const retired = "sql/.xirang-volumes/pgdata"
	old := strings.Repeat("c", 64) + ".tar"
	write(project+"/.xirang-images/"+old, "previous image")
	write(project+"/.xirang-images/index.json", "previous index")
	write("sql/.xirang-images/pg-import.json", `["db"]`)
	write(retired+"/old", "retired database")
	write(live+"/record", "latest change")
	write(project+"/compose.yaml", "services: {}")
	write(project+"/service.env", "disposable configuration")
	write("webxyz/document", "ordinary")
	write("sql/compose.yaml", "services: {}")
	src := backupsource.Source{ID: "files", Kind: backupsource.KindFiles, NodeID: 1, Path: base, Output: "application"}
	app := &ComposeDiscovery{projects: map[string]composeProject{project: {Volumes: map[string]string{"data": filepath.Join(base, live)}}, "sql": {RetiredPGVolumes: map[string]bool{"pgdata": true}}}}
	entries, err := composeInventory(ctx, model.Node{}, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRecoveryEntries(src, app, entries); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []recoverylaunch.Entry{
		{Path: project + "/.xirang-images/notes", Type: recoverylaunch.RegularFile},
		{Path: project + "/.xirang-volumes/unknown", Type: recoverylaunch.Directory},
		{Path: "other/.xirang-images", Type: recoverylaunch.Directory},
		{Path: ".xirang-compose-unknown.json", Type: recoverylaunch.RegularFile},
		{Path: project + "/.xirang-images/" + old, Type: recoverylaunch.Symlink},
	} {
		if err := checkRecoveryEntries(src, app, append(entries, invalid)); err == nil {
			t.Fatal("would silently drop unrelated data")
		}
	}
	app.projects[project].Volumes["data"] = "/other"
	if err := checkRecoveryEntries(src, app, entries); err == nil {
		t.Fatal("accepted volume outside delivered project")
	}
	app.projects[project].Volumes["data"] = filepath.Join(base, live)
	task := model.Task{NodeID: 1, Node: model.Node{ID: 1}}
	policy := rsyncconfinement.Policy{}
	output := filepath.Join(workspace, "next")
	filtered := projectExcludes(src, app)
	if err := captureComposedFiles(ctx, task, policy, filtered, output, workspace, nil); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{project + "/.xirang-images", live, retired, "sql/.xirang-images"} {
		if _, err := os.Lstat(filepath.Join(output, rel)); !os.IsNotExist(err) {
			t.Fatal("old payload included by directory capture")
		}
	}
	if body, err := os.ReadFile(filepath.Join(output, "webxyz/document")); err != nil || string(body) != "ordinary" {
		t.Fatal("ordinary sibling lost")
	}
	target := filepath.Join(output, live)
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	volume := backupsource.Source{ID: src.ID, Kind: backupsource.KindFiles, Path: filepath.Join(base, live) + "/", Output: filepath.Join(src.Output, live)}
	if err := captureComposedFiles(ctx, task, policy, volume, target, workspace, nil); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(target, "record")); err != nil || string(body) != "latest change" {
		t.Fatal("fresh volume contents missing")
	}
	if err := verifyComposedFiles(ctx, task, policy, filtered, output); err != nil {
		t.Fatal(err)
	}
	if err := verifyComposedFiles(ctx, task, policy, volume, target); err != nil {
		t.Fatal(err)
	}
	write(live+"/record", "newer write")
	if verifyComposedFiles(ctx, task, policy, volume, target) == nil {
		t.Fatal("missed write in live volume")
	}
	item := backupsource.InventoryItem{Output: src.Output}
	if err := sealComposedConfigs(output, &item, []string{project + "/compose.yaml", project + "/service.env", "sql/compose.yaml"}); err != nil {
		t.Fatal(err)
	}
	sealed, err := os.ReadFile(filepath.Join(output, project, "service.env"))
	if err != nil || bytes.Contains(sealed, []byte("disposable configuration")) {
		t.Fatal("configuration leaked")
	}
	raw, err := backupsource.OpenSealedConfig(src.Output+"/"+project+"/service.env", sealed)
	if err != nil || string(raw) != "disposable configuration" {
		t.Fatal("new sealed config is unreadable")
	}
}

func TestComposedRecoveryRejectsOrphanManagementFile(t *testing.T) {
	root := t.TempDir()
	name := ".xirang-compose-" + strings.Repeat("a", 32) + ".json"
	if err := os.WriteFile(filepath.Join(root, name), []byte(`{"services":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: []backupsource.Source{{NodeID: 1, ID: "orphan", Kind: "files", Path: root, Output: "app"}}})
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{NodeID: 1, BackupSourcesJSON: cfg}
	result, err := PrepareComposedBackupWithNodes(t.Context(), task, nil, nil, nil, func(context.Context, uint) (model.Node, error) { return model.Node{ID: 1}, nil })
	if result != nil {
		_ = result.Close()
		t.Fatal("orphan management file became a plaintext backup")
	}
	if err == nil {
		t.Fatal("unverified project accepted")
	}
}
