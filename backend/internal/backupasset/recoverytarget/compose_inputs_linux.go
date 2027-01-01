//go:build linux

package recoverytarget

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"runtime"
	"strings"
	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

type composeInputs struct {
	fd     int
	items  map[string]Item
	pinned map[string]unix.Stat_t
}

func (in *composeInputs) open(name string) (*os.File, error) {
	item, ok := in.items[name]
	if !ok || item.Type != "regular" {
		return nil, unix.EINVAL
	}
	fd, err := unix.Openat2(in.fd, name, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK, Resolve: beneath})
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	prev, seen := in.pinned[name]
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size < 0 || uint64(st.Size) != item.Size || seen && !sameStat(prev, st) {
		_ = unix.Close(fd)
		return nil, unix.EINVAL
	}
	in.pinned[name] = st
	return os.NewFile(uintptr(fd), "compose-input"), nil
}
func (in *composeInputs) stable() bool {
	for p := range in.pinned {
		f, err := in.open(p)
		if err != nil || f.Close() != nil {
			return false
		}
	}
	return true
}
func (in *composeInputs) read(name string) ([]byte, error) {
	item := in.items[name]
	if item.Size > 1<<20 {
		return nil, unix.EINVAL
	}
	f, err := in.open(name)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(item.Size)+1))
	reportReadClose(f.Close())
	sum := sha256.Sum256(data)
	if err != nil || uint64(len(data)) != item.Size || hex.EncodeToString(sum[:]) != item.SHA256 {
		return nil, unix.EINVAL
	}
	return data, nil
}

func (in *composeInputs) verifyFile(name string) bool {
	f, err := in.open(name)
	if err != nil {
		return false
	}
	matches := in.matchesContent(name, f)
	reportReadClose(f.Close())
	return matches
}

func (in *composeInputs) matchesContent(name string, f io.Reader) bool {
	item := in.items[name]
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(f, int64(item.Size)+1))
	return err == nil && uint64(n) == item.Size && hex.EncodeToString(hash.Sum(nil)) == item.SHA256
}

func compatibleComposePlatform(platform string) bool {
	return platform == "" || strings.TrimSuffix(platform, "/v8") == "linux/"+runtime.GOARCH
}

type imageLoader interface {
	RestoreImage(context.Context, recoverydocker.ImageID, io.ReadSeeker) recoverydocker.Status
}

func (in *composeInputs) restore(ctx context.Context, engine launchEngine, s recoverylaunch.ComposeService) recoverydocker.Status {
	if s.Copy == nil {
		return recoverydocker.OK
	}
	loader, ok := engine.(imageLoader)
	if !ok {
		return recoverydocker.Unavailable
	}
	name := s.Copy.Archive
	file, err := in.open(name)
	if err != nil {
		return recoverydocker.Rejected
	}
	defer func() { reportReadClose(file.Close()) }()
	if !in.matchesContent(name, file) || !in.stable() {
		return recoverydocker.Rejected
	}
	return loader.RestoreImage(ctx, recoverydocker.ImageID(s.Copy.ID), io.NewSectionReader(file, 0, int64(in.items[name].Size)))
}

// A read-only descriptor's close failure cannot change the result of a completed
// operation, especially an image load that must not be repeated. Keep the
// diagnostic free of paths and other potentially sensitive data.
func reportReadClose(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "recovery target: failed to close read-only descriptor")
	}
}
