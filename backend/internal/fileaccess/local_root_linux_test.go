//go:build linux

package fileaccess

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestStrictRootClassifiesOnlyRegularFiles(t *testing.T) {
	parent := t.TempDir()
	directory := filepath.Join(parent, "directory")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(directory, "file")
	if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(parent, "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	tree := NewLocalTree()
	for _, test := range []struct {
		name    string
		path    string
		want    error
		regular bool
	}{
		{"file", file, ErrNotDirectory, true},
		{"directory with one file", directory, nil, false},
		{"missing", filepath.Join(parent, "missing"), os.ErrNotExist, false},
		{"symlink", link, ErrSymlinkDenied, false},
		{"fifo", fifo, ErrNotDirectory, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := tree.Lstat(context.Background(), Root{Path: test.path}, RootLocator(), ProviderPolicy)
			if !errors.Is(err, test.want) || errors.Is(err, ErrRegularRoot) != test.regular {
				t.Fatalf("error=%v want=%v regular=%v", err, test.want, test.regular)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tree.Lstat(ctx, Root{Path: file}, RootLocator(), ProviderPolicy); !errors.Is(err, context.Canceled) || errors.Is(err, ErrRegularRoot) {
		t.Fatalf("canceled error=%v", err)
	}
}
