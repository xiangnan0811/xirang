//go:build linux

package recoverytarget

import (
	"errors"
	"os"
	"path"

	"golang.org/x/sys/unix"
)

type cleanupEntry struct {
	path string
	id   Identity
	mode uint32
}

// cleanupWorkspace only removes an authenticated job and its pinned payload.
// The destination leaf is never opened or removed by this operation.
func cleanupWorkspace(req Request, op operations, rootFD, parentFD int, ids IdentitySet) Response {
	jobsFD, err := openDir(rootFD, workspaceDirectory(req))
	if err != nil {
		if errors.Is(err, unix.ENOENT) && pathsMatch(req, rootFD, parentFD, ids) {
			return response(Ready)
		}
		return response(Unavailable)
	}
	defer func() { _ = unix.Close(jobsFD) }()
	jobsID, err := identity(jobsFD)
	if err != nil || jobsID.Device != ids.Root.Device || jobsID.MountID != ids.Root.MountID || !privateDirectory(jobsFD) || !pathsMatch(req, rootFD, parentFD, ids) || !childMatches(rootFD, workspaceDirectory(req), jobsID) {
		return response(Unavailable)
	}
	jobFD, err := openDir(jobsFD, req.JobID)
	if err != nil {
		if errors.Is(err, unix.ENOENT) && pathsMatch(req, rootFD, parentFD, ids) && childMatches(rootFD, workspaceDirectory(req), jobsID) {
			return response(Ready)
		}
		return response(SourceDrift)
	}
	_ = unix.Close(jobFD)
	w, outcome := openWorkspace(rootFD, req, ids.Root)
	if w == nil {
		return response(outcome)
	}
	defer w.close()
	if w.jobsID != jobsID || !w.stable(req, rootFD, parentFD, ids) {
		return response(SourceDrift)
	}

	names, ok := cleanupNames(w.jobFD)
	if !ok {
		return response(SourceDrift)
	}
	hasMarker, hasPayload := false, false
	for _, name := range names {
		switch name {
		case workspaceMarker:
			hasMarker = true
		case "payload":
			hasPayload = true
		default:
			return response(SourceDrift)
		}
	}
	if !hasMarker {
		return response(SourceDrift)
	}
	payloadFD := -1
	var entries []cleanupEntry
	if hasPayload {
		if req.ExpectedPayloadIdentity == nil {
			return response(SourceDrift)
		}
		payloadFD, err = openDir(w.jobFD, "payload")
		if err != nil {
			return response(SourceDrift)
		}
		defer func() { _ = unix.Close(payloadFD) }()
		payloadID := *req.ExpectedPayloadIdentity
		if payloadID.Device != ids.Root.Device || payloadID.MountID != ids.Root.MountID || !cleanupPrivateDirectory(payloadFD) || !matchesFD(payloadFD, payloadID) || !childMatches(w.jobFD, "payload", payloadID) {
			return response(SourceDrift)
		}
		entries, ok = cleanupInventory(payloadFD, payloadID)
		if !ok {
			return response(SourceDrift)
		}
	}
	if !w.stable(req, rootFD, parentFD, ids) || hasPayload && !childMatches(w.jobFD, "payload", *req.ExpectedPayloadIdentity) {
		return response(SourceDrift)
	}

	changed := false
	fail := func() Response {
		if changed {
			return response(Unknown)
		}
		return response(SourceDrift)
	}
	if hasPayload {
		dirs := make(map[string]Identity, len(entries)+1)
		dirs[""] = *req.ExpectedPayloadIdentity
		for _, entry := range entries {
			if entry.mode == unix.S_IFDIR {
				dirs[entry.path] = entry.id
			}
		}
		for i := len(entries) - 1; i >= 0; i-- {
			entry := entries[i]
			parent := path.Dir(entry.path)
			if parent == "." {
				parent = ""
			}
			fd, err := openDir(payloadFD, relativeOrDot(parent))
			if err != nil {
				return fail()
			}
			valid := cleanupPrivateDirectory(payloadFD) && cleanupPrivateDirectory(fd) && matchesFD(fd, dirs[parent]) && w.stable(req, rootFD, parentFD, ids) && childMatches(w.jobFD, "payload", *req.ExpectedPayloadIdentity) && cleanupMatch(fd, path.Base(entry.path), entry, ids.Root)
			if valid && entry.mode == unix.S_IFDIR {
				child, openErr := openDir(fd, path.Base(entry.path))
				if openErr != nil {
					valid = false
				} else {
					valid = cleanupPrivateDirectory(child) && matchesFD(child, entry.id) && op.sync(child) == nil
					_ = unix.Close(child)
				}
			}
			flags := 0
			if entry.mode == unix.S_IFDIR {
				flags = unix.AT_REMOVEDIR
			}
			if !valid || unix.Unlinkat(fd, path.Base(entry.path), flags) != nil {
				_ = unix.Close(fd)
				return fail()
			}
			changed = true
			_ = unix.Close(fd)
		}
		if !cleanupPrivateDirectory(payloadFD) || !w.stable(req, rootFD, parentFD, ids) || !childMatches(w.jobFD, "payload", *req.ExpectedPayloadIdentity) || op.sync(payloadFD) != nil || unix.Unlinkat(w.jobFD, "payload", unix.AT_REMOVEDIR) != nil {
			return fail()
		}
		changed = true
	}
	if !w.stable(req, rootFD, parentFD, ids) || unix.Unlinkat(w.jobFD, workspaceMarker, 0) != nil {
		return fail()
	}
	changed = true
	if op.sync(w.jobFD) != nil || !pathsMatch(req, rootFD, parentFD, ids) || !childMatches(rootFD, workspaceDirectory(req), w.jobsID) || !childMatches(w.jobsFD, req.JobID, w.jobID) || unix.Unlinkat(w.jobsFD, req.JobID, unix.AT_REMOVEDIR) != nil || op.sync(w.jobsFD) != nil {
		return fail()
	}
	return response(Ready)
}

// cleanupNames reads from a separate description so repeated scans start at
// offset zero and do not change any held directory descriptor.
func cleanupNames(fd int) ([]string, bool) {
	scan, err := openDir(fd, ".")
	if err != nil {
		return nil, false
	}
	defer func() { _ = unix.Close(scan) }()
	var names []string
	buf := make([]byte, 8192)
	for {
		n, err := unix.ReadDirent(scan, buf)
		if err != nil {
			return nil, false
		}
		if n == 0 {
			return names, true
		}
		_, _, found := unix.ParseDirent(buf[:n], -1, nil)
		for _, name := range found {
			if !validLeaf(name) || len(names) >= 100001 {
				return nil, false
			}
			names = append(names, name)
		}
	}
}

func cleanupInventory(root int, rootID Identity) ([]cleanupEntry, bool) {
	var entries []cleanupEntry
	pending := []string{""}
	for len(pending) != 0 {
		prefix := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		fd, err := openDir(root, relativeOrDot(prefix))
		if err != nil {
			return nil, false
		}
		if !cleanupPrivateDirectory(fd) {
			_ = unix.Close(fd)
			return nil, false
		}
		names, ok := cleanupNames(fd)
		if !ok {
			_ = unix.Close(fd)
			return nil, false
		}
		for _, name := range names {
			p := name
			if prefix != "" {
				p = prefix + "/" + name
			}
			if len(entries) >= 100001 || !validRelative(p, false) {
				_ = unix.Close(fd)
				return nil, false
			}
			entry, ok := cleanupInspect(fd, name, rootID)
			if !ok {
				_ = unix.Close(fd)
				return nil, false
			}
			entry.path = p
			entries = append(entries, entry)
			if entry.mode == unix.S_IFDIR {
				pending = append(pending, p)
			}
		}
		_ = unix.Close(fd)
	}
	return entries, true
}

func cleanupInspect(parent int, name string, rootID Identity) (cleanupEntry, bool) {
	fd, err := unix.Openat2(parent, name, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: beneath})
	if err != nil {
		return cleanupEntry{}, false
	}
	defer func() { _ = unix.Close(fd) }()
	id, err := identity(fd)
	var stat unix.Stat_t
	if err != nil || id.Device != rootID.Device || id.MountID != rootID.MountID || unix.Fstat(fd, &stat) != nil {
		return cleanupEntry{}, false
	}
	mode := stat.Mode & unix.S_IFMT
	if mode != unix.S_IFDIR && mode != unix.S_IFREG && mode != unix.S_IFLNK {
		return cleanupEntry{}, false
	}
	if mode == unix.S_IFDIR && (stat.Uid != uint32(os.Geteuid()) || stat.Mode&0022 != 0) {
		return cleanupEntry{}, false
	}
	return cleanupEntry{id: id, mode: mode}, true
}

func cleanupPrivateDirectory(fd int) bool {
	var stat unix.Stat_t
	return unix.Fstat(fd, &stat) == nil && stat.Mode&unix.S_IFMT == unix.S_IFDIR && stat.Uid == uint32(os.Geteuid()) && stat.Mode&0022 == 0
}

func cleanupMatch(parent int, name string, expected cleanupEntry, rootID Identity) bool {
	actual, ok := cleanupInspect(parent, name, rootID)
	return ok && actual.id == expected.id && actual.mode == expected.mode
}
