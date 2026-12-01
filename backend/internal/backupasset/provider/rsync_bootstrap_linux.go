//go:build linux

package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"xirang/backend/internal/backupasset"

	"golang.org/x/sys/unix"
)

// Hooks allow tests to interrupt the operation at its publication boundary.
var rsyncBootstrapBeforePublishHook func()
var rsyncBootstrapAfterPublishHook func()
var rsyncBootstrapParentFsync = unix.Fsync

func bootstrapRsyncManagedRoot(ctx context.Context, request RsyncManagedRootBootstrapRequest) (_ RsyncManagedRootBootstrapEvidence, resultErr error) {
	if err := ctx.Err(); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	parentPath := filepath.Dir(request.ManagedRoot)
	component := filepath.Base(request.ManagedRoot)
	parentFD, _, _, _, err := openTrustedRsyncManagedRoot(parentPath)
	if err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	defer func() { _ = unix.Close(parentFD) }()
	var existing unix.Stat_t
	if err := unix.Fstatat(parentFD, component, &existing, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		return adoptRsyncManagedRoot(ctx, request)
	} else if !errors.Is(err, unix.ENOENT) {
		return RsyncManagedRootBootstrapEvidence{}, rsyncManagedTreeSystemError(err)
	}

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	scratch := ".xirang-rsync-bootstrap-" + hex.EncodeToString(nonce[:])
	if err := unix.Mkdirat(parentFD, scratch, 0o700); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, rsyncManagedTreeSystemError(err)
	}
	var scratchStat unix.Stat_t
	if err := unix.Fstatat(parentFD, scratch, &scratchStat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, rsyncManagedTreeSystemError(err)
	}
	scratchFD := -1
	published := false
	defer func() {
		if scratchFD >= 0 {
			defer func() { _ = unix.Close(scratchFD) }()
		}
		if published {
			return
		}
		var current unix.Stat_t
		if err := unix.Fstatat(parentFD, scratch, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			resultErr = errors.Join(resultErr, rsyncManagedTreeSystemError(err))
			return
		}
		if current.Dev != scratchStat.Dev || current.Ino != scratchStat.Ino {
			resultErr = errors.Join(resultErr, fmt.Errorf("%w: bootstrap scratch entry changed", errRsyncManagedTreeUnsafe))
			return
		}
		if scratchFD < 0 {
			if err := unix.Unlinkat(parentFD, scratch, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
				resultErr = errors.Join(resultErr, rsyncManagedTreeSystemError(err))
			} else if err == nil {
				if syncErr := unix.Fsync(parentFD); syncErr != nil {
					resultErr = errors.Join(resultErr, rsyncManagedTreeSystemError(syncErr))
				}
			}
			return
		}
		for _, name := range []string{".repository.json.tmp", "repository.json"} {
			if err := unix.Unlinkat(scratchFD, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
				resultErr = errors.Join(resultErr, rsyncManagedTreeSystemError(err))
			}
		}
		for _, name := range []string{"staging", "points"} {
			if err := unix.Unlinkat(scratchFD, name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
				resultErr = errors.Join(resultErr, rsyncManagedTreeSystemError(err))
			}
		}
		if err := unix.Unlinkat(parentFD, scratch, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
			resultErr = errors.Join(resultErr, rsyncManagedTreeSystemError(err))
		} else if err == nil {
			if syncErr := unix.Fsync(parentFD); syncErr != nil {
				resultErr = errors.Join(resultErr, rsyncManagedTreeSystemError(syncErr))
			}
		}
	}()
	scratchFD, err = unix.Openat2(parentFD, scratch, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return RsyncManagedRootBootstrapEvidence{}, rsyncManagedTreeSystemError(err)
	}
	var openedStat unix.Stat_t
	if err := unix.Fstat(scratchFD, &openedStat); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, rsyncManagedTreeSystemError(err)
	}
	if openedStat.Dev != scratchStat.Dev || openedStat.Ino != scratchStat.Ino {
		_ = unix.Close(scratchFD)
		scratchFD = -1
		return RsyncManagedRootBootstrapEvidence{}, fmt.Errorf("%w: bootstrap scratch identity changed", errRsyncManagedTreeUnsafe)
	}
	scratchPath := filepath.Join(parentPath, scratch)
	tree, err := openRsyncManagedTreeBase(scratchPath)
	if err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	defer func() { _ = tree.Close() }()
	if tree.rootDevice != uint64(scratchStat.Dev) || tree.rootInode != scratchStat.Ino {
		return RsyncManagedRootBootstrapEvidence{}, fmt.Errorf("%w: bootstrap scratch identity changed", errRsyncManagedTreeUnsafe)
	}
	marker, err := encodeRsyncManagedRootMarkerV1(request)
	if err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	if err := tree.writeRepositoryMarker(marker); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	for _, name := range []string{"staging", "points"} {
		if err := ensureRsyncManagedTreeControlDir(tree, name); err != nil {
			return RsyncManagedRootBootstrapEvidence{}, err
		}
	}
	if rsyncBootstrapBeforePublishHook != nil {
		rsyncBootstrapBeforePublishHook()
	}
	if err := ctx.Err(); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	if err := tree.VerifyRootIdentity(); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	if err := unix.Renameat2(parentFD, scratch, parentFD, component, unix.RENAME_NOREPLACE); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return adoptRsyncManagedRoot(ctx, request)
		}
		return RsyncManagedRootBootstrapEvidence{}, rsyncManagedTreeSystemError(err)
	}
	published = true
	if rsyncBootstrapAfterPublishHook != nil {
		rsyncBootstrapAfterPublishHook()
	}
	evidence, err := adoptRsyncManagedRoot(ctx, request)
	if err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	if tree.rootDevice != uint64(scratchStat.Dev) || tree.rootInode != scratchStat.Ino || evidence.ManagedRootIdentityDigest != tree.identityDigest(rsyncTreeDigest(marker)) {
		return RsyncManagedRootBootstrapEvidence{}, fmt.Errorf("%w: published managed root identity changed", errRsyncManagedTreeUnsafe)
	}
	evidence.Created = true
	return evidence, nil
}

// Adoption must make the directory entry durable itself: a publisher may still
// be running, or its own parent sync may fail after this operation returns.
func adoptRsyncManagedRoot(ctx context.Context, request RsyncManagedRootBootstrapRequest) (RsyncManagedRootBootstrapEvidence, error) {
	return authenticateRsyncManagedRoot(ctx, request, true)
}

func revalidateRsyncManagedRoot(ctx context.Context, request RsyncManagedRootBootstrapRequest) (RsyncManagedRootBootstrapEvidence, error) {
	return authenticateRsyncManagedRoot(ctx, request, false)
}

func authenticateRsyncManagedRoot(ctx context.Context, request RsyncManagedRootBootstrapRequest, syncParent bool) (RsyncManagedRootBootstrapEvidence, error) {
	if err := ctx.Err(); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	tree, err := openRsyncManagedTreeReadOnly(request.ManagedRoot)
	if err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	defer func() { _ = tree.Close() }()

	marker, err := tree.readRepositoryMarker()
	if err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	if err := decodeRsyncManagedRootMarkerV1(marker, request); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	if err := tree.VerifyRootIdentity(); err != nil {
		return RsyncManagedRootBootstrapEvidence{}, err
	}
	if syncParent {
		parentPath := filepath.Dir(tree.rootPath)
		parentFD, device, inode, mountID, err := openTrustedRsyncManagedRoot(parentPath)
		if err != nil {
			return RsyncManagedRootBootstrapEvidence{}, err
		}
		defer func() { _ = unix.Close(parentFD) }()
		verifyParent := func() error {
			fd, currentDevice, currentInode, currentMountID, err := openTrustedRsyncManagedRoot(parentPath)
			if err != nil {
				return err
			}
			if err := unix.Close(fd); err != nil {
				return rsyncManagedTreeSystemError(err)
			}
			if device != currentDevice || inode != currentInode || mountID != currentMountID {
				return fmt.Errorf("%w: managed root parent changed", errRsyncManagedTreeUnsafe)
			}
			childFD, err := unix.Openat2(parentFD, filepath.Base(tree.rootPath), &unix.OpenHow{
				Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
				Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS,
			})
			if err != nil {
				return rsyncManagedTreeSystemError(err)
			}
			defer func() { _ = unix.Close(childFD) }()
			var stat unix.Stat_t
			if err := unix.Fstat(childFD, &stat); err != nil {
				return rsyncManagedTreeSystemError(err)
			}
			childMountID, err := rsyncManagedTreeMountID(childFD)
			if err != nil {
				return err
			}
			if uint64(stat.Dev) != tree.rootDevice || stat.Ino != tree.rootInode || childMountID != tree.rootMountID {
				return fmt.Errorf("%w: managed root parent entry changed", errRsyncManagedTreeUnsafe)
			}
			return tree.VerifyRootIdentity()
		}
		if err := verifyParent(); err != nil {
			return RsyncManagedRootBootstrapEvidence{}, err
		}
		if err := rsyncBootstrapParentFsync(parentFD); err != nil {
			return RsyncManagedRootBootstrapEvidence{}, rsyncManagedTreeSystemError(err)
		}
		if err := verifyParent(); err != nil {
			return RsyncManagedRootBootstrapEvidence{}, err
		}
		if err := ctx.Err(); err != nil {
			return RsyncManagedRootBootstrapEvidence{}, err
		}
	}
	markerDigest := rsyncTreeDigest(marker)
	return RsyncManagedRootBootstrapEvidence{
		Created: false, RepositoryMarkerDigest: markerDigest, ManagedRootIdentityDigest: tree.identityDigest(markerDigest),
	}, nil
}

func validateRsyncManagedRootBootstrapSeparation(ctx context.Context, managedRoot, otherRoot string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	parentPath := filepath.Dir(managedRoot)
	component := filepath.Base(managedRoot)
	if component == "." || component == string(filepath.Separator) || component == ".." || strings.ContainsRune(component, '\x00') {
		return fmt.Errorf("%w: invalid managed Rsync root component", backupasset.ErrInvalidState)
	}
	otherFD, otherDev, otherIno, _, err := openTrustedRsyncManagedRoot(otherRoot)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(otherFD) }()

	parentFD, parentDev, parentIno, _, err := openTrustedRsyncManagedRoot(parentPath)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(parentFD) }()

	if otherDev == parentDev && otherIno == parentIno {
		return fmt.Errorf("%w: source and managed root overlap", errRsyncManagedTreeUnsafe)
	}
	otherIsParentAncestor, err := rsyncManagedTreeDirectoryIsAncestor(otherFD, parentFD)
	if err != nil {
		return err
	}
	if otherIsParentAncestor {
		return fmt.Errorf("%w: source and managed root overlap", errRsyncManagedTreeUnsafe)
	}

	managedFD, err := unix.Openat2(parentFD, component, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS,
	})
	if errors.Is(err, unix.ENOENT) {
		return ctx.Err()
	}
	if err != nil {
		return rsyncManagedTreeSystemError(err)
	}
	defer func() { _ = unix.Close(managedFD) }()

	var managedStat unix.Stat_t
	if err := unix.Fstat(managedFD, &managedStat); err != nil {
		return rsyncManagedTreeSystemError(err)
	}
	if uint64(managedStat.Dev) == otherDev && managedStat.Ino == otherIno {
		return fmt.Errorf("%w: source and managed root overlap", errRsyncManagedTreeUnsafe)
	}
	managedIsOtherAncestor, err := rsyncManagedTreeDirectoryIsAncestor(managedFD, otherFD)
	if err != nil {
		return err
	}
	otherIsManagedAncestor, err := rsyncManagedTreeDirectoryIsAncestor(otherFD, managedFD)
	if err != nil {
		return err
	}
	if managedIsOtherAncestor || otherIsManagedAncestor {
		return fmt.Errorf("%w: source and managed root overlap", errRsyncManagedTreeUnsafe)
	}
	return ctx.Err()
}

func validateRsyncManagedRootBootstrapSourceSeparation(ctx context.Context, managedRoot, source string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sourceParent := filepath.Dir(source)
	var sourceParentFD int
	var err error
	if sourceParent == string(filepath.Separator) {
		sourceParentFD, err = unix.Open(sourceParent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return rsyncManagedTreeSystemError(err)
		}
	} else {
		sourceParentFD, _, _, _, err = openTrustedRsyncManagedRoot(sourceParent)
		if err != nil {
			return err
		}
	}
	defer func() { _ = unix.Close(sourceParentFD) }()

	sourceFD, err := unix.Openat2(sourceParentFD, filepath.Base(source), &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return rsyncManagedTreeSystemError(err)
	}
	defer func() { _ = unix.Close(sourceFD) }()
	var sourceStat unix.Stat_t
	if err := unix.Fstat(sourceFD, &sourceStat); err != nil {
		return rsyncManagedTreeSystemError(err)
	}
	switch sourceStat.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return validateRsyncManagedRootBootstrapSeparation(ctx, managedRoot, source)
	case unix.S_IFREG:
		// A file-only bind mount has an unrelated parent, so directory ancestry
		// cannot detect it. Reopen the file without crossing a mount boundary.
		checkedFD, err := unix.Openat2(sourceParentFD, filepath.Base(source), &unix.OpenHow{
			Flags:   unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
		})
		if err != nil {
			return rsyncManagedTreeSystemError(err)
		}
		defer func() { _ = unix.Close(checkedFD) }()
		var checkedStat unix.Stat_t
		if err := unix.Fstat(checkedFD, &checkedStat); err != nil {
			return rsyncManagedTreeSystemError(err)
		}
		if checkedStat.Mode&unix.S_IFMT != unix.S_IFREG || checkedStat.Dev != sourceStat.Dev || checkedStat.Ino != sourceStat.Ino {
			return fmt.Errorf("%w: source changed during separation check", errRsyncManagedTreeUnsafe)
		}
	default:
		return fmt.Errorf("%w: source is not a regular file or directory", errRsyncManagedTreeUnsafe)
	}

	parentFD, _, _, _, err := openTrustedRsyncManagedRoot(filepath.Dir(managedRoot))
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(parentFD) }()
	managedFD, err := unix.Openat2(parentFD, filepath.Base(managedRoot), &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS,
	})
	if errors.Is(err, unix.ENOENT) {
		return ctx.Err()
	}
	if err != nil {
		return rsyncManagedTreeSystemError(err)
	}
	defer func() { _ = unix.Close(managedFD) }()
	managedIsSourceAncestor, err := rsyncManagedTreeDirectoryIsAncestor(managedFD, sourceParentFD)
	if err != nil {
		return err
	}
	if managedIsSourceAncestor {
		return fmt.Errorf("%w: source and managed root overlap", errRsyncManagedTreeUnsafe)
	}
	return ctx.Err()
}

func validateRsyncManagedRootSeparation(ctx context.Context, managedRoot, otherRoot string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tree, err := openRsyncManagedTreeReadOnly(managedRoot)
	if err != nil {
		return err
	}
	defer func() { _ = tree.Close() }()
	if _, err := tree.validateLocalSourceRoot(otherRoot); err != nil {
		return err
	}
	return ctx.Err()
}

func (tree *rsyncManagedTree) writeRepositoryMarker(marker []byte) error {
	if tree == nil || len(marker) == 0 || len(marker) > 64<<10 {
		return fmt.Errorf("%w: invalid managed Rsync root marker", backupasset.ErrInvalidState)
	}
	if err := tree.VerifyRootIdentity(); err != nil {
		return err
	}
	return tree.writeRepositoryMarkerToFD(marker)
}

func (tree *rsyncManagedTree) writeRepositoryMarkerToFD(marker []byte) error {
	if tree == nil || len(marker) == 0 || len(marker) > 64<<10 {
		return fmt.Errorf("%w: invalid managed Rsync root marker", backupasset.ErrInvalidState)
	}
	const tmpMarker = ".repository.json.tmp"
	fd, err := unix.Openat2(tree.rootFD, tmpMarker, &unix.OpenHow{
		Flags:   unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_CLOEXEC,
		Mode:    0o600,
		Resolve: rsyncManagedTreeResolve,
	})
	if err != nil {
		return rsyncManagedTreeSystemError(err)
	}
	cleanupTemp := true
	defer func() {
		if cleanupTemp {
			_ = unix.Unlinkat(tree.rootFD, tmpMarker, 0)
		}
	}()
	for offset := 0; offset < len(marker); {
		count, writeErr := unix.Write(fd, marker[offset:])
		if count > 0 {
			offset += count
		}
		if writeErr != nil {
			_ = unix.Close(fd)
			return rsyncManagedTreeSystemError(writeErr)
		}
		if count == 0 {
			_ = unix.Close(fd)
			return fmt.Errorf("%w: short managed Rsync root marker write", backupasset.ErrInvalidState)
		}
	}
	if err := tree.sync(fd); err != nil {
		_ = unix.Close(fd)
		return err
	}
	if err := unix.Close(fd); err != nil {
		return rsyncManagedTreeSystemError(err)
	}
	rename := tree.renameat2
	if rename == nil {
		rename = unix.Renameat2
	}
	if err := rename(tree.rootFD, tmpMarker, tree.rootFD, "repository.json", unix.RENAME_NOREPLACE); err != nil {
		return rsyncManagedTreeSystemError(err)
	}
	cleanupTemp = false
	return tree.sync(tree.rootFD)
}
