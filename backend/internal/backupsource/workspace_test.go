package backupsource

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceRootRejectsUnsafeExistingDirectory(t *testing.T) {
	parent := t.TempDir()
	t.Setenv("TMPDIR", parent)
	root, err := WorkspaceRoot()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(root)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("workspace mode: %v %v", info, err)
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := WorkspaceRoot(); err == nil {
		t.Fatal("accepted unsafe workspace permissions")
	}
}

func TestWorkspaceRootRejectsSymlink(t *testing.T) {
	parent := t.TempDir()
	t.Setenv("TMPDIR", parent)
	if err := os.Symlink(t.TempDir(), filepath.Join(parent, "xirang-composed-backup")); err != nil {
		t.Fatal(err)
	}
	if _, err := WorkspaceRoot(); err == nil {
		t.Fatal("accepted symlink workspace")
	}
}
