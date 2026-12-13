// Package recoveryhelpertransport stages the packaged Linux helper over an
// already authenticated, dedicated SSH connection. It does not authorize a
// recovery operation or establish an SSH connection.
package recoveryhelpertransport

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"xirang/backend/internal/backupasset/recoveryhelperartifact"
)

var (
	// ErrNotStarted means this invocation did not attempt to start the helper.
	ErrNotStarted = errors.New("recovery helper not started")
	// ErrUnknown means a helper exec request may have reached the target but a
	// successful, complete response and exit were not both observed.
	ErrUnknown     = errors.New("recovery helper outcome unknown")
	ErrUnsupported = errors.New("recovery helper target unsupported")
	ErrUnavailable = errors.New("recovery helper transport unavailable")
)

const maxProbeStderr = 4096

type artifact struct {
	io.ReadCloser
	size   int64
	digest [sha256.Size]byte
}

type artifactOpener func(recoveryhelperartifact.Architecture) (*artifact, error)

func packagedArtifact(arch recoveryhelperartifact.Architecture) (*artifact, error) {
	file, err := recoveryhelperartifact.Open(arch)
	if err != nil {
		return nil, err
	}
	return &artifact{ReadCloser: file, size: file.Size, digest: file.SHA256}, nil
}

// Staged owns one verified helper for one authorized Recovery claim. Runs are
// serialized. The caller must use a dedicated client and contexts with bounded
// deadlines: cancellation closes that SSH connection to join outstanding I/O.
// Close removes only the recorded objects after known-complete runs. An
// uncertain run invalidates the instance and deliberately leaves them in place.
// The authenticated target principal and administrators are trusted; this is
// not protection from malicious code running as that principal or as root.
type Staged struct {
	client    *ssh.Client
	sftp      *sftp.Client
	gate      chan struct{}
	jobID     string
	uid       uint32
	parents   []observedPath
	directory observedPath
	binary    observedPath
	size      int64
	digest    [sha256.Size]byte
	unsafe    bool
	closed    bool
}

type fileIdentity struct {
	device, inode uint64
	mode          uint32
	uid, gid      uint32
	links         uint64
	size          int64
	times         string
}

type observedPath struct {
	name string
	id   fileIdentity
}

func (id fileIdentity) sameObject(other fileIdentity) bool {
	return id.device == other.device && id.inode == other.inode && id.mode == other.mode && id.uid == other.uid && id.gid == other.gid
}
func (id fileIdentity) sameFile(other fileIdentity) bool {
	return id.sameObject(other) && id.links == other.links && id.size == other.size && id.times == other.times
}

// Stage accepts ownership of client, including closing it on failure or Close.
// The first frame must already have been prepared before staging. No helper
// process is started here; caller authorization and the job lease must already
// have been established before calling it.
func Stage(ctx context.Context, client *ssh.Client, first Frame) (*Staged, error) {
	return stage(ctx, client, first, packagedArtifact)
}

func boundedContext(ctx context.Context) bool {
	if ctx == nil || ctx.Err() != nil {
		return false
	}
	_, ok := ctx.Deadline()
	return ok
}

// watchTransport interrupts potentially blocked SFTP operations. Stopping the
// watcher joins it before the caller may reuse the connection.
func watchTransport(ctx context.Context, client *ssh.Client) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
			_ = client.Close()
		case <-stop:
		}
	}()
	return func() { close(stop); <-done }
}

func stage(ctx context.Context, client *ssh.Client, first Frame, open artifactOpener) (result *Staged, resultErr error) {
	if client == nil || open == nil || len(first.payload) == 0 || first.used == nil || first.used.Load() || !boundedContext(ctx) {
		if client != nil {
			_ = client.Close()
		}
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	stop := watchTransport(ctx, client)
	defer stop()
	st := &Staged{client: client, gate: make(chan struct{}, 1), jobID: first.jobID}
	st.gate <- struct{}{}
	defer func() {
		if resultErr != nil {
			// Only known identities in a still-verified private directory are
			// eligible; an observation failure or cancellation leaves them alone.
			if !st.unsafe && ctx.Err() == nil && st.sftp != nil && st.directory.name != "" {
				_ = st.removeKnown(ctx, st.binary.name != "")
			}
			if st.sftp != nil {
				_ = st.sftp.Close()
			}
			_ = client.Close()
		}
	}()

	probe := runFixed(ctx, client, systemProbeCommand, nil, 64+recoveryhelperartifact.MaxUnameBytes+11+4096, maxProbeStderr)
	if probe.err != nil || !probe.exited || probe.status != 0 {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	fields := strings.SplitN(string(probe.output), "\n", 4)
	if len(fields) != 4 || fields[0] == "" || fields[1] == "" || fields[2] == "" || len(fields[0]) > 64 || len(fields[1]) > recoveryhelperartifact.MaxUnameBytes || len(fields[2]) > 10 || len(fields[3]) > 4096 {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	if fields[0] != "Linux" {
		return nil, errors.Join(ErrNotStarted, ErrUnsupported)
	}
	arch, err := recoveryhelperartifact.DecodeUname(fields[1])
	if err != nil {
		return nil, errors.Join(ErrNotStarted, ErrUnsupported)
	}
	payload, err := open(arch)
	if err != nil || payload == nil {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	defer func() { _ = payload.Close() }()
	if payload.size <= 0 || payload.size > recoveryhelperartifact.MaxSize {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	st.size, st.digest = payload.size, payload.digest

	uidText := fields[2]
	uid, err := strconv.ParseUint(uidText, 10, 32)
	if err != nil || strconv.FormatUint(uid, 10) != uidText {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	st.uid = uint32(uid)
	homePath := fields[3]
	if !path.IsAbs(homePath) || homePath == "/" || path.Clean(homePath) != homePath || strings.ContainsAny(homePath, "\x00\r\n") {
		return nil, errors.Join(ErrNotStarted, ErrUnsupported)
	}
	st.sftp, err = sftp.NewClient(client, sftp.UseConcurrentWrites(true))
	if err != nil {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}

	prefixes := []string{"/"}
	current := ""
	for _, component := range strings.Split(strings.TrimPrefix(homePath, "/"), "/") {
		current = path.Join(current, "/", component)
		prefixes = append(prefixes, current)
	}
	parentIDs, observeErr := st.observePaths(ctx, prefixes, len(prefixes))
	if observeErr != nil {
		return nil, errors.Join(ErrNotStarted, ErrUnsupported)
	}
	for i, prefix := range prefixes {
		id := parentIDs[i]
		if !isDirectory(id) || (id.uid != 0 && id.uid != st.uid) || id.mode&0022 != 0 {
			return nil, errors.Join(ErrNotStarted, ErrUnsupported)
		}
		st.parents = append(st.parents, observedPath{prefix, id})
	}
	if st.parents[len(st.parents)-1].id.uid != st.uid {
		return nil, errors.Join(ErrNotStarted, ErrUnsupported)
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	dir := path.Join(homePath, ".xirang-recovery-"+hex.EncodeToString(random[:]))
	mkdir := runFixed(ctx, client, "mkdir -m 700 -- "+shellQuote(dir), nil, 0, maxProbeStderr)
	if mkdir.err != nil || !mkdir.exited || mkdir.status != 0 {
		// An unacknowledged mkdir is not proof that this directory is ours.
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	dirID, err := st.observe(ctx, dir)
	if err != nil || !isDirectory(dirID) || dirID.uid != st.uid || dirID.mode&07777 != 0700 {
		st.unsafe = true
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	st.directory = observedPath{dir, dirID}
	if err := st.checkDirectories(ctx); err != nil {
		st.unsafe = true
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	binary := path.Join(dir, "recovery-target")
	file, err := st.sftp.OpenFile(binary, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		// A lost open reply may still have created a file; its identity is not known.
		st.unsafe = true
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	if err = file.Chmod(0700); err != nil {
		_ = file.Close()
		st.unsafe = true
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	fileID, err := st.observe(ctx, binary)
	if err != nil || !st.acceptFile(fileID) {
		_ = file.Close()
		st.unsafe = true
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	st.binary = observedPath{binary, fileID}
	// Only the exclusively created private file receives pipelined writes: a
	// failed acknowledgement can leave later packets written past a hole.
	hash := sha256.New()
	written, writeErr := copyStagedExact(io.MultiWriter(file, hash), payload, st.size)
	var extraCount int
	var extraErr error
	if writeErr == nil {
		var extra [1]byte
		extraCount, extraErr = payload.Read(extra[:])
	}
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil || written != st.size ||
		extraCount != 0 || extraErr != io.EOF || !equalDigest(hash.Sum(nil), st.digest) {
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	finalID, err := st.observe(ctx, binary)
	if err != nil || !fileID.sameObject(finalID) || !st.acceptFile(finalID) || finalID.size != st.size {
		st.unsafe = true
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	st.binary.id = finalID
	if err := st.verifyContents(ctx); err != nil {
		// A mismatched digest is not an ownership failure: cleanup still
		// requires and checks the original directory and file identity.
		return nil, errors.Join(ErrNotStarted, ErrUnavailable)
	}
	return st, nil
}

const systemProbeCommand = `set -e; uname -s; uname -m; id -u; printf '%s' "$HOME"`

func shellQuote(value string) string   { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
func isDirectory(id fileIdentity) bool { return id.mode&0170000 == 0040000 }
func (st *Staged) acceptFile(id fileIdentity) bool {
	return id.mode&0170000 == 0100000 && id.mode&07777 == 0700 && id.uid == st.uid && id.links == 1
}

// stat is deliberately fixed and bounded; paths are internally generated or the
// verified HOME and are shell-quoted, never included in returned errors.
func (st *Staged) observe(ctx context.Context, name string) (fileIdentity, error) {
	return st.observePath(ctx, name, false)
}

func (st *Staged) observePath(ctx context.Context, name string, sharedParent bool) (fileIdentity, error) {
	parents := 0
	if sharedParent {
		parents = 1
	}
	ids, err := st.observePaths(ctx, []string{name}, parents)
	if err != nil {
		return fileIdentity{}, err
	}
	return ids[0], nil
}

// Observe independent SFTP metadata requests concurrently, then cross-check
// every result with one bounded stat invocation at this observation boundary.
func (st *Staged) observePaths(ctx context.Context, names []string, sharedParents int) ([]fileIdentity, error) {
	type snapshot struct {
		info             os.FileInfo
		canonical        string
		statErr, pathErr error
	}
	snapshots := make([]snapshot, len(names))
	tasks := make(chan int)
	var workers sync.WaitGroup
	for range min(8, len(names)*2) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for task := range tasks {
				index := task / 2
				if task%2 == 0 {
					snapshots[index].info, snapshots[index].statErr = st.sftp.Lstat(names[index])
				} else {
					snapshots[index].canonical, snapshots[index].pathErr = st.sftp.RealPath(names[index])
				}
			}
		}()
	}
	for i := range len(names) * 2 {
		tasks <- i
	}
	close(tasks)
	workers.Wait()
	for i, name := range names {
		snapshot := snapshots[i]
		if snapshot.statErr != nil || snapshot.pathErr != nil || snapshot.info == nil || snapshot.info.Mode()&os.ModeSymlink != 0 || snapshot.canonical != name {
			return nil, ErrUnavailable
		}
	}
	ids := make([]fileIdentity, len(names))
	for start := 0; start < len(names); {
		cmd := "stat -c '%d:%i:%f:%u:%g:%h:%s:%y:%z' --"
		end := start
		for end < len(names) {
			quoted := shellQuote(names[end])
			if end > start && len(cmd)+1+len(quoted) > 65536 {
				break
			}
			cmd += " " + quoted
			end++
		}
		result := runFixed(ctx, st.client, cmd, nil, 512*(end-start), maxProbeStderr)
		if result.err != nil || !result.exited || result.status != 0 || len(result.output) == 0 || result.output[len(result.output)-1] != '\n' {
			return nil, ErrUnavailable
		}
		lines := strings.Split(string(result.output[:len(result.output)-1]), "\n")
		if len(lines) != end-start {
			return nil, ErrUnavailable
		}
		for offset, line := range lines {
			i := start + offset
			id, err := parseObservedIdentity(line, snapshots[i].info, i < sharedParents)
			if err != nil {
				return nil, err
			}
			ids[i] = id
		}
		start = end
	}
	return ids, nil
}

func parseObservedIdentity(line string, info os.FileInfo, sharedParent bool) (fileIdentity, error) {
	parts := strings.SplitN(line, ":", 8)
	if len(parts) != 8 {
		return fileIdentity{}, ErrUnavailable
	}
	parse := func(s string, base int, bits int) (uint64, error) { return strconv.ParseUint(s, base, bits) }
	dev, e1 := parse(parts[0], 10, 64)
	ino, e2 := parse(parts[1], 10, 64)
	mode, e3 := parse(parts[2], 16, 32)
	uid, e4 := parse(parts[3], 10, 32)
	gid, e5 := parse(parts[4], 10, 32)
	links, e6 := parse(parts[5], 10, 64)
	size, e7 := strconv.ParseInt(parts[6], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || e6 != nil || e7 != nil || ino == 0 || size < 0 || parts[7] == "" {
		return fileIdentity{}, ErrUnavailable
	}
	id := fileIdentity{dev, ino, uint32(mode), uint32(uid), uint32(gid), links, size, parts[7]}
	// Cross-check the SFTP observation against the fixed remote stat; neither a
	// symlink nor a mode/ownership change is accepted between the observations.
	attrs, ok := info.Sys().(*sftp.FileStat)
	// Entries in shared parent directories can change their size between observations.
	if !ok || attrs.UID != id.uid || attrs.GID != id.gid || uint32(attrs.Mode) != id.mode ||
		(info.Size() != id.size && (!sharedParent || !isDirectory(id))) {
		return fileIdentity{}, ErrUnavailable
	}
	return id, nil
}

func (st *Staged) checkDirectories(ctx context.Context) error {
	return st.checkObjects(ctx, false, false)
}

func (st *Staged) checkObjects(ctx context.Context, withFile, exactFile bool) error {
	if st.directory.name == "" {
		return ErrUnavailable
	}
	names := make([]string, 0, len(st.parents)+2)
	for _, parent := range st.parents {
		names = append(names, parent.name)
	}
	names = append(names, st.directory.name)
	if withFile {
		names = append(names, st.binary.name)
	}
	ids, err := st.observePaths(ctx, names, len(st.parents))
	if err != nil {
		return ErrUnavailable
	}
	for i, parent := range st.parents {
		if !parent.id.sameObject(ids[i]) {
			return ErrUnavailable
		}
	}
	if !st.directory.id.sameObject(ids[len(st.parents)]) {
		return ErrUnavailable
	}
	if withFile {
		id := ids[len(ids)-1]
		if !st.binary.id.sameObject(id) || (exactFile && (!st.binary.id.sameFile(id) || !st.acceptFile(id))) {
			return ErrUnavailable
		}
	}
	return nil
}

// The held descriptor and pathname must both remain the recorded SFTP/stat
// object throughout the local read. Status 77 alone permits SFTP fallback.
const localHashScript = `set -eu
export LC_ALL=C
command -v sha256sum >/dev/null 2>&1 || exit 77
command -v stat >/dev/null 2>&1 || exit 77
[ -d /proc/self/fd ] || exit 77
file=$1
expected=$2
[ ! -L "$file" ] && [ -f "$file" ] || exit 42
before=$(stat -c '%d:%i:%f:%u:%g:%h:%s:%y:%z' -- "$file") || exit 42
[ "$before" = "$expected" ] || exit 42
exec 3< "$file"
held=$(stat -Lc '%d:%i:%f:%u:%g:%h:%s:%y:%z' /proc/self/fd/3) || exit 42
[ "$held" = "$before" ] || exit 42
sum=$(sha256sum <&3) || exit 1
[ "$(stat -Lc '%d:%i:%f:%u:%g:%h:%s:%y:%z' /proc/self/fd/3)" = "$held" ] || exit 42
[ ! -L "$file" ] && [ -f "$file" ] || exit 42
[ "$(stat -c '%d:%i:%f:%u:%g:%h:%s:%y:%z' -- "$file")" = "$held" ] || exit 42
printf '%s\n' "$sum"`

func (st *Staged) verifyContents(ctx context.Context) error {
	before := st.binary.id
	expected := fmt.Sprintf("%d:%d:%x:%d:%d:%d:%d:%s", before.device, before.inode, before.mode, before.uid, before.gid, before.links, before.size, before.times)
	command := "sh -c " + shellQuote(localHashScript) + " sh " + shellQuote(st.binary.name) + " " + shellQuote(expected)
	result := runFixed(ctx, st.client, command, nil, 68, maxProbeStderr)
	if !result.exited || result.streamErr || ctx.Err() != nil {
		st.unsafe = true
		return ErrUnavailable
	}
	if result.status == 77 && len(result.output) != 0 {
		st.unsafe = true
		return ErrUnavailable
	}
	if result.status != 77 {
		if err := st.checkObjects(ctx, true, true); err != nil {
			st.unsafe = true
			return ErrUnavailable
		}
		if result.status != 0 {
			st.unsafe = true
			return ErrUnavailable
		}
		if string(result.output) != hex.EncodeToString(st.digest[:])+"  -\n" {
			return ErrUnavailable
		}
		return nil
	}
	file, err := st.sftp.Open(st.binary.name)
	if err != nil {
		st.unsafe = true
		return ErrUnavailable
	}
	hash := sha256.New()
	size, readErr := copyStagedExact(hash, file, st.size)
	var extraCount int
	var extraErr error
	if readErr == nil {
		var extra [1]byte
		extraCount, extraErr = file.Read(extra[:])
	}
	closeErr := file.Close()
	if err := st.checkObjects(ctx, true, true); err != nil {
		st.unsafe = true
		return ErrUnavailable
	}
	if readErr != nil || closeErr != nil || size != st.size || extraCount != 0 ||
		extraErr != io.EOF || !equalDigest(hash.Sum(nil), st.digest) {
		return ErrUnavailable
	}
	return nil
}

// copyStagedExact fills a bounded SFTP window and preserves read and write
// errors, including errors returned with the final bytes. Some SFTP servers
// return short data packets before EOF; pkg/sftp reports those as positive EOF,
// so continue at the returned offset until the requested size is accounted for.
func copyStagedExact(dst io.Writer, src io.Reader, size int64) (int64, error) {
	if size == 0 {
		return 0, nil
	}
	const window = 2 * 1024 * 1024
	bufferSize := int64(window)
	if size < bufferSize {
		bufferSize = size
	}
	buffer := make([]byte, int(bufferSize))
	var copied int64
	for copied < size {
		want := len(buffer)
		if remaining := size - copied; remaining < int64(want) {
			want = int(remaining)
		}
		filled, emptyReads := 0, 0
		for filled < want {
			n, err := src.Read(buffer[filled:want])
			filled += n
			if err != nil && err != io.EOF {
				return copied, err
			}
			if n == 0 {
				if err != nil {
					return copied, err
				}
				emptyReads++
				if emptyReads >= 100 {
					return copied, io.ErrNoProgress
				}
			} else {
				emptyReads = 0
			}
		}
		written, err := dst.Write(buffer[:filled])
		copied += int64(written)
		if err != nil {
			return copied, err
		}
		if written != filled {
			return copied, io.ErrShortWrite
		}
	}
	return copied, nil
}

func equalDigest(value []byte, expected [sha256.Size]byte) bool {
	return bytes.Equal(value, expected[:])
}

func (st *Staged) removeKnown(ctx context.Context, withFile bool) error {
	if err := st.checkObjects(ctx, withFile, false); err != nil {
		st.unsafe = true
		return ErrUnavailable
	}
	if withFile {
		if err := st.sftp.Remove(st.binary.name); err != nil {
			return ErrUnavailable
		}
	}
	if err := st.checkDirectories(ctx); err != nil {
		st.unsafe = true
		return ErrUnavailable
	}
	if err := st.sftp.RemoveDirectory(st.directory.name); err != nil {
		return ErrUnavailable
	}
	return nil
}

// guard serializes operations without making a canceled waiter block on a run.
func (st *Staged) guard(ctx context.Context) (func(), bool) {
	if st == nil || !boundedContext(ctx) {
		return nil, false
	}
	select {
	case <-ctx.Done():
		return nil, false
	case <-st.gate:
		return func() { st.gate <- struct{}{} }, true
	}
}
