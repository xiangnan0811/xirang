//go:build linux

package rsyncconfinement

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
	"xirang/backend/internal/backupsource"
)

type confinedNamespaceObservation struct {
	dev     uint64
	ino     uint64
	encoded []byte
}

// Proof mode has exactly one sender operand, already covered by the read mount.
func validProofReader(request helperRequest) bool {
	if request.MountReadPath == "" || !validProofNonce(request.ProofNonce) {
		return false
	}
	args := request.Args
	if len(args) > 0 && args[0] == "--server" {
		return len(args) == 5 && args[1] == "--sender" && filepath.Clean(args[4]) == filepath.Clean(request.MountReadPath)
	}
	start := helperOperandStart(args)
	return start >= 0 && len(args)-start == 2 && filepath.Clean(args[start]) == filepath.Clean(request.MountReadPath)
}

func observeConfinedNamespace(path string, pinnedFD int) confinedNamespaceObservation {
	var result confinedNamespaceObservation
	if !filepath.IsAbs(path) || len(path) > 4096 || strings.ContainsAny(path, "\x00\r\n") {
		return result
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || (!info.Mode().IsRegular() && !info.IsDir()) {
		return result
	}
	var st unix.Stat_t
	if err = unix.Lstat(path, &st); err != nil {
		return result
	}
	var pinned unix.Stat_t
	if pinnedFD < 0 || unix.Fstat(pinnedFD, &pinned) != nil || pinned.Dev != st.Dev || pinned.Ino != st.Ino {
		return result
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(canonical) {
		return result
	}
	var canonicalStat unix.Stat_t
	if unix.Lstat(canonical, &canonicalStat) != nil || canonicalStat.Dev != pinned.Dev || canonicalStat.Ino != pinned.Ino || canonicalStat.Mode&unix.S_IFMT == unix.S_IFLNK {
		return result
	}
	ids, ok := confinedFilesystemIDs(pinnedFD)
	if !ok {
		return result
	}
	var visibleAgain unix.Stat_t
	if unix.Lstat(path, &visibleAgain) != nil || visibleAgain.Dev != pinned.Dev || visibleAgain.Ino != pinned.Ino || visibleAgain.Mode&unix.S_IFMT == unix.S_IFLNK ||
		unix.Lstat(canonical, &canonicalStat) != nil || canonicalStat.Dev != pinned.Dev || canonicalStat.Ino != pinned.Ino || canonicalStat.Mode&unix.S_IFMT == unix.S_IFLNK {
		return result
	}
	ordered := make([]uint64, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	operands := []backupsource.NamespaceOperand{{Kind: backupsource.KindFiles, Path: canonical, FilesystemIDs: ordered}}
	if !(backupsource.NamespaceEvidence{Operands: operands}).Valid() {
		return result
	}
	encoded, err := json.Marshal(operands)
	if err != nil || len(encoded) > 1<<20 {
		return result
	}
	return confinedNamespaceObservation{dev: uint64(st.Dev), ino: st.Ino, encoded: encoded}
}

// Every entry is opened relative to a pinned directory without following links.
// This keeps concurrent replacements from redirecting traversal outside source.
func confinedFilesystemIDs(rootFD int) (map[uint64]struct{}, bool) {
	ids := make(map[uint64]struct{})
	count := 0
	var visit func(int, int) bool
	visit = func(fd, depth int) bool {
		count++
		if count > 100000 || depth > 256 {
			return false
		}
		var st unix.Stat_t
		if unix.Fstat(fd, &st) != nil {
			return false
		}
		if st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return true
		}
		var fsstat unix.Statfs_t
		if unix.Fstatfs(fd, &fsstat) != nil {
			return false
		}
		id := uint64(uint32(fsstat.Fsid.Val[0])) | uint64(uint32(fsstat.Fsid.Val[1]))<<32
		if id == 0 {
			return false
		}
		ids[id] = struct{}{}
		if len(ids) > 4096 {
			return false
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return true
		}
		dirFD, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if err != nil {
			return false
		}
		dir := os.NewFile(uintptr(dirFD), "source")
		if dir == nil {
			_ = unix.Close(dirFD)
			return false
		}
		defer func() { _ = dir.Close() }()
		for {
			entries, readErr := dir.ReadDir(128)
			for _, entry := range entries {
				child, openErr := unix.Openat(dirFD, entry.Name(), unix.O_PATH|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
				if openErr != nil {
					return false
				}
				ok := visit(child, depth+1)
				_ = unix.Close(child)
				if !ok {
					return false
				}
			}
			if readErr == io.EOF {
				return true
			}
			if readErr != nil {
				return false
			}
		}
	}
	return ids, visit(rootFD, 0)
}

func emitConfinedNamespaceProof(nonce, path string, pinnedFD int, before confinedNamespaceObservation) {
	if len(before.encoded) == 0 {
		return
	}
	after := observeConfinedNamespace(path, pinnedFD)
	if before.dev != after.dev || before.ino != after.ino || !bytes.Equal(before.encoded, after.encoded) {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "\nXIRANG-NAMESPACE-1 %s %s\n", nonce, base64.StdEncoding.EncodeToString(before.encoded))
}
