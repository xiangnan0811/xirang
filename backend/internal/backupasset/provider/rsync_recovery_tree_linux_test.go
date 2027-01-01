//go:build linux

package provider

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"xirang/backend/internal/backupasset"

	"golang.org/x/sys/unix"
)

func closeRecoveryTreeFD(t *testing.T, fd int) {
	t.Helper()
	if err := unix.Close(fd); err != nil {
		t.Errorf("close recovery tree descriptor: %v", err)
	}
}

func unmapRecoveryTreeFile(t *testing.T, data []byte) {
	t.Helper()
	if err := unix.Munmap(data); err != nil {
		t.Errorf("unmap recovery tree file: %v", err)
	}
}

func recoveryTreeForTest(t *testing.T, fixture rsyncTreeReconcileFixture) *RsyncRecoveryTree {
	t.Helper()
	s, err := OpenRsyncRecoveryTree(context.Background(), rsyncCommittedPointRequestForTest(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if s == nil {
		t.Skip("filesystem or kernel does not support pinned recovery trees")
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestRsyncRecoveryTreeReadsFilesOnlyForFullProofs(t *testing.T) {
	fixture := newPublishedRsyncTreeFixtureWithSibling(t, "", true)
	path := filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "tree", "sibling")
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRecoveryTreeFD(t, fd)
	if _, err := unix.InotifyAddWatch(fd, path, unix.IN_ACCESS); err != nil {
		t.Fatal(err)
	}
	accesses := func() int {
		t.Helper()
		count := 0
		var buffer [4096]byte
		for {
			n, err := unix.Read(fd, buffer[:])
			if errors.Is(err, unix.EAGAIN) {
				return count
			}
			if err != nil {
				t.Fatal(err)
			}
			for off := 0; off+unix.SizeofInotifyEvent <= n; {
				mask := binary.NativeEndian.Uint32(buffer[off+4:])
				length := binary.NativeEndian.Uint32(buffer[off+12:])
				if mask&unix.IN_ACCESS != 0 {
					count++
				}
				off += unix.SizeofInotifyEvent + int(length)
			}
		}
	}
	s := recoveryTreeForTest(t, fixture)
	if accesses() == 0 {
		t.Fatal("initial proof did not read the sibling")
	}
	request := rsyncCommittedPointRequestForTest(fixture)
	if !s.Matches(request) || s.Root() == "" {
		t.Fatal("missing authenticated binding")
	}
	digest, ok := s.RegularDigest("sibling", int64(len("unselected content")))
	if !ok || digest == "" {
		t.Fatal("missing authenticated digest")
	}
	if _, ok := s.RegularDigest("sibling", 1); ok {
		t.Fatal("accepted wrong size")
	}
	changed := cloneRsyncCommittedPointReadRequest(request)
	changed.MarkerKey[0] ^= 1
	if s.Matches(changed) {
		t.Fatal("accepted changed request")
	}
	for range 2 {
		if err := s.Revalidate(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := accesses(); n != 0 {
		t.Fatalf("cheap validation read sibling %d times", n)
	}
	if err := s.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if accesses() == 0 {
		t.Fatal("full verification did not read sibling")
	}
}

func TestRsyncRecoveryTreeRejectsDrift(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, rsyncTreeReconcileFixture)
	}{
		{"same size and restored mtime", func(t *testing.T, f rsyncTreeReconcileFixture) {
			path := filepath.Join(f.root, "points", f.attempt.RecoveryPointID, "tree", "file")
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			body[0] ^= 1
			if err = os.WriteFile(path, body, info.Mode()); err != nil {
				t.Fatal(err)
			}
			if err = os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		}},
		{"new entry", func(t *testing.T, f rsyncTreeReconcileFixture) {
			path := filepath.Join(f.root, "points", f.attempt.RecoveryPointID, "tree", "added")
			if err := os.WriteFile(path, []byte("new"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"replacement", func(t *testing.T, f rsyncTreeReconcileFixture) {
			path := filepath.Join(f.root, "points", f.attempt.RecoveryPointID, "tree", "file")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("other", path); err != nil {
				t.Fatal(err)
			}
		}},
		{"marker", func(t *testing.T, f rsyncTreeReconcileFixture) {
			path := filepath.Join(f.root, "points", f.attempt.RecoveryPointID, "commit.json")
			if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"root replacement", func(t *testing.T, f rsyncTreeReconcileFixture) {
			if err := os.Rename(f.root, f.root+"-old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(f.root, 0700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPublishedRsyncTreeReconcileFixture(t)
			s := recoveryTreeForTest(t, fixture)
			test.mutate(t, fixture)
			if err := s.Revalidate(context.Background()); err == nil {
				t.Fatal("drift accepted")
			}
			if err := s.Verify(context.Background()); err == nil {
				t.Fatal("invalidated proof reused")
			}
		})
	}
}

func TestRsyncRecoveryTreeRejectsExistingWritableMapping(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	path := filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "tree", "file")
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := unix.Mmap(fd, 0, int(info.Size()), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	defer unmapRecoveryTreeFile(t, data)
	if err := unix.Close(fd); err != nil {
		t.Fatal(err)
	}
	s, err := OpenRsyncRecoveryTree(context.Background(), rsyncCommittedPointRequestForTest(fixture))
	if s != nil {
		_ = s.Close()
		t.Fatal("accepted existing writable mapping")
	}
	if err == nil {
		t.Skip("filesystem or kernel does not support pinned recovery trees")
	}
}

func TestRsyncRecoveryTreeRejectsMappedWriteAfterOpen(t *testing.T) {
	for _, keepMapped := range []bool{true, false} {
		name := "unmapped before validation"
		if keepMapped {
			name = "still mapped during validation"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newPublishedRsyncTreeReconcileFixture(t)
			s := recoveryTreeForTest(t, fixture)
			path := filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "tree", "file")
			fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			data, err := unix.Mmap(fd, 0, int(info.Size()), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
			if err != nil {
				t.Fatal(err)
			}
			if err := unix.Close(fd); err != nil {
				t.Fatal(err)
			}
			data[0] ^= 1
			if keepMapped {
				defer unmapRecoveryTreeFile(t, data)
			} else if err := unix.Munmap(data); err != nil {
				t.Fatal(err)
			}
			if err := s.Revalidate(context.Background()); err == nil {
				t.Fatal("mapped write accepted")
			}
		})
	}
}

func TestRsyncRecoveryTreeCancellationAndClose(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	s := recoveryTreeForTest(t, fixture)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Revalidate(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("revalidate: %v", err)
	}
	if err := s.Verify(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("verify: %v", err)
	}
	if err := s.Revalidate(context.Background()); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for _, action := range []func() error{s.Close, s.Close, func() error { return s.Revalidate(context.Background()) }} {
		group.Add(1)
		go func(action func() error) {
			defer group.Done()
			if err := action(); err != nil && !errors.Is(err, backupasset.ErrInvalidState) {
				t.Errorf("concurrent close: %v", err)
			}
		}(action)
	}
	group.Wait()
	if err := s.Verify(context.Background()); !errors.Is(err, backupasset.ErrInvalidState) {
		t.Fatalf("verify after close: %v", err)
	}
}

func TestRsyncRecoveryTreeLeaseRelease(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	s := recoveryTreeForTest(t, fixture)
	path := filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "tree", "file")
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Errorf("close concurrent reader: %v", err)
		}
	}()
	if err := s.Revalidate(context.Background()); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRecoveryTreeFD(t, fd)
	if err := acquireRecoveryTreeLease(fd); err != nil {
		t.Fatal(err)
	}
	// Linux may clear F_SETSIG on unlock. Check it during the protected interval.
	if signal, err := unix.FcntlInt(uintptr(fd), unix.F_GETSIG, 0); err != nil || signal != int(unix.SIGWINCH) {
		t.Fatalf("lease signal %d: %v", signal, err)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETLEASE, unix.F_UNLCK); err != nil {
		t.Fatal(err)
	}
	if err := recoveryTreeLease(fd); err != nil {
		t.Fatal(err)
	}
	if lease, err := unix.FcntlInt(uintptr(fd), unix.F_GETLEASE, 0); err != nil || lease != unix.F_UNLCK {
		t.Fatalf("retained lease %d: %v", lease, err)
	}
	writer, err := unix.Open(path, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRecoveryTreeFD(t, writer)
	if err := s.Revalidate(context.Background()); err == nil {
		t.Fatal("open writer accepted")
	}
}

func TestRsyncRecoveryTreeLostWatch(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	s := recoveryTreeForTest(t, fixture)
	path := filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "tree", "file")
	wd, err := unix.InotifyAddWatch(s.watchFD, path, unix.IN_MASK_ADD|unix.IN_MODIFY)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unix.InotifyRmWatch(s.watchFD, uint32(wd)); err != nil {
		t.Fatal(err)
	}
	if err := s.Revalidate(context.Background()); err == nil {
		t.Fatal("lost watch accepted")
	}
	if err := s.Verify(context.Background()); err == nil {
		t.Fatal("lost watch reused")
	}
}

func TestRsyncRecoveryTreeInapplicable(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	request := rsyncCommittedPointRequestForTest(fixture)
	request.HardlinkRepository = true
	if s, err := OpenRsyncRecoveryTree(context.Background(), request); s != nil || err != nil {
		t.Fatalf("hardlink repository: %v %v", s, err)
	}
	request.HardlinkRepository = false
	request.Semantics = backupasset.PointImportedBaseline
	if s, err := OpenRsyncRecoveryTree(context.Background(), request); s != nil || err != nil {
		t.Fatalf("imported baseline: %v %v", s, err)
	}
}
