//go:build linux

package recoverytarget

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func withFidelity(item Item, mode uint32) Item {
	uid, gid := uint32(os.Geteuid()), uint32(os.Getegid())
	mtime := int64(1700000000123456789)
	item.Mode, item.UID, item.GID, item.MtimeNS = &mode, &uid, &gid, &mtime
	return item
}

func TestFidelityPublication(t *testing.T) {
	f := newFixture(t)
	if err := os.Mkdir(filepath.Join(f.payload, "nested", ".空"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := f.publishRequest(t)
	for i, mode := range []uint32{0, 0o750, 0o751, 0o640, 0o777} {
		if i > 0 {
			r.Items[i] = withFidelity(r.Items[i], mode)
		}
	}
	r.Items = append(r.Items, withFidelity(Item{Path: "nested/.空", Type: "directory"}, 0o710))
	r.Items[2].HardlinkGroup = strings.Repeat("1", 64)
	for _, name := range []string{"copy", "nested/other"} {
		if err := os.WriteFile(filepath.Join(f.payload, name), []byte("hello restored world\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		other := r.Items[2]
		other.Path = name
		r.Items = append(r.Items, other)
	}
	got := serveRequest(t, r)
	if got.Outcome != Published || got.FidelityLimited || got.LogicalBytes != 63 || got.ItemCount != 8 {
		t.Fatalf("publication: %+v", got)
	}
	root := filepath.Join(f.parent, r.Name)
	var inode uint64
	for _, item := range r.Items[1:] {
		var st unix.Stat_t
		if err := unix.Lstat(filepath.Join(root, item.Path), &st); err != nil {
			t.Fatal(err)
		}
		if st.Mode&0o7777 != *item.Mode || st.Mtim.Nano() != *item.MtimeNS || st.Uid != *item.UID || st.Gid != *item.GID {
			t.Fatalf("%q: mode %o, mtime %d, owner %d:%d", item.Path, st.Mode, st.Mtim.Nano(), st.Uid, st.Gid)
		}
		if item.HardlinkGroup != "" {
			if st.Nlink != 3 || inode != 0 && inode != st.Ino {
				t.Fatalf("%q: broken hard link group", item.Path)
			}
			inode = st.Ino
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "link")); err != nil || string(data) != "hello restored world\n" {
		t.Fatalf("link contents %q, %v", data, err)
	}
}

func TestFidelityRejectsInconsistentGroupBeforeMutation(t *testing.T) {
	f := newFixture(t)
	r := f.publishRequest(t)
	for _, i := range []int{2, 3} {
		r.Items[i] = withFidelity(r.Items[i], 0o755)
		r.Items[i].HardlinkGroup = strings.Repeat("d", 64)
	}
	if got := serveRequest(t, r); got.Outcome != InvalidRequest {
		t.Fatalf("inconsistent group: %+v", got)
	}
	if st, err := os.Stat(filepath.Join(f.payload, "nested", "data")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("modified before validation: %v %v", st, err)
	}
	if _, err := os.Lstat(filepath.Join(f.parent, r.Name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid tree was exposed")
	}
}

func TestFidelityLegacyAndRestrictedModes(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode uint32
		want os.FileMode
	}{
		{"legacy", 0, 0o600}, {"setid", 0o6755, 0o755}, {"other owner", 0o755, 0o700},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "other owner" && os.Geteuid() == 0 {
				t.Skip("requires a non-root login")
			}
			f := newFixture(t)
			r := f.publishRequest(t)
			if tc.mode != 0 {
				r.Items[2] = withFidelity(r.Items[2], tc.mode)
				if tc.name == "other owner" {
					*r.Items[2].UID = 0
				}
			}
			if got := serveRequest(t, r); got.Outcome != Published || !got.FidelityLimited {
				t.Fatalf("missing limitation: %+v", got)
			}
			st, err := os.Stat(filepath.Join(f.parent, r.Name, "nested", "data"))
			if err != nil || st.Mode() != tc.want {
				t.Fatalf("mode: %v, %v", st, err)
			}
		})
	}
}

func TestFidelityManagedPublication(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome Outcome
		limited bool
	}{
		{"private", Published, false},
		{"original missing metadata", Published, true},
		{"original restricted", Published, true},
		{"nonprivate file", SourceDrift, false},
		{"nonprivate directory", SourceDrift, false},
		{"conflicting source attributes", InvalidRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUnpreparedFixture(t)
			prepared := Execute(f.prepareRequest(t))
			if prepared.Outcome != Prepared || prepared.PayloadIdentity == nil {
				t.Fatalf("prepare: %+v", prepared)
			}
			f.payloadIdentity = *prepared.PayloadIdentity
			f.items = []Item{{Type: "directory"}, {Path: ".xirang-sources.json", Type: "regular", Generated: true}, {Path: "db", Type: "directory", Generated: true}, {Path: "db/app.dump", Type: "regular", Generated: true}, withFidelity(Item{Path: "app.db", Type: "regular"}, 0o600)}
			for i := 1; i < len(f.items); i++ {
				item := &f.items[i]
				name := filepath.Join(f.payload, item.Path)
				if item.Type == "directory" {
					if err := os.Mkdir(name, 0o700); err != nil {
						t.Fatal(err)
					}
					continue
				}
				body := []byte(item.Path)
				item.Size, item.SHA256 = uint64(len(body)), fmt.Sprintf("%x", sha256.Sum256(body))
				if err := os.WriteFile(name, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.name {
			case "original missing metadata":
				f.items[4].Mode, f.items[4].UID, f.items[4].GID, f.items[4].MtimeNS = nil, nil, nil, nil
			case "original restricted":
				*f.items[4].Mode = 0o4600
			case "nonprivate file":
				if err := os.Chmod(filepath.Join(f.payload, "db/app.dump"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "nonprivate directory":
				if err := os.Chmod(filepath.Join(f.payload, "db"), 0o755); err != nil {
					t.Fatal(err)
				}
			case "conflicting source attributes":
				f.items[4].Generated = true
			}
			got := serveRequest(t, f.publishRequest(t))
			if got.Outcome != tc.outcome || got.FidelityLimited != tc.limited {
				t.Fatalf("publication: %+v", got)
			}
			destination := filepath.Join(f.parent, f.inspect.Name)
			if tc.outcome != Published {
				if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("invalid tree exposed")
				}
				return
			}
			for _, item := range f.items[1:4] {
				info, err := os.Lstat(filepath.Join(destination, item.Path))
				want := os.FileMode(0o600)
				if item.Type == "directory" {
					want = 0o700
				}
				if err != nil || info.Mode().Perm() != want {
					t.Fatalf("nonprivate output %q: %v %v", item.Path, info, err)
				}
			}
		})
	}
}

func TestFidelityPrepareLateConflict(t *testing.T) {
	f := newUnpreparedFixture(t)
	r := f.prepareRequest(t)
	name := filepath.Join(f.parent, r.Name)
	created := false
	op := operations{mkdir: unix.Mkdirat, sync: func(fd int) error {
		if !created {
			created = true
			if err := os.Symlink("missing", name); err != nil {
				t.Fatal(err)
			}
		}
		return unix.Fsync(fd)
	}}
	if got := execute(r, op); got.Outcome != Conflict || got.PayloadIdentity != nil {
		t.Fatalf("late conflict acknowledged: %+v", got)
	}
	if target, err := os.Readlink(name); err != nil || target != "missing" {
		t.Fatalf("competing entry changed: %s %v", target, err)
	}
}
