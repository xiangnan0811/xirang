//go:build linux

package recoverytarget

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// createDirectWorkspace creates only below the authenticated, pinned parent.
// A crash after mkdir may leave an unmarked job; it is never adopted or removed.
// Other job IDs remain independently usable under the same private container.
// An existing job is adopted only when its private marker is byte-identical.
func createDirectWorkspace(req Request, op operations, rootFD, parentFD int, ids IdentitySet) Response {
	changed := false
	fail := func(outcome Outcome) Response {
		if changed {
			return response(Unknown)
		}
		return response(outcome)
	}
	if !pathsMatch(req, rootFD, parentFD, ids) {
		return fail(Unavailable)
	}
	present, err := entryPresent(parentFD, req.Name)
	if err != nil {
		return fail(Unavailable)
	}
	if present {
		return fail(Conflict)
	}
	oldMask := unix.Umask(0)
	err = op.mkdir(rootFD, workspaceDirectory(req), 0o700)
	unix.Umask(oldMask)
	createdJobs := err == nil
	if createdJobs {
		changed = true
	} else if !errors.Is(err, unix.EEXIST) {
		return response(Unknown)
	}
	w := &workspace{jobsFD: -1, jobFD: -1, markerFD: -1}
	defer w.close()
	w.jobsFD, err = openDir(rootFD, workspaceDirectory(req))
	if err != nil {
		return fail(Unavailable)
	}
	w.jobsID, err = identity(w.jobsFD)
	if err != nil || w.jobsID.Device != ids.Root.Device || w.jobsID.MountID != ids.Root.MountID ||
		!pathsMatch(req, rootFD, parentFD, ids) || !childMatches(rootFD, workspaceDirectory(req), w.jobsID) {
		return fail(Unavailable)
	}
	if !privateCreatedDirectory(w.jobsFD, createdJobs) {
		return fail(Unavailable)
	}
	present, err = entryPresent(parentFD, req.Name)
	if err != nil {
		return fail(Unavailable)
	}
	if present {
		return fail(Conflict)
	}
	oldMask = unix.Umask(0)
	err = op.mkdir(w.jobsFD, req.JobID, 0o700)
	unix.Umask(oldMask)
	createdJob := err == nil
	if createdJob {
		changed = true
	} else if !errors.Is(err, unix.EEXIST) {
		return response(Unknown)
	}
	w.jobFD, err = openDir(w.jobsFD, req.JobID)
	if err != nil {
		return fail(Unavailable)
	}
	w.jobID, err = identity(w.jobFD)
	if err != nil || w.jobID.Device != ids.Root.Device || w.jobID.MountID != ids.Root.MountID ||
		!pathsMatch(req, rootFD, parentFD, ids) || !childMatches(rootFD, workspaceDirectory(req), w.jobsID) || !childMatches(w.jobsFD, req.JobID, w.jobID) {
		return fail(Unavailable)
	}
	if !privateCreatedDirectory(w.jobFD, createdJob) {
		return fail(Unavailable)
	}
	present, err = entryPresent(parentFD, req.Name)
	if err != nil {
		return fail(Unavailable)
	}
	if present {
		return fail(Conflict)
	}
	if createdJob {
		oldMask = unix.Umask(0)
		w.markerFD, err = unix.Openat2(w.jobFD, workspaceMarker, &unix.OpenHow{
			Flags: unix.O_RDWR | unix.O_CREAT | unix.O_EXCL | unix.O_CLOEXEC | unix.O_NOFOLLOW, Mode: 0o600, Resolve: beneath,
		})
		unix.Umask(oldMask)
		if err != nil {
			return fail(Unavailable)
		}
		written := 0
		for written < len(req.WorkspaceMarker) {
			n, writeErr := unix.Write(w.markerFD, req.WorkspaceMarker[written:])
			if writeErr != nil || n <= 0 {
				return fail(Unavailable)
			}
			written += n
		}
		if op.sync(w.markerFD) != nil {
			return fail(Unavailable)
		}
	} else {
		w.markerFD, err = unix.Openat2(w.jobFD, workspaceMarker, &unix.OpenHow{
			Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK, Resolve: beneath,
		})
		if err != nil {
			return fail(Conflict)
		}
	}
	digest := sha256.Sum256(req.WorkspaceMarker)
	if !w.checkMarker(hex.EncodeToString(digest[:])) {
		return fail(Conflict)
	}
	var actual [workspaceMarkerMaxBytes + 1]byte
	n, err := unix.Pread(w.markerFD, actual[:], 0)
	if err != nil || !bytes.Equal(actual[:n], req.WorkspaceMarker) || !w.stable(req, rootFD, parentFD, ids) {
		return fail(Conflict)
	}
	if changed && (op.sync(w.jobFD) != nil || op.sync(w.jobsFD) != nil || op.sync(rootFD) != nil || !w.stable(req, rootFD, parentFD, ids)) {
		return response(Unknown)
	}
	return response(Ready)
}

// A setgid parent causes Linux to add setgid to a new directory. Only a
// successfully created, pinned and path-verified directory may be normalized.
func privateCreatedDirectory(fd int, created bool) bool {
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != uint32(os.Geteuid()) {
		return false
	}
	if created && st.Mode&0o7777 == 0o2700 {
		if unix.Fchmod(fd, 0o700) != nil {
			return false
		}
	}
	return privateDirectory(fd)
}
