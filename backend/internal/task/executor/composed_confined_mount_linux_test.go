//go:build linux

package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
)

// Run only in a disposable mount namespace owned by the test invocation.
func TestComposedConfinedNestedFilesystemProof(t *testing.T) {
	if os.Getenv("XIRANG_COMPOSED_PROOF_MOUNTS") != "1" {
		t.Skip("disposable mount namespace not configured")
	}
	helper := os.Getenv("XIRANG_COMPOSED_PROOF_HELPER")
	if helper == "" {
		t.Fatal("matching confinement helper not configured")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	nested := filepath.Join(source, "nested")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("tmpfs", nested, "tmpfs", 0, "size=1m"); err != nil {
		t.Fatalf("mount isolated nested filesystem: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(nested, unix.MNT_DETACH) })
	if err := os.WriteFile(filepath.Join(nested, "payload"), []byte("nested"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(rsyncconfinement.HelperPathEnv, helper)
	t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, root)
	t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, "")
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	var proof composedRemoteProof
	if err := captureComposedFiles(context.Background(), model.Task{}, policy, backupsource.Source{Path: source + "/"}, filepath.Join(parent, "out"), parent, &proof); err != nil {
		t.Fatal(err)
	}
	if !proof.valid || len(proof.operands) != 1 || len(proof.operands[0].FilesystemIDs) < 2 {
		t.Fatal("missing nested filesystem evidence")
	}
	if data, err := os.ReadFile(filepath.Join(parent, "out", "nested", "payload")); err != nil || string(data) != "nested" {
		t.Fatalf("payload=%q err=%v", data, err)
	}
}
