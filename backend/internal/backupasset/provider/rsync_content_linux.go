//go:build linux

package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"xirang/backend/internal/backupasset"

	"golang.org/x/sys/unix"
)

// RsyncContentSession owns the authenticated tree and selected file descriptors.
type RsyncContentSession struct {
	request   RsyncCommittedPointReadRequest
	tree      *rsyncManagedTree
	treeFD    int
	file      *os.File
	path      string
	selected  rsyncTreeManifestEntry
	rootStat  unix.Stat_t
	ctx       context.Context
	mu        sync.Mutex
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

func OpenRsyncContentSession(ctx context.Context, request RsyncCommittedPointReadRequest, locator EntryLocator) (_ *RsyncContentSession, resultErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateRsyncCommittedPointReadRequest(request); err != nil {
		return nil, err
	}
	if request.Attempt.PublicationMode != backupasset.PublicationVersionedFullCopy {
		return nil, fmt.Errorf("%w: pinned Rsync content requires full-copy publication", backupasset.ErrInvalidState)
	}
	parsed, _, err := rsyncFileLocator(locator.Native, false)
	if err != nil {
		return nil, err
	}
	tree, err := openRsyncManagedTreeReadOnly(request.ManagedRoot)
	if err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	s := &RsyncContentSession{request: cloneRsyncCommittedPointReadRequest(request), tree: tree, treeFD: -1, path: parsed.Path, ctx: ctx}
	defer func() {
		if resultErr != nil {
			_ = s.Close()
		}
	}()
	s.treeFD, err = tree.openFinalTree(request.Attempt.FinalComponent)
	if err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	if err = unix.Fstat(s.treeFD, &s.rootStat); err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	manifest, err := s.prove(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	found := false
	for _, entry := range manifest.Entries {
		if entry.RelativePath == s.path && entry.Kind == rsyncTreeManifestRegular {
			s.selected = entry
			found = true
			break
		}
	}
	if !found {
		return nil, mapRsyncCommittedPointReadError(ctx, backupasset.ErrConflict)
	}
	fd, err := unix.Openat2(s.treeFD, s.path, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK, Resolve: rsyncManagedTreeResolve})
	if err != nil {
		return nil, mapRsyncCommittedPointReadError(ctx, err)
	}
	s.file = os.NewFile(uintptr(fd), "managed-rsync-content")
	if err := s.verifySelected(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *RsyncContentSession) prove(ctx context.Context) (rsyncTreeManifest, error) {
	ctx, cancel := context.WithTimeout(ctx, s.request.ManifestLimits.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return rsyncTreeManifest{}, err
	}
	commit, input, err := validateRsyncCommittedPointMarkers(ctx, s.tree, s.request)
	if err != nil {
		return rsyncTreeManifest{}, err
	}
	if err = s.verifyTree(); err != nil {
		return rsyncTreeManifest{}, err
	}
	manifest, err := buildRsyncTreeManifest(ctx, s.treeFD, s.request.ManifestLimits)
	if err != nil {
		return rsyncTreeManifest{}, err
	}
	if manifest.Digest != commit.ManifestDigest || manifest.EntryCount != commit.ManifestEntryCount || manifest.LogicalBytes != commit.LogicalBytes {
		return rsyncTreeManifest{}, backupasset.ErrConflict
	}
	if err = validateRsyncTreeReconcileFidelity(ctx, s.tree, s.request.Attempt, input, manifest); err != nil {
		return rsyncTreeManifest{}, err
	}
	if _, _, err = validateRsyncCommittedPointMarkers(ctx, s.tree, s.request); err != nil {
		return rsyncTreeManifest{}, err
	}
	if err = s.verifyTree(); err != nil {
		return rsyncTreeManifest{}, err
	}
	if err = ctx.Err(); err != nil {
		return rsyncTreeManifest{}, err
	}
	return manifest, nil
}

func (s *RsyncContentSession) verifyTree() error {
	if err := s.tree.VerifyRootIdentity(); err != nil {
		return err
	}
	var pinned unix.Stat_t
	if err := unix.Fstat(s.treeFD, &pinned); err != nil {
		return err
	}
	fd, err := s.tree.openFinalTree(s.request.Attempt.FinalComponent)
	if err != nil {
		return err
	}
	var current unix.Stat_t
	err = unix.Fstat(fd, &current)
	closeErr := unix.Close(fd)
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if pinned.Dev != s.rootStat.Dev || pinned.Ino != s.rootStat.Ino || current.Dev != pinned.Dev || current.Ino != pinned.Ino {
		return backupasset.ErrConflict
	}
	return nil
}

func (s *RsyncContentSession) Revalidate(ctx context.Context) error {
	if s == nil {
		return backupasset.ErrInvalidState
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revalidate(ctx)
}

func (s *RsyncContentSession) revalidate(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed || s.tree == nil || s.file == nil {
		return backupasset.ErrInvalidState
	}
	if _, _, err := validateRsyncCommittedPointMarkers(ctx, s.tree, s.request); err != nil {
		return mapRsyncCommittedPointReadError(ctx, err)
	}
	if err := s.verifyTree(); err != nil {
		return mapRsyncCommittedPointReadError(ctx, err)
	}
	return s.verifySelected(ctx)
}

func (s *RsyncContentSession) verifySelected(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed || s.tree == nil || s.file == nil {
		return backupasset.ErrInvalidState
	}
	var pinned unix.Stat_t
	if err := unix.Fstat(int(s.file.Fd()), &pinned); err != nil {
		return mapRsyncCommittedPointReadError(ctx, err)
	}
	fd, err := unix.Openat2(s.treeFD, s.path, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: rsyncManagedTreeResolve})
	if err != nil {
		return mapRsyncCommittedPointReadError(ctx, err)
	}
	var current unix.Stat_t
	err = unix.Fstat(fd, &current)
	closeErr := unix.Close(fd)
	if err != nil || closeErr != nil || !s.matches(pinned) || !s.matches(current) {
		return mapRsyncCommittedPointReadError(ctx, backupasset.ErrConflict)
	}
	return ctx.Err()
}

func (s *RsyncContentSession) matches(stat unix.Stat_t) bool {
	e := s.selected
	return stat.Mode&unix.S_IFMT == unix.S_IFREG && uint64(stat.Dev) == e.Device && stat.Ino == e.Inode && stat.Size >= 0 && uint64(stat.Size) == e.Size && uint32(stat.Mode&0o7777) == e.Mode && stat.Uid == e.UID && stat.Gid == e.GID && uint64(stat.Nlink) == e.Nlink && stat.Mtim.Sec*timeSecondNanoseconds+stat.Mtim.Nsec == e.ModTimeNS && stat.Ctim.Sec*timeSecondNanoseconds+stat.Ctim.Nsec == e.ChangeTimeNS
}

func (s *RsyncContentSession) Entry() (Entry, string) {
	e := s.selected
	return Entry{Type: backupasset.CatalogEntryFile, Size: int64(e.Size), ModTime: time.Unix(0, e.ModTimeNS).UTC(), SourceRevision: s.request.SourceFingerprint, Locator: EntryLocator{Native: s.path}}, e.ContentDigest
}

func (s *RsyncContentSession) Open(offset, length int64, sequential bool) (ReadHandle, ContentStat, error) {
	if s == nil {
		return nil, ContentStat{}, backupasset.ErrInvalidState
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if offset < 0 || length <= 0 || (sequential && offset != 0) {
		return nil, ContentStat{}, fmt.Errorf("%w: invalid managed content range", backupasset.ErrInvalidState)
	}
	if err := s.verifySelected(s.ctx); err != nil {
		return nil, ContentStat{}, err
	}
	entry, _ := s.Entry()
	available := entry.Size - offset
	if available < 0 {
		available = 0
	}
	if !sequential && available > length {
		available = length
	}
	reader := &rsyncContentReader{ctx: s.ctx, reader: io.NewSectionReader(s.file, offset, available)}
	return newBoundedReadHandle(reader, length), ContentStat{Size: entry.Size, ModTime: entry.ModTime, SourceRevision: entry.SourceRevision}, nil
}

type rsyncContentReader struct {
	ctx    context.Context
	reader *io.SectionReader
}

func (r *rsyncContentReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
func (*rsyncContentReader) Close() error { return nil }

// Verify performs the final proof under the live operation context.
func (s *RsyncContentSession) Verify(ctx context.Context) error {
	if s == nil {
		return backupasset.ErrInvalidState
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.verifySelected(ctx); err != nil {
		return err
	}
	if _, err := s.prove(ctx); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return mapRsyncCommittedPointReadError(ctx, err)
	}
	return s.verifySelected(ctx)
}

func (s *RsyncContentSession) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.closed = true
		var fileErr, treeErr, rootErr error
		if s.file != nil {
			fileErr = s.file.Close()
		}
		if s.treeFD >= 0 {
			treeErr = unix.Close(s.treeFD)
		}
		if s.tree != nil {
			rootErr = s.tree.Close()
		}
		s.closeErr = errors.Join(fileErr, treeErr, rootErr)
	})
	return s.closeErr
}
