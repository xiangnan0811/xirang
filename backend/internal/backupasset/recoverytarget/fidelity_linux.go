//go:build linux

package recoverytarget

import (
	"crypto/rand"
	"os"
	"path"
	"sort"

	"golang.org/x/sys/unix"
)

// applyFidelity runs only after the complete private payload was authenticated.
// Never make the synthetic root public, follow a link, or mutate the source.
func (c *treeCollector) applyFidelity(root int) Outcome {
	var names []string
	var groups map[string][]string
	for name, item := range c.items {
		if name == "" {
			continue
		}
		if item.Generated {
			// Managed artifacts have no original owner or mode to reproduce.
			// They must still match the authenticated tree and stay private.
			st := c.observed[name]
			want := uint32(0o600)
			if item.Type == "directory" {
				want = 0o700
			}
			if st.Uid != uint32(os.Geteuid()) || st.Mode&0o7777 != want {
				return SourceDrift
			}
			continue
		}
		if item.Mode == nil {
			c.fidelityLimited = true
			continue
		}
		if item.HardlinkGroup != "" {
			if groups == nil {
				groups = make(map[string][]string)
			}
			groups[item.HardlinkGroup] = append(groups[item.HardlinkGroup], name)
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 && len(groups) == 0 {
		return ""
	}
	for _, members := range groups {
		first := members[0]
		for _, name := range members[1:] {
			// Config publication may have replaced authenticated ciphertext.
			// Never coalesce two different final files.
			if c.items[first].SHA256 != c.items[name].SHA256 || c.items[first].Size != c.items[name].Size {
				return SourceDrift
			}
			if outcome := c.joinFiles(root, first, name); outcome != "" {
				return outcome
			}
		}
		if outcome := c.restoreMetadata(root, first); outcome != "" {
			return outcome
		}
		for _, name := range members[1:] {
			c.observed[name] = c.observed[first]
		}
	}
	// Children precede their parents so directory permissions and mtimes are
	// applied only after the last change inside them.
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, name := range names {
		if outcome := c.restoreMetadata(root, name); outcome != "" {
			return outcome
		}
	}
	if !c.revalidate(root) {
		return SourceDrift
	}
	return ""
}

func (c *treeCollector) restoreMetadata(root int, name string) Outcome {
	item := c.items[name]
	flags := uint64(unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_CLOEXEC)
	if item.Type == "symlink" {
		flags = unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC
	}
	fd, err := unix.Openat2(root, name, &unix.OpenHow{Flags: flags, Resolve: beneath})
	if err != nil {
		return SourceDrift
	}
	defer func() { _ = unix.Close(fd) }()
	var before, after unix.Stat_t
	if unix.Fstat(fd, &before) != nil || !sameStat(before, c.observed[name]) || before.Uid != uint32(os.Geteuid()) {
		return SourceDrift
	}
	// Never request privilege escalation. A non-root login keeps ownership
	// when the captured numeric IDs cannot be applied on this machine.
	ownerMatches := before.Uid == *item.UID && before.Gid == *item.GID
	if !ownerMatches && os.Geteuid() == 0 {
		err = unix.Fchownat(fd, "", int(*item.UID), int(*item.GID), unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW)
		if err != nil && err != unix.EPERM && err != unix.EINVAL {
			return Unavailable
		}
		ownerMatches = err == nil
	}
	if item.Type != "symlink" {
		// Never install setuid/setgid or grant access to an unrelated group.
		mode := *item.Mode & 0o777
		if !ownerMatches {
			mode &= 0o700
		}
		if item.Type == "directory" {
			mode |= 0o500
		}
		if mode != before.Mode&0o7777 || !ownerMatches {
			if unix.Fchmod(fd, mode) != nil {
				return Unavailable
			}
		}
	}
	if item.MtimeNS != nil {
		times := []unix.Timespec{{Nsec: unix.UTIME_OMIT}, unix.NsecToTimespec(*item.MtimeNS)}
		err = unix.UtimesNanoAt(fd, "", times, unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW)
		if err != nil && err != unix.EOPNOTSUPP && err != unix.EINVAL && err != unix.EPERM {
			return Unavailable
		}
	}
	if unix.Fstat(fd, &after) != nil || after.Dev != before.Dev || after.Ino != before.Ino || after.Size != before.Size || after.Nlink != before.Nlink {
		return SourceDrift
	}
	// Snapshot before syncing so a concurrent change during sync is caught by
	// the final named-inode revalidation. O_PATH link FDs cannot be synced.
	if item.Type != "symlink" && c.sync(fd) != nil {
		return Unavailable
	}
	if after.Mode&0o7777 != *item.Mode || after.Uid != *item.UID || after.Gid != *item.GID ||
		item.MtimeNS == nil || after.Mtim != unix.NsecToTimespec(*item.MtimeNS) {
		c.fidelityLimited = true
	}
	c.observed[name] = after
	return ""
}

// joinFiles replaces a verified duplicate only inside the unpublished tree.
// Both parents are pinned. An interrupted exchange cannot publish a partial tree.
func (c *treeCollector) joinFiles(root int, first, duplicate string) Outcome {
	src, err := openDir(root, path.Dir(first))
	if err != nil {
		return SourceDrift
	}
	defer func() { _ = unix.Close(src) }()
	parent := path.Dir(duplicate)
	dst, err := openDir(root, parent)
	if err != nil {
		return SourceDrift
	}
	defer func() { _ = unix.Close(dst) }()
	if parent == "." {
		parent = ""
	}
	var dir, a, b unix.Stat_t
	if unix.Fstat(dst, &dir) != nil || !sameStat(dir, c.observed[parent]) ||
		unix.Fstatat(src, path.Base(first), &a, unix.AT_SYMLINK_NOFOLLOW) != nil || !sameStat(a, c.observed[first]) ||
		unix.Fstatat(dst, path.Base(duplicate), &b, unix.AT_SYMLINK_NOFOLLOW) != nil || !sameStat(b, c.observed[duplicate]) {
		return SourceDrift
	}
	tmp := ".xirang-link-" + rand.Text()
	if unix.Linkat(src, path.Base(first), dst, tmp, 0) != nil {
		return Unavailable
	}
	if unix.Renameat2(dst, tmp, dst, path.Base(duplicate), unix.RENAME_EXCHANGE) != nil {
		return Unavailable
	}
	var old, linked unix.Stat_t
	if unix.Fstatat(dst, tmp, &old, unix.AT_SYMLINK_NOFOLLOW) != nil || old.Dev != b.Dev || old.Ino != b.Ino ||
		unix.Fstatat(dst, path.Base(duplicate), &linked, unix.AT_SYMLINK_NOFOLLOW) != nil || linked.Dev != a.Dev || linked.Ino != a.Ino ||
		linked.Nlink != a.Nlink+1 || linked.Mtim != a.Mtim || linked.Size != a.Size || linked.Mode != a.Mode || linked.Uid != a.Uid || linked.Gid != a.Gid {
		return SourceDrift
	}
	if unix.Unlinkat(dst, tmp, 0) != nil || unix.Fstat(dst, &dir) != nil || c.sync(dst) != nil {
		return Unavailable
	}
	c.observed[parent], c.observed[first] = dir, linked
	return ""
}
