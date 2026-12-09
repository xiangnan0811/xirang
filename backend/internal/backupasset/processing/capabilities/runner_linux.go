//go:build linux

package capabilities

import (
	"io"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

const anonymousInputName = "xirang-input"
const anonymousInputSeals = unix.F_SEAL_WRITE | unix.F_SEAL_GROW | unix.F_SEAL_SHRINK | unix.F_SEAL_SEAL
const anonymousOutputName = "xirang-output"

// Path-based tools require access to the single /proc/self/fd/3 alias; the
// parent reopens only its own sealed memfd through its descriptor alias.
func materializeAnonymousInput(source io.Reader, maximum int64) (*os.File, error) {
	fd, err := unix.MemfdCreate(anonymousInputName, unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, ErrSecureWorkspaceUnavailable
	}
	file := os.NewFile(uintptr(fd), anonymousInputName)
	defer func() { _ = file.Close() }()
	tracked := &eofTrackingReader{source: source}
	written, err := io.Copy(file, io.LimitReader(tracked, maximum+1))
	if err != nil {
		return nil, ErrSecureWorkspaceUnavailable
	}
	if written > maximum {
		return nil, ErrInputLimit
	}
	if !tracked.sawEOF {
		return nil, ErrSecureWorkspaceUnavailable
	}
	if err := file.Chmod(0o400); err != nil {
		return nil, ErrSecureWorkspaceUnavailable
	}
	if _, err := unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, anonymousInputSeals); err != nil {
		return nil, ErrSecureWorkspaceUnavailable
	}
	readOnly, err := os.Open("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil {
		return nil, ErrSecureWorkspaceUnavailable
	}
	if err := validateAnonymousInput(int(readOnly.Fd())); err != nil {
		_ = readOnly.Close()
		return nil, ErrSecureWorkspaceUnavailable
	}
	return readOnly, nil
}

func validateAnonymousInput(fd int) error {
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_ACCMODE != unix.O_RDONLY || flags&unix.O_PATH != 0 {
		return ErrSecureWorkspaceUnavailable
	}
	seals, err := unix.FcntlInt(uintptr(fd), unix.F_GET_SEALS, 0)
	if err != nil || seals&anonymousInputSeals != anonymousInputSeals {
		return ErrSecureWorkspaceUnavailable
	}
	var actual unix.Stat_t
	if err := unix.Fstat(fd, &actual); err != nil || actual.Mode&unix.S_IFMT != unix.S_IFREG || actual.Nlink != 0 || actual.Mode&0o777 != 0o400 || actual.Uid != uint32(os.Geteuid()) {
		return ErrSecureWorkspaceUnavailable
	}
	// Match the kernel's anonymous memfd filesystem, not a caller-selected
	// unlinked tmpfs file with an otherwise similar name and seals.
	probe, err := unix.MemfdCreate(anonymousInputName, unix.MFD_CLOEXEC)
	if err != nil {
		return ErrSecureWorkspaceUnavailable
	}
	defer func() { _ = unix.Close(probe) }()
	var expected unix.Stat_t
	if err := unix.Fstat(probe, &expected); err != nil || actual.Dev != expected.Dev {
		return ErrSecureWorkspaceUnavailable
	}
	link, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil || link != "/memfd:"+anonymousInputName+" (deleted)" {
		return ErrSecureWorkspaceUnavailable
	}
	offset, err := unix.Seek(fd, 0, io.SeekCurrent)
	if err != nil || offset != 0 {
		return ErrSecureWorkspaceUnavailable
	}
	return nil
}

func newAnonymousOutput() (*os.File, error) {
	fd, err := unix.MemfdCreate(anonymousOutputName, unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, ErrSecureWorkspaceUnavailable
	}
	file := os.NewFile(uintptr(fd), anonymousOutputName)
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, ErrSecureWorkspaceUnavailable
	}
	if err := validateAnonymousOutput(fd, true); err != nil {
		_ = file.Close()
		return nil, ErrSecureWorkspaceUnavailable
	}
	return file, nil
}

func validateAnonymousOutput(fd int, empty bool) error {
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_ACCMODE != unix.O_RDWR || flags&(unix.O_PATH|unix.O_APPEND) != 0 {
		return ErrSecureWorkspaceUnavailable
	}
	seals, err := unix.FcntlInt(uintptr(fd), unix.F_GET_SEALS, 0)
	if err != nil || seals != 0 {
		return ErrSecureWorkspaceUnavailable
	}
	var actual unix.Stat_t
	if err := unix.Fstat(fd, &actual); err != nil || actual.Mode&unix.S_IFMT != unix.S_IFREG || actual.Nlink != 0 ||
		actual.Mode&0o777 != 0o600 || actual.Uid != uint32(os.Geteuid()) || actual.Size < 0 || empty && actual.Size != 0 {
		return ErrSecureWorkspaceUnavailable
	}
	probe, err := unix.MemfdCreate(anonymousOutputName, unix.MFD_CLOEXEC)
	if err != nil {
		return ErrSecureWorkspaceUnavailable
	}
	defer func() { _ = unix.Close(probe) }()
	var expected unix.Stat_t
	if err := unix.Fstat(probe, &expected); err != nil || actual.Dev != expected.Dev {
		return ErrSecureWorkspaceUnavailable
	}
	link, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil || link != "/memfd:"+anonymousOutputName+" (deleted)" {
		return ErrSecureWorkspaceUnavailable
	}
	if empty {
		offset, err := unix.Seek(fd, 0, io.SeekCurrent)
		if err != nil || offset != 0 {
			return ErrSecureWorkspaceUnavailable
		}
	}
	return nil
}

func readAnonymousOutput(file *os.File, maximum int64) ([]byte, error) {
	if maximum < 0 || validateAnonymousOutput(int(file.Fd()), false) != nil {
		return nil, ErrInvalidToolOutput
	}
	if _, err := unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, anonymousInputSeals); err != nil {
		return nil, ErrInvalidToolOutput
	}
	info, err := file.Stat()
	if err != nil || info.Size() < 0 || info.Size() > maximum {
		return nil, ErrInvalidToolOutput
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, ErrInvalidToolOutput
	}
	content, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil || int64(len(content)) != info.Size() {
		return nil, ErrInvalidToolOutput
	}
	return content, nil
}
