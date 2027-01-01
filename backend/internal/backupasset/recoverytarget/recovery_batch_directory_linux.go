//go:build linux

package recoverytarget

import (
	"path"
	"slices"

	"golang.org/x/sys/unix"
)

// Only empty branches explicitly assigned to the helper may be missing. A
// pre-existing entry at a marked path is drift, never a directory to adopt.
func createWholeTreeDirectories(root int, items []Item, op operations) bool {
	var paths []string
	for _, item := range items {
		if item.CreateDirectory {
			paths = append(paths, item.Path)
		}
	}
	if len(paths) == 0 {
		return true
	}
	if !privateDirectory(root) {
		return false
	}
	slices.Sort(paths)
	for _, name := range paths {
		parent, err := openDir(root, path.Dir(name))
		if err != nil {
			return false
		}
		err = op.mkdir(parent, path.Base(name), 0700)
		reportReadClose(unix.Close(parent))
		if err != nil {
			return false
		}
	}
	return true
}
