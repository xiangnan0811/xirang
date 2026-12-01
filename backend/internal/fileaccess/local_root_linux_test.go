//go:build linux

package fileaccess

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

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

func TestStrictRegularOpensRejectFIFOWithoutBlocking(t *testing.T) {
	root := t.TempDir()
	treePath := filepath.Join(root, "points", "point-a", "tree")
	if err := os.MkdirAll(treePath, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(treePath, "entry")
	if err := os.WriteFile(path, []byte("declared"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := entryFromFileInfo("entry", Locator{Path: "entry"}, info)
	pinned, err := OpenPinnedStrictTree(context.Background(), Root{Path: root}, Locator{Path: "points/point-a/tree"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		open func(context.Context) error
		want error
	}{
		{"regular", func(ctx context.Context) error {
			_, _, err := NewLocalTree().OpenRegular(ctx, Root{Path: treePath}, Locator{Path: "entry"}, ProviderPolicy)
			return err
		}, ErrNotRegular},
		{"range", func(ctx context.Context) error {
			_, _, err := NewLocalTree().OpenRange(ctx, Root{Path: treePath}, Locator{Path: "entry"}, ProviderPolicy, ByteRange{Offset: 0, Length: 1})
			return err
		}, ErrNotRegular},
		{"declared", func(ctx context.Context) error {
			_, _, err := pinned.OpenDeclaredRegular(ctx, entry)
			return err
		}, ErrSourceChanged},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- test.open(ctx) }()
			select {
			case err := <-done:
				if !errors.Is(err, test.want) {
					t.Fatalf("FIFO open error=%v, want %v", err, test.want)
				}
			case <-time.After(2 * time.Second):
				fd, err := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
				if err == nil {
					defer func() { _ = unix.Close(fd) }()
					select {
					case <-done:
					case <-time.After(time.Second):
					}
				}
				cancel()
				t.Fatal("FIFO open blocked before the read deadline")
			}
		})
	}
}
