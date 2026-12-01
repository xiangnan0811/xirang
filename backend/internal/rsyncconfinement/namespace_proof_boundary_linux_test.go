//go:build linux

package rsyncconfinement

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNamespaceProofCannotWriteOutsidePinnedTarget(t *testing.T) {
	helper := os.Getenv("XIRANG_COMPOSED_PROOF_HELPER")
	if helper == "" {
		t.Skip("matching confinement helper not configured")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	outside := filepath.Join(root, "outside")
	for _, dir := range []string{source, target, outside} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "payload"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(HelperPathEnv, helper)
	t.Setenv(AllowedSourceRootsEnv, root)
	t.Setenv(AllowedTargetRootsEnv, root)
	cmd, cleanup, err := NewCommand(context.Background(), CommandRequest{
		Binary: "rsync", Args: []string{"-a", "--", source + "/", outside + "/"},
		LocalSource: source, LocalTarget: target, NamespaceProofNonce: strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if err := cmd.Run(); err == nil {
		t.Fatal("transfer outside pinned target succeeded")
	}
	if _, err := os.Stat(filepath.Join(outside, "payload")); !os.IsNotExist(err) {
		t.Fatalf("outside payload exists or is inaccessible: %v", err)
	}
}
