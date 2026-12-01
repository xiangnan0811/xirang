//go:build linux

package rsyncconfinement

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestNamespaceProofRequiresExactSender(t *testing.T) {
	nonce := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"local sender", []string{"-a", "--", "/src/", "/dst/"}, true},
		{"remote sender", []string{"--server", "--sender", "-log", ".", "/src"}, true},
		{"remote receiver", []string{"--server", "-log", ".", "/src"}, false},
		{"different source", []string{"-a", "--", "/other", "/dst"}, false},
		{"multiple sources", []string{"-a", "--", "/src", "/other", "/dst"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := validProofReader(helperRequest{ProofNonce: nonce, MountReadPath: "/src", Args: tc.args}); got != tc.want {
				t.Fatalf("valid=%v want %v", got, tc.want)
			}
		})
	}
}

func TestNamespaceProofPinsVisibleSource(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "file"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Close(fd); err != nil {
			t.Errorf("close pinned source: %v", err)
		}
	}()
	before := observeConfinedNamespace(path, fd)
	if len(before.encoded) == 0 {
		t.Fatal("missing evidence for pinned source")
	}
	if err := os.Symlink("/proc", filepath.Join(path, "external-link")); err != nil {
		t.Fatal(err)
	}
	if after := observeConfinedNamespace(path, fd); !bytes.Equal(before.encoded, after.encoded) {
		t.Fatal("proof followed an escaping symlink")
	}
	if err := os.Rename(path, path+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if got := observeConfinedNamespace(path, fd); len(got.encoded) != 0 {
		t.Fatal("accepted replacement source")
	}
}
