//go:build linux

// The only untrusted input is the inherited channel, which remains unread until
// after the locked thread installs confinement and execs the Worker.
package main

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	workspace = "/dev/shm/xirang-asset-jobs"
	worker    = "/usr/local/bin/asset-worker"
	readTree  = unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR
	writeTree = readTree | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
		unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK | unix.LANDLOCK_ACCESS_FS_MAKE_SYM | unix.LANDLOCK_ACCESS_FS_REFER |
		unix.LANDLOCK_ACCESS_FS_TRUNCATE
)

func main() {
	runtime.LockOSThread()
	if len(os.Args) != 1 || !unprivileged() || !secureWorkspace() ||
		unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != nil ||
		!confineFilesystem() || !confineNetwork() {
		os.Exit(20)
	}
	_ = unix.Exec(worker, []string{worker, "--bundled-worker"}, []string{})
	os.Exit(21)
}

func unprivileged() bool {
	if os.Getuid() != 10003 || os.Geteuid() != 10003 || os.Getgid() != 10003 || os.Getegid() != 10003 {
		return false
	}
	groups, err := unix.Getgroups()
	if err != nil || len(groups) != 0 {
		return false
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if unix.Capget(&header, &caps[0]) != nil {
		return false
	}
	for _, cap := range caps {
		if cap.Effective != 0 || cap.Permitted != 0 || cap.Inheritable != 0 {
			return false
		}
	}
	return true
}

func secureWorkspace() bool {
	var st unix.Stat_t
	if unix.Lstat(workspace, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR ||
		st.Mode&0o7777 != 0o700 || st.Uid != 10003 || st.Gid != 10003 {
		return false
	}
	var fs unix.Statfs_t
	if unix.Statfs(workspace, &fs) != nil || fs.Type != unix.TMPFS_MAGIC || fs.Flags&unix.ST_RDONLY != 0 ||
		fs.Flags&(unix.ST_NOEXEC|unix.ST_NOSUID|unix.ST_NODEV) != unix.ST_NOEXEC|unix.ST_NOSUID|unix.ST_NODEV {
		return false
	}
	return unix.Statfs("/proc/self/fd", &fs) == nil && fs.Type == unix.PROC_SUPER_MAGIC
}

func confineFilesystem() bool {
	abi, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION, 0, 0, 0)
	if errno != 0 || abi < 3 {
		return false
	}
	attr := unix.LandlockRulesetAttr{Handled_access_fs: writeTree | unix.LANDLOCK_ACCESS_FS_EXECUTE}
	fd, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr.Handled_access_fs), 0, 0, 0, 0)
	if errno != 0 {
		return false
	}
	defer func() { _ = unix.Close(int(fd)) }()
	loader := ""
	switch runtime.GOARCH {
	case "amd64":
		loader = "/lib/ld-musl-x86_64.so.1"
	case "arm64":
		loader = "/lib/ld-musl-aarch64.so.1"
	default:
		return false
	}
	paths := []struct {
		path   string
		access uint64
	}{
		{"/usr", readTree}, {"/lib", readTree}, {"/bin", readTree}, {"/sbin", readTree},
		{"/etc/fonts", readTree}, {"/dev/urandom", unix.LANDLOCK_ACCESS_FS_READ_FILE},
		{"/var/lib/xirang/asset-worker-bundles", readTree}, {workspace, writeTree},
		{worker, unix.LANDLOCK_ACCESS_FS_EXECUTE}, {"/usr/local/bin/asset-tool-sandbox", unix.LANDLOCK_ACCESS_FS_EXECUTE},
		{"/usr/bin/vips", unix.LANDLOCK_ACCESS_FS_EXECUTE}, {"/usr/bin/tesseract", unix.LANDLOCK_ACCESS_FS_EXECUTE},
		{"/usr/bin/pdftocairo", unix.LANDLOCK_ACCESS_FS_EXECUTE}, {"/usr/bin/pdftotext", unix.LANDLOCK_ACCESS_FS_EXECUTE},
		{"/usr/bin/python3.12", unix.LANDLOCK_ACCESS_FS_EXECUTE},
		{"/usr/bin/clamscan", unix.LANDLOCK_ACCESS_FS_EXECUTE}, {"/usr/bin/ffprobe", unix.LANDLOCK_ACCESS_FS_EXECUTE},
		{"/usr/bin/ffmpeg", unix.LANDLOCK_ACCESS_FS_EXECUTE}, {"/bin/gzip", unix.LANDLOCK_ACCESS_FS_EXECUTE},
		{"/usr/bin/xz", unix.LANDLOCK_ACCESS_FS_EXECUTE}, {"/usr/bin/zstd", unix.LANDLOCK_ACCESS_FS_EXECUTE},
		{loader, unix.LANDLOCK_ACCESS_FS_EXECUTE},
	}
	for _, path := range paths {
		pathFD, err := unix.Open(path.path, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err != nil {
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
	return errno == 0
}

func confineNetwork() bool {
	var architecture uint32
	switch runtime.GOARCH {
	case "amd64":
		architecture = unix.AUDIT_ARCH_X86_64
	case "arm64":
		architecture = unix.AUDIT_ARCH_AARCH64
	default:
		return false
	}
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 1, K: architecture},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
	}
	if runtime.GOARCH == "amd64" {
		filter = append(filter,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, Jf: 1, K: 0x40000000},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS})
	}
	for _, number := range []uint32{unix.SYS_SOCKET, unix.SYS_SOCKETPAIR, unix.SYS_CONNECT, unix.SYS_BIND,
		unix.SYS_LISTEN, unix.SYS_ACCEPT, unix.SYS_ACCEPT4, unix.SYS_IO_URING_SETUP} {
		filter = append(filter,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 1, K: number},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)})
	}
	filter = append(filter, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	result, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&program)))
	runtime.KeepAlive(filter)
	return errno == 0 && result == 0
}
