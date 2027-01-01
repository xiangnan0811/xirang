package executor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/util"
)

const composedNamespaceProofLimit = 1 << 20

type pgNamespaceDirsKey struct{}

func pgNamespaceDirs(ctx context.Context) []string {
	dirs, _ := ctx.Value(pgNamespaceDirsKey{}).([]string)
	return dirs
}

// The collector runs in the reader's mount namespace. A failure means only that
// recovery proof is unavailable; it must not interrupt an otherwise valid backup.
const composedNamespacePython = `import json, os, stat

def namespace_observe(kind, source, pgdirs=()):
    if not os.path.isabs(source) or len(source.encode("utf-8")) > 4096 or any(c in source for c in "\x00\r\n"):
        raise ValueError("invalid source")
    root = os.path.realpath(source)
    st = os.lstat(source)
    if stat.S_ISLNK(st.st_mode) or not (stat.S_ISREG(st.st_mode) or (kind == "files" and stat.S_ISDIR(st.st_mode))):
        raise ValueError("invalid source type")
    if kind == "sqlite" and root != os.path.normpath(source):
        raise ValueError("invalid database path")
    ids = set()
    def add(path):
        fsid = os.statvfs(path).f_fsid
        if fsid <= 0 or fsid > 0xffffffffffffffff:
            raise ValueError("invalid filesystem id")
        ids.add(fsid)
        if len(ids) > 4096:
            raise ValueError("too many filesystems")
    add(root)
    remaining = {os.path.join(root, rel) for rel in pgdirs}
    binds = []
    if kind == "files" and stat.S_ISDIR(st.st_mode):
        pending = [root]
        count = 0
        while pending:
            with os.scandir(pending.pop()) as entries:
                for entry in entries:
                    count += 1
                    if count > 100000:
                        raise ValueError("too many entries")
                    info = entry.stat(follow_symlinks=False)
                    if entry.path in remaining:
                        if not stat.S_ISDIR(info.st_mode):
                            raise ValueError("database bind changed type")
                        add(entry.path)
                        binds.append((entry.path, info.st_dev, info.st_ino))
                        remaining.remove(entry.path)
                        continue
                    if stat.S_ISLNK(info.st_mode):
                        continue
                    add(entry.path)
                    if stat.S_ISDIR(info.st_mode):
                        pending.append(entry.path)
    if kind == "sqlite":
        add(os.path.dirname(root))
        for suffix in ("-wal", "-shm", "-journal"):
            name = root + suffix
            try:
                sidecar = os.lstat(name)
            except FileNotFoundError:
                continue
            if not stat.S_ISREG(sidecar.st_mode):
                raise ValueError("invalid sidecar")
            add(name)
        if len(ids) != 1:
            raise ValueError("database spans filesystems")
    ordered = sorted(ids)
    if kind == "files":
        operands = [{"kind":"files", "path":root, "filesystem_ids":ordered}]
    else:
        operands = [{"kind":"sqlite", "path":root + suffix, "filesystem_ids":ordered} for suffix in ("", "-wal", "-shm", "-journal")]
    encoded = json.dumps(operands, separators=(",", ":"), ensure_ascii=True).encode("ascii")
    if len(encoded) > 1048576:
        raise ValueError("namespace proof too large")
    if remaining:
        raise ValueError("database bind unavailable")
    return (st.st_dev, st.st_ino, encoded, sorted(binds))

def namespace_try(kind, source, pgdirs=()):
    try:
        return namespace_observe(kind, source, pgdirs)
    except Exception:
        return None
`

const composedRsyncProofPython = composedNamespacePython + `
import base64, signal, subprocess, sys
nonce, source, raw_dirs = sys.argv[1:4]
pgdirs = json.loads(raw_dirs) or []
before = namespace_try("files", source, pgdirs)
child = subprocess.Popen(sys.argv[4:])
def forward(sig, frame):
    try:
        child.send_signal(sig)
    except ProcessLookupError:
        pass
signal.signal(signal.SIGTERM, forward)
signal.signal(signal.SIGHUP, forward)
status = child.wait()
after = namespace_try("files", source, pgdirs)
if status == 0 and before is not None and before == after:
    try:
        sys.stderr.write("\nXIRANG-NAMESPACE-1 " + nonce + " " + base64.b64encode(before[2]).decode("ascii") + "\n")
        sys.stderr.flush()
    except Exception:
        pass
sys.exit(status if status >= 0 else 128 - status)
`

type composedRemoteProof struct {
	operands []backupsource.NamespaceOperand
	valid    bool
}

func composedProofNonce() string {
	var value [32]byte
	if _, err := rand.Read(value[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(value[:])
}

func decodeComposedNamespaceProof(raw []byte) composedRemoteProof {
	if len(raw) == 0 || len(raw) > composedNamespaceProofLimit || !composedUniqueJSON(raw) {
		return composedRemoteProof{}
	}
	var operands []backupsource.NamespaceOperand
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&operands) != nil || decoder.Decode(new(any)) != io.EOF || !(backupsource.NamespaceEvidence{Operands: operands}).Valid() {
		return composedRemoteProof{}
	}
	return composedRemoteProof{operands: operands, valid: true}
}

func composedUniqueJSON(raw []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var consume func(int) bool
	consume = func(depth int) bool {
		if depth > 64 {
			return false
		}
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return true
		}
		switch delim {
		case '{':
			seen := make(map[string]struct{})
			for decoder.More() {
				key, err := decoder.Token()
				name, ok := key.(string)
				if err != nil || !ok {
					return false
				}
				if _, exists := seen[name]; exists {
					return false
				}
				seen[name] = struct{}{}
				if !consume(depth + 1) {
					return false
				}
			}
			end, err := decoder.Token()
			return err == nil && end == json.Delim('}')
		case '[':
			for decoder.More() {
				if !consume(depth + 1) {
					return false
				}
			}
			end, err := decoder.Token()
			return err == nil && end == json.Delim(']')
		default:
			return false
		}
	}
	if !consume(0) {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}

// A private copy makes the key set immutable before any auto-registration or
// connection. It is used only for evidence; the ordinary backup remains usable.
type composedPinnedHosts struct {
	original string
	file     string
	cleanup  func()
}

func prepareComposedPinnedHosts() *composedPinnedHosts {
	strict, err := util.ReadBoolEnv("SSH_STRICT_HOST_KEY_CHECKING", true)
	if err != nil || !strict {
		return nil
	}
	auto, err := sshutil.AutoAcceptNewHosts()
	if err != nil || auto {
		return nil
	}
	path, err := util.ExpandHomePath(util.GetEnvOrDefault("SSH_KNOWN_HOSTS_PATH", "~/.ssh/known_hosts"))
	if err != nil {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }() // The known-hosts file is read-only.
	content, err := io.ReadAll(io.LimitReader(file, 4<<20+1))
	if err != nil || len(content) > 4<<20 {
		return nil
	}
	dir, err := os.MkdirTemp("", "xirang-ssh-proof-*")
	if err != nil {
		return nil
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	pinned := filepath.Join(dir, "known_hosts")
	if os.WriteFile(pinned, content, 0600) != nil {
		cleanup()
		return nil
	}
	return &composedPinnedHosts{file: pinned, original: filepath.Clean(path), cleanup: cleanup}
}

func (p *composedPinnedHosts) dial(ctx context.Context, node model.Node) (*ssh.Client, error) {
	callback, err := knownhosts.New(p.file)
	if err != nil {
		return nil, err
	}
	auth, credential, err := resolveSSHAuthMethodsForPurpose(node, sshutil.PurposeTaskBackup)
	if err != nil {
		return nil, err
	}
	port := node.Port
	if port == 0 {
		port = 22
	}
	started := time.Now()
	client, err := sshutil.DialSSH(ctx, net.JoinHostPort(node.Host, strconv.Itoa(port)), ResolveSSHUser(node), auth, callback)
	if err == nil {
		writeRuntimeCredentialAudit(ctx, node, sshutil.PurposeTaskBackup, credential, "success", sshutil.NodeDialStageDial, nil, time.Since(started).Milliseconds())
	}
	return client, err
}

func (p *composedPinnedHosts) options() []string {
	return []string{"-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "StrictHostKeyChecking=yes", "-o", "UpdateHostKeys=no", "-o", "GlobalKnownHostsFile=/dev/null", "-o", "UserKnownHostsFile=" + p.file}
}

func (p *composedPinnedHosts) preflightCommand(ctx context.Context, node model.Node, command string) bool {
	parts, cleanup, err := buildRsyncSSHArgs(ctx, node, sshutil.PurposeTaskBackup)
	if err != nil {
		return false
	}
	defer cleanup()
	if len(parts) == 0 || parts[0] != "ssh" {
		return false
	}
	args := append(p.options(), parts[1:]...)
	args = append(args, "--", ResolveSSHUser(node)+"@"+node.Host, command)
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, "ssh", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, io.Discard, io.Discard
	return cmd.Run() == nil
}

func proofCapability(ctx context.Context, executable string, args ...string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, executable, args...)
	var output bytes.Buffer
	cmd.Stdout = &boundedProofOutput{output: &output, remaining: 128}
	cmd.Stderr = io.Discard
	return cmd.Run() == nil && output.String() == rsyncconfinement.NamespaceProofCapabilityResponse+"\n"
}

type boundedProofOutput struct {
	output    *bytes.Buffer
	remaining int
}

func (w *boundedProofOutput) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		return 0, fmt.Errorf("capability response too large")
	}
	w.remaining -= len(p)
	return w.output.Write(p)
}

func (p *composedPinnedHosts) remoteHelperProofCapability(ctx context.Context, node model.Node) bool {
	if NeedsSudo(node) {
		return false
	}
	parts, cleanup, err := buildRsyncSSHArgs(ctx, node, sshutil.PurposeTaskBackup)
	if err != nil {
		return false
	}
	defer cleanup()
	if len(parts) == 0 || parts[0] != "ssh" {
		return false
	}
	helper := strings.TrimSpace(os.Getenv(rsyncconfinement.RemoteHelperPathEnv))
	if helper == "" {
		helper = rsyncconfinement.DefaultHelperPath
	}
	args := append(p.options(), parts[1:]...)
	args = append(args, "--", ResolveSSHUser(node)+"@"+node.Host, ShellEscape(helper)+" "+rsyncconfinement.NamespaceProofCapabilityCommand)
	return proofCapability(ctx, "ssh", args...)
}

func localHelperProofCapability(ctx context.Context) bool {
	helper := strings.TrimSpace(os.Getenv(rsyncconfinement.HelperPathEnv))
	if helper == "" {
		helper = rsyncconfinement.DefaultHelperPath
	}
	return proofCapability(ctx, helper, rsyncconfinement.NamespaceProofCapabilityCommand)
}

func (p *composedPinnedHosts) pinTransport(transport []string) bool {
	for i := 0; i+1 < len(transport); i++ {
		if transport[i] == "-e" && strings.HasPrefix(transport[i+1], "ssh ") {
			options := p.options()
			for j := range options {
				options[j] = ShellEscape(options[j])
			}
			transport[i+1] = "ssh " + strings.Join(options, " ") + " " + strings.TrimPrefix(transport[i+1], "ssh ")
			return true
		}
	}
	return false
}

func composedRsyncProofCommand(task model.Task, source, nonce string, pgdirs []string) string {
	// rsync appends its server argv to this command. The shell forwards those
	// arguments unchanged; a host without Python runs ordinary rsync instead.
	dirs, _ := json.Marshal(pgdirs)
	script := "if python3 -c 'import os,json,stat,base64,signal,subprocess,sys' >/dev/null 2>&1; then exec python3 -c " + ShellEscape(composedRsyncProofPython) + " \"$@\"; else shift 3; exec \"$@\"; fi"
	command := "sh -c " + ShellEscape(script) + " sh " + ShellEscape(nonce) + " " + ShellEscape(source) + " " + ShellEscape(string(dirs)) + " " + ShellEscape(rsyncCommandBinary(task))
	if NeedsSudo(task.Node) {
		command = "sudo -- " + command
	}
	return command
}

// The marker is stripped before diagnostics are retained, including malformed
// or oversized marker lines, so private source paths cannot reach task logs.
type composedRsyncProofWriter struct {
	diagnostic io.Writer
	nonce      string
	line       []byte
	overflow   bool
	seen       bool
	proof      composedRemoteProof
}

func (w *composedRsyncProofWriter) Write(p []byte) (int, error) {
	for _, c := range p {
		if c == '\n' {
			if err := w.flush(); err != nil {
				return 0, err
			}
			continue
		}
		if !w.overflow {
			if len(w.line) >= base64.StdEncoding.EncodedLen(composedNamespaceProofLimit)+256 {
				w.overflow = true
			} else {
				w.line = append(w.line, c)
			}
		}
	}
	return len(p), nil
}

// An unterminated reserved record can never provide proof or enter diagnostics.
func (w *composedRsyncProofWriter) finish() error {
	if len(w.line) == 0 && !w.overflow {
		return nil
	}
	if bytes.HasPrefix(w.line, []byte("XIRANG-NAMESPACE-1")) {
		w.proof = composedRemoteProof{}
		w.line = w.line[:0]
		w.overflow = false
		return nil
	}
	return w.flush()
}

func (w *composedRsyncProofWriter) flush() error {
	defer func() { w.line = w.line[:0]; w.overflow = false }()
	if bytes.HasPrefix(w.line, []byte("XIRANG-NAMESPACE-1")) {
		if w.seen {
			w.proof = composedRemoteProof{}
			return nil
		}
		w.seen = true
		if w.nonce == "" {
			return nil
		}
		if w.overflow {
			return nil
		}
		prefix := "XIRANG-NAMESPACE-1 " + w.nonce + " "
		if !bytes.HasPrefix(w.line, []byte(prefix)) {
			return nil
		}
		body, err := base64.StdEncoding.Strict().DecodeString(string(w.line[len(prefix):]))
		if err == nil {
			w.proof = decodeComposedNamespaceProof(body)
		}
		return nil
	}
	if w.overflow {
		return fmt.Errorf("rsync diagnostic line too long")
	}
	if len(w.line) > 0 {
		if _, err := w.diagnostic.Write(w.line); err != nil {
			return err
		}
	}
	_, err := w.diagnostic.Write([]byte{'\n'})
	return err
}
