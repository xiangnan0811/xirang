//go:build linux

package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"xirang/backend/internal/backupasset"

	"golang.org/x/sys/unix"
)

type retainedLinkGroup struct {
	sample *rsyncTreeManifestEntry
	count  uint64
	nlink  uint64
}

func validateRsyncRetainedLinks(ctx context.Context, tree *rsyncManagedTree, request RsyncCommittedPointReadRequest, manifest rsyncTreeManifest) error {
	if err := validateRsyncTreeManifestIdentity(manifest); err != nil {
		return err
	}
	groups := make(map[rsyncTreeInode]*retainedLinkGroup)
	for i := range manifest.Entries {
		entry := &manifest.Entries[i]
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Kind != rsyncTreeManifestRegular {
			continue
		}
		if err := validateRsyncTreeHardlinkRegularEvidence(*entry, "retained"); err != nil {
			return err
		}
		key := rsyncTreeInode{device: entry.Device, inode: entry.Inode}
		group := groups[key]
		if group == nil {
			group = &retainedLinkGroup{sample: entry, nlink: entry.Nlink}
			groups[key] = group
		}
		if group.nlink != entry.Nlink || group.count >= group.nlink ||
			(group.count != 0 && !rsyncTreeRegularEntriesEquivalent(*group.sample, *entry)) {
			return fmt.Errorf("%w: inconsistent retained link evidence", errRsyncManagedTreeUnsafe)
		}
		group.count++
	}
	if retainedLinksComplete(groups) {
		return nil
	}
	pointsFD, err := openRsyncManagedTreeChildDir(tree.rootFD, "points")
	if err != nil {
		return err
	}
	points := os.NewFile(uintptr(pointsFD), "managed-rsync-points")
	defer func() { _ = points.Close() }()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, readErr := points.ReadDir(32)
		for _, entry := range entries {
			name := entry.Name()
			if name == request.Attempt.FinalComponent || !validRsyncManagedTreeComponent(name) {
				continue
			}
			if err := countRsyncRetainedSibling(ctx, tree, request, name, groups); err != nil {
				return err
			}
			if retainedLinksComplete(groups) {
				return tree.VerifyRootIdentity()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return rsyncManagedTreeSystemError(readErr)
		}
	}
	return fmt.Errorf("%w: retained Rsync tree shares an unexplained inode", errRsyncManagedTreeUnsafe)
}

func retainedLinksComplete(groups map[rsyncTreeInode]*retainedLinkGroup) bool {
	for _, group := range groups {
		if group.count != group.nlink {
			return false
		}
	}
	return true
}

// Siblings may retain disjoint names from one parent inode group. Probe by
// inode, without hashing unrelated files. Only the authenticated manifest
// below can contribute links to the count.
func hasRetainedAlias(ctx context.Context, dir *os.File, groups map[rsyncTreeInode]*retainedLinkGroup, remaining *int64, depth int) (bool, error) {
	if depth < 0 {
		return false, fmt.Errorf("%w: retained sibling exceeds manifest depth", errRsyncManagedTreeUnsafe)
	}
	for {
		names, readErr := dir.Readdirnames(64)
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if *remaining == 0 {
				return false, fmt.Errorf("%w: retained sibling exceeds manifest entry limit", errRsyncManagedTreeUnsafe)
			}
			*remaining--
			var stat unix.Stat_t
			if err := unix.Fstatat(int(dir.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return false, rsyncManagedTreeSystemError(err)
			}
			switch stat.Mode & unix.S_IFMT {
			case unix.S_IFREG:
				group := groups[rsyncTreeInode{device: uint64(stat.Dev), inode: stat.Ino}]
				if group != nil && group.count < group.nlink {
					return true, nil
				}
			case unix.S_IFDIR:
				fd, err := unix.Openat2(int(dir.Fd()), name, &unix.OpenHow{
					Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: rsyncManagedTreeResolve,
				})
				if err != nil {
					return false, rsyncManagedTreeSystemError(err)
				}
				child := os.NewFile(uintptr(fd), "managed-rsync-directory")
				found, err := hasRetainedAlias(ctx, child, groups, remaining, depth-1)
				if closeErr := child.Close(); closeErr != nil {
					return false, rsyncManagedTreeSystemError(closeErr)
				}
				if err != nil || found {
					return found, err
				}
			}
		}
		if readErr == io.EOF {
			return false, nil
		}
		if readErr != nil {
			return false, rsyncManagedTreeSystemError(readErr)
		}
	}
}

func countRsyncRetainedSibling(ctx context.Context, tree *rsyncManagedTree, request RsyncCommittedPointReadRequest, name string, groups map[rsyncTreeInode]*retainedLinkGroup) error {
	fd, err := tree.openFinalTree(name)
	if err != nil {
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			return nil
		}
		return err
	}
	dir := os.NewFile(uintptr(fd), "managed-rsync-sibling")
	defer func() { _ = dir.Close() }()
	var initial unix.Stat_t
	if err := unix.Fstat(fd, &initial); err != nil {
		return rsyncManagedTreeSystemError(err)
	}
	remaining := request.ManifestLimits.MaxEntries
	if matched, err := hasRetainedAlias(ctx, dir, groups, &remaining, request.ManifestLimits.MaxDepth); err != nil || !matched {
		return err
	}
	attemptRaw, err := tree.readFinalMetadataBounded(ctx, name, "attempt.json", maxTaggedPublicationPayloadBytes)
	if err != nil {
		return err
	}
	attempt, err := decodeRsyncTreeAttemptMarkerV1(attemptRaw, request.MarkerKey)
	if err != nil {
		return err
	}
	selected := request.Attempt
	if attempt.FinalComponent != name || attempt.RepositoryID != selected.RepositoryID || attempt.TaskRepositoryLinkID != selected.TaskRepositoryLinkID ||
		attempt.TaskID != selected.TaskID || attempt.RepositoryMarkerDigest != selected.RepositoryMarkerDigest ||
		attempt.ManagedRootIdentityDigest != selected.ManagedRootIdentityDigest || attempt.RootIdentityScheme != selected.RootIdentityScheme ||
		attempt.PreflightID != selected.PreflightID || attempt.PreflightDigest != selected.PreflightDigest {
		return fmt.Errorf("%w: retained Rsync sibling identity mismatch", backupasset.ErrConflict)
	}
	commitRaw, err := tree.readFinalMetadataBounded(ctx, name, "commit.json", maxTaggedPublicationPayloadBytes)
	if err != nil {
		return err
	}
	commit, err := decodeRsyncTreeCommitMarkerV1(commitRaw, request.MarkerKey)
	if err != nil {
		return err
	}
	input := RsyncTreeReconcileInput{SourceFingerprint: commit.SourceFingerprint, ChildFenceDigest: commit.ChildFenceDigest}
	if err := validateRsyncTreeReconcileCommit(attempt, input, commit); err != nil {
		return err
	}
	sibling, err := buildRsyncTreeManifest(ctx, fd, request.ManifestLimits)
	if err != nil {
		return err
	}
	if sibling.Digest != commit.ManifestDigest || sibling.EntryCount != commit.ManifestEntryCount || sibling.LogicalBytes != commit.LogicalBytes {
		return fmt.Errorf("%w: retained Rsync sibling manifest changed", backupasset.ErrConflict)
	}
	currentFD, err := tree.openFinalTree(name)
	if err != nil {
		return err
	}
	var current unix.Stat_t
	statErr := unix.Fstat(currentFD, &current)
	closeErr := unix.Close(currentFD)
	if statErr != nil {
		return rsyncManagedTreeSystemError(statErr)
	}
	if closeErr != nil {
		return rsyncManagedTreeSystemError(closeErr)
	}
	if initial.Dev != current.Dev || initial.Ino != current.Ino {
		return fmt.Errorf("%w: retained Rsync sibling tree changed", backupasset.ErrConflict)
	}
	// Authenticated points need not be adjacent: a path can disappear and
	// later be recreated with a different inode while another path is shared.
	for _, entry := range sibling.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Kind != rsyncTreeManifestRegular {
			continue
		}
		key := rsyncTreeInode{device: entry.Device, inode: entry.Inode}
		group := groups[key]
		if group == nil {
			continue
		}
		if entry.Nlink != group.nlink || group.count >= group.nlink {
			return fmt.Errorf("%w: inconsistent retained Rsync sibling links", errRsyncManagedTreeUnsafe)
		}
		if !rsyncTreeRegularEntriesEquivalent(*group.sample, entry) {
			return fmt.Errorf("%w: incompatible retained Rsync inode evidence", errRsyncManagedTreeUnsafe)
		}
		group.count++
	}
	return nil
}
