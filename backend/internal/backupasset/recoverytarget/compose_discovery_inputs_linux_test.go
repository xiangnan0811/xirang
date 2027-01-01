//go:build linux

package recoverytarget

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

func compileDelivery(t *testing.T, req *Request, root string) string {
	t.Helper()
	var items []recoverylaunch.Entry
	for _, it := range req.Items {
		if it.Path == "" {
			continue
		}
		kind := recoverylaunch.EntryType(it.Type)
		if it.Type == "regular" {
			kind = recoverylaunch.RegularFile
		}
		items = append(items, recoverylaunch.Entry{Path: it.Path, Type: kind})
	}
	r, s, err := recoverylaunch.CompileProjects(items, func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(root, name)) })
	if err != nil || s == nil || r.Status != recoverylaunch.Supported {
		t.Fatalf("compile %v %v", r, err)
	}
	return r.ManifestSHA256
}
func addDeliveryFile(t *testing.T, req *Request, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	req.Items = append(req.Items, Item{Path: name, Type: "regular", Size: uint64(len(content)), SHA256: hashText(content)})
}
func TestLaunchRejectsChangedReadOnlyFile(t *testing.T) {
	for _, multi := range []bool{true, false} {
		for _, action := range []string{"create_container", "compose_up"} {
			req, dir := launchFixture(t, true)
			root := filepath.Dir(dir)
			replaceLaunchManifest(t, &req, dir, "services:\n  app:\n    image: app:1\n    volumes: ['./nginx.conf:/etc/nginx.conf:ro']\n")
			addDeliveryFile(t, &req, root, "files/nginx.conf", "verified")
			if multi {
				if err := os.Mkdir(filepath.Join(root, "side"), 0700); err != nil {
					t.Fatal(err)
				}
				req.Items = append(req.Items, Item{Path: "side", Type: "directory"})
				addDeliveryFile(t, &req, root, "side/compose.yaml", "services:\n  worker:\n    image: worker:1\n")
			}
			hash := compileDelivery(t, &req, root)
			req.Launch.ManifestSHA256 = hash
			if action == "compose_up" {
				req.Launch = &LaunchCommand{Action: action, ManifestSHA256: hash}
			}
			if err := os.WriteFile(filepath.Join(dir, "nginx.conf"), []byte("modified"), 0600); err != nil {
				t.Fatal(err)
			}
			f := &launchFake{open: func() { t.Fatal("Docker contacted after read-only config drift") }}
			if reply := f.execute(req); reply.Outcome != SourceDrift {
				t.Fatalf("%s multi=%v accepted modified bytes: %s", action, multi, reply.Outcome)
			}
		}
	}
}
func TestLaunchManagedBundleOmission(t *testing.T) {
	req, root := launchFixture(t, false)
	base := len(req.Items)
	if err := os.Mkdir(filepath.Join(root, ".xirang-images"), 0700); err != nil {
		t.Fatal(err)
	}
	req.Items = append(req.Items, Item{Path: ".xirang-images", Type: "directory"})
	addDeliveryFile(t, &req, root, ".xirang-images/index.json", `{"louislam/uptime-kuma:1":{"id":"`+launchImageID+`","platform":"linux/`+runtime.GOARCH+`"}}`)
	addDeliveryFile(t, &req, root, ".xirang-images/"+launchImageID[7:]+".tar", "archive")
	digest := compileDelivery(t, &req, root)
	if digest == hashText(launchManifest) {
		t.Fatal("bundle identity missing")
	}
	for _, count := range []int{base, len(req.Items) - 1} {
		for _, action := range []string{"resolve_image", "compose_up"} {
			partial := req
			partial.Items = partial.Items[:count]
			partial.Launch = &LaunchCommand{Action: action, ManifestSHA256: digest}
			if action == "resolve_image" {
				partial.Launch.Service = "app"
			}
			f := &launchFake{open: func() { t.Fatal("fell back to mutable tag") }}
			if r := f.execute(partial); r.Outcome != SourceDrift {
				t.Fatalf("partial %s %s", action, r.Outcome)
			}
		}
	}
	req.Launch.ManifestSHA256 = digest
	req.Launch.ImageID = "sha256:" + strings.Repeat("f", 64)
	f := &launchFake{}
	if r := f.execute(req); r.Outcome != SourceDrift || len(f.calls) > 0 {
		t.Fatal("accepted a same-tag different ID on Engine create")
	}
}
func TestLaunchMixedPlatformBeforeAnyLoad(t *testing.T) {
	req, root := launchFixture(t, false)
	other := "arm64"
	if runtime.GOARCH == "arm64" {
		other = "amd64"
	}
	replaceLaunchManifest(t, &req, root, "services:\n  app:\n    image: app:1\n    platform: linux/"+runtime.GOARCH+"\n  zzz:\n    image: next:1\n    platform: linux/"+other+"\n")
	for _, action := range []string{"resolve_image", "compose_up"} {
		req.Launch = &LaunchCommand{Action: action, ManifestSHA256: req.Launch.ManifestSHA256}
		if action == "resolve_image" {
			req.Launch.Service = "app"
		}
		f := &launchFake{open: func() { t.Fatal("opened Docker before validating all platforms") }}
		if r := f.execute(req); r.Launch == nil || r.Launch.Status != recoverydocker.Rejected {
			t.Fatal("late incompatible image not refused")
		}
	}
}
