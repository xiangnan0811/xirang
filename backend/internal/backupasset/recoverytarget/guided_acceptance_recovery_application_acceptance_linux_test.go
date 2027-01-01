//go:build linux

package recoverytarget

import (
	"os"
	"path/filepath"
	"testing"
)

// Exercise the target wire protocol even when Docker is unavailable. One
// destination becomes occupied after inspection, while a second can publish.
func TestGuidedAcceptanceIndependentDestinations(t *testing.T) {
	blocked, good := newFixture(t), newFixture(t)
	first, second := blocked.publishRequest(t), good.publishRequest(t)
	occupied := filepath.Join(blocked.parent, first.Name)
	if err := os.Mkdir(occupied, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(occupied, "keep"), []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := serveRequest(t, first); got.Outcome != Conflict || got.PublishedIdentity != nil {
		t.Fatalf("late collision: %+v", got)
	}
	if err := os.Mkdir(filepath.Join(good.payload, "vacant"), 0o700); err != nil {
		t.Fatal(err)
	}
	second.Items = append(second.Items, Item{Path: "vacant", Type: "directory"})
	if got := serveRequest(t, second); got.Outcome != Published || got.PublishedIdentity == nil {
		t.Fatalf("independent delivery: %+v", got)
	}
	root := filepath.Join(good.parent, second.Name)
	for path, mode := range map[string]os.FileMode{"vacant": 0o700, "nested": 0o700, "nested/data": 0o600} {
		info, err := os.Lstat(filepath.Join(root, path))
		if err != nil || info.Mode().Perm() != mode || info.IsDir() != (path != "nested/data") {
			t.Fatalf("delivered %s: %v, %v", path, info, err)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(root, "vacant")); err != nil || len(entries) != 0 {
		t.Fatalf("empty directory: %v, %v", entries, err)
	}
	if link, err := os.Readlink(filepath.Join(root, "link")); err != nil || link != "nested/data" {
		t.Fatalf("relative link: %q, %v", link, err)
	}
	for file, want := range map[string]string{
		filepath.Join(occupied, "keep"):        "existing",
		filepath.Join(blocked.payload, "link"): "hello restored world\n",
		filepath.Join(root, "link"):            "hello restored world\n",
	} {
		if data, err := os.ReadFile(file); err != nil || string(data) != want {
			t.Fatalf("unexpected content for %s: %v", file, err)
		}
	}
}
