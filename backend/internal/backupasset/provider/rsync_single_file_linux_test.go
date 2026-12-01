//go:build linux

package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"xirang/backend/internal/backupasset"

	"golang.org/x/sys/unix"
)

func TestRsyncProbeRegularRootPreservesOfflineClassification(t *testing.T) {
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
	adapter := newRsyncAdapterForTest(t)
	for _, test := range []struct {
		name    string
		path    string
		regular bool
		online  bool
	}{
		{"file", file, true, false},
		{"directory with one file", directory, false, true},
		{"missing", filepath.Join(parent, "missing"), false, false},
		{"symlink", link, false, false},
		{"fifo", fifo, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := adapter.Probe(context.Background(), rsyncBindingForTest(test.path), testOperationLimits())
			if test.online {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var capability *CapabilityError
			if errors.Is(err, ErrRsyncRegularRoot) != test.regular || !errors.As(err, &capability) || capability.Reason.Code != backupasset.CapabilityRepositoryOffline {
				t.Fatalf("error=%v regular=%v", err, test.regular)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := adapter.Probe(ctx, rsyncBindingForTest(file), testOperationLimits()); !errors.Is(err, context.Canceled) || errors.Is(err, ErrRsyncRegularRoot) {
		t.Fatalf("canceled error=%v", err)
	}
}
