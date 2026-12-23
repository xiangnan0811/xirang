//go:build linux

package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

type rsyncDatabaseExportWriter struct {
	ctx  context.Context
	file *os.File
	hash hash.Hash
	size uint64
	err  error
}

func (writer *rsyncDatabaseExportWriter) Write(p []byte) (int, error) {
	if writer.err != nil {
		return 0, writer.err
	}
	if err := writer.ctx.Err(); err != nil {
		writer.err = err
		return 0, err
	}
	n, err := writer.file.Write(p)
	if n > 0 {
		_, _ = writer.hash.Write(p[:n])
		writer.size += uint64(n)
	}
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	writer.err = err
	return n, err
}

func writeRsyncTreeDatabaseExport(ctx context.Context, attempt RsyncTreeAttemptV1, root string, export RsyncDatabaseExport) (rsyncTreeDatabaseExportEvidence, error) {
	if ctx == nil || !validRsyncDatabaseExportFilename(export.Filename) || export.Write == nil {
		return rsyncTreeDatabaseExportEvidence{}, fmt.Errorf("%w: invalid database export", errRsyncManagedTreeUnsafe)
	}
	if err := ctx.Err(); err != nil {
		return rsyncTreeDatabaseExportEvidence{}, err
	}
	tree, err := openRsyncManagedTreeForAttempt(root, attempt)
	if err != nil {
		return rsyncTreeDatabaseExportEvidence{}, err
	}
	defer func() { _ = tree.Close() }()
	if err := validateRsyncTreeManagedRoot(tree, attempt); err != nil {
		return rsyncTreeDatabaseExportEvidence{}, err
	}
	stagingFD, err := tree.openStagingTree(attempt.StagingComponent)
	if err != nil {
		return rsyncTreeDatabaseExportEvidence{}, err
	}
	defer func() { _ = unix.Close(stagingFD) }()
	fd, err := unix.Openat2(stagingFD, export.Filename, &unix.OpenHow{
		Flags: unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Mode:  0o600, Resolve: rsyncManagedTreeResolve,
	})
	if err != nil {
		return rsyncTreeDatabaseExportEvidence{}, rsyncManagedTreeSystemError(err)
	}
	file := os.NewFile(uintptr(fd), export.Filename)
	var created unix.Stat_t
	if err := unix.Fstat(fd, &created); err != nil {
		return rsyncTreeDatabaseExportEvidence{}, errors.Join(rsyncManagedTreeSystemError(err), file.Close())
	}
	cleanup := func() error {
		return removeRsyncTreeDatabaseExport(stagingFD, export.Filename, created)
	}
	writer := &rsyncDatabaseExportWriter{ctx: ctx, file: file, hash: sha256.New()}
	if err := file.Chmod(0o600); err != nil {
		return rsyncTreeDatabaseExportEvidence{}, errors.Join(err, cleanup(), file.Close())
	}
	writeErr := export.Write(ctx, writer)
	failure := errors.Join(writeErr, writer.err, ctx.Err())
	if failure == nil && writer.size == 0 {
		failure = fmt.Errorf("%w: empty database export", errRsyncManagedTreeUnsafe)
	}
	if failure != nil {
		return rsyncTreeDatabaseExportEvidence{}, errors.Join(failure, cleanup(), file.Close())
	}
	if err := file.Close(); err != nil {
		return rsyncTreeDatabaseExportEvidence{}, errors.Join(err, cleanup())
	}
	return rsyncTreeDatabaseExportEvidence{filename: export.Filename, size: writer.size, digest: hex.EncodeToString(writer.hash.Sum(nil))}, nil
}

// Remove only the file created by this invocation, never a replacement.
func removeRsyncTreeDatabaseExport(stagingFD int, name string, created unix.Stat_t) error {
	var current unix.Stat_t
	if err := unix.Fstatat(stagingFD, name, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return rsyncManagedTreeSystemError(err)
	}
	if current.Mode&unix.S_IFMT != unix.S_IFREG || current.Dev != created.Dev || current.Ino != created.Ino {
		return fmt.Errorf("%w: database export ownership changed during cleanup", errRsyncManagedTreeUnsafe)
	}
	return rsyncManagedTreeSystemError(unix.Unlinkat(stagingFD, name, 0))
}
