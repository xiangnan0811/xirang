//go:build linux

package main

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// This subprocess has no Core descriptors or environment. Landlock additionally
// prevents the network-facing updater from reading Core's private data.
func runFreshclamChild() bool {
	runtime.LockOSThread()
	uid, gid, err := clamavIdentity()
	if err != nil || uint32(os.Getuid()) != uid || uint32(os.Geteuid()) != uid || uint32(os.Getgid()) != gid || uint32(os.Getegid()) != gid {
		return false
	}
	groups, err := unix.Getgroups()
	if err != nil || len(groups) != 0 || unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != nil {
		return false
	}
	read := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR)
	write := read | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_SYM |
		unix.LANDLOCK_ACCESS_FS_REFER | unix.LANDLOCK_ACCESS_FS_TRUNCATE
	handled := write | unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO
	abi, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION, 0, 0, 0)
	if errno != 0 || abi < 3 {
		return false
	}
	attr := unix.LandlockRulesetAttr{Handled_access_fs: handled}
	fd, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr.Handled_access_fs), 0, 0, 0, 0)
	if errno != 0 {
		return false
	}
	defer func() { _ = unix.Close(int(fd)) }()
	loader := "/lib/ld-musl-x86_64.so.1"
	if runtime.GOARCH == "arm64" {
		loader = "/lib/ld-musl-aarch64.so.1"
	} else if runtime.GOARCH != "amd64" {
		return false
	}
	paths := []struct {
		path     string
		access   uint64
		optional bool
	}{
		{"/usr", read, false}, {"/lib", read, false},
		{"/usr/bin/freshclam", unix.LANDLOCK_ACCESS_FS_EXECUTE, false}, {loader, unix.LANDLOCK_ACCESS_FS_EXECUTE, false},
		{freshclamWork, write, false}, {freshclamConfig, unix.LANDLOCK_ACCESS_FS_READ_FILE, false},
		{"/etc/ssl", read, false}, {"/etc/resolv.conf", unix.LANDLOCK_ACCESS_FS_READ_FILE, false},
		{"/etc/hosts", unix.LANDLOCK_ACCESS_FS_READ_FILE, true}, {"/etc/passwd", unix.LANDLOCK_ACCESS_FS_READ_FILE, true},
		{"/etc/group", unix.LANDLOCK_ACCESS_FS_READ_FILE, true}, {"/etc/nsswitch.conf", unix.LANDLOCK_ACCESS_FS_READ_FILE, true},
		{"/dev/null", unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE, false},
		{"/dev/urandom", unix.LANDLOCK_ACCESS_FS_READ_FILE, false},
	}
	for _, path := range paths {
		pathFD, err := unix.Open(path.path, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err != nil {
			if path.optional {
				continue
			}
			return false
		}
		rule := unix.LandlockPathBeneathAttr{Allowed_access: path.access, Parent_fd: int32(pathFD)}
		_, _, ruleErr := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, fd, unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
		_ = unix.Close(pathFD)
		if ruleErr != 0 {
			return false
		}
	}
	_, _, errno = unix.Syscall6(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0, 0, 0, 0)
	if errno != 0 {
		return false
	}
	_ = unix.Exec("/usr/bin/freshclam", []string{"/usr/bin/freshclam", "--config-file=" + freshclamConfig}, []string{"TMPDIR=" + freshclamWork})
	return false
}
