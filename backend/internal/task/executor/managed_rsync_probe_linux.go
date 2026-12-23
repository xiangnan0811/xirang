//go:build linux

package executor

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func managedRsyncRootFilesystem(root string) (uint64, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return 0, fmt.Errorf("invalid managed root")
	}
	current := root
	for {
		_, err := os.Lstat(current)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return 0, err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return 0, fmt.Errorf("managed root ancestor unavailable")
		}
		current = parent
	}
	resolved, err := filepath.EvalSymlinks(current)
	if err != nil {
		return 0, err
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(resolved, &fs); err != nil {
		return 0, err
	}
	id := uint64(uint32(fs.Fsid.Val[0])) | uint64(uint32(fs.Fsid.Val[1]))<<32
	if id == 0 {
		return 0, fmt.Errorf("managed root filesystem identity unavailable")
	}
	return id, nil
}
