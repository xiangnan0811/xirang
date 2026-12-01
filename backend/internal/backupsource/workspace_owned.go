package backupsource

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

const workspacePrefix = "workspace-"
const workspaceGuard = ".workspace-guard"

// Workspace owns an attempt directory and its interprocess lease. Close must be
// called only after every process and goroutine using Path has stopped.
type Workspace struct {
	path     string
	lease    *os.File
	once     sync.Once
	closeErr error
}

func (w *Workspace) Path() string { return w.path }

// CreateWorkspace reclaims previously closed owned workspaces before creating
// an attempt directory. Interrupted attempts are retained unless their owner
// recorded that all users had stopped before removal began.
func CreateWorkspace() (*Workspace, error) {
	root, err := WorkspaceRoot()
	if err != nil {
		return nil, err
	}
	guard, err := lockWorkspaceGuard(root)
	if err != nil {
		return nil, err
	}
	// Closing the guard only releases its lock; it has no pending writes.
	defer func() { _ = guard.Close() }()
	if err := sweepWorkspaces(root); err != nil {
		return nil, err
	}

	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	name := workspacePrefix + hex.EncodeToString(token[:])
	leasePath := filepath.Join(root, name+".lock")
	lease, err := openWorkspaceLock(leasePath, true)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lease.Fd()), syscall.LOCK_EX); err != nil {
		return nil, errors.Join(err, lease.Close(), os.Remove(leasePath))
	}
	path := filepath.Join(root, name)
	if err := os.Mkdir(path, 0700); err != nil {
		return nil, errors.Join(err, lease.Close(), os.Remove(leasePath))
	}
	return &Workspace{path: path, lease: lease}, nil
}

// Close releases the workspace and its lease. A failed removal leaves the
// lease file for a later sweep, after the lease has been released.
func (w *Workspace) Close() error {
	if w == nil {
		return nil
	}
	w.once.Do(func() {
		defer func() { w.closeErr = errors.Join(w.closeErr, w.lease.Close()) }()
		guard, err := lockWorkspaceGuard(filepath.Dir(w.path))
		if err != nil {
			w.closeErr = err
			return
		}
		defer func() { w.closeErr = errors.Join(w.closeErr, guard.Close()) }()
		if err := markWorkspaceReclaimable(w.lease); err != nil {
			w.closeErr = err
			return
		}
		if err := removeWorkspace(w.path); err != nil {
			w.closeErr = err
			return
		}
		w.closeErr = os.Remove(w.path + ".lock")
	})
	return w.closeErr
}

// Close is the handoff: its caller guarantees that all writers, including
// subprocess descendants, have stopped. Record that fact before removal, so a
// later process can finish interrupted cleanup.
func markWorkspaceReclaimable(lease *os.File) error {
	if _, err := lease.WriteAt([]byte{1}, 0); err != nil {
		return err
	}
	return lease.Sync()
}

func lockWorkspaceGuard(root string) (*os.File, error) {
	guard, err := openWorkspaceLock(filepath.Join(root, workspaceGuard), false)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(guard.Fd()), syscall.LOCK_EX); err != nil {
		return nil, errors.Join(err, guard.Close())
	}
	return guard, nil
}

// Lock files are never followed through symlinks and must be private,
// single-link regular files owned by this user.
func openWorkspaceLock(path string, exclusive bool) (*os.File, error) {
	flags := syscall.O_RDWR | syscall.O_CLOEXEC | syscall.O_NOFOLLOW
	fd, err := syscall.Open(path, flags|syscall.O_CREAT|syscall.O_EXCL, 0600)
	if err == nil {
		if err = syscall.Fchmod(fd, 0600); err != nil {
			return nil, errors.Join(err, syscall.Close(fd), os.Remove(path))
		}
	} else if errors.Is(err, syscall.EEXIST) && !exclusive {
		fd, err = syscall.Open(path, flags, 0)
	}
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || int(stat.Uid) != os.Geteuid() || stat.Nlink != 1 {
		return nil, errors.Join(fmt.Errorf("unsafe workspace lock %q", path), file.Close())
	}
	return file, nil
}

// IsWorkspaceName reports whether name matches a generated attempt directory.
func IsWorkspaceName(name string) bool {
	if !strings.HasPrefix(name, workspacePrefix) || len(name) != len(workspacePrefix)+32 {
		return false
	}
	for _, c := range name[len(workspacePrefix):] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func sweepWorkspaces(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".lock")
		if !ok || !IsWorkspaceName(name) {
			continue
		}
		lockPath := filepath.Join(root, entry.Name())
		lease, err := openWorkspaceLock(lockPath, false)
		if err != nil {
			return err
		}
		err = syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			if err := lease.Close(); err != nil {
				return err
			}
			continue
		}
		if err == nil {
			path := filepath.Join(root, name)
			info, statErr := os.Lstat(path)
			if errors.Is(statErr, os.ErrNotExist) {
				err = os.Remove(lockPath)
			} else if statErr != nil {
				err = statErr
			} else if err = validateWorkspaceDirectory(path, info); err == nil {
				lockInfo, statErr := lease.Stat()
				if statErr != nil {
					return errors.Join(statErr, lease.Close())
				}
				if lockInfo.Size() > 1 {
					return errors.Join(fmt.Errorf("invalid workspace lease %q", lockPath), lease.Close())
				}
				var marker [1]byte
				n, readErr := lease.ReadAt(marker[:], 0)
				if n == 1 && marker[0] == 1 && readErr == nil {
					err = removeWorkspace(path)
					if err == nil {
						err = os.Remove(lockPath)
					}
				} else if n != 0 || (readErr != nil && !errors.Is(readErr, io.EOF)) {
					err = fmt.Errorf("invalid workspace lease %q", lockPath)
				}
			}
		}
		err = errors.Join(err, lease.Close())
		if err != nil {
			return err
		}
	}
	return nil
}

// Captured trees may legitimately contain symlinks. WalkDir and RemoveAll do
// not follow them. Mount IDs prevent traversal into nested mounts, including
// bind mounts on the same device.
func removeWorkspace(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := validateWorkspaceDirectory(path, info); err != nil {
		return err
	}
	mountID, err := workspaceMountID(path)
	if err != nil {
		return err
	}
	parentMountID, err := workspaceMountID(filepath.Dir(path))
	if err != nil {
		return err
	}
	if mountID != parentMountID {
		return fmt.Errorf("workspace is a mount %q", path)
	}
	if err := filepath.WalkDir(path, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() {
			return nil
		}
		id, err := workspaceMountID(current)
		if err != nil {
			return err
		}
		if id != mountID {
			return fmt.Errorf("nested mount in workspace %q", current)
		}
		return os.Chmod(current, 0700)
	}); err != nil {
		return err
	}
	return os.RemoveAll(path)
}

func validateWorkspaceDirectory(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0700 || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("unsafe workspace directory %q", path)
	}
	return nil
}

func workspaceMountID(path string) (uint64, error) {
	var stat unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, unix.STATX_MNT_ID, &stat); err != nil {
		return 0, err
	}
	if stat.Mask&unix.STATX_MNT_ID == 0 || stat.Mnt_id == 0 {
		return 0, fmt.Errorf("workspace mount identity unavailable for %q", path)
	}
	return stat.Mnt_id, nil
}
