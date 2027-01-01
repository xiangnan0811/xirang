package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/sshutil"
)

// Use the backup transport and pinned host keys for the same reader as rsync.
// Inputs travel over stdin, never as shell arguments or command diagnostics.
func composedPython(ctx context.Context, node model.Node, script string) (*exec.Cmd, func(), error) {
	if strings.TrimSpace(node.Host) == "" {
		return exec.CommandContext(ctx, "python3", "-I", "-c", script), func() {}, nil
	}
	pinned := prepareComposedPinnedHosts()
	if pinned == nil {
		return nil, nil, errors.New("source host identity unavailable")
	}
	parts, cleanup, err := buildRsyncSSHArgs(ctx, node, sshutil.PurposeTaskBackup)
	if err != nil {
		pinned.cleanup()
		return nil, nil, err
	}
	closeAll := func() { cleanup(); pinned.cleanup() }
	if len(parts) == 0 || parts[0] != "ssh" {
		closeAll()
		return nil, nil, errors.New("invalid source transport")
	}
	command := "python3 -I -c " + ShellEscape(script)
	if NeedsSudo(node) {
		command = "sudo -n -- " + command
	}
	args := append(pinned.options(), parts[1:]...)
	args = append(args, "--", ResolveSSHUser(node)+"@"+node.Host, "exec "+command)
	return exec.CommandContext(ctx, "ssh", args...), closeAll, nil
}

// Only inspect entries actually selected by rsync. Do not follow a replacement
// symlink on the source, or derive ownership from the private staging tree.
const composedMetadataPython = `import json, os, stat, sys
root, paths = json.load(sys.stdin)
flags = os.O_DIRECTORY | os.O_NOFOLLOW | os.O_RDONLY
for p in paths:
    if p == '.':
        s = os.lstat(root)
    else:
        parts = p.split('/')
        if any(part in ('', '.', '..') for part in parts): raise ValueError()
        fd = os.open(root, flags)
        try:
            for part in parts[:-1]:
                child = os.open(part,flags,dir_fd=fd)
                os.close(fd)
                fd = child
            s = os.stat(parts[-1],dir_fd=fd,follow_symlinks=False)
        finally:
            os.close(fd)
    kind = 'd' if stat.S_ISDIR(s.st_mode) else 'f' if stat.S_ISREG(s.st_mode) else 'l' if stat.S_ISLNK(s.st_mode) else ''
    print(json.dumps(dict(k=kind,m=stat.S_IMODE(s.st_mode),u=s.st_uid,g=s.st_gid,t=s.st_mtime_ns,d=s.st_dev,i=s.st_ino,n=s.st_nlink)))
`

func sourceFileMetadata(ctx context.Context, node model.Node, src backupsource.Source, output string) ([]backupsource.FileMetadata, error) {
	var paths, kinds []string
	err := filepath.WalkDir(output, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(output, name)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(rel))
		kind := "f"
		if entry.IsDir() {
			kind = "d"
		} else if entry.Type()&os.ModeSymlink != 0 {
			kind = "l"
		}
		kinds = append(kinds, kind)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return readSourceMetadata(ctx, node, src, paths, kinds)
}

// Re-read the original selection, including config aliases. A second walk of
// the staging tree would also see generated files and overlaid SQLite snapshots.
func verifySourceMetadata(ctx context.Context, node model.Node, src backupsource.Source, output string, expected []backupsource.FileMetadata) error {
	if len(expected) == 0 {
		return errors.New("missing source metadata")
	}
	paths := make([]string, 0, len(expected))
	kinds := make([]string, 0, len(expected))
	for _, row := range expected {
		rel, err := filepath.Rel(src.Output, row.Path)
		if err != nil || !filepath.IsLocal(rel) {
			return errors.New("invalid metadata selection")
		}
		info, err := os.Lstat(filepath.Join(output, rel))
		if err != nil {
			return err
		}
		kind := "f"
		if info.IsDir() {
			kind = "d"
		} else if info.Mode()&os.ModeSymlink != 0 {
			kind = "l"
		}
		paths = append(paths, filepath.ToSlash(rel))
		kinds = append(kinds, kind)
	}
	current, err := readSourceMetadata(ctx, node, src, paths, kinds)
	if err != nil {
		return err
	}
	for i, entry := range current {
		// A live database can legitimately advance after its online snapshot.
		if src.Kind == backupsource.KindSQLite {
			entry.MtimeNS = expected[i].MtimeNS
		}
		if entry != expected[i] {
			return errors.New("source metadata changed during capture")
		}
	}
	return nil
}

func readSourceMetadata(ctx context.Context, node model.Node, src backupsource.Source, paths, kinds []string) ([]backupsource.FileMetadata, error) {
	var err error
	var decoder *json.Decoder
	var local *os.Root
	if strings.TrimSpace(node.Host) == "" {
		if kinds[0] == "d" {
			local, err = os.OpenRoot(src.Path)
			if err != nil {
				return nil, err
			}
			defer closeComposeInput(local)
		}
	} else {
		payload, err := json.Marshal([]any{src.Path, paths})
		if err != nil {
			return nil, err
		}
		cmd, cleanup, err := composedPython(ctx, node, composedMetadataPython)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		cmd.Stdin = bytes.NewReader(payload)
		var result bytes.Buffer
		cmd.Stdout = &boundedProofOutput{output: &result, remaining: backupsource.MaxInventoryBytes}
		if err = cmd.Run(); err != nil {
			return nil, err
		}
		decoder = json.NewDecoder(&result)
	}
	rows := make([]backupsource.FileMetadata, 0, len(paths))
	groups := map[string]int{}
	for index, rel := range paths {
		var stat struct {
			K       string
			M, U, G uint32
			T       int64
			D, I, N uint64
		}
		if decoder != nil {
			if err := decoder.Decode(&stat); err != nil {
				return nil, err
			}
		} else {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var info os.FileInfo
			if local != nil {
				info, err = local.Lstat(rel)
			} else {
				info, err = os.Lstat(src.Path)
			}
			if err != nil {
				return nil, err
			}
			s, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				return nil, errors.New("source metadata unavailable")
			}
			switch {
			case info.IsDir():
				stat.K = "d"
			case info.Mode().IsRegular():
				stat.K = "f"
			case info.Mode()&os.ModeSymlink != 0:
				stat.K = "l"
			}
			stat.M, stat.U, stat.G = uint32(s.Mode)&07777, s.Uid, s.Gid
			stat.T, stat.D, stat.I, stat.N = info.ModTime().UnixNano(), uint64(s.Dev), uint64(s.Ino), uint64(s.Nlink)
		}
		if stat.K != kinds[index] || stat.M > 07777 || stat.U == ^uint32(0) || stat.G == ^uint32(0) {
			return nil, errors.New("source type changed")
		}
		row := backupsource.FileMetadata{Path: path.Join(src.Output, rel), Mode: stat.M, UID: stat.U, GID: stat.G, MtimeNS: stat.T}
		if stat.K == "f" && stat.N > 1 {
			row.HardlinkGroup = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d", src.ID, stat.D, stat.I))))
			groups[row.HardlinkGroup]++
		}
		rows = append(rows, row)
	}
	if decoder != nil && decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("unexpected source metadata")
	}
	for i := range rows {
		if groups[rows[i].HardlinkGroup] < 2 {
			rows[i].HardlinkGroup = ""
		}
	}
	return rows, nil
}

// Compare content and topology after database capture. Permissions deliberately
// differ in staging; SQLite and its sidecars belong to the snapshot reader.
func verifyComposedFiles(ctx context.Context, task model.Task, policy rsyncconfinement.Policy, src backupsource.Source, output string) error {
	info, err := os.Lstat(output)
	if err != nil {
		return err
	}
	source := filepath.Clean(src.Path)
	args := []string{"--dry-run", "--recursive", "--links", "--checksum", "--itemize-changes"}
	if info.IsDir() {
		source += "/"
		args = append(args, "--delete")
	}
	for _, rule := range src.Excludes {
		// FileExcludes anchors on the basename when copying the directory itself.
		// Here we compare its contents against an output with a different basename.
		if info.IsDir() && src.Path != "/" && strings.HasPrefix(rule, "/") {
			if _, suffix, ok := strings.Cut(rule[1:], "/"); ok {
				rule = "/" + suffix
			}
		}
		args = append(args, "--exclude", rule)
	}
	operand, local, transport, runtime, cleanup, err := prepareRsyncCaptureSourceForPurpose(ctx, task, source, policy, RsyncCaptureSourceRole, sshutil.PurposeTaskBackup)
	if err != nil {
		return err
	}
	defer cleanup()
	args = append(args, transport...)
	args = append(args, "--", composedRsyncOperand(operand, source, strings.TrimSpace(task.Node.Host) != ""), output)
	var result bytes.Buffer
	if err = runComposedRsyncCommand(ctx, task, args, local, output, runtime, &boundedProofOutput{output: &result, remaining: 4096}, io.Discard); err != nil {
		return err
	}
	if result.Len() != 0 {
		return errors.New("source changed")
	}
	return nil
}

func observeComposedVolumes(ctx context.Context, task model.Task, app *ComposeDiscovery, src backupsource.Source) ([]*composedNamespaceCapture, error) {
	var paths []string
	for _, project := range app.projects {
		for _, volume := range project.Volumes {
			paths = append(paths, volume)
		}
	}
	sort.Strings(paths)
	var result []*composedNamespaceCapture
	for _, volume := range paths {
		part := newComposedNamespaceCapture(task)
		src.Path = volume
		probe := part.before(ctx, src)
		if strings.TrimSpace(task.Node.Host) != "" {
			cmd, cleanup, err := composedPython(ctx, task.Node, composedNamespacePython+"\nimport sys\nsys.stdout.buffer.write(namespace_observe('files',json.load(sys.stdin))[2])")
			if err != nil {
				return nil, err
			}
			data, _ := json.Marshal(volume)
			cmd.Stdin = bytes.NewReader(data)
			var buf bytes.Buffer
			cmd.Stdout = &boundedProofOutput{output: &buf, remaining: composedNamespaceProofLimit}
			err = cmd.Run()
			cleanup()
			proof := decodeComposedNamespaceProof(buf.Bytes())
			if err != nil || !proof.valid || len(proof.operands) != 1 || proof.operands[0].Path != volume {
				return nil, errors.New("volume namespace unavailable")
			}
			part.acceptRemote(&probe, proof.operands)
		}
		part.after(ctx, probe)
		result = append(result, part)
	}
	return result, nil
}

// Declared SQLite files have been excluded from rsync and are replaced only
// after all file sources. A raw database here has no online snapshot evidence.
func validateApplicationDatabases(ctx context.Context, output string) error {
	return filepath.WalkDir(output, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() && entry.Name() == ".xirang-images" && !strings.Contains(name[len(output):], "/.xirang-volumes/") {
			return filepath.SkipDir
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if entry.Name() == "PG_VERSION" {
			if info, err := os.Lstat(filepath.Join(filepath.Dir(name), "global", "pg_control")); err == nil && info.Mode().IsRegular() {
				return errors.New("application includes a live PostgreSQL directory; use a logical export")
			}
		}
		file, err := os.Open(name)
		if err != nil {
			return err
		}
		var header [16]byte
		_, err = io.ReadFull(file, header[:])
		closeErr := file.Close()
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		}
		if string(header[:]) == "SQLite format 3\x00" {
			return errors.New("application includes SQLite without an online snapshot")
		}
		return closeErr
	})
}

func rejectConfinedApplication(output string) error {
	return filepath.WalkDir(output, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if recoveryManagedName(entry.Name()) || !entry.IsDir() && (recoverylaunch.IsManifest(entry.Name()) || entry.Name() == ".env") {
			return errors.New("application protection unavailable under source confinement")
		}
		return nil
	})
}

func sealComposedConfigs(output string, item *backupsource.InventoryItem, paths []string) error {
	if len(paths) == 0 {
		return errors.New("missing application configuration")
	}
	root, err := os.OpenRoot(output)
	if err != nil {
		return err
	}
	defer closeComposeInput(root)
	paths = composeSealPaths(item, paths)
	for _, name := range paths {
		if !filepath.IsLocal(name) || filepath.Clean(name) != name || name == "." {
			return errors.New("invalid configuration path")
		}
		for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
			info, err := root.Lstat(parent)
			if err != nil || !info.IsDir() {
				return errors.New("invalid configuration parent")
			}
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() > backupsource.MaxSealedConfigBytes {
			return errors.New("invalid configuration file")
		}
		raw, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		key := path.Join(item.Output, name)
		sealed, err := backupsource.SealConfig(key, raw)
		clear(raw)
		if err != nil {
			return err
		}
		if err = root.WriteFile(name, sealed, 0600); err != nil {
			return err
		}
		item.SealedConfigs = append(item.SealedConfigs, key)
	}
	return nil
}
