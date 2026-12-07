package logger

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const rotationLimit int64 = 10 * 1024 * 1024
const rotationRetry = 30 * time.Second

var errOwnership = errors.New("cannot inspect file ownership")

type rotatingWriter struct {
	mu               sync.Mutex
	path             string
	stdout, warnings io.Writer
	limit            int64
	file             *os.File
	size             int64
	retryAt          time.Time
}

type rotationArchive struct {
	name string
	info os.FileInfo
}

func newRotatingWriter(path string, stdout, warnings io.Writer, limit int64) *rotatingWriter {
	w := &rotatingWriter{path: path, stdout: stdout, warnings: warnings, limit: limit}
	if err := w.recover(); err != nil {
		w.fail("open or recover", err)
	}
	return w
}

func (w *rotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Always try stdout independently, even if the managed file is unavailable.
	_, _ = w.stdout.Write(p)
	if int64(len(p)) > w.limit {
		return len(p), nil
	}
	if w.file == nil {
		if time.Now().Before(w.retryAt) {
			return len(p), nil
		}
		if err := w.recover(); err != nil {
			w.fail("open or recover", err)
			return len(p), nil
		}
	}
	if w.size+int64(len(p)) > w.limit {
		if err := w.rotate(); err != nil {
			w.fail("rotate or retain", err)
			return len(p), nil
		}
	}
	oldSize := w.size
	n, err := w.file.Write(p)
	w.size += int64(n)
	if err != nil || n != len(p) {
		if n > 0 {
			// Only undo bytes from this append, and only while this descriptor
			// still has the expected length. Recovery handles any leftover tail.
			if info, statErr := w.file.Stat(); statErr == nil && info.Size() == w.size {
				_ = w.file.Truncate(oldSize)
			}
		}
		if err == nil {
			err = io.ErrShortWrite
		}
		w.fail("write", err)
	}
	return len(p), nil
}

func (w *rotatingWriter) fail(operation string, err error) {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	reason := "I/O failure"
	switch {
	case errors.Is(err, os.ErrPermission):
		reason = "permission denied"
	case errors.Is(err, os.ErrNotExist):
		reason = "path missing"
	case errors.Is(err, syscall.ENOSPC):
		reason = "storage full"
	case errors.Is(err, errOwnership):
		reason = "cannot preserve file ownership"
	}
	_, _ = fmt.Fprintf(w.warnings, "logger: managed file %s failed (%s); using stdout, retrying on activity\n", operation, reason)
	w.retryAt = time.Now().Add(rotationRetry)
}

// archives reserves every matching name, including symlinks and special files,
// but only regular files belong to retention. Fixed-width decimal names sort in
// numeric order without limiting the counter to uint64.
func (w *rotatingWriter) archives() ([]rotationArchive, string, error) {
	entries, err := os.ReadDir(filepath.Dir(w.path))
	if err != nil {
		return nil, "", err
	}
	prefix := filepath.Base(w.path) + ".core-rotation."
	var archives []rotationArchive
	var highest string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		number := strings.TrimPrefix(name, prefix)
		if len(number) != 20 || number == "00000000000000000000" {
			continue
		}
		valid := true
		for i := range number {
			if number[i] < '0' || number[i] > '9' {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		if number > highest {
			highest = number
		}
		info, err := entry.Info()
		if err != nil {
			return nil, "", err
		}
		if info.Mode().IsRegular() {
			archives = append(archives, rotationArchive{name, info})
		}
	}
	sort.Slice(archives, func(i, j int) bool { return archives[i].name < archives[j].name })
	return archives, highest, nil
}

func (w *rotatingWriter) prune(archives []rotationArchive, keep int) error {
	for _, archive := range archives[:max(0, len(archives)-keep)] {
		if err := os.Remove(filepath.Join(filepath.Dir(w.path), archive.name)); err != nil {
			return err
		}
	}
	return nil
}

func nextCounter(highest string) (string, error) {
	if highest == "" {
		return "00000000000000000001", nil
	}
	b := []byte(highest)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] != '9' {
			b[i]++
			return string(b), nil
		}
		b[i] = '0'
	}
	return "", errors.New("rotation counter exhausted")
}

func (w *rotatingWriter) recover() error {
	if err := w.clearStage(); err != nil {
		return err
	}
	archives, _, err := w.archives()
	if err != nil {
		return err
	}
	info, err := os.Lstat(w.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("active log is not a regular file")
		}
		// A crash between linking and unlinking leaves the active name on an
		// archive. Detach it before any subsequent append.
		for _, archive := range archives {
			if os.SameFile(info, archive.info) {
				if err := os.Remove(w.path); err != nil {
					return err
				}
				info = nil
				break
			}
		}
	}
	var previous *fileMetadata
	if info == nil && len(archives) > 0 {
		archive := archives[len(archives)-1]
		f, err := os.Open(filepath.Join(filepath.Dir(w.path), archive.name))
		if err != nil {
			return err
		}
		actual, err := f.Stat()
		if err == nil && !os.SameFile(actual, archive.info) {
			err = errors.New("archive changed while opening")
		}
		if err == nil {
			previous, err = metadata(f, actual)
		}
		_ = f.Close()
		if err != nil {
			return err
		}
	}
	if err := w.prune(archives, 2); err != nil {
		return err
	}
	if info == nil {
		return w.create(previous)
	}
	f, err := os.OpenFile(w.path, os.O_APPEND|os.O_RDWR, 0)
	if err != nil {
		return err
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		_ = f.Close()
		if err != nil {
			return err
		}
		return errors.New("active log changed while opening")
	}
	w.file, w.size = f, actual.Size()
	if w.size > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], w.size-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			// Preserve the entire legacy or interrupted file as one archive.
			return w.rotate()
		}
	}
	return nil
}

type fileMetadata struct {
	info os.FileInfo
	acl  []byte
}

const accessACL = "system.posix_acl_access"

func metadata(f *os.File, info os.FileInfo) (*fileMetadata, error) {
	n, err := unix.Fgetxattr(int(f.Fd()), accessACL, nil)
	if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) {
		return &fileMetadata{info: info}, nil
	}
	if err != nil {
		return nil, err
	}
	acl := make([]byte, n)
	if n > 0 {
		if n, err = unix.Fgetxattr(int(f.Fd()), accessACL, acl); err != nil {
			return nil, err
		}
		acl = acl[:n]
	}
	return &fileMetadata{info: info, acl: acl}, nil
}

func (w *rotatingWriter) stagePath() string {
	return w.path + ".core-rotation.pending"
}

// The reserved staging name can only be removed if it is an empty regular
// file owned by this process, or by a previous owner restored by root.
func (w *rotatingWriter) clearStage() error {
	info, err := os.Lstat(w.stagePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Size() != 0 || (os.Geteuid() != 0 && stat.Uid != uint32(os.Geteuid())) {
		return errors.New("staging path is not an owned empty file")
	}
	return os.Remove(w.stagePath())
}

func (w *rotatingWriter) create(previous *fileMetadata) error {
	mode := os.FileMode(0644)
	if previous != nil {
		mode = 0
	}
	stage := w.stagePath()
	f, err := os.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_APPEND|os.O_RDWR, mode)
	if err != nil {
		return err
	}
	defer func() {
		if f != nil {
			_ = f.Close()
			_ = os.Remove(stage)
		}
	}()
	if previous != nil {
		old, ok := previous.info.Sys().(*syscall.Stat_t)
		current, statErr := f.Stat()
		if !ok || statErr != nil {
			return errOwnership
		}
		now, ok := current.Sys().(*syscall.Stat_t)
		if !ok {
			return errOwnership
		}
		if old.Uid != now.Uid || old.Gid != now.Gid {
			if err := f.Chown(int(old.Uid), int(old.Gid)); err != nil {
				return err
			}
		}
		if len(previous.acl) > 0 {
			err = unix.Fsetxattr(int(f.Fd()), accessACL, previous.acl, 0)
		} else {
			err = unix.Fremovexattr(int(f.Fd()), accessACL)
			if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) {
				err = nil
			}
		}
		if err != nil {
			return err
		}
		// Apply mode only after replacing inherited ACLs. chmod can widen an ACL mask.
		if err := f.Chmod(previous.info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)); err != nil {
			return err
		}
	}
	// Link publishes only the fully prepared inode and cannot replace a path.
	if err := os.Link(stage, w.path); err != nil {
		return err
	}
	if err := os.Remove(stage); err != nil {
		return err
	}
	w.file, w.size = f, 0
	f = nil
	return nil
}

func (w *rotatingWriter) rotate() error {
	actual, err := w.file.Stat()
	if err != nil {
		return err
	}
	pathInfo, err := os.Lstat(w.path)
	if err != nil {
		return err
	}
	if !pathInfo.Mode().IsRegular() || !os.SameFile(actual, pathInfo) {
		return errors.New("active log changed during rotation")
	}
	// An external truncate can only be noticed at this boundary.
	w.size = actual.Size()
	previous, err := metadata(w.file, actual)
	if err != nil {
		return err
	}
	archives, highest, err := w.archives()
	if err != nil {
		return err
	}
	next, err := nextCounter(highest)
	if err != nil {
		return err
	}
	archive := w.path + ".core-rotation." + next
	// Link does not overwrite an existing name. If interrupted after linking,
	// recovery recognizes the shared inode before allowing further writes.
	if err := os.Link(w.path, archive); err != nil {
		return err
	}
	if err := os.Remove(w.path); err != nil {
		return err
	}
	if err := w.file.Close(); err != nil {
		w.file = nil
		return err
	}
	w.file = nil
	if err := w.prune(archives, 1); err != nil {
		return err
	}
	return w.create(previous)
}
