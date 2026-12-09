//go:build linux

package processing

import (
	"errors"
	"net"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// NewBundledWorkerSocketpair creates the private stream before either child is
// launched. The root supervisor must pass exactly one endpoint to each child
// and close both of its copies after starting them. SO_PEERCRED on both ends
// records this root creator, not the subsequently forked child.
func NewBundledWorkerSocketpair() (core, worker *os.File, err error) {
	if os.Geteuid() != 0 {
		return nil, nil, ErrWorkerTransportUnsafe
	}
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, errors.Join(ErrWorkerTransportUnsafe, err)
	}
	return os.NewFile(uintptr(fds[0]), "bundled-worker-core"), os.NewFile(uintptr(fds[1]), "bundled-worker-worker"), nil
}

// AcceptBundledWorkerConn consumes an inherited endpoint, including on error.
// Only a connected, unnamed Unix stream created by a root launcher is accepted.
// The caller must supply the supervisor's fixed inherited FD, never user input.
func AcceptBundledWorkerConn(file *os.File) (net.Conn, error) {
	return acceptBundledWorkerConn(file, 0)
}

func acceptBundledWorkerConn(file *os.File, launcherUID uint32) (net.Conn, error) {
	if file == nil {
		return nil, ErrWorkerTransportUnsafe
	}
	defer func() { _ = file.Close() }()
	connection, err := net.FileConn(file)
	if err != nil {
		return nil, errors.Join(ErrWorkerTransportUnsafe, err)
	}
	unixConn, ok := connection.(*net.UnixConn)
	if !ok {
		_ = connection.Close()
		return nil, ErrWorkerTransportUnsafe
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		_ = connection.Close()
		return nil, errors.Join(ErrWorkerTransportUnsafe, err)
	}
	var credential *syscall.Ucred
	var checkErr error
	if err = raw.Control(func(fd uintptr) {
		var typ, accepting int
		typ, checkErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_TYPE)
		if checkErr != nil || typ != syscall.SOCK_STREAM {
			checkErr = ErrWorkerTransportUnsafe
			return
		}
		accepting, checkErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN)
		if checkErr != nil || accepting != 0 {
			checkErr = ErrWorkerTransportUnsafe
			return
		}
		if !bundledUnnamedUnixSocket(int(fd), unix.SYS_GETSOCKNAME) || !bundledUnnamedUnixSocket(int(fd), unix.SYS_GETPEERNAME) {
			checkErr = ErrWorkerTransportUnsafe
			return
		}
		credential, checkErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if checkErr != nil || credential == nil || credential.Uid != launcherUID || credential.Pid <= 0 {
			checkErr = ErrWorkerUnauthenticated
		}
	}); err != nil || checkErr != nil {
		_ = connection.Close()
		return nil, errors.Join(ErrWorkerTransportUnsafe, err, checkErr)
	}
	return &workerIdentityConn{Conn: unixConn, identity: localCredentialIdentity(credential)}, nil
}

// bundledUnnamedUnixSocket checks the kernel's returned length because Go's
// sockaddr conversion renders both unnamed and empty abstract addresses as "@".
func bundledUnnamedUnixSocket(fd int, call uintptr) bool {
	var address unix.RawSockaddrUnix
	length := uint32(unsafe.Sizeof(address))
	_, _, errno := unix.Syscall(call, uintptr(fd), uintptr(unsafe.Pointer(&address)), uintptr(unsafe.Pointer(&length)))
	return errno == 0 && address.Family == unix.AF_UNIX && length == uint32(unsafe.Offsetof(address.Path))
}
