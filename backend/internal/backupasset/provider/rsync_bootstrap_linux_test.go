//go:build linux

package provider

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func bootstrapRequestForBoundaryTest(t *testing.T) RsyncManagedRootBootstrapRequest {
	t.Helper()
	return RsyncManagedRootBootstrapRequest{
		ManagedRoot: filepath.Join(t.TempDir(), "managed"), RepositoryID: strings.Repeat("a", 32),
		MarkerKey: bytes.Repeat([]byte{0x42}, 32), CreatedAt: time.Now().UTC(),
	}
}

func assertNoBootstrapScratch(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".xirang-rsync-bootstrap-") {
			t.Fatalf("unpublished scratch remains: %s", entry.Name())
		}
	}
}

func TestBootstrapRsyncManagedRootInterruptedBeforePublication(t *testing.T) {
	request := bootstrapRequestForBoundaryTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rsyncBootstrapBeforePublishHook = func() {
		if _, err := os.Lstat(request.ManagedRoot); !os.IsNotExist(err) {
			t.Fatalf("canonical root visible before publication: %v", err)
		}
		cancel()
	}
	t.Cleanup(func() { rsyncBootstrapBeforePublishHook = nil })
	if _, err := BootstrapRsyncManagedRoot(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("bootstrap error=%v, want canceled", err)
	}
	if _, err := os.Lstat(request.ManagedRoot); !os.IsNotExist(err) {
		t.Fatalf("canonical root remains after interruption: %v", err)
	}
	assertNoBootstrapScratch(t, request.ManagedRoot)
	rsyncBootstrapBeforePublishHook = nil
	if evidence, err := BootstrapRsyncManagedRoot(context.Background(), request); err != nil || !evidence.Created {
		t.Fatalf("retry evidence=%+v err=%v", evidence, err)
	}
}

func TestBootstrapRsyncManagedRootAdoptedBeforePublisherCancellation(t *testing.T) {
	request := bootstrapRequestForBoundaryTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var adopted RsyncManagedRootBootstrapEvidence
	rsyncBootstrapAfterPublishHook = func() {
		var err error
		adopted, err = BootstrapRsyncManagedRoot(context.Background(), request)
		if err != nil || adopted.Created {
			t.Fatalf("adoption evidence=%+v err=%v", adopted, err)
		}
		if err := os.WriteFile(filepath.Join(request.ManagedRoot, "staging", "adopted"), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		cancel()
	}
	t.Cleanup(func() { rsyncBootstrapAfterPublishHook = nil })
	if _, err := BootstrapRsyncManagedRoot(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("bootstrap error=%v, want canceled", err)
	}
	got, err := RevalidateRsyncManagedRoot(context.Background(), request)
	if err != nil || got.ManagedRootIdentityDigest != adopted.ManagedRootIdentityDigest {
		t.Fatalf("revalidation evidence=%+v adopted=%+v err=%v", got, adopted, err)
	}
	if data, err := os.ReadFile(filepath.Join(request.ManagedRoot, "staging", "adopted")); err != nil || string(data) != "keep" {
		t.Fatalf("adopted data=%q err=%v", data, err)
	}
	assertNoBootstrapScratch(t, request.ManagedRoot)
}

func TestBootstrapRsyncManagedRootAuthenticatesPublicationRaceWinner(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(map[bool]string{false: "cooperative", true: "foreign"}[foreign], func(t *testing.T) {
			request := bootstrapRequestForBoundaryTest(t)
			var winner RsyncManagedRootBootstrapEvidence
			rsyncBootstrapBeforePublishHook = func() {
				rsyncBootstrapBeforePublishHook = nil
				if foreign {
					if err := os.Mkdir(request.ManagedRoot, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(request.ManagedRoot, "foreign"), []byte("keep"), 0o600); err != nil {
						t.Fatal(err)
					}
					return
				}
				var err error
				winner, err = BootstrapRsyncManagedRoot(context.Background(), request)
				if err != nil || !winner.Created {
					t.Fatalf("winner=%+v err=%v", winner, err)
				}
			}
			t.Cleanup(func() { rsyncBootstrapBeforePublishHook = nil })
			got, err := BootstrapRsyncManagedRoot(context.Background(), request)
			if foreign {
				if err == nil {
					t.Fatal("foreign root accepted")
				}
				if data, readErr := os.ReadFile(filepath.Join(request.ManagedRoot, "foreign")); readErr != nil || string(data) != "keep" {
					t.Fatalf("foreign data=%q err=%v", data, readErr)
				}
			} else if err != nil || got.Created || got.ManagedRootIdentityDigest != winner.ManagedRootIdentityDigest {
				t.Fatalf("loser=%+v winner=%+v err=%v", got, winner, err)
			}
			assertNoBootstrapScratch(t, request.ManagedRoot)
		})
	}
}

func TestBootstrapRsyncManagedRootAdoptionRequiresParentFsync(t *testing.T) {
	for _, race := range []bool{false, true} {
		t.Run(map[bool]string{false: "existing", true: "publication_race"}[race], func(t *testing.T) {
			request := bootstrapRequestForBoundaryTest(t)
			failure := errors.New("injected parent fsync failure")
			syncCalls := 0
			inject := func() {
				rsyncBootstrapParentFsync = func(fd int) error {
					syncCalls++
					var got unix.Stat_t
					if err := unix.Fstat(fd, &got); err != nil {
						t.Fatal(err)
					}
					var want unix.Stat_t
					if err := unix.Stat(filepath.Dir(request.ManagedRoot), &want); err != nil {
						t.Fatal(err)
					}
					if got.Dev != want.Dev || got.Ino != want.Ino {
						t.Fatal("fsync did not use the managed root parent")
					}
					return failure
				}
			}
			t.Cleanup(func() {
				rsyncBootstrapBeforePublishHook = nil
				rsyncBootstrapParentFsync = unix.Fsync
			})
			if race {
				rsyncBootstrapBeforePublishHook = func() {
					rsyncBootstrapBeforePublishHook = nil
					if winner, err := BootstrapRsyncManagedRoot(context.Background(), request); err != nil || !winner.Created {
						t.Fatalf("winner=%+v err=%v", winner, err)
					}
					inject()
				}
			} else {
				if _, err := BootstrapRsyncManagedRoot(context.Background(), request); err != nil {
					t.Fatal(err)
				}
				inject()
			}
			if evidence, err := BootstrapRsyncManagedRoot(context.Background(), request); !errors.Is(err, failure) || evidence != (RsyncManagedRootBootstrapEvidence{}) {
				t.Fatalf("adoption evidence=%+v err=%v", evidence, err)
			}
			if syncCalls != 1 {
				t.Fatalf("parent fsync calls=%d, want 1", syncCalls)
			}
			if _, err := RevalidateRsyncManagedRoot(context.Background(), request); err != nil {
				t.Fatalf("canonical root was not retained: %v", err)
			}
			assertNoBootstrapScratch(t, request.ManagedRoot)
		})
	}
}

func TestBootstrapRsyncManagedRootRejectsForeignRootBeforeFsync(t *testing.T) {
	request := bootstrapRequestForBoundaryTest(t)
	if err := os.Mkdir(request.ManagedRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(request.ManagedRoot, "foreign"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	rsyncBootstrapParentFsync = func(int) error {
		calls++
		return nil
	}
	t.Cleanup(func() { rsyncBootstrapParentFsync = unix.Fsync })
	if _, err := BootstrapRsyncManagedRoot(context.Background(), request); err == nil || calls != 0 {
		t.Fatalf("foreign root err=%v fsync calls=%d", err, calls)
	}
	if data, err := os.ReadFile(filepath.Join(request.ManagedRoot, "foreign")); err != nil || string(data) != "keep" {
		t.Fatalf("foreign data=%q err=%v", data, err)
	}
}

func TestBootstrapRsyncManagedRootAdoptsBeforePublisherFsyncFailure(t *testing.T) {
	request := bootstrapRequestForBoundaryTest(t)
	failure := errors.New("publisher parent fsync failure")
	var adopted RsyncManagedRootBootstrapEvidence
	calls := 0
	rsyncBootstrapParentFsync = func(fd int) error {
		calls++
		if calls == 1 {
			return unix.Fsync(fd)
		}
		return failure
	}
	rsyncBootstrapAfterPublishHook = func() {
		var err error
		adopted, err = BootstrapRsyncManagedRoot(context.Background(), request)
		if err != nil || adopted.Created || calls != 1 {
			t.Fatalf("adoption=%+v fsync calls=%d err=%v", adopted, calls, err)
		}
	}
	t.Cleanup(func() {
		rsyncBootstrapAfterPublishHook = nil
		rsyncBootstrapParentFsync = unix.Fsync
	})
	if evidence, err := BootstrapRsyncManagedRoot(context.Background(), request); !errors.Is(err, failure) || evidence != (RsyncManagedRootBootstrapEvidence{}) {
		t.Fatalf("publisher evidence=%+v err=%v", evidence, err)
	}
	if calls != 2 {
		t.Fatalf("fsync calls=%d, want 2", calls)
	}
	if got, err := RevalidateRsyncManagedRoot(context.Background(), request); err != nil || got.ManagedRootIdentityDigest != adopted.ManagedRootIdentityDigest {
		t.Fatalf("retained root=%+v adopted=%+v err=%v", got, adopted, err)
	}
	assertNoBootstrapScratch(t, request.ManagedRoot)
}

func TestBootstrapRsyncManagedRootRejectsParentReplacementDuringFsync(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "parent")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	request := bootstrapRequestForBoundaryTest(t)
	request.ManagedRoot = filepath.Join(parent, "managed")
	if _, err := BootstrapRsyncManagedRoot(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	rsyncBootstrapParentFsync = func(fd int) error {
		if err := unix.Fsync(fd); err != nil {
			return err
		}
		if err := os.Rename(parent, parent+"-moved"); err != nil {
			return err
		}
		return os.Mkdir(parent, 0o700)
	}
	t.Cleanup(func() { rsyncBootstrapParentFsync = unix.Fsync })
	if _, err := BootstrapRsyncManagedRoot(context.Background(), request); !errors.Is(err, errRsyncManagedTreeUnsafe) {
		t.Fatalf("parent replacement error=%v", err)
	}
	if _, err := os.Stat(filepath.Join(parent+"-moved", "managed", "repository.json")); err != nil {
		t.Fatalf("original canonical root lost: %v", err)
	}
}

func TestReadRepositoryMarkerRejectsFIFOWithoutBlocking(t *testing.T) {
	markerDir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(markerDir, "repository.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	tree, err := openRsyncManagedTreeBase(markerDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tree.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := tree.readRepositoryMarkerFromFDContext(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errRsyncManagedTreeUnsafe) {
			t.Fatalf("FIFO marker error=%v, want unsafe", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("FIFO marker read blocked")
	}
}

func TestBootstrapSourceSeparationRegularFilesAndDirectories(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "parent")
	managed := filepath.Join(parent, "managed")
	directory := filepath.Join(base, "directory")
	for _, dir := range []string{parent, directory} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sibling := filepath.Join(parent, "sibling")
	besideParent := filepath.Join(base, "beside-parent")
	for _, file := range []string{sibling, besideParent} {
		if err := os.WriteFile(file, []byte("source"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, source := range []string{sibling, besideParent, directory} {
		if err := ValidateRsyncManagedRootBootstrapSourceSeparation(context.Background(), managed, source); err != nil {
			t.Fatalf("separate source %q rejected before bootstrap: %v", source, err)
		}
	}
	if err := ValidateRsyncManagedRootBootstrapSeparation(context.Background(), managed, sibling); err == nil {
		t.Fatal("directory-only separation accepted a regular file")
	}
	if err := os.Mkdir(managed, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(managed, "source")
	if err := os.WriteFile(inside, []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{sibling, besideParent, directory} {
		if err := ValidateRsyncManagedRootBootstrapSourceSeparation(context.Background(), managed, source); err != nil {
			t.Fatalf("separate source %q rejected after bootstrap: %v", source, err)
		}
	}
	for _, source := range []string{inside, parent, managed, filepath.Join(base, "missing")} {
		if err := ValidateRsyncManagedRootBootstrapSourceSeparation(context.Background(), managed, source); err == nil {
			t.Fatalf("unsafe source %q accepted", source)
		}
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(sibling, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(base, "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{link, fifo} {
		if err := ValidateRsyncManagedRootBootstrapSourceSeparation(context.Background(), managed, source); err == nil {
			t.Fatalf("nonregular source %q accepted", source)
		}
	}
}

func TestBootstrapSourceSeparationRejectsBindAliasedManagedAncestor(t *testing.T) {
	base := t.TempDir()
	managed := filepath.Join(base, "managed")
	alias := filepath.Join(base, "alias")
	for _, dir := range []string{managed, alias} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(managed, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managed, "nested", "source"), []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(managed, alias, "", unix.MS_BIND, ""); err != nil {
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOSYS) {
			t.Skipf("bind mount unavailable: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Unmount(alias, 0); err != nil {
			t.Errorf("unmount bind alias: %v", err)
		}
	})
	for _, source := range []string{alias, filepath.Join(alias, "nested"), filepath.Join(alias, "nested", "source")} {
		if err := ValidateRsyncManagedRootBootstrapSourceSeparation(context.Background(), managed, source); err == nil {
			t.Fatalf("source %q under bind-aliased managed root accepted", source)
		}
	}
}

func TestBootstrapSourceSeparationRejectsFileOnlyBindAlias(t *testing.T) {
	base := t.TempDir()
	managed := filepath.Join(base, "managed")
	if err := os.Mkdir(managed, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(managed, "source")
	alias := filepath.Join(base, "alias")
	for _, path := range []string{inside, alias} {
		if err := os.WriteFile(path, []byte("source"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mount(inside, alias, "", unix.MS_BIND, ""); err != nil {
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOSYS) {
			t.Skipf("bind mount unavailable: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Unmount(alias, 0); err != nil {
			t.Errorf("unmount file bind alias: %v", err)
		}
	})
	if err := ValidateRsyncManagedRootBootstrapSourceSeparation(context.Background(), managed, alias); err == nil {
		t.Fatal("file-only bind alias of managed source accepted")
	}
}
