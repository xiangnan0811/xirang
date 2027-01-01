//go:build linux

package recoverytarget

import (
	"os"
	"path/filepath"
	"testing"
)

func batchEmptyDirectory(name string) Item {
	return Item{Path: name, Type: "directory", Mode: new(uint32(0750)), UID: new(uint32(os.Geteuid())), GID: new(uint32(os.Getegid())), MtimeNS: new(int64(1800000000123456789)), CreateDirectory: true}
}
func TestRecoveryBatchPublishEmptyBranches(t *testing.T) {
	f := newFixture(t)
	req := f.publishRequest(t)
	req.Items = append(req.Items, batchEmptyDirectory("empty-parent/child"), batchEmptyDirectory("uploads"), batchEmptyDirectory("nested/empty-child"), batchEmptyDirectory("empty-parent"))
	result := serveRequest(t, req)
	if result.Outcome != Published || result.ItemCount != uint64(len(req.Items)) {
		t.Fatalf("publication failed %+v", result)
	}
	for _, name := range []string{"empty-parent/child", "uploads", "nested/empty-child"} {
		dir := filepath.Join(f.parent, req.Name, name)
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatal(name, err)
		}
		st, err := os.Stat(dir)
		if err != nil || st.Mode().Perm() != 0750 || st.ModTime().UnixNano() != 1800000000123456789 {
			t.Fatal("directory metadata lost", err)
		}
	}
}
func TestRecoveryBatchEmptyBranchRejectsDrift(t *testing.T) {
	for _, tc := range []string{"missing unmarked", "collision", "link parent", "generated", "no metadata", "file", "root", "child file", "escape"} {
		t.Run(tc, func(t *testing.T) {
			f := newFixture(t)
			req := f.publishRequest(t)
			item := batchEmptyDirectory("extra")
			want := InvalidRequest
			switch tc {
			case "missing unmarked":
				item.CreateDirectory = false
				want = SourceDrift
			case "collision":
				if err := os.Mkdir(filepath.Join(f.payload, "extra"), 0700); err != nil {
					t.Fatal(err)
				}
				want = SourceDrift
			case "link parent":
				if err := os.Symlink(f.root, filepath.Join(f.payload, "other")); err != nil {
					t.Fatal(err)
				}
				req.Items = append(req.Items, Item{Path: "other", Type: "directory"})
				item.Path = "other/escaped"
				want = SourceDrift
			case "generated":
				item.Generated = true
			case "no metadata":
				item.UID = nil
			case "file":
				req.Items[2].CreateDirectory = true
			case "root":
				item.Path = ""
			case "child file":
				req.Items[2].Path = "extra/data"
			case "escape":
				item.Path = "../escaped"
			}
			req.Items = append(req.Items, item)
			if got := serveRequest(t, req); got.Outcome != want {
				t.Fatalf("got %+v want %s", got, want)
			}
			for _, name := range []string{filepath.Join(f.parent, req.Name), filepath.Join(f.root, "escaped"), filepath.Join(f.jobDir, "escaped")} {
				if _, err := os.Lstat(name); !os.IsNotExist(err) {
					t.Fatal("unexpected output", err)
				}
			}
		})
	}
}
