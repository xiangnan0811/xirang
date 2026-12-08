//go:build linux

package recoverytarget

import (
	"crypto/sha256"
	"encoding/hex"
	"os"

	"golang.org/x/sys/unix"
)

const (
	workspaceMarker = ".xirang-recovery-owner-v1"
	// Match the existing Core workspace-marker document bound.
	workspaceMarkerMaxBytes = 2048
)

type workspace struct {
	jobsFD, jobFD, markerFD int
	jobsID, jobID           Identity
	markerStat              unix.Stat_t
}

func openWorkspace(rootFD int, req Request, rootID Identity) (*workspace, Outcome) {
	w := &workspace{jobsFD: -1, jobFD: -1, markerFD: -1}
	fail := func(outcome Outcome) (*workspace, Outcome) { w.close(); return nil, outcome }
	var err error
	w.jobsFD, err = openDir(rootFD, "jobs")
	if err != nil {
		return fail(SourceDrift)
	}
	if !privateDirectory(w.jobsFD) {
		return fail(Unavailable)
	}
	w.jobFD, err = openDir(w.jobsFD, req.JobID)
	if err != nil {
		return fail(SourceDrift)
	}
	if !privateDirectory(w.jobFD) {
		return fail(Unavailable)
	}
	w.jobsID, err = identity(w.jobsFD)
	if err != nil || w.jobsID.Device != rootID.Device || w.jobsID.MountID != rootID.MountID {
		return fail(Unavailable)
	}
	w.jobID, err = identity(w.jobFD)
	if err != nil || w.jobID.Device != rootID.Device || w.jobID.MountID != rootID.MountID {
		return fail(Unavailable)
	}
	w.markerFD, err = unix.Openat2(w.jobFD, workspaceMarker, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK, Resolve: beneath,
	})
	if err != nil {
		return fail(SourceDrift)
	}
	if !w.checkMarker(req.ExpectedWorkspaceMarkerSHA256) {
		return fail(SourceDrift)
	}
	return w, ""
}

func (w *workspace) close() {
	if w.markerFD >= 0 {
		_ = unix.Close(w.markerFD)
	}
	if w.jobFD >= 0 {
		_ = unix.Close(w.jobFD)
	}
	if w.jobsFD >= 0 {
		_ = unix.Close(w.jobsFD)
	}
}

func (w *workspace) checkMarker(expected string) bool {
	var before unix.Stat_t
	if unix.Fstat(w.markerFD, &before) != nil || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Mode&0o7777 != 0o600 || before.Uid != uint32(os.Geteuid()) || before.Nlink != 1 || before.Size <= 0 || before.Size > workspaceMarkerMaxBytes {
		return false
	}
	var buf [workspaceMarkerMaxBytes + 1]byte
	count := 0
	for count < len(buf) {
		n, err := unix.Pread(w.markerFD, buf[count:], int64(count))
		if err != nil {
			return false
		}
		if n == 0 {
			break
		}
		count += n
	}
	var after unix.Stat_t
	if count != int(before.Size) || unix.Fstat(w.markerFD, &after) != nil || !sameStat(before, after) {
		return false
	}
	hash := sha256.Sum256(buf[:count])
	if hex.EncodeToString(hash[:]) != expected {
		return false
	}
	w.markerStat = before
	return true
}

func (w *workspace) stable(req Request, rootFD, parentFD int, ids IdentitySet) bool {
	if !pathsMatch(req, rootFD, parentFD, ids) || !privateDirectory(w.jobsFD) || !privateDirectory(w.jobFD) ||
		!childMatches(rootFD, "jobs", w.jobsID) || !childMatches(w.jobsFD, req.JobID, w.jobID) {
		return false
	}
	var held unix.Stat_t
	if unix.Fstat(w.markerFD, &held) != nil || !sameStat(w.markerStat, held) {
		return false
	}
	fd, err := unix.Openat2(w.jobFD, workspaceMarker, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: beneath,
	})
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(fd) }()
	var current unix.Stat_t
	return unix.Fstat(fd, &current) == nil && sameStat(w.markerStat, current)
}
