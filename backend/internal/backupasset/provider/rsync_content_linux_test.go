//go:build linux

package provider

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"xirang/backend/internal/backupasset"

	"golang.org/x/sys/unix"
)

func TestRsyncContentSessionRangeAndEarlyReaderClose(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	session, err := OpenRsyncContentSession(context.Background(), rsyncCommittedPointRequestForTest(fixture), EntryLocator{Native: "file"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	reader, _, err := session.Open(3, 5, false)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	if err != nil || string(body) != "sione" {
		t.Fatalf("range=%q err=%v", body, err)
	}
	if got := reader.(ProviderByteReporter).ProviderBytes(); got != 5 {
		t.Fatalf("provider bytes=%d", got)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := session.Revalidate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := session.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRsyncContentSessionReadsUnselectedFileOnlyForFullProofs(t *testing.T) {
	fixture := newPublishedRsyncTreeFixtureWithSibling(t, "", true)
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	path := filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "tree", "sibling")
	if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE); err != nil {
		t.Fatal(err)
	}
	check := func(wantOpen, wantClose int) {
		t.Helper()
		var opens, closes int
		buffer := make([]byte, 4096)
		for {
			n, err := unix.Read(fd, buffer)
			if errors.Is(err, unix.EAGAIN) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			for offset := 0; offset+unix.SizeofInotifyEvent <= n; {
				mask := binary.NativeEndian.Uint32(buffer[offset+4:])
				length := binary.NativeEndian.Uint32(buffer[offset+12:])
				if mask&unix.IN_OPEN != 0 {
					opens++
				}
				if mask&unix.IN_CLOSE_NOWRITE != 0 {
					closes++
				}
				offset += unix.SizeofInotifyEvent + int(length)
			}
		}
		if opens != wantOpen || closes != wantClose {
			t.Fatalf("unselected file opens=%d closes=%d, want %d/%d", opens, closes, wantOpen, wantClose)
		}
	}
	session, err := OpenRsyncContentSession(context.Background(), rsyncCommittedPointRequestForTest(fixture), EntryLocator{Native: "file"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	check(1, 1)
	reader, _, err := session.Open(3, 5, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(reader); err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := session.Revalidate(context.Background()); err != nil {
		t.Fatal(err)
	}
	check(0, 0)
	if err := session.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	check(1, 1)
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	check(0, 0)
}

func TestRsyncContentSessionConcurrentValidationAndClose(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	session, err := OpenRsyncContentSession(context.Background(), rsyncCommittedPointRequestForTest(fixture), EntryLocator{Native: "file"})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var group sync.WaitGroup
	for _, action := range []func() error{
		func() error { return session.Revalidate(context.Background()) },
		func() error { return session.Verify(context.Background()) },
		session.Close,
	} {
		group.Add(1)
		go func(action func() error) {
			defer group.Done()
			<-start
			if err := action(); err != nil && !errors.Is(err, backupasset.ErrInvalidState) {
				t.Errorf("concurrent session operation: %v", err)
			}
		}(action)
	}
	close(start)
	group.Wait()
}

func TestRsyncContentSessionDetectsRestoredMtimeAndUnrelatedDrift(t *testing.T) {
	for _, selected := range []bool{true, false} {
		name := "unrelated"
		if selected {
			name = "selected"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newPublishedRsyncTreeReconcileFixture(t)
			session, err := OpenRsyncContentSession(context.Background(), rsyncCommittedPointRequestForTest(fixture), EntryLocator{Native: "file"})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = session.Close() }()
			root := filepath.Join(fixture.root, "points", fixture.attempt.RecoveryPointID, "tree")
			if selected {
				path := filepath.Join(root, "file")
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				body[0] ^= 1
				if err := os.WriteFile(path, body, info.Mode()); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
				if err := session.Revalidate(context.Background()); err == nil {
					t.Fatal("selected drift accepted")
				}
			} else {
				if err := os.WriteFile(filepath.Join(root, "unrelated"), []byte("drift"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := session.Revalidate(context.Background()); err != nil {
					t.Fatalf("cheap validation: %v", err)
				}
			}
			if err := session.Verify(context.Background()); err == nil {
				t.Fatal("tree drift accepted")
			}
		})
	}
}

func TestRsyncContentSessionCancellation(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session, err := OpenRsyncContentSession(ctx, rsyncCommittedPointRequestForTest(fixture), EntryLocator{Native: "file"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	reader, _, err := session.Open(2, 3, false)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := io.ReadAll(reader); !errors.Is(err, context.Canceled) {
		t.Fatalf("read err=%v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := session.Verify(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("verify err=%v", err)
	}
}
