//go:build linux

package recoverytarget

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func directWorkspaceRequest(t *testing.T, root string) Request {
	t.Helper()
	fd, err := openRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity(fd)
	_ = unix.Close(fd)
	if err != nil {
		t.Fatal(err)
	}
	return Request{Version: SchemaVersion, Operation: "create_workspace", JobID: job, Root: root,
		Name: "restored", DirectParent: &id, WorkspaceMarker: []byte("authenticated marker bytes")}
}

func TestDirectWorkspaceCreateAndAuthenticatedResume(t *testing.T) {
	root := t.TempDir()
	req := directWorkspaceRequest(t, root)
	if got := serveRequest(t, req); got.Outcome != Ready {
		t.Fatalf("create: %+v", got)
	}
	marker := filepath.Join(root, ".xirang-guided-jobs", job, workspaceMarker)
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != string(req.WorkspaceMarker) {
		t.Fatalf("marker: %q, %v", data, err)
	}
	info, err := os.Stat(marker)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("marker mode: %v, %v", info, err)
	}
	if got := serveRequest(t, req); got.Outcome != Ready {
		t.Fatalf("resume: %+v", got)
	}
	req.WorkspaceMarker = []byte("different authenticated marker")
	if got := serveRequest(t, req); got.Outcome != Conflict {
		t.Fatalf("different marker: %+v", got)
	}
	data, err = os.ReadFile(marker)
	if err != nil || string(data) != "authenticated marker bytes" {
		t.Fatalf("marker changed: %q, %v", data, err)
	}
}

func TestDirectWorkspaceRejectsOccupiedLeafAndParentReplacementBeforeWrites(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(map[bool]string{false: "file", true: "dangling symlink"}[symlink], func(t *testing.T) {
			root := t.TempDir()
			req := directWorkspaceRequest(t, root)
			leaf := filepath.Join(root, req.Name)
			var err error
			if symlink {
				err = os.Symlink("missing", leaf)
			} else {
				err = os.WriteFile(leaf, nil, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := serveRequest(t, req); got.Outcome != Conflict {
				t.Fatalf("occupied: %+v", got)
			}
			if _, err := os.Lstat(filepath.Join(root, ".xirang-guided-jobs")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("workspace created: %v", err)
			}
		})
	}
	root := filepath.Join(t.TempDir(), "parent")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	req := directWorkspaceRequest(t, root)
	if err := os.Rename(root, root+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := serveRequest(t, req); got.Outcome != Unavailable {
		t.Fatalf("replaced parent: %+v", got)
	}
	if _, err := os.Lstat(filepath.Join(root, ".xirang-guided-jobs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace created under replacement: %v", err)
	}
}

func TestDirectWorkspaceRejectsUnmarkedExistingJob(t *testing.T) {
	root := t.TempDir()
	req := directWorkspaceRequest(t, root)
	jobDir := filepath.Join(root, ".xirang-guided-jobs", job)
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := serveRequest(t, req); got.Outcome != Conflict {
		t.Fatalf("unmarked job: %+v", got)
	}
	if _, err := os.Lstat(filepath.Join(jobDir, workspaceMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker created in unowned job: %v", err)
	}
}

func TestDirectWorkspaceUnknownAfterMkdirStaysClosed(t *testing.T) {
	root := t.TempDir()
	req := directWorkspaceRequest(t, root)
	op := operations{sync: unix.Fsync, mkdir: func(parent int, name string, mode uint32) error {
		err := unix.Mkdirat(parent, name, mode)
		if err == nil && name == req.JobID {
			return unix.EIO
		}
		return err
	}}
	if got := execute(req, op); got.Outcome != Unknown {
		t.Fatalf("interrupted mkdir: %+v", got)
	}
	jobDir := filepath.Join(root, ".xirang-guided-jobs", req.JobID)
	if _, err := os.Stat(jobDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(jobDir, workspaceMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected marker: %v", err)
	}
	if got := serveRequest(t, req); got.Outcome != Conflict {
		t.Fatalf("unmarked adoption: %+v", got)
	}
	req.JobID = "1123456789abcdef0123456789abcdef"
	if got := serveRequest(t, req); got.Outcome != Ready {
		t.Fatalf("independent job: %+v", got)
	}
	if _, err := os.Stat(jobDir); err != nil {
		t.Fatalf("unmarked evidence removed: %v", err)
	}
}

func TestDirectWorkspaceSetgidParentAndExistingDirectories(t *testing.T) {
	t.Run("new workspace inherits setgid", func(t *testing.T) {
		root := t.TempDir()
		if err := unix.Chmod(root, 0o2700); err != nil {
			t.Fatal(err)
		}
		req := directWorkspaceRequest(t, root)
		if got := serveRequest(t, req); got.Outcome != Ready {
			t.Fatalf("create under setgid parent: %+v", got)
		}
		for _, dir := range []string{filepath.Join(root, ".xirang-guided-jobs"), filepath.Join(root, ".xirang-guided-jobs", job)} {
			var st unix.Stat_t
			if err := unix.Stat(dir, &st); err != nil || st.Mode&0o7777 != 0o700 {
				t.Fatalf("private directory %s mode=%o err=%v", dir, st.Mode&0o7777, err)
			}
		}
	})
	for _, existingJob := range []bool{false, true} {
		t.Run(map[bool]string{false: "existing container", true: "existing job"}[existingJob], func(t *testing.T) {
			root := t.TempDir()
			req := directWorkspaceRequest(t, root)
			dir := filepath.Join(root, ".xirang-guided-jobs")
			if existingJob {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				dir = filepath.Join(dir, job)
			}
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := unix.Chmod(dir, 0o2700); err != nil {
				t.Fatal(err)
			}
			if got := serveRequest(t, req); got.Outcome != Unavailable {
				t.Fatalf("existing setgid directory: %+v", got)
			}
			var st unix.Stat_t
			if err := unix.Stat(dir, &st); err != nil || st.Mode&0o7777 != 0o2700 {
				t.Fatalf("existing directory mode changed: %o, %v", st.Mode&0o7777, err)
			}
		})
	}
}

func TestDirectWorkspaceDoesNotChmodAmbiguousMkdir(t *testing.T) {
	root := t.TempDir()
	req := directWorkspaceRequest(t, root)
	op := operations{sync: unix.Fsync, mkdir: func(parent int, name string, mode uint32) error {
		if err := unix.Mkdirat(parent, name, mode); err != nil {
			return err
		}
		if err := unix.Fchmodat(parent, name, 0o2700, 0); err != nil {
			return err
		}
		return unix.EEXIST
	}}
	if got := execute(req, op); got.Outcome != Unavailable {
		t.Fatalf("ambiguous mkdir: %+v", got)
	}
	var st unix.Stat_t
	if err := unix.Stat(filepath.Join(root, ".xirang-guided-jobs"), &st); err != nil || st.Mode&0o7777 != 0o2700 {
		t.Fatalf("ambiguous directory mode changed: %o, %v", st.Mode&0o7777, err)
	}
}
