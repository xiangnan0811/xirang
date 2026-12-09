//go:build linux

package recoverytarget

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDirectHelperUsesBoundParentAndScopedWorkspace(t *testing.T) {
	f := newUnpreparedFixture(t)
	if err := os.Rename(filepath.Join(f.root, "jobs"), filepath.Join(f.parent, ".xirang-guided-jobs")); err != nil {
		t.Fatal(err)
	}
	fd, err := openRoot(f.parent)
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity(fd)
	_ = unix.Close(fd)
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Version: SchemaVersion, Operation: "inspect", JobID: job, Root: f.parent, Name: "restored", DirectParent: &id}
	inspected := serveRequest(t, req)
	if inspected.Outcome != Ready || inspected.Identity == nil || inspected.Identity.Root != id || inspected.Identity.Parent != id {
		t.Fatalf("direct inspect: %+v", inspected)
	}
	req.Operation, req.Expected, req.ExpectedWorkspaceMarkerSHA256 = "prepare", inspected.Identity, f.markerSHA
	prepared := serveRequest(t, req)
	if prepared.Outcome != Prepared || prepared.PayloadIdentity == nil {
		t.Fatalf("direct prepare: %+v", prepared)
	}
	payload := filepath.Join(f.parent, ".xirang-guided-jobs", job, "payload")
	if _, err := os.Stat(payload); err != nil {
		t.Fatal(err)
	}
	req.Operation, req.ExpectedPayloadIdentity = "publish", prepared.PayloadIdentity
	req.Items = []Item{{Path: "", Type: "directory"}}
	published := serveRequest(t, req)
	if published.Outcome != Published {
		t.Fatalf("direct publish: %+v", published)
	}
	if _, err := os.Stat(filepath.Join(f.parent, "restored")); err != nil {
		t.Fatal(err)
	}
}

func TestDirectHelperRejectsReplacementAndDanglingLeaf(t *testing.T) {
	f := newUnpreparedFixture(t)
	fd, err := openRoot(f.parent)
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity(fd)
	_ = unix.Close(fd)
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Version: SchemaVersion, Operation: "inspect", JobID: job, Root: f.parent, Name: "restored", DirectParent: &id}
	if err := os.Symlink("absent", filepath.Join(f.parent, "restored")); err != nil {
		t.Fatal(err)
	}
	if got := serveRequest(t, req); got.Outcome != Conflict {
		t.Fatalf("dangling link: %+v", got)
	}
	if err := os.Remove(filepath.Join(f.parent, "restored")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.parent, f.parent+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := serveRequest(t, req); got.Outcome != Unavailable {
		t.Fatalf("replaced parent: %+v", got)
	}
	if _, err := os.Lstat(filepath.Join(f.parent, "restored")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected write: %v", err)
	}
}

func TestDirectHelperRejectsWorkspaceNamespaceInRoot(t *testing.T) {
	id := Identity{Inode: 1, MountID: 1}
	for _, root := range []string{"/srv/.xirang-guided-jobs", "/srv/.xirang-guided-jobs/job", "/.xirang-guided-jobs/job/child"} {
		req := Request{Version: SchemaVersion, Operation: "inspect", JobID: job, Root: root, Name: "restored", DirectParent: &id}
		if ValidateRequest(req) {
			t.Fatalf("direct root accepted: %s", root)
		}
		req.DirectParent = nil
		if !ValidateRequest(req) {
			t.Fatalf("registered root rejected: %s", root)
		}
	}
	req := Request{Version: SchemaVersion, Operation: "inspect", JobID: job, Root: "/srv", Name: ".xirang-guided-jobs", DirectParent: &id}
	if ValidateRequest(req) {
		t.Fatal("direct workspace leaf accepted")
	}
}
