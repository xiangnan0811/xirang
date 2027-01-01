//go:build linux

package executor

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
)

const composedNamespaceMaxEntries = 100000

type composedNamespaceCapture struct {
	local     bool
	available bool
	evidence  backupsource.NamespaceEvidence
}

type composedNamespaceProbe struct {
	remote   bool
	source   backupsource.Source
	observed []backupsource.NamespaceOperand
	identity composedNamespaceIdentity
	valid    bool
}

func newComposedNamespaceCapture(task model.Task) *composedNamespaceCapture {
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	return &composedNamespaceCapture{
		local:     strings.TrimSpace(task.Node.Host) == "" && err == nil && !policy.Configured(),
		available: true, evidence: backupsource.NamespaceEvidence{Operands: make([]backupsource.NamespaceOperand, 0)},
	}
}

func (capture *composedNamespaceCapture) before(ctx context.Context, source backupsource.Source) composedNamespaceProbe {
	probe := composedNamespaceProbe{source: source}
	if source.Kind == backupsource.KindPostgres {
		probe.valid = true
		return probe
	}
	if capture == nil || !capture.available || !capture.local {
		return probe
	}
	probe.observed, probe.identity, probe.valid = observeComposedNamespace(ctx, source)
	return probe
}

func (capture *composedNamespaceCapture) after(ctx context.Context, probe composedNamespaceProbe) {
	if capture == nil {
		return
	}
	if !probe.valid {
		capture.available = false
		return
	}
	if probe.source.Kind == backupsource.KindPostgres {
		return
	}
	if probe.remote {
		capture.evidence.Operands = append(capture.evidence.Operands, probe.observed...)
		if !capture.evidence.Valid() {
			capture.available = false
		}
		return
	}
	current, identity, ok := observeComposedNamespace(ctx, probe.source)
	if !ok || !reflect.DeepEqual(probe.identity, identity) || !reflect.DeepEqual(probe.observed, current) {
		capture.available = false
		return
	}
	capture.evidence.Operands = append(capture.evidence.Operands, current...)
	if !capture.evidence.Valid() {
		capture.available = false
	}
}

// acceptRemote is called only for evidence returned by the authenticated
// reader itself, after its before/after observations and frame are verified.
func (capture *composedNamespaceCapture) acceptRemote(probe *composedNamespaceProbe, operands []backupsource.NamespaceOperand) {
	if capture == nil || probe == nil || capture.local || !capture.available {
		return
	}
	evidence := backupsource.NamespaceEvidence{Operands: operands}
	if !evidence.Valid() {
		return
	}
	switch probe.source.Kind {
	case backupsource.KindFiles:
		if len(operands) != 1 || operands[0].Kind != backupsource.KindFiles {
			return
		}
	case backupsource.KindSQLite:
		if len(operands) != 4 || len(operands[0].FilesystemIDs) != 1 {
			return
		}
		for i, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			if operands[i].Kind != backupsource.KindSQLite || operands[i].Path != operands[0].Path+suffix ||
				len(operands[i].FilesystemIDs) != 1 || operands[i].FilesystemIDs[0] != operands[0].FilesystemIDs[0] {
				return
			}
		}
	default:
		return
	}
	probe.observed, probe.valid, probe.remote = operands, true, true
}

// NamespaceEvidence returns no authority when any source could not be observed.
func (capture *ComposedBackupCapture) NamespaceEvidence() (backupsource.NamespaceEvidence, bool) {
	if capture == nil || capture.namespace == nil || !capture.namespace.available || !capture.namespace.evidence.Valid() {
		return backupsource.NamespaceEvidence{}, false
	}
	return capture.namespace.evidence, true
}

type composedNamespaceIdentity struct {
	device, inode uint64
	binds         map[string][2]uint64
}

func observeComposedNamespace(ctx context.Context, source backupsource.Source) ([]backupsource.NamespaceOperand, composedNamespaceIdentity, bool) {
	var identity composedNamespaceIdentity
	if ctx == nil || ctx.Err() != nil || (source.Kind != backupsource.KindFiles && source.Kind != backupsource.KindSQLite) {
		return nil, identity, false
	}
	info, err := os.Lstat(source.Path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || (!info.Mode().IsRegular() && !info.IsDir()) || (source.Kind == backupsource.KindSQLite && !info.Mode().IsRegular()) {
		return nil, identity, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, identity, false
	}
	identity.device, identity.inode = uint64(stat.Dev), stat.Ino
	canonical, err := filepath.EvalSymlinks(source.Path)
	if err != nil || !filepath.IsAbs(canonical) {
		return nil, identity, false
	}
	dirs := pgNamespaceDirs(ctx)
	remaining := len(dirs)
	if remaining > 0 {
		identity.binds = make(map[string][2]uint64, remaining)
		for _, rel := range dirs {
			identity.binds[filepath.Join(canonical, rel)] = [2]uint64{}
		}
	}
	ids := make(map[uint64]struct{})
	count := 0
	add := func(p string) bool {
		if ctx.Err() != nil {
			return false
		}
		var stat unix.Statfs_t
		if err := unix.Statfs(p, &stat); err != nil {
			return false
		}
		id := uint64(uint32(stat.Fsid.Val[0])) | uint64(uint32(stat.Fsid.Val[1]))<<32
		if id == 0 {
			return false
		}
		ids[id] = struct{}{}
		return len(ids) <= 4096
	}
	if err := filepath.WalkDir(canonical, func(p string, d fs.DirEntry, walkErr error) error {
		count++
		if walkErr != nil || count > composedNamespaceMaxEntries || ctx.Err() != nil {
			return fs.ErrInvalid
		}
		if _, bound := identity.binds[p]; bound {
			// Prove the directory itself, without entering a postgres-owned
			// 0700 tree that is captured via its bound logical export.
			entry, err := d.Info()
			if err != nil || !entry.IsDir() || !add(p) {
				return fs.ErrInvalid
			}
			s, ok := entry.Sys().(*syscall.Stat_t)
			if !ok {
				return fs.ErrInvalid
			}
			identity.binds[p] = [2]uint64{uint64(s.Dev), s.Ino}
			remaining--
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !add(p) {
			return fs.ErrInvalid
		}
		return nil
	}); err != nil {
		return nil, identity, false
	}
	if remaining != 0 {
		return nil, identity, false
	}
	ordered := make([]uint64, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	operands := []backupsource.NamespaceOperand{{Kind: source.Kind, Path: canonical, FilesystemIDs: ordered}}
	if source.Kind == backupsource.KindSQLite {
		if len(ordered) != 1 {
			return nil, identity, false
		}
		if !add(filepath.Dir(canonical)) || len(ids) != 1 {
			return nil, identity, false
		}
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			name := canonical + suffix
			sidecar, err := os.Lstat(name)
			if err != nil && !os.IsNotExist(err) {
				return nil, identity, false
			}
			if err == nil && (sidecar.Mode()&os.ModeSymlink != 0 || !sidecar.Mode().IsRegular() || !add(name)) {
				return nil, identity, false
			}
			if len(ids) != 1 {
				return nil, identity, false
			}
			operands = append(operands, backupsource.NamespaceOperand{Kind: source.Kind, Path: name, FilesystemIDs: ordered})
		}
	}
	return operands, identity, true
}
