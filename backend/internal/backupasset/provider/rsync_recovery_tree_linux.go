//go:build linux

package provider

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"

	"xirang/backend/internal/backupasset"

	"golang.org/x/sys/unix"
)

// RsyncRecoveryTree owns a proof for one committed full-copy tree and its watches.
// Its proof is private to the current recovery operation.
type RsyncRecoveryTree struct {
	mu       sync.Mutex
	request  RsyncCommittedPointReadRequest
	tree     *rsyncManagedTree
	treeFD   int
	watchFD  int
	root     unix.Stat_t
	proof    rsyncCommittedTreeProof
	digests  map[string]*rsyncTreeManifestEntry
	invalid  bool
	closed   bool
	closeErr error
}

// OpenRsyncRecoveryTree returns nil, nil when this optimization is unavailable.
func OpenRsyncRecoveryTree(ctx context.Context, request RsyncCommittedPointReadRequest) (_ *RsyncRecoveryTree, resultErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateRsyncCommittedPointReadRequest(request); err != nil {
		return nil, err
	}
	if request.HardlinkRepository || request.Attempt.PublicationMode != backupasset.PublicationVersionedFullCopy || request.Semantics != backupasset.PointXirangManifest {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, request.ManifestLimits.Timeout)
	defer cancel()
	tree, err := openRsyncManagedTreeReadOnly(request.ManagedRoot)
	if errors.Is(err, errRsyncManagedTreeUnsupported) {
		return nil, nil
	}
	if err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	s := &RsyncRecoveryTree{request: cloneRsyncCommittedPointReadRequest(request), tree: tree, treeFD: -1, watchFD: -1}
	keep := false
	defer func() {
		if !keep {
			_ = s.Close()
		}
	}()
	s.treeFD, err = tree.openFinalTree(request.Attempt.FinalComponent)
	if errors.Is(err, errRsyncManagedTreeUnsupported) {
		return nil, nil
	}
	if err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	var fs unix.Statfs_t
	if err = unix.Fstatfs(s.treeFD, &fs); err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	switch uint64(fs.Type) {
	case unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC:
	default:
		return nil, nil
	}
	if err = unix.Fstat(s.treeFD, &s.root); err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	// Authenticate the point before allocating per-entry watches or taking leases.
	if _, _, err = validateRsyncCommittedPointMarkers(ctx, tree, request); err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	if err = s.verifyRoot(); err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	s.watchFD, err = unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		if recoveryTreeWatchUnavailable(err) {
			return nil, nil
		}
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	entries, err := s.watchTree(ctx)
	if errors.Is(err, errRsyncManagedTreeUnsupported) {
		return nil, nil
	}
	if err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	manifest, err := s.prove(ctx)
	if errors.Is(err, errRsyncManagedTreeUnsupported) {
		return nil, nil
	}
	if err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	if !recoveryTreeEntriesEqual(entries, manifest.Entries) {
		return nil, mapRsyncCommittedPointReadError(ctx, backupasset.ErrConflict)
	}
	root, err := tree.finalTreePath(request.Attempt.FinalComponent)
	if err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	s.proof = rsyncCommittedTreeProof{root: root, entries: manifest.Entries}
	s.digests = make(map[string]*rsyncTreeManifestEntry)
	for i := range s.proof.entries {
		entry := &s.proof.entries[i]
		if entry.Kind == rsyncTreeManifestRegular {
			s.digests[entry.RelativePath] = entry
		}
	}
	if err = s.revalidate(ctx); err != nil {
		return nil, err
	}
	keep = true
	return s, nil
}

// watchTree establishes watches before hashing. Each watched file is checked for
// existing writers using a private, immediately released read lease.
func (s *RsyncRecoveryTree) watchTree(ctx context.Context) ([]rsyncTreeManifestEntry, error) {
	entries := make([]rsyncTreeManifestEntry, 0)
	var walk func(int, string, int) error
	walk = func(fd int, prefix string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > s.request.ManifestLimits.MaxDepth {
			return errRsyncManagedTreeUnsafe
		}
		if err := s.addWatch(fd); err != nil {
			return err
		}
		copyFD, err := unix.Openat2(fd, ".", &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: rsyncManagedTreeResolve})
		if err != nil {
			return rsyncManagedTreeSystemError(err)
		}
		names, err := rsyncTreeDirectoryNames(copyFD)
		closeErr := unix.Close(copyFD)
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			path := name
			if prefix != "" {
				path = prefix + "/" + name
			}
			if len(path) > s.request.ManifestLimits.MaxRecordBytes || int64(len(entries)) >= s.request.ManifestLimits.MaxEntries {
				return errRsyncManagedTreeUnsafe
			}
			var stat unix.Stat_t
			if err := unix.Fstatat(fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return rsyncManagedTreeSystemError(err)
			}
			entry, err := rsyncTreeManifestEntryFromStat(path, stat)
			if err != nil {
				return err
			}
			if stat.Dev != s.root.Dev {
				return errRsyncManagedTreeUnsafe
			}
			switch entry.Kind {
			case rsyncTreeManifestDirectory, rsyncTreeManifestRegular:
				flags := uint64(unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK)
				if entry.Kind == rsyncTreeManifestDirectory {
					flags |= unix.O_DIRECTORY
				}
				child, err := unix.Openat2(fd, name, &unix.OpenHow{Flags: flags, Resolve: rsyncManagedTreeResolve})
				if err != nil {
					return rsyncManagedTreeSystemError(err)
				}
				var opened unix.Stat_t
				err = unix.Fstat(child, &opened)
				if err == nil && !recoveryTreeStatEqual(stat, opened) {
					err = backupasset.ErrConflict
				}
				if err == nil && entry.Kind == rsyncTreeManifestRegular {
					err = s.addWatch(child)
					if err == nil {
						err = recoveryTreeLease(child)
					}
				}
				entries = append(entries, entry)
				if err == nil && entry.Kind == rsyncTreeManifestDirectory {
					err = walk(child, path, depth+1)
				}
				closeErr := unix.Close(child)
				if err != nil {
					return err
				}
				if closeErr != nil {
					return closeErr
				}
			case rsyncTreeManifestSymlink:
				entry.LinkTarget, err = rsyncTreeLinkTarget(fd, name, s.request.ManifestLimits.MaxRecordBytes)
				if err != nil {
					return err
				}
				entries = append(entries, entry)
			}
		}
		return nil
	}
	if err := walk(s.treeFD, "", 0); err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].RelativePath < entries[j].RelativePath })
	return entries, nil
}

func recoveryTreeUnsupported(err error) bool {
	return errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL)
}

func recoveryTreeWatchUnavailable(err error) bool {
	return recoveryTreeUnsupported(err) || errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EMFILE) || errors.Is(err, unix.ENFILE) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES)
}

func (s *RsyncRecoveryTree) addWatch(fd int) error {
	mask := uint32(unix.IN_MODIFY | unix.IN_ATTRIB | unix.IN_CLOSE_WRITE | unix.IN_CREATE | unix.IN_DELETE | unix.IN_DELETE_SELF | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_MOVE_SELF | unix.IN_UNMOUNT | unix.IN_ONLYDIR)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		mask &^= unix.IN_ONLYDIR
	}
	_, err := unix.InotifyAddWatch(s.watchFD, fmt.Sprintf("/proc/self/fd/%d", fd), mask)
	if errors.Is(err, unix.ENOENT) || recoveryTreeWatchUnavailable(err) {
		return errRsyncManagedTreeUnsupported
	}
	return err
}

func acquireRecoveryTreeLease(fd int) error {
	// Configure break notifications on this private file description only.
	// Choose a default-ignored signal without changing process signal handlers.
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETSIG, int(unix.SIGWINCH)); err != nil {
		if recoveryTreeUnsupported(err) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
			return errRsyncManagedTreeUnsupported
		}
		return err
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETLEASE, unix.F_RDLCK); err != nil {
		if recoveryTreeUnsupported(err) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
			return errRsyncManagedTreeUnsupported
		}
		if errors.Is(err, unix.EAGAIN) {
			return backupasset.ErrConflict
		}
		return err
	}
	return nil
}

func recoveryTreeLease(fd int) error {
	if err := acquireRecoveryTreeLease(fd); err != nil {
		return err
	}
	lease, getErr := unix.FcntlInt(uintptr(fd), unix.F_GETLEASE, 0)
	_, unlockErr := unix.FcntlInt(uintptr(fd), unix.F_SETLEASE, unix.F_UNLCK)
	if getErr != nil {
		return getErr
	}
	if unlockErr != nil {
		return unlockErr
	}
	if lease != unix.F_RDLCK {
		return backupasset.ErrConflict
	}
	return nil
}

func recoveryTreeStatEqual(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Uid == b.Uid && a.Gid == b.Gid && a.Nlink == b.Nlink && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

func recoveryTreeEntriesEqual(a, b []rsyncTreeManifestEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		x.ContentDigest = ""
		y.ContentDigest = ""
		if x != y {
			return false
		}
	}
	return true
}

func (s *RsyncRecoveryTree) checkEvents() error {
	var buffer [unix.SizeofInotifyEvent + unix.NAME_MAX + 1]byte
	_, err := unix.Read(s.watchFD, buffer[:])
	if errors.Is(err, unix.EAGAIN) {
		return nil
	}
	if err != nil {
		return err
	}
	// Only an empty nonblocking queue proves continuity. Even watch loss fails closed.
	return backupasset.ErrConflict
}

func (s *RsyncRecoveryTree) verifyRoot() error {
	if err := s.tree.VerifyRootIdentity(); err != nil {
		return err
	}
	var pinned, current unix.Stat_t
	if err := unix.Fstat(s.treeFD, &pinned); err != nil {
		return err
	}
	fd, err := s.tree.openFinalTree(s.request.Attempt.FinalComponent)
	if err != nil {
		return err
	}
	err = unix.Fstat(fd, &current)
	closeErr := unix.Close(fd)
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if !recoveryTreeStatEqual(s.root, pinned) || !recoveryTreeStatEqual(pinned, current) {
		return backupasset.ErrConflict
	}
	return nil
}

func (s *RsyncRecoveryTree) prove(ctx context.Context) (rsyncTreeManifest, error) {
	commit, input, err := validateRsyncCommittedPointMarkers(ctx, s.tree, s.request)
	if err != nil {
		return rsyncTreeManifest{}, err
	}
	if err = s.verifyRoot(); err != nil {
		return rsyncTreeManifest{}, err
	}
	manifest, err := buildRsyncTreeManifest(ctx, s.treeFD, s.request.ManifestLimits)
	if err != nil {
		return rsyncTreeManifest{}, err
	}
	if manifest.Digest != commit.ManifestDigest || manifest.EntryCount != commit.ManifestEntryCount || manifest.LogicalBytes != commit.LogicalBytes {
		return rsyncTreeManifest{}, backupasset.ErrConflict
	}
	if err = validateRsyncCommittedReadFidelity(ctx, s.tree, s.request, input, manifest); err != nil {
		return rsyncTreeManifest{}, err
	}
	if _, _, err = validateRsyncCommittedPointMarkers(ctx, s.tree, s.request); err != nil {
		return rsyncTreeManifest{}, err
	}
	if err = s.verifyRoot(); err != nil {
		return rsyncTreeManifest{}, err
	}
	return manifest, ctx.Err()
}

func (s *RsyncRecoveryTree) revalidate(ctx context.Context) error {
	if s.closed || s.invalid || s.tree == nil {
		return backupasset.ErrInvalidState
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, s.request.ManifestLimits.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.checkState(ctx)
	if err == nil {
		return nil
	}
	if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		s.invalid = true
	}
	return mapRsyncCommittedPointReadError(ctx, err)
}

func (s *RsyncRecoveryTree) checkState(ctx context.Context) error {
	if err := s.checkEvents(); err != nil {
		return err
	}
	if _, _, err := validateRsyncCommittedPointMarkers(ctx, s.tree, s.request); err != nil {
		return err
	}
	if err := s.verifyRoot(); err != nil {
		return err
	}
	for _, entry := range s.proof.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		flags := uint64(unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW)
		if entry.Kind == rsyncTreeManifestRegular {
			flags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
		}
		fd, err := unix.Openat2(s.treeFD, entry.RelativePath, &unix.OpenHow{Flags: flags, Resolve: rsyncManagedTreeResolve})
		if err != nil {
			return err
		}
		var stat unix.Stat_t
		err = unix.Fstat(fd, &stat)
		if err == nil {
			var actual rsyncTreeManifestEntry
			actual, err = rsyncTreeManifestEntryFromStat(entry.RelativePath, stat)
			if err == nil {
				expected := entry
				expected.ContentDigest = ""
				expected.LinkTarget = ""
				if actual != expected {
					err = backupasset.ErrConflict
				}
			}
		}
		if err == nil && entry.Kind == rsyncTreeManifestRegular {
			err = recoveryTreeLease(fd)
		}
		if err == nil && entry.Kind == rsyncTreeManifestSymlink {
			var target string
			target, err = rsyncTreeLinkTarget(fd, "", s.request.ManifestLimits.MaxRecordBytes)
			if err == nil && target != entry.LinkTarget {
				err = backupasset.ErrConflict
			}
		}
		if err == nil {
			var after unix.Stat_t
			err = unix.Fstat(fd, &after)
			if err == nil && !recoveryTreeStatEqual(stat, after) {
				err = backupasset.ErrConflict
			}
		}
		closeErr := unix.Close(fd)
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if err := s.verifyRoot(); err != nil {
		return err
	}
	if err := s.checkEvents(); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *RsyncRecoveryTree) Revalidate(ctx context.Context) error {
	if s == nil {
		return backupasset.ErrInvalidState
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revalidate(ctx)
}

func (s *RsyncRecoveryTree) Verify(ctx context.Context) error {
	if s == nil {
		return backupasset.ErrInvalidState
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.revalidate(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.request.ManifestLimits.Timeout)
	defer cancel()
	manifest, err := s.prove(ctx)
	if err == nil && !reflect.DeepEqual(manifest.Entries, s.proof.entries) {
		err = backupasset.ErrConflict
	}
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.invalid = true
		}
		return mapRsyncCommittedPointReadError(ctx, err)
	}
	return s.revalidate(ctx)
}

func (s *RsyncRecoveryTree) Root() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.invalid {
		return ""
	}
	return s.proof.root
}
func (s *RsyncRecoveryTree) RegularDigest(relativePath string, size int64) (string, bool) {
	if s == nil || size < 0 {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.digests[relativePath]
	if s.closed || s.invalid || !ok || entry.Size != uint64(size) {
		return "", false
	}
	return entry.ContentDigest, true
}
func (s *RsyncRecoveryTree) Matches(request RsyncCommittedPointReadRequest) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && !s.invalid && reflect.DeepEqual(s.request, request)
}
func (s *RsyncRecoveryTree) committedProof() rsyncCommittedTreeProof {
	if s == nil {
		return rsyncCommittedTreeProof{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.invalid {
		return rsyncCommittedTreeProof{}
	}
	return s.proof
}
func (s *RsyncRecoveryTree) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return s.closeErr
	}
	s.closed = true
	var watchErr, fdErr, treeErr error
	if s.watchFD >= 0 {
		watchErr = unix.Close(s.watchFD)
		s.watchFD = -1
	}
	if s.treeFD >= 0 {
		fdErr = unix.Close(s.treeFD)
		s.treeFD = -1
	}
	if s.tree != nil {
		treeErr = s.tree.Close()
		s.tree = nil
	}
	s.closeErr = errors.Join(watchErr, fdErr, treeErr)
	return s.closeErr
}
