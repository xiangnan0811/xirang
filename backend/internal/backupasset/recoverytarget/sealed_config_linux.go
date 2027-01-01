//go:build linux

package recoverytarget

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math"
	"os"

	"golang.org/x/sys/unix"
)

// applyConfigs is called only after the complete ciphertext inventory has
// been checked and revalidated, while the payload is still private.
func (c *treeCollector) applyConfigs(rootFD int, req Request) Outcome {
	if !validConfigs(req) {
		return InvalidRequest
	}
	for _, config := range req.Configs {
		item, ok := c.items[config.Path]
		before, observed := c.observed[config.Path]
		if !ok || !observed || item.Type != "regular" || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Nlink != 1 {
			return SourceDrift
		}
		fd, err := unix.Openat2(rootFD, config.Path, &unix.OpenHow{Flags: unix.O_RDWR | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK, Resolve: beneath})
		if err != nil {
			return SourceDrift
		}
		file := os.NewFile(uintptr(fd), "")
		outcome := c.replaceConfig(rootFD, file, config, item, before)
		_ = file.Close()
		if outcome != "" {
			return outcome
		}
	}
	if len(req.Configs) > 0 {
		if !c.revalidate(rootFD) {
			return SourceDrift
		}
		for _, config := range req.Configs {
			if config.HardlinkGroup != "" {
				items := make([]Item, 0, len(c.items))
				for _, entry := range c.items {
					items = append(items, entry)
				}
				if !ValidFidelity(items) {
					return SourceDrift
				}
				break
			}
		}
	}
	return ""
}

func (c *treeCollector) replaceConfig(rootFD int, file *os.File, config ConfigPublication, item Item, before unix.Stat_t) Outcome {
	fd := int(file.Fd())
	var opened unix.Stat_t
	if unix.Fstat(fd, &opened) != nil || !sameStat(before, opened) {
		return SourceDrift
	}
	if c.logicalBytes < item.Size || uint64(len(config.Content)) > math.MaxUint64-(c.logicalBytes-item.Size) {
		return SourceDrift
	}
	if unix.Ftruncate(fd, 0) != nil {
		return Unavailable
	}
	if _, err := file.Write(config.Content); err != nil {
		return Unavailable
	}
	if c.sync(fd) != nil {
		return Unavailable
	}
	var after unix.Stat_t
	if unix.Fstat(fd, &after) != nil || after.Dev != before.Dev || after.Ino != before.Ino || after.Mode != before.Mode || after.Uid != before.Uid || after.Gid != before.Gid || after.Nlink != 1 || after.Size < 0 || uint64(after.Size) != uint64(len(config.Content)) {
		return SourceDrift
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return Unavailable
	}
	hash := sha256.New()
	count, err := io.CopyBuffer(hash, struct{ io.Reader }{file}, c.buffer)
	if err != nil {
		return Unavailable
	}
	digest := sha256.Sum256(config.Content)
	var end unix.Stat_t
	if count != int64(len(config.Content)) || hex.EncodeToString(hash.Sum(nil)) != hex.EncodeToString(digest[:]) || unix.Fstat(fd, &end) != nil || !sameStat(after, end) {
		return SourceDrift
	}
	checkFD, err := unix.Openat2(rootFD, config.Path, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: beneath})
	if err != nil {
		return SourceDrift
	}
	var named unix.Stat_t
	err = unix.Fstat(checkFD, &named)
	_ = unix.Close(checkFD)
	if err != nil || !sameStat(end, named) {
		return SourceDrift
	}
	c.logicalBytes = c.logicalBytes - item.Size + uint64(len(config.Content))
	item.HardlinkGroup = config.HardlinkGroup
	item.Size = uint64(len(config.Content))
	item.SHA256 = hex.EncodeToString(digest[:])
	c.items[config.Path] = item
	c.observed[config.Path] = end
	return ""
}
