//go:build linux

package recoverytarget

import (
	"errors"

	"golang.org/x/sys/unix"
)

func prepare(req Request, op operations, rootFD, parentFD int, ids IdentitySet) Response {
	w, outcome := openWorkspace(rootFD, req, ids.Root)
	if w == nil {
		return response(outcome)
	}
	defer w.close()

	if req.ExpectedPayloadIdentity != nil {
		// Only a caller holding a durable earlier receipt may adopt this exact
		// directory. A collision without that receipt is never adopted.
		fd, err := openDir(w.jobFD, "payload")
		if err != nil {
			return response(SourceDrift)
		}
		defer func() { _ = unix.Close(fd) }()
		id := *req.ExpectedPayloadIdentity
		if id.Device != ids.Root.Device || id.MountID != ids.Root.MountID || !privateDirectory(fd) || !matchesFD(fd, id) ||
			!w.stable(req, rootFD, parentFD, ids) || !childMatches(w.jobFD, "payload", id) {
			return response(SourceDrift)
		}
		// A prior receipt authorizes resuming this payload, never reclaiming
		// a destination created while the worker was disconnected.
		return preparedIfVacant(parentFD, req.Name, id)
	}

	if !w.stable(req, rootFD, parentFD, ids) {
		return response(Unavailable)
	}
	present, err := entryPresent(parentFD, req.Name)
	if err != nil {
		return response(Unavailable)
	}
	if present {
		return response(Conflict)
	}
	// The helper is a single-request process. A restrictive inherited umask
	// must not prevent the exclusively created private directory being usable.
	oldMask := unix.Umask(0)
	err = op.mkdir(w.jobFD, "payload", 0o700)
	unix.Umask(oldMask)
	if err != nil {
		if errors.Is(err, unix.EEXIST) {
			return response(Conflict)
		}
		return response(Unknown)
	}
	fd, err := openDir(w.jobFD, "payload")
	if err != nil {
		return response(Unknown)
	}
	defer func() { _ = unix.Close(fd) }()
	id, err := identity(fd)
	if err != nil || id.Device != ids.Root.Device || id.MountID != ids.Root.MountID || !privateDirectory(fd) {
		return response(Unknown)
	}
	payloadSyncErr := op.sync(fd)
	parentSyncErr := op.sync(w.jobFD)
	if payloadSyncErr != nil || parentSyncErr != nil || !privateDirectory(fd) || !matchesFD(fd, id) ||
		!w.stable(req, rootFD, parentFD, ids) || !childMatches(w.jobFD, "payload", id) {
		return response(Unknown)
	}
	return preparedIfVacant(parentFD, req.Name, id)
}

func preparedIfVacant(parentFD int, name string, id Identity) Response {
	present, err := entryPresent(parentFD, name)
	if err != nil {
		return response(Unavailable)
	}
	if present {
		return response(Conflict)
	}
	result := response(Prepared)
	result.PayloadIdentity = &id
	return result
}
