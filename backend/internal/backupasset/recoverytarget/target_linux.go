//go:build linux

package recoverytarget

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"xirang/backend/internal/backupasset/recoverydocker"
)

const beneath = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV

type operations struct {
	sync       func(int) error
	mkdir      func(int, string, uint32) error
	rename     func(int, string, int, string, uint) error
	openEngine func() (launchEngine, recoverydocker.Status)
}

// Execute inspects, prepares, or publishes within a root approved by its
// authenticated caller. This helper does not authorize that root.
func Execute(req Request) Response {
	return execute(req, operations{sync: unix.Fsync, mkdir: unix.Mkdirat, rename: unix.Renameat2, openEngine: openLaunchEngine})
}

func execute(req Request, op operations) Response {
	if !ValidateRequest(req) {
		return response(InvalidRequest)
	}
	if req.Operation == "pg_network" {
		return inspectPGNetwork(req)
	}
	rootFD, err := openRoot(req.Root)
	if err != nil {
		return response(Unavailable)
	}
	defer func() { _ = unix.Close(rootFD) }()
	parentFD, err := openDir(rootFD, relativeOrDot(req.Parent))
	if err != nil {
		return response(Unavailable)
	}
	defer func() { _ = unix.Close(parentFD) }()
	rootID, err := identity(rootFD)
	if err != nil {
		return response(Unavailable)
	}
	parentID, err := identity(parentFD)
	if err != nil || parentID.Device != rootID.Device || parentID.MountID != rootID.MountID {
		return response(Unavailable)
	}
	ids := IdentitySet{Root: rootID, Parent: parentID}
	if req.DirectParent != nil && (rootID != *req.DirectParent || parentID != *req.DirectParent) {
		return response(Unavailable)
	}
	if req.Operation != "inspect" && req.Operation != "create_workspace" && req.Operation != "cleanup_workspace" && *req.Expected != ids {
		return response(Unavailable)
	}
	if !pathsMatch(req, rootFD, parentFD, ids) {
		return response(Unavailable)
	}
	if req.Operation == "create_workspace" {
		return createDirectWorkspace(req, op, rootFD, parentFD, ids)
	}
	if req.Operation == "cleanup_workspace" {
		return cleanupWorkspace(req, op, rootFD, parentFD, ids)
	}
	if req.Operation == "launch" {
		return launch(req, rootFD, parentFD, ids, op.openEngine)
	}
	if req.Operation == "recheck" {
		return recheck(req, rootFD, parentFD, ids, op.openEngine)
	}

	present, err := entryPresent(parentFD, req.Name)
	if err != nil {
		return response(Unavailable)
	}
	if req.Operation == "inspect" {
		available, err := availableBytes(parentFD)
		if err != nil || !pathsMatch(req, rootFD, parentFD, ids) {
			return response(Unavailable)
		}
		result := response(Ready)
		if present {
			result.Outcome = Conflict
		}
		result.Identity, result.AvailableBytes = &ids, &available
		return result
	}
	if present {
		return response(Conflict)
	}
	if req.Operation == "prepare" {
		return prepare(req, op, rootFD, parentFD, ids)
	}
	return publish(req, op, rootFD, parentFD, ids)
}

func openRoot(root string) (int, error) {
	slash, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer func() { _ = unix.Close(slash) }()
	return unix.Openat2(slash, strings.TrimPrefix(root, "/"), &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS,
	})
}

func relativeOrDot(p string) string {
	if p == "" {
		return "."
	}
	return p
}

func openDir(parent int, p string) (int, error) {
	return unix.Openat2(parent, p, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: beneath})
}

func identity(fd int) (Identity, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return Identity{}, err
	}
	var sx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_NO_AUTOMOUNT, unix.STATX_MNT_ID, &sx); err != nil {
		return Identity{}, err
	}
	if sx.Mask&unix.STATX_MNT_ID == 0 || sx.Mnt_id == 0 || st.Ino == 0 {
		return Identity{}, unix.EOPNOTSUPP
	}
	return Identity{Device: uint64(st.Dev), Inode: st.Ino, MountID: sx.Mnt_id}, nil
}

func matchesFD(fd int, expected Identity) bool {
	actual, err := identity(fd)
	return err == nil && actual == expected
}

func pathsMatch(req Request, rootFD, parentFD int, ids IdentitySet) bool {
	if !matchesFD(rootFD, ids.Root) || !matchesFD(parentFD, ids.Parent) {
		return false
	}
	root, err := openRoot(req.Root)
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(root) }()
	if !matchesFD(root, ids.Root) {
		return false
	}
	parent, err := openDir(root, relativeOrDot(req.Parent))
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(parent) }()
	return matchesFD(parent, ids.Parent)
}

func entryPresent(parent int, name string) (bool, error) {
	var st unix.Stat_t
	err := unix.Fstatat(parent, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func availableBytes(fd int) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Fstatfs(fd, &stat); err != nil {
		return 0, err
	}
	if stat.Bsize <= 0 {
		return 0, unix.EIO
	}
	size := uint64(stat.Bsize)
	if stat.Bavail > math.MaxUint64/size {
		return math.MaxUint64, nil
	}
	return stat.Bavail * size, nil
}

func privateDirectory(fd int) bool {
	var st unix.Stat_t
	return unix.Fstat(fd, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Uid == uint32(os.Geteuid()) && st.Mode&0o7777 == 0o700
}

func ownedDirectory(fd int) bool {
	var st unix.Stat_t
	return unix.Fstat(fd, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Uid == uint32(os.Geteuid())
}

func publish(req Request, op operations, rootFD, parentFD int, ids IdentitySet) Response {
	w, outcome := openWorkspace(rootFD, req, ids.Root)
	if w == nil {
		return response(outcome)
	}
	defer w.close()
	payloadFD, err := openDir(w.jobFD, "payload")
	if err != nil {
		return response(SourceDrift)
	}
	defer func() { _ = unix.Close(payloadFD) }()
	if !ownedDirectory(payloadFD) {
		return response(Unavailable)
	}
	payloadID, err := identity(payloadFD)
	if err != nil || payloadID.MountID != ids.Root.MountID || payloadID.Device != ids.Root.Device {
		return response(Unavailable)
	}
	if payloadID != *req.ExpectedPayloadIdentity {
		return response(SourceDrift)
	}

	if !createWholeTreeDirectories(payloadFD, req.Items, op) {
		return response(SourceDrift)
	}
	inventory := make(map[string]Item, len(req.Items))
	for _, item := range req.Items {
		inventory[item.Path] = item
	}
	collector := treeCollector{items: inventory, observed: make(map[string]unix.Stat_t, len(req.Items)), sync: op.sync, buffer: make([]byte, 64<<10), dirBuffer: make([]byte, 8192), failure: SourceDrift}
	if !collector.walk(payloadFD, "") || len(collector.observed) != len(inventory) {
		return response(collector.failure)
	}
	// Reopen every observed name after the complete walk and fsync, not merely
	// the top-level payload; directory metadata detects added/removed entries.
	if !collector.revalidate(payloadFD) {
		return response(SourceDrift)
	}
	// The publication receipt is compared with the frozen transfer manifest.
	// Only launch evidence uses the size and digest of unsealed contents.
	verifiedBytes := collector.logicalBytes
	if outcome := collector.applyConfigs(payloadFD, req); outcome != "" {
		return response(outcome)
	}
	if outcome := collector.applyFidelity(payloadFD); outcome != "" {
		return response(outcome)
	}
	if !w.stable(req, rootFD, parentFD, ids) || !ownedDirectory(payloadFD) || !childMatches(w.jobFD, "payload", payloadID) {
		return response(Unavailable)
	}
	// The kernel's atomic no-replace is essential; there is no check/rename fallback.
	if err := op.rename(w.jobFD, "payload", parentFD, req.Name, unix.RENAME_NOREPLACE); err != nil {
		switch {
		case errors.Is(err, unix.EEXIST), errors.Is(err, unix.ENOTEMPTY):
			return response(Conflict)
		case errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, unix.EXDEV), errors.Is(err, unix.EINVAL):
			return response(Unavailable)
		default:
			return response(Unknown)
		}
	}
	sourceSyncErr := op.sync(w.jobFD)
	targetSyncErr := op.sync(parentFD)
	if sourceSyncErr != nil || targetSyncErr != nil || !w.stable(req, rootFD, parentFD, ids) || !childMatches(parentFD, req.Name, payloadID) {
		return response(Unknown)
	}
	result := response(Published)
	result.PublishedIdentity = &payloadID
	result.ItemCount = uint64(len(collector.observed))
	result.LogicalBytes = verifiedBytes
	result.FidelityLimited = collector.fidelityLimited
	return result
}

func childMatches(parent int, name string, expected Identity) bool {
	fd, err := openDir(parent, name)
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(fd) }()
	return matchesFD(fd, expected)
}

type treeCollector struct {
	items           map[string]Item
	observed        map[string]unix.Stat_t
	logicalBytes    uint64
	fidelityLimited bool
	sync            func(int) error
	buffer          []byte
	dirBuffer       []byte
	failure         Outcome
}

func sameStat(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Uid == b.Uid && a.Gid == b.Gid && a.Nlink == b.Nlink && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

func (c *treeCollector) walk(root int, prefix string) bool {
	item, ok := c.items[prefix]
	if !ok || item.Type != "directory" {
		return false
	}
	var rootStat unix.Stat_t
	if unix.Fstat(root, &rootStat) != nil || rootStat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return false
	}
	c.observed[prefix] = rootStat
	pending := []string{prefix}
	for len(pending) > 0 {
		p := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if !c.scanDirectory(root, p, &pending) {
			return false
		}
	}
	return true
}

// Scan one directory at a time so a deep tree does not consume one open
// descriptor per level. Each name is revalidated against its observed inode.
func (c *treeCollector) scanDirectory(root int, prefix string, pending *[]string) bool {
	fd, err := openDir(root, relativeOrDot(prefix))
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(fd) }()
	var before unix.Stat_t
	if unix.Fstat(fd, &before) != nil || !sameStat(before, c.observed[prefix]) {
		return false
	}
	buf := c.dirBuffer
	for {
		n, err := unix.ReadDirent(fd, buf)
		if err != nil {
			return false
		}
		if n == 0 {
			break
		}
		_, _, names := unix.ParseDirent(buf[:n], -1, nil)
		for _, name := range names {
			if !validLeaf(name) {
				return false
			}
			p := name
			if prefix != "" {
				p = prefix + "/" + name
			}
			if !validRelative(p, false) || !c.entry(fd, name, p, pending) {
				return false
			}
		}
	}
	var after unix.Stat_t
	if unix.Fstat(fd, &after) != nil || !sameStat(before, after) {
		return false
	}
	if c.sync(fd) != nil {
		c.failure = Unavailable
		return false
	}
	return true
}

func (c *treeCollector) entry(parent int, name, p string, pending *[]string) bool {
	item, ok := c.items[p]
	if !ok {
		return false
	}
	flags := uint64(unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW)
	fd, err := unix.Openat2(parent, name, &unix.OpenHow{Flags: flags, Resolve: beneath})
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(fd) }()
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil {
		return false
	}
	switch item.Type {
	case "directory":
		if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
			return false
		}
		c.observed[p] = stat
		*pending = append(*pending, p)
		return true
	case "regular":
		if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Size < 0 || uint64(stat.Size) != item.Size || stat.Nlink != 1 {
			return false
		}
		readFD, err := unix.Openat2(parent, name, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK, Resolve: beneath})
		if err != nil {
			return false
		}
		file := os.NewFile(uintptr(readFD), "")
		defer func() { _ = file.Close() }()
		var opened, after unix.Stat_t
		if unix.Fstat(readFD, &opened) != nil || !sameStat(stat, opened) {
			return false
		}
		hash := sha256.New()
		// Hide File.WriteTo so CopyBuffer reuses the single buffer for every file.
		count, err := io.CopyBuffer(hash, struct{ io.Reader }{file}, c.buffer)
		if err != nil {
			c.failure = Unavailable
			return false
		}
		if count < 0 || uint64(count) != item.Size || hex.EncodeToString(hash.Sum(nil)) != item.SHA256 || unix.Fstat(readFD, &after) != nil || !sameStat(stat, after) {
			return false
		}
		if c.sync(readFD) != nil {
			c.failure = Unavailable
			return false
		}
		if math.MaxUint64-c.logicalBytes < item.Size {
			return false
		}
		c.logicalBytes += item.Size
		c.observed[p] = stat
		return true
	case "symlink":
		if stat.Mode&unix.S_IFMT != unix.S_IFLNK {
			return false
		}
		buf := make([]byte, 4097)
		n, err := unix.Readlinkat(fd, "", buf)
		if err != nil || n >= len(buf) || string(buf[:n]) != item.LinkTarget {
			return false
		}
		var after unix.Stat_t
		if unix.Fstat(fd, &after) != nil || !sameStat(stat, after) {
			return false
		}
		c.observed[p] = stat
		return true
	default:
		return false
	}
}

func (c *treeCollector) revalidate(root int) bool {
	for p, expected := range c.observed {
		if p == "" {
			var stat unix.Stat_t
			if unix.Fstat(root, &stat) != nil || !sameStat(expected, stat) {
				return false
			}
			continue
		}
		fd, err := unix.Openat2(root, p, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: beneath})
		if err != nil {
			return false
		}
		var stat unix.Stat_t
		err = unix.Fstat(fd, &stat)
		_ = unix.Close(fd)
		if err != nil || !sameStat(expected, stat) {
			return false
		}
	}
	return true
}
