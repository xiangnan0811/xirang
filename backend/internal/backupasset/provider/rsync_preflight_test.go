package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"

	"golang.org/x/sys/unix"
)

func TestRsyncTreePreflightBuildsBoundEvidenceFromTrustedRoot(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	tree := newRsyncManagedTreeForTest(t, t.TempDir())
	// Some filesystems report no fixed inode count; keep capacity evidence
	// deterministic while probing the real trusted root and commit primitives.
	const expectedFreeBytes = 33554432
	const expectedFreeInodes = 65536
	tree.statfs = func(_ int, stat *rsyncTreeFilesystemStats) error {
		stat.BlockSize = 4096
		stat.AvailableBlocks = 8192
		stat.FreeInodes = expectedFreeInodes
		return nil
	}
	request, markerDigest := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedFullCopy)
	request.LocalSourceRoot = t.TempDir()

	preflighter, err := NewRsyncTreePreflighter(func() time.Time { return now }, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := preflighter.Preflight(context.Background(), tree, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := backupasset.ValidateOpaqueID(evidence.ID); err != nil {
		t.Fatalf("preflight ID=%q: %v", evidence.ID, err)
	}
	if evidence.Mode != backupasset.PublicationVersionedFullCopy || evidence.TaskID != 7 || evidence.ExpectedTaskRevision != 3 || !evidence.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("preflight binding drifted: %+v", evidence)
	}
	if evidence.RepositoryMarkerDigest != markerDigest || len(evidence.ManagedRootIdentityDigest) != 64 || len(evidence.Digest) != 64 {
		t.Fatalf("preflight identity evidence is incomplete: %+v", evidence)
	}
	if !evidence.RenameNoReplaceVerified || !evidence.DirectoryFsyncVerified || evidence.FreeBytes != expectedFreeBytes || evidence.FreeInodes != expectedFreeInodes {
		t.Fatalf("preflight capability evidence=%+v, want free bytes=%d and free inodes=%d", evidence, expectedFreeBytes, expectedFreeInodes)
	}
	encoded, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	for _, unsafe := range []string{tree.RootPath(), markerDigest, evidence.ManagedRootIdentityDigest, evidence.SourceIdentityDigest, "free_bytes", "free_inodes"} {
		if bytes.Contains(encoded, []byte(unsafe)) {
			t.Fatalf("preflight JSON leaked internal filesystem evidence %q: %s", unsafe, encoded)
		}
	}
}

func TestBootstrapRsyncManagedRootCreatesAndRevalidatesOwnedLayout(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("managed Rsync tree bootstrap is Linux-only")
	}
	root := filepath.Join(t.TempDir(), "legacy.xirang-rsync-v1")
	request := RsyncManagedRootBootstrapRequest{
		ManagedRoot: root, RepositoryID: strings.Repeat("a", 32), MarkerKey: bytes.Repeat([]byte{0x42}, 32),
		CreatedAt: time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC),
	}
	first, err := BootstrapRsyncManagedRoot(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Created || !validRsyncTreeDigest(first.RepositoryMarkerDigest) || !validRsyncTreeDigest(first.ManagedRootIdentityDigest) {
		t.Fatalf("bootstrap evidence=%+v", first)
	}
	for _, component := range []string{"repository.json", "staging", "points"} {
		if _, err := os.Lstat(filepath.Join(root, component)); err != nil {
			t.Fatalf("bootstrap did not create %s: %v", component, err)
		}
	}

	second, err := BootstrapRsyncManagedRoot(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if second.Created || second.RepositoryMarkerDigest != first.RepositoryMarkerDigest || second.ManagedRootIdentityDigest != first.ManagedRootIdentityDigest {
		t.Fatalf("bootstrap revalidation drifted: first=%+v second=%+v", first, second)
	}

	request.RepositoryID = strings.Repeat("b", 32)
	if _, err := BootstrapRsyncManagedRoot(context.Background(), request); err == nil {
		t.Fatal("bootstrap accepted an existing root for a different repository")
	}
}

func TestRevalidateRsyncManagedRootAndPreflightManagedRootDoNotCreateMissingPaths(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("managed Rsync tree revalidation is Linux-only")
	}
	baseDir := t.TempDir()
	missingRoot := filepath.Join(baseDir, "missing.xirang-rsync-v1")
	request := RsyncManagedRootBootstrapRequest{
		ManagedRoot: missingRoot, RepositoryID: strings.Repeat("a", 32), MarkerKey: bytes.Repeat([]byte{0x42}, 32),
		CreatedAt: time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC),
	}
	if _, err := RevalidateRsyncManagedRoot(context.Background(), request); err == nil {
		t.Fatal("RevalidateRsyncManagedRoot succeeded for missing root")
	}
	if _, err := os.Lstat(missingRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RevalidateRsyncManagedRoot created missing root or failed unexpectedly: %v", err)
	}

	preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	preflightRequest := RsyncTreePreflightRequest{
		TaskID: 7, ExpectedTaskRevision: 3, Mode: backupasset.PublicationVersionedFullCopy,
		LocalSourceRoot: t.TempDir(), RepositoryMarkerDigest: strings.Repeat("a", 64), CapabilityRevision: 1,
	}
	if _, err := preflighter.PreflightManagedRoot(context.Background(), missingRoot, preflightRequest); err == nil {
		t.Fatal("PreflightManagedRoot succeeded for missing root")
	}
	if _, err := os.Lstat(missingRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("PreflightManagedRoot created missing root or failed unexpectedly: %v", err)
	}

	bootstrappedRoot := filepath.Join(baseDir, "bootstrapped.xirang-rsync-v1")
	request.ManagedRoot = bootstrappedRoot
	first, err := BootstrapRsyncManagedRoot(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	revalidated, err := RevalidateRsyncManagedRoot(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if revalidated.Created || revalidated.RepositoryMarkerDigest != first.RepositoryMarkerDigest || revalidated.ManagedRootIdentityDigest != first.ManagedRootIdentityDigest {
		t.Fatalf("revalidated=%+v, want non-creating match with %+v", revalidated, first)
	}

	for _, component := range []string{"staging", "points", "repository.json"} {
		t.Run("missing_"+component, func(t *testing.T) {
			candidateRoot := filepath.Join(t.TempDir(), "candidate.xirang-rsync-v1")
			candidateReq := request
			candidateReq.ManagedRoot = candidateRoot
			boot, err := BootstrapRsyncManagedRoot(context.Background(), candidateReq)
			if err != nil {
				t.Fatal(err)
			}
			removedPath := filepath.Join(candidateRoot, component)
			if err := os.Remove(removedPath); err != nil {
				t.Fatal(err)
			}
			if _, err := RevalidateRsyncManagedRoot(context.Background(), candidateReq); err == nil {
				t.Fatalf("RevalidateRsyncManagedRoot accepted missing %s", component)
			}
			if _, err := os.Lstat(removedPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("RevalidateRsyncManagedRoot recreated missing %s: %v", component, err)
			}
			probeReq := preflightRequest
			probeReq.RepositoryMarkerDigest = boot.RepositoryMarkerDigest
			if _, err := preflighter.PreflightManagedRoot(context.Background(), candidateRoot, probeReq); err == nil {
				t.Fatalf("PreflightManagedRoot accepted missing %s", component)
			}
			if _, err := os.Lstat(removedPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("PreflightManagedRoot recreated missing %s: %v", component, err)
			}
		})
	}
}

func TestValidateRsyncManagedRootSeparationRejectsLegacyOverlap(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("managed Rsync tree validation is Linux-only")
	}
	parent := t.TempDir()
	managedRoot := filepath.Join(parent, "legacy.xirang-rsync-v1")
	if _, err := BootstrapRsyncManagedRoot(context.Background(), RsyncManagedRootBootstrapRequest{
		ManagedRoot: managedRoot, RepositoryID: strings.Repeat("a", 32), MarkerKey: bytes.Repeat([]byte{0x42}, 32), CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	for _, legacyTarget := range []string{managedRoot, parent} {
		if err := ValidateRsyncManagedRootSeparation(context.Background(), managedRoot, legacyTarget); err == nil {
			t.Fatalf("legacy target %q overlapped managed root", legacyTarget)
		}
	}
	legacyTarget := filepath.Join(parent, "legacy")
	if err := os.Mkdir(legacyTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRsyncManagedRootSeparation(context.Background(), managedRoot, legacyTarget); err != nil {
		t.Fatalf("separate legacy target rejected: %v", err)
	}
}

func TestValidateRsyncManagedRootBootstrapSeparationBeforeAndAfterBootstrap(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("managed Rsync tree validation is Linux-only")
	}
	parent := t.TempDir()
	legacyTarget := filepath.Join(parent, "legacy")
	source := filepath.Join(parent, "source")
	managedRoot := filepath.Join(parent, "legacy.xirang-rsync-v1")
	for _, dir := range []string{legacyTarget, source} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	for _, overlapping := range []string{
		managedRoot,
		parent,
		filepath.Join(managedRoot, "sub"),
		filepath.Join(parent, "missing"),
	} {
		if err := ValidateRsyncManagedRootBootstrapSeparation(context.Background(), managedRoot, overlapping); err == nil {
			t.Fatalf("ValidateRsyncManagedRootBootstrapSeparation accepted %q before bootstrap", overlapping)
		}
		if _, err := os.Lstat(managedRoot); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ValidateRsyncManagedRootBootstrapSeparation created %q: %v", managedRoot, err)
		}
	}

	for _, separate := range []string{legacyTarget, source} {
		if err := ValidateRsyncManagedRootBootstrapSeparation(context.Background(), managedRoot, separate); err != nil {
			t.Fatalf("ValidateRsyncManagedRootBootstrapSeparation rejected separate %q before bootstrap: %v", separate, err)
		}
		if _, err := os.Lstat(managedRoot); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ValidateRsyncManagedRootBootstrapSeparation created %q for %q: %v", managedRoot, separate, err)
		}
	}

	if _, err := BootstrapRsyncManagedRoot(context.Background(), RsyncManagedRootBootstrapRequest{
		ManagedRoot: managedRoot, RepositoryID: strings.Repeat("a", 32), MarkerKey: bytes.Repeat([]byte{0x42}, 32), CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	for _, overlapping := range []string{managedRoot, parent, filepath.Join(managedRoot, "staging")} {
		if err := ValidateRsyncManagedRootBootstrapSeparation(context.Background(), managedRoot, overlapping); err == nil {
			t.Fatalf("ValidateRsyncManagedRootBootstrapSeparation accepted %q after bootstrap", overlapping)
		}
	}
	for _, separate := range []string{legacyTarget, source} {
		if err := ValidateRsyncManagedRootBootstrapSeparation(context.Background(), managedRoot, separate); err != nil {
			t.Fatalf("ValidateRsyncManagedRootBootstrapSeparation rejected separate %q after bootstrap: %v", separate, err)
		}
	}
}

func TestRsyncTreePreflighterPreflightManagedRootUsesOnlyTrustedRootPath(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("managed Rsync tree preflight is Linux-only")
	}
	root := filepath.Join(t.TempDir(), "legacy.xirang-rsync-v1")
	bootstrap, err := BootstrapRsyncManagedRoot(context.Background(), RsyncManagedRootBootstrapRequest{
		ManagedRoot: root, RepositoryID: strings.Repeat("a", 32), MarkerKey: bytes.Repeat([]byte{0x42}, 32), CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := preflighter.PreflightManagedRoot(context.Background(), root, RsyncTreePreflightRequest{
		TaskID: 7, ExpectedTaskRevision: 3, Mode: backupasset.PublicationVersionedFullCopy,
		LocalSourceRoot: source, RepositoryMarkerDigest: bootstrap.RepositoryMarkerDigest, CapabilityRevision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if evidence.ManagedRootIdentityDigest != bootstrap.ManagedRootIdentityDigest {
		t.Fatalf("managed-root preflight identity=%q, want %q", evidence.ManagedRootIdentityDigest, bootstrap.ManagedRootIdentityDigest)
	}
}

func TestRsyncTreePreflightRejectsHardlinkEPERM(t *testing.T) {
	tree := newRsyncManagedTreeForTest(t, t.TempDir())
	request, _ := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedHardlink)
	request.LocalSourceRoot = t.TempDir()
	tree.linkat = func(int, string, int, string, int) error { return unix.EPERM }
	preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, err = preflighter.Preflight(context.Background(), tree, request)
	if !errors.Is(err, errRsyncManagedTreeUnsafe) {
		t.Fatalf("hardlink EPERM error=%v, want managed-tree safety error", err)
	}
	var reason *backupasset.RsyncVersioningPreflightError
	if !errors.As(err, &reason) || string(reason.Code) != "hardlink_unavailable" {
		t.Fatalf("hardlink reason=%+v, err=%v", reason, err)
	}
}

func TestRsyncTreePreflightRejectsRenameEXDEV(t *testing.T) {
	tree := newRsyncManagedTreeForTest(t, t.TempDir())
	request, _ := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedHardlink)
	request.LocalSourceRoot = t.TempDir()
	tree.renameat2 = func(int, string, int, string, uint) error { return unix.EXDEV }
	preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, err = preflighter.Preflight(context.Background(), tree, request)
	if !errors.Is(err, errRsyncManagedTreeUnsafe) {
		t.Fatalf("rename EXDEV error=%v, want managed-tree safety error", err)
	}
	var reason *backupasset.RsyncVersioningPreflightError
	if errors.As(err, &reason) && string(reason.Code) == "hardlink_unavailable" {
		t.Fatalf("rename failure misclassified as hardlink failure: %v", err)
	}
}

func TestRsyncTreePreflightRejectsInsufficientCapacity(t *testing.T) {
	tree := newRsyncManagedTreeForTest(t, t.TempDir())
	request, _ := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedFullCopy)
	request.LocalSourceRoot = t.TempDir()
	tree.statfs = func(_ int, stat *rsyncTreeFilesystemStats) error {
		stat.BlockSize = 1024
		stat.AvailableBlocks = 1
		stat.FreeInodes = 1
		return nil
	}
	preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request.Capacity = RsyncTreeCapacityRequirement{RequiredFreeBytes: 2 * 1024, RequiredFreeInodes: 2}
	_, err = preflighter.Preflight(context.Background(), tree, request)
	if !errors.Is(err, errRsyncManagedTreeUnsafe) {
		t.Fatalf("insufficient capacity error=%v, want managed-tree safety error", err)
	}
}

func TestRsyncTreePreflightRejectsLocalSourceOverlap(t *testing.T) {
	for _, sourceKind := range []string{"same", "ancestor", "descendant"} {
		t.Run(sourceKind, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "managed")
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			tree := newRsyncManagedTreeForTest(t, root)
			request, _ := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedFullCopy)
			switch sourceKind {
			case "same":
				request.LocalSourceRoot = root
			case "ancestor":
				request.LocalSourceRoot = parent
			case "descendant":
				request.LocalSourceRoot = filepath.Join(root, "staging")
			}
			preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			_, err = preflighter.Preflight(context.Background(), tree, request)
			if !errors.Is(err, errRsyncManagedTreeUnsafe) {
				t.Fatalf("source overlap error=%v, want managed-tree safety error", err)
			}
		})
	}
}

func TestRsyncTreePreflightRejectsMarkerOrSourceSymlinkDrift(t *testing.T) {
	t.Run("marker digest", func(t *testing.T) {
		tree := newRsyncManagedTreeForTest(t, t.TempDir())
		request, _ := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedFullCopy)
		request.LocalSourceRoot = t.TempDir()
		request.RepositoryMarkerDigest = strings.Repeat("0", 64)
		preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := preflighter.Preflight(context.Background(), tree, request); !errors.Is(err, errRsyncManagedTreeUnsafe) {
			t.Fatalf("marker drift error=%v, want managed-tree safety error", err)
		}
	})

	t.Run("source symlink", func(t *testing.T) {
		tree := newRsyncManagedTreeForTest(t, t.TempDir())
		request, _ := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedFullCopy)
		target := t.TempDir()
		link := filepath.Join(t.TempDir(), "source")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		request.LocalSourceRoot = link
		preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := preflighter.Preflight(context.Background(), tree, request); !errors.Is(err, errRsyncManagedTreeUnsafe) {
			t.Fatalf("source symlink error=%v, want managed-tree safety error", err)
		}
	})
}

func TestRsyncTreePreflightRejectsFsyncFailure(t *testing.T) {
	tree := newRsyncManagedTreeForTest(t, t.TempDir())
	request, _ := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedFullCopy)
	request.LocalSourceRoot = t.TempDir()
	tree.fsync = func(int) error { return unix.EIO }
	preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preflighter.Preflight(context.Background(), tree, request); !errors.Is(err, errRsyncManagedTreeUnsafe) {
		t.Fatalf("fsync failure error=%v, want managed-tree safety error", err)
	}
}

func TestRsyncTreePreflightRejectsParentLinkSafetyCeiling(t *testing.T) {
	tree := newRsyncManagedTreeForTest(t, t.TempDir())
	request, _ := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedHardlink)
	request.LocalSourceRoot = t.TempDir()
	request.Capacity = RsyncTreeCapacityRequirement{ParentLinkCount: 100, LinkSafetyCeiling: 100}
	preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preflighter.Preflight(context.Background(), tree, request); !errors.Is(err, errRsyncManagedTreeUnsafe) {
		t.Fatalf("link safety ceiling error=%v, want managed-tree safety error", err)
	}
}

func TestRsyncTreePreflightKeepsExplicitFullCopyModeWhenHardlinksUnavailable(t *testing.T) {
	tree := newRsyncManagedTreeForTest(t, t.TempDir())
	request, _ := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedFullCopy)
	request.LocalSourceRoot = t.TempDir()
	tree.linkat = func(int, string, int, string, int) error { return unix.EPERM }
	preflighter, err := NewRsyncTreePreflighter(func() time.Time { return time.Now().UTC() }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := preflighter.Preflight(context.Background(), tree, request)
	if err != nil {
		t.Fatal(err)
	}
	if evidence.Mode != backupasset.PublicationVersionedFullCopy || evidence.HardlinkVerified {
		t.Fatalf("full-copy preflight silently changed mode or capability: %+v", evidence)
	}
}

func TestRsyncTreePreflightBindsRemoteSourceDigest(t *testing.T) {
	tree := newRsyncManagedTreeForTest(t, t.TempDir())
	request, _ := rsyncTreePreflightRequestForTest(t, tree, backupasset.PublicationVersionedFullCopy)
	request.LocalSourceRoot = ""
	request.RemoteSourceDigest = strings.Repeat("a", 64)
	preflighter, err := NewRsyncTreePreflighter(time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := preflighter.Preflight(context.Background(), tree, request)
	if err != nil || evidence.SourceIdentityDigest != request.RemoteSourceDigest {
		t.Fatalf("remote source evidence=%+v err=%v", evidence, err)
	}
	request.LocalSourceRoot = t.TempDir()
	if _, err := preflighter.Preflight(context.Background(), tree, request); err == nil {
		t.Fatal("preflight accepted both local and remote source identities")
	}
	request.LocalSourceRoot = ""
	request.RemoteSourceDigest = "invalid"
	if _, err := preflighter.Preflight(context.Background(), tree, request); err == nil {
		t.Fatal("preflight accepted invalid remote source digest")
	}
}

func rsyncTreePreflightRequestForTest(t *testing.T, tree *rsyncManagedTree, mode backupasset.TaskPublicationMode) (RsyncTreePreflightRequest, string) {
	t.Helper()
	marker := []byte(`{"layout_version":1,"repository":"opaque"}`)
	if err := os.WriteFile(filepath.Join(tree.RootPath(), "repository.json"), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	markerSum := sha256.Sum256(marker)
	markerDigest := hex.EncodeToString(markerSum[:])
	return RsyncTreePreflightRequest{
		TaskID:                 7,
		ExpectedTaskRevision:   3,
		Mode:                   mode,
		LocalSourceRoot:        t.TempDir(),
		RepositoryMarkerDigest: markerDigest,
		CapabilityRevision:     1,
	}, markerDigest
}
