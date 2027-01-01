//go:build linux

package recoverytarget

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"xirang/backend/internal/backupasset/recoverydocker"
)

func TestLaunchEnvFilePinnedBeforeCreate(t *testing.T) {
	req, dir := launchFixture(t, true)
	replaceLaunchManifest(t, &req, dir, "services:\n  app:\n    image: alpine:3\n    env_file: runtime.env\n")
	file := filepath.Join(dir, "runtime.env")
	value := "MODE=one\n"
	if err := os.WriteFile(file, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
	req.Items = append(req.Items, Item{Path: "files/runtime.env", Type: "regular", Size: uint64(len(value)), SHA256: hashText(value)})
	f := &launchFake{}
	if result := f.execute(req); result.Outcome != Ready || len(f.containerSpec.Environment) != 1 || f.containerSpec.Environment[0].Value != "one" {
		t.Fatalf("env_file missing: %v", result.Outcome)
	}
	f = &launchFake{open: func() {
		if err := os.WriteFile(file, []byte("MODE=two\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}}
	if result := f.execute(req); result.Outcome != SourceDrift || len(f.calls) != 0 {
		t.Fatal("changed env_file reached engine")
	}
}

func TestLaunchWrongArchitectureBeforeImageResolution(t *testing.T) {
	req, root := launchFixture(t, false)
	arch := "arm64"
	if runtime.GOARCH == arch {
		arch = "amd64"
	}
	replaceLaunchManifest(t, &req, root, "services:\n  app:\n    image: app:1\n    platform: linux/"+arch+"\n")
	req.Launch = &LaunchCommand{Action: "resolve_image", ManifestSHA256: req.Launch.ManifestSHA256, Service: "app"}
	engine := &launchFake{}
	reply := engine.execute(req)
	if reply.Launch == nil || reply.Launch.Status != recoverydocker.Rejected || len(engine.calls) != 0 {
		t.Fatal("wrong architecture reached image resolution")
	}
}

func TestLaunchClusterCannotBypassUnsupportedCompose(t *testing.T) {
	req, root := launchFixture(t, false)
	replaceLaunchManifest(t, &req, root, "services:\n  app:\n    build: .\n")
	dump := "--\n-- PostgreSQL database cluster dump\n--\n"
	if err := os.WriteFile(filepath.Join(root, ".xirang-postgres.sql"), []byte(dump), 0600); err != nil {
		t.Fatal(err)
	}
	req.Items = append(req.Items, Item{Path: ".xirang-postgres.sql", Type: "regular", SHA256: hashText(dump), Size: uint64(len(dump))})
	req.Launch = &LaunchCommand{Action: "pg_import", ManifestSHA256: hashText(dump), PGImports: []PGImportCommand{{Scope: "cluster", SHA256: hashText(dump)}}}
	engine := &launchFake{}
	if got := engine.execute(req); got.Outcome != SourceDrift || len(engine.calls) != 0 {
		t.Fatal("unsupported Compose triggered standalone import")
	}
}

func TestLaunchLegacyClusterRejectsTruncatedSQLBeforeDocker(t *testing.T) {
	req, root := launchFixture(t, false)
	dump := "--\n-- PostgreSQL database cluster dump\n--\n"
	if err := os.WriteFile(filepath.Join(root, ".xirang-postgres.sql"), []byte(dump), 0600); err != nil {
		t.Fatal(err)
	}
	req.Items = []Item{{Type: "directory"}, {Path: ".xirang-postgres.sql", Type: "regular", SHA256: hashText(dump), Size: uint64(len(dump))}}
	req.Launch = &LaunchCommand{Action: "pg_import", ManifestSHA256: hashText(dump), PGImports: []PGImportCommand{{Scope: "cluster", SHA256: hashText(dump)}}}
	engine := &launchFake{}
	got := engine.execute(req)
	if got.Launch == nil || got.Launch.Status != recoverydocker.Rejected || len(engine.calls) != 0 {
		t.Fatal("incomplete cluster was not rejected by standalone SQL validation")
	}
	req.Launch.ManifestSHA256 = hashText("different")
	if got := engine.execute(req); got.Outcome != SourceDrift {
		t.Fatal("unbound legacy SQL passed selection")
	}
}

func TestLaunchPGImportsRequireMatchingReceipt(t *testing.T) {
	req, _ := launchFixture(t, true)
	cmd := &LaunchCommand{Action: "pg_import", ManifestSHA256: req.Launch.ManifestSHA256, PGImports: []PGImportCommand{{Scope: "database", SHA256: hashText("dump")}}}
	req.Launch = cmd
	valid := func() bool {
		wire, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		decoded, ok := decodeRequest(wire)
		return ok && ValidateRequest(decoded)
	}
	if !valid() {
		t.Fatal("import frame rejected")
	}
	cmd.Action = "compose_up"
	if valid() {
		t.Fatal("accepted launch without prior PG receipt")
	}
	cmd.PGContainers = []string{launchContainerID}
	if !valid() {
		t.Fatal("bound launch rejected")
	}
	cmd.Action = "describe"
	if valid() {
		t.Fatal("accepted unexpected import on describe")
	}
}
