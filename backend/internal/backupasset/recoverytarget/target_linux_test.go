//go:build linux

package recoverytarget

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const job = "0123456789abcdef0123456789abcdef"

type fixture struct {
	root, parent, jobDir, payload string
	inspect                       Request
	items                         []Item
	markerSHA                     string
	payloadIdentity               Identity
}

func newUnpreparedFixture(t *testing.T) fixture {
	t.Helper()
	root := t.TempDir()
	parent := filepath.Join(root, "destination")
	jobs := filepath.Join(root, "jobs")
	jobDir := filepath.Join(jobs, job)
	payload := filepath.Join(jobDir, "payload")
	for _, p := range []string{parent, jobs, jobDir} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	marker := []byte("authenticated workspace marker")
	if err := os.WriteFile(filepath.Join(jobDir, workspaceMarker), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	markerDigest := sha256.Sum256(marker)
	h := sha256.Sum256([]byte("hello restored world\n"))
	empty := sha256.Sum256(nil)
	return fixture{root: root, parent: parent, jobDir: jobDir, payload: payload,
		markerSHA: hex.EncodeToString(markerDigest[:]),
		inspect:   Request{Version: 1, Operation: "inspect", JobID: job, Root: root, Parent: "destination", Name: "restored"},
		items:     []Item{{Path: "", Type: "directory"}, {Path: "nested", Type: "directory"}, {Path: "nested/data", Type: "regular", Size: 21, SHA256: hex.EncodeToString(h[:])}, {Path: "empty", Type: "regular", Size: 0, SHA256: hex.EncodeToString(empty[:])}, {Path: "link", Type: "symlink", LinkTarget: "nested/data"}},
	}
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	f := newUnpreparedFixture(t)
	prepared := Execute(f.prepareRequest(t))
	if prepared.Outcome != Prepared || prepared.PayloadIdentity == nil {
		t.Fatalf("prepare: %+v", prepared)
	}
	f.payloadIdentity = *prepared.PayloadIdentity
	if err := os.Mkdir(filepath.Join(f.payload, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.payload, "nested", "data"), []byte("hello restored world\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.payload, "empty"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nested/data", filepath.Join(f.payload, "link")); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) prepareRequest(t *testing.T) Request {
	t.Helper()
	inspect := Execute(f.inspect)
	if inspect.Outcome != Ready || inspect.Identity == nil {
		t.Fatalf("inspect: %+v", inspect)
	}
	r := f.inspect
	r.Operation, r.Expected = "prepare", inspect.Identity
	r.ExpectedWorkspaceMarkerSHA256 = f.markerSHA
	return r
}

func (f fixture) publishRequest(t *testing.T) Request {
	t.Helper()
	inspect := Execute(f.inspect)
	if inspect.Outcome != Ready || inspect.Identity == nil {
		t.Fatalf("inspect: %+v", inspect)
	}
	r := f.inspect
	r.Operation, r.Expected, r.Items = "publish", inspect.Identity, append([]Item(nil), f.items...)
	r.ExpectedWorkspaceMarkerSHA256 = f.markerSHA
	r.ExpectedPayloadIdentity = &f.payloadIdentity
	return r
}

func serveRequest(t *testing.T, req Request) Response {
	t.Helper()
	frame, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := Serve(bytes.NewReader(frame), &output); err != nil {
		t.Fatal(err)
	}
	var result Response
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), req.Root) || strings.Contains(output.String(), "nested/data") {
		t.Fatal("response exposes paths")
	}
	return result
}

func TestInspectAndPublishRealTree(t *testing.T) {
	f := newFixture(t)
	info := serveRequest(t, f.inspect)
	if info.Outcome != Ready || info.Identity == nil || info.AvailableBytes == nil {
		t.Fatalf("inspect: %+v", info)
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(f.parent, &stat); err != nil {
		t.Fatal(err)
	}
	if stat.Bsize <= 0 {
		t.Fatalf("invalid filesystem block size: %d", stat.Bsize)
	}
	// Other processes can change free space between the two calls. The sampled
	// value must still count whole blocks within this filesystem's capacity.
	blockSize := uint64(stat.Bsize)
	if available := *info.AvailableBytes; available%blockSize != 0 || available/blockSize > stat.Blocks {
		t.Fatalf("available bytes %d do not match filesystem geometry: %d blocks of %d bytes", available, stat.Blocks, blockSize)
	}
	r := f.inspect
	r.Operation, r.Expected, r.Items = "publish", info.Identity, f.items
	r.ExpectedWorkspaceMarkerSHA256, r.ExpectedPayloadIdentity = f.markerSHA, &f.payloadIdentity
	result := serveRequest(t, r)
	if result.Outcome != Published || result.PublishedIdentity == nil || result.ItemCount != 5 || result.LogicalBytes != 21 {
		t.Fatalf("publish: %+v", result)
	}
	destination := filepath.Join(f.parent, "restored")
	if content, err := os.ReadFile(filepath.Join(destination, "nested", "data")); err != nil || string(content) != "hello restored world\n" {
		t.Fatalf("content %q, %v", content, err)
	}
	if link, err := os.Readlink(filepath.Join(destination, "link")); err != nil || link != "nested/data" {
		t.Fatalf("link %q, %v", link, err)
	}
	if _, err := os.Stat(f.payload); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("payload remains: %v", err)
	}
	if marker, err := os.ReadFile(filepath.Join(f.jobDir, workspaceMarker)); err != nil || string(marker) != "authenticated workspace marker" {
		t.Fatalf("marker %q, %v", marker, err)
	}
	conflict := serveRequest(t, f.inspect)
	if conflict.Outcome != Conflict || conflict.Identity == nil || conflict.AvailableBytes == nil {
		t.Fatalf("conflict inspect: %+v", conflict)
	}
}

func TestConflictNeverReplacesDestination(t *testing.T) {
	f := newFixture(t)
	r := f.publishRequest(t)
	destination := filepath.Join(f.parent, "restored")
	if err := os.WriteFile(destination, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Execute(r); got.Outcome != Conflict {
		t.Fatalf("publish: %+v", got)
	}
	if content, err := os.ReadFile(destination); err != nil || string(content) != "existing" {
		t.Fatalf("destination %q, %v", content, err)
	}
	if _, err := os.Stat(f.payload); err != nil {
		t.Fatal(err)
	}
}

func TestNoReplaceSurvivesCompetingWriter(t *testing.T) {
	f := newFixture(t)
	r := f.publishRequest(t)
	op := operations{sync: unix.Fsync, rename: func(oldFD int, old string, newFD int, name string, flags uint) error {
		fd, err := unix.Openat(newFD, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_ = unix.Close(fd)
		return unix.Renameat2(oldFD, old, newFD, name, flags)
	}}
	if got := execute(r, op); got.Outcome != Conflict {
		t.Fatalf("publish: %+v", got)
	}
	if st, err := os.Stat(filepath.Join(f.parent, "restored")); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("competitor: %v, %v", st, err)
	}
	if _, err := os.Stat(f.payload); err != nil {
		t.Fatal(err)
	}
}

func TestRejectsStaleParentAndUnsafeStaging(t *testing.T) {
	t.Run("replaced parent", func(t *testing.T) {
		f := newFixture(t)
		r := f.publishRequest(t)
		if err := os.Rename(f.parent, f.parent+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(f.parent, 0o700); err != nil {
			t.Fatal(err)
		}
		if got := Execute(r); got.Outcome != Unavailable {
			t.Fatalf("publish: %+v", got)
		}
		if _, err := os.Stat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected destination: %v", err)
		}
		if _, err := os.Stat(f.payload); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("nonprivate job", func(t *testing.T) {
		f := newFixture(t)
		r := f.publishRequest(t)
		if err := os.Chmod(f.jobDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if got := Execute(r); got.Outcome != Unavailable {
			t.Fatalf("publish: %+v", got)
		}
		if _, err := os.Stat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected destination: %v", err)
		}
	})
	t.Run("symlink parent", func(t *testing.T) {
		f := newFixture(t)
		if err := os.Rename(f.parent, f.parent+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(f.parent+"-old", f.parent); err != nil {
			t.Fatal(err)
		}
		if got := Execute(f.inspect); got.Outcome != Unavailable {
			t.Fatalf("inspect: %+v", got)
		}
	})
}

func TestPublicationOfDeepTree(t *testing.T) {
	f := newFixture(t)
	current := f.payload
	relative := ""
	for range 200 {
		current = filepath.Join(current, "d")
		if relative == "" {
			relative = "d"
		} else {
			relative += "/d"
		}
		if err := os.Mkdir(current, 0o700); err != nil {
			t.Fatal(err)
		}
		f.items = append(f.items, Item{Path: relative, Type: "directory"})
	}
	r := f.publishRequest(t)
	if got := Execute(r); got.Outcome != Published {
		t.Fatalf("publish: %+v", got)
	}
	if info, err := os.Stat(filepath.Join(f.parent, "restored", relative)); err != nil || !info.IsDir() {
		t.Fatalf("deep directory: %v, %v", info, err)
	}
}

func TestPublicationPreservesLinuxFilenameCharacters(t *testing.T) {
	f := newFixture(t)
	name := "back\\slash\nname"
	content := []byte("unusual name")
	if err := os.WriteFile(filepath.Join(f.payload, name), content, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	f.items = append(f.items, Item{Path: name, Type: "regular", Size: uint64(len(content)), SHA256: hex.EncodeToString(digest[:])})
	r := f.publishRequest(t)
	if got := Execute(r); got.Outcome != Published {
		t.Fatalf("publish: %+v", got)
	}
	if got, err := os.ReadFile(filepath.Join(f.parent, "restored", name)); err != nil || !bytes.Equal(got, content) {
		t.Fatalf("content %q, %v", got, err)
	}
}

func TestInventoryDriftNeverExposesPartialTree(t *testing.T) {
	cases := []struct {
		name  string
		alter func(*testing.T, fixture)
	}{
		{"content mismatch", func(t *testing.T, f fixture) {
			if err := os.WriteFile(filepath.Join(f.payload, "nested", "data"), []byte("hello corrupted data\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"extra file", func(t *testing.T, f fixture) {
			if err := os.WriteFile(filepath.Join(f.payload, "extra"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing file", func(t *testing.T, f fixture) {
			if err := os.Remove(filepath.Join(f.payload, "empty")); err != nil {
				t.Fatal(err)
			}
		}},
		{"link mismatch", func(t *testing.T, f fixture) {
			p := filepath.Join(f.payload, "link")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../outside", p); err != nil {
				t.Fatal(err)
			}
		}},
		{"hardlink outside", func(t *testing.T, f fixture) {
			if err := os.Link(filepath.Join(f.payload, "empty"), filepath.Join(f.root, "outside")); err != nil {
				t.Fatal(err)
			}
		}},
		{"fifo", func(t *testing.T, f fixture) {
			p := filepath.Join(f.payload, "empty")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(p, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			r := f.publishRequest(t)
			tc.alter(t, f)
			if got := Execute(r); got.Outcome != SourceDrift {
				t.Fatalf("publish: %+v", got)
			}
			if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("partial destination: %v", err)
			}
			if _, err := os.Stat(f.payload); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestValidRequestBeforeFilesystemAccess(t *testing.T) {
	f := newFixture(t)
	if !ValidateRequest(f.inspect) {
		t.Fatal("valid inspect rejected")
	}
	r := f.publishRequest(t)
	if !ValidateRequest(r) {
		t.Fatal("valid publish rejected")
	}
	badRoot := r
	badRoot.Root = "/"
	badLink := r
	badLink.Items = []Item{
		{Path: "", Type: "directory"},
		{Path: "link", Type: "symlink", LinkTarget: "../outside"},
	}
	badIdentity := r
	badIdentity.Expected = nil
	for _, candidate := range []Request{badRoot, badLink, badIdentity} {
		if ValidateRequest(candidate) {
			t.Fatal("invalid request accepted")
		}
	}
}

func TestConfinedSymlinkCycleCanBePublished(t *testing.T) {
	f := newFixture(t)
	if err := os.Symlink("self", filepath.Join(f.payload, "self")); err != nil {
		t.Fatal(err)
	}
	f.items = append(f.items, Item{Path: "self", Type: "symlink", LinkTarget: "self"})
	r := f.publishRequest(t)
	if got := Execute(r); got.Outcome != Published {
		t.Fatalf("publish: %+v", got)
	}
	if target, err := os.Readlink(filepath.Join(f.parent, "restored", "self")); err != nil || target != "self" {
		t.Fatalf("link %q, %v", target, err)
	}
}

func TestLinkEscapesAndSymlinkChainsRejected(t *testing.T) {
	for _, items := range [][]Item{
		{{Path: "", Type: "directory"}, {Path: "a", Type: "symlink", LinkTarget: "../outside"}},
		{{Path: "", Type: "directory"}, {Path: "dir", Type: "directory"}, {Path: "dir/up", Type: "symlink", LinkTarget: ".."}, {Path: "a", Type: "symlink", LinkTarget: "dir/up/../outside"}},
	} {
		f := newFixture(t)
		r := f.publishRequest(t)
		r.Items = items
		if got := Execute(r); got.Outcome != InvalidRequest {
			t.Fatalf("unsafe link: %+v", got)
		}
		if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected destination: %v", err)
		}
	}
}

func TestUncertainPublicationIsNotSuccess(t *testing.T) {
	for _, mode := range []string{"rename response", "parent sync"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			r := f.publishRequest(t)
			renamed := false
			op := operations{
				sync: func(fd int) error {
					if mode == "parent sync" && renamed {
						return unix.EIO
					}
					return unix.Fsync(fd)
				},
				rename: func(a int, b string, c int, d string, flags uint) error {
					if err := unix.Renameat2(a, b, c, d, flags); err != nil {
						return err
					}
					renamed = true
					if mode == "rename response" {
						return unix.EIO
					}
					return nil
				},
			}
			if got := execute(r, op); got.Outcome != Unknown {
				t.Fatalf("publish: %+v", got)
			}
			if _, err := os.Stat(filepath.Join(f.parent, "restored")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPublishAtApprovedRootAndRejectsStaleRoot(t *testing.T) {
	t.Run("root parent", func(t *testing.T) {
		f := newFixture(t)
		f.inspect.Parent = ""
		r := f.publishRequest(t)
		if got := Execute(r); got.Outcome != Published {
			t.Fatalf("publish: %+v", got)
		}
		if content, err := os.ReadFile(filepath.Join(f.root, "restored", "nested", "data")); err != nil || string(content) != "hello restored world\n" {
			t.Fatalf("content %q, %v", content, err)
		}
	})
	t.Run("root identity mismatch", func(t *testing.T) {
		f := newFixture(t)
		r := f.publishRequest(t)
		r.Expected.Root.MountID++
		if got := Execute(r); got.Outcome != Unavailable {
			t.Fatalf("publish: %+v", got)
		}
		if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("partial destination: %v", err)
		}
	})
}

func TestPrePublicationSyncFailureDoesNotExposeTree(t *testing.T) {
	f := newFixture(t)
	r := f.publishRequest(t)
	op := operations{sync: func(int) error { return unix.EIO }, rename: unix.Renameat2}
	if got := execute(r, op); got.Outcome != Unavailable {
		t.Fatalf("publish: %+v", got)
	}
	if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial destination: %v", err)
	}
	if _, err := os.Stat(f.payload); err != nil {
		t.Fatal(err)
	}
}

func TestReplacedInventoryEntryIsDetected(t *testing.T) {
	f := newFixture(t)
	r := f.publishRequest(t)
	changed := false
	op := operations{rename: unix.Renameat2, sync: func(fd int) error {
		var st unix.Stat_t
		if unix.Fstat(fd, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR && !changed {
			changed = true
			if err := os.WriteFile(filepath.Join(f.payload, "empty"), []byte("changed"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return unix.Fsync(fd)
	}}
	if got := execute(r, op); got.Outcome != SourceDrift {
		t.Fatalf("publish: %+v", got)
	}
	if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial destination: %v", err)
	}
}

func TestStrictSingleRequestFrames(t *testing.T) {
	f := newFixture(t)
	good, err := json.Marshal(f.inspect)
	if err != nil {
		t.Fatal(err)
	}
	frames := [][]byte{
		append(append([]byte(nil), good...), good...),
		append(append([]byte(nil), good...), []byte(" garbage")...),
		bytes.Replace(good, []byte(`"schema_version":1`), []byte(`"schema_version":1,"schema_version":1`), 1),
		bytes.Replace(good, []byte(`"schema_version"`), []byte(`"Schema_Version"`), 1),
		bytes.Replace(good, []byte(`"operation":"inspect"`), []byte(`"operation":"inspect","items":null`), 1),
		bytes.Replace(good, []byte(`"operation":"inspect"`), []byte(`"operation":"inspect","unknown":1`), 1),
		bytes.Replace(good, []byte(`"schema_version":1`), []byte(`"schema_version":2`), 1),
		bytes.Replace(good, []byte(`"parent":"destination"`), []byte(`"parent":null`), 1),
		bytes.Replace(good, []byte(`"destination"`), []byte{'"', 0xff, '"'}, 1),
		[]byte(`[]`), []byte(`{`),
	}
	for i, frame := range frames {
		var output bytes.Buffer
		if err := Serve(bytes.NewReader(frame), &output); err != nil {
			t.Fatal(err)
		}
		var got Response
		if err := json.Unmarshal(output.Bytes(), &got); err != nil || got.Outcome != InvalidRequest {
			t.Fatalf("frame %d: %s, %v", i, output.String(), err)
		}
	}
	var output bytes.Buffer
	oversized := io.MultiReader(bytes.NewReader(good), io.LimitReader(zeroReader{}, MaxFrameBytes))
	if err := Serve(oversized, &output); err != nil {
		t.Fatal(err)
	}
	var got Response
	if err := json.Unmarshal(output.Bytes(), &got); err != nil || got.Outcome != InvalidRequest {
		t.Fatalf("oversized: %s, %v", output.String(), err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }
