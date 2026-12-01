package backupsource

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// WorkspaceRoot returns the private parent for per-run staging directories.
func WorkspaceRoot() (string, error) {
	parent, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(parent)
	if err != nil || canonical != parent {
		return "", fmt.Errorf("unsafe temporary parent")
	}
	parentInfo, err := os.Lstat(parent)
	if err != nil || !parentInfo.IsDir() {
		return "", fmt.Errorf("unsafe temporary parent")
	}
	parentStat, ok := parentInfo.Sys().(*syscall.Stat_t)
	if !ok || (parentStat.Uid != 0 && int(parentStat.Uid) != os.Geteuid()) || (parentInfo.Mode().Perm()&0022 != 0 && parentInfo.Mode()&os.ModeSticky == 0) {
		return "", fmt.Errorf("unsafe temporary parent")
	}
	root := filepath.Join(parent, "xirang-composed-backup")
	if err := os.Mkdir(root, 0700); err != nil && !os.IsExist(err) {
		return "", err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0700 || int(stat.Uid) != os.Geteuid() {
		return "", fmt.Errorf("unsafe composed workspace")
	}
	return root, nil
}
