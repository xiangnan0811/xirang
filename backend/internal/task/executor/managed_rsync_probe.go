package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/sshutil"
)

type managedRsyncProofWriter struct {
	diagnostic     io.Writer
	nonce          string
	line           []byte
	overflow, seen bool
	identity       *provider.RsyncTreeSenderIdentity
}

func (w *managedRsyncProofWriter) Write(p []byte) (int, error) {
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
func (w *managedRsyncProofWriter) finish() error {
	if len(w.line) == 0 && !w.overflow {
		return nil
	}
	if bytes.HasPrefix(w.line, []byte("XIRANG-MANAGED-NAMESPACE-1")) {
		w.identity = nil
		w.line = nil
		w.overflow = false
		return nil
	}
	return w.flush()
}
func (w *managedRsyncProofWriter) flush() error {
	defer func() { w.line = w.line[:0]; w.overflow = false }()
	if bytes.HasPrefix(w.line, []byte("XIRANG-MANAGED-NAMESPACE-1")) {
		if w.seen {
			w.identity = nil
			return nil
		}
		w.seen = true
		prefix := "XIRANG-MANAGED-NAMESPACE-1 " + w.nonce + " "
		if w.overflow || w.nonce == "" || !bytes.HasPrefix(w.line, []byte(prefix)) {
			return nil
		}
		data, err := base64.StdEncoding.Strict().DecodeString(string(w.line[len(prefix):]))
		if err != nil || len(data) > composedNamespaceProofLimit || !composedUniqueJSON(data) {
			return nil
		}
		var value provider.RsyncTreeSenderIdentity
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&value) != nil || decoder.Decode(new(any)) != io.EOF || value.Inode == 0 || len(value.Operands) != 1 || value.Operands[0].Kind != backupsource.KindFiles || !(backupsource.NamespaceEvidence{Operands: value.Operands}).Valid() {
			return nil
		}
		w.identity = &value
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

// ProbeManagedRsyncSource checks the actual trusted sender with a dry run.
// The returned digest binds its identity and transport to the destination filesystem.
func ProbeManagedRsyncSource(ctx context.Context, task model.Task, managedRoot string, maxEntries int64) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	pinned := prepareComposedPinnedHosts()
	if pinned == nil {
		return "", fmt.Errorf("managed remote sender requires strictly pinned hosts without auto-accept")
	}
	defer pinned.cleanup()
	identity, fsid, err := probeManagedRsyncSender(ctx, task, managedRoot, pinned, maxEntries)
	if err != nil {
		return "", err
	}
	key, _, _, err := resolveNodePrivateKeyForPurpose(task.Node, sshutil.PurposeTaskBackup)
	if err != nil {
		return "", err
	}
	known, err := os.ReadFile(pinned.file)
	if err != nil {
		return "", err
	}
	keyHash := sha256.Sum256([]byte(key))
	hostsHash := sha256.Sum256(known)
	data, err := json.Marshal(struct {
		NodeID                             uint
		Host                               string
		Port                               int
		User, Auth, Revision, Source, Root string
		SSHKeyID                           *uint
		Sudo                               bool
		Filesystem                         uint64
		Identity                           *provider.RsyncTreeSenderIdentity
		Key, Hosts                         [32]byte
	}{task.Node.ID, task.Node.Host, task.Node.Port, task.Node.Username, task.Node.AuthType, task.Node.ConfigRevision, task.RsyncSource, managedRoot, task.Node.SSHKeyID, task.Node.UseSudo, fsid, identity, keyHash, hostsHash})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func probeManagedRsyncSender(ctx context.Context, task model.Task, root string, pinned *composedPinnedHosts, maxEntries int64) (*provider.RsyncTreeSenderIdentity, uint64, error) {
	if pinned == nil || strings.TrimSpace(task.Node.Host) == "" || strings.ToLower(strings.TrimSpace(task.Node.AuthType)) != "key" {
		return nil, 0, fmt.Errorf("managed remote sender requires trusted SSH key")
	}
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return nil, 0, err
	}
	if len(policy.SourceRoots) != 0 {
		return nil, 0, fmt.Errorf("managed remote sender cannot prove confined filesystem isolation")
	}
	fsid, err := managedRsyncRootFilesystem(root)
	if err != nil {
		return nil, 0, err
	}
	source := filepath.Clean(strings.TrimSpace(task.RsyncSource))
	if !filepath.IsAbs(source) || task.Node.Port < 0 || task.Node.Port > 65535 {
		return nil, 0, fmt.Errorf("invalid managed remote source")
	}
	_, err = provider.BuildRsyncTreeCommand(provider.RsyncTreeCommandInput{
		Mode:        backupasset.PublicationVersionedFullCopy,
		Source:      provider.RsyncTreeCommandSource{Remote: &provider.RsyncTreeRemoteSource{User: strings.TrimSpace(task.Node.Username), Host: strings.TrimSpace(task.Node.Host), Path: source, Transport: provider.RsyncTreeSSHTransport{Port: uint16(task.Node.Port), HostKeyMode: provider.RsyncTreeHostKeyStrict, KnownHostsFile: pinned.file}}},
		StagingTree: filepath.Join(os.TempDir(), "xirang-managed-probe-validation"),
	})
	if err != nil {
		return nil, 0, err
	}
	nonce := composedProofNonce()
	if nonce == "" {
		return nil, 0, fmt.Errorf("sender proof nonce unavailable")
	}
	command, err := provider.BuildRsyncTreeGuardedSender(source, nonce, fsid, nil, NeedsSudo(task.Node), maxEntries)
	if err != nil {
		return nil, 0, err
	}
	task.RsyncBinary = "rsync"
	operand, local, transport, runtime, cleanup, err := prepareRsyncCaptureSourceForPurpose(ctx, task, source, policy, RsyncCaptureSourceRole, sshutil.PurposeTaskBackup)
	if err != nil {
		return nil, 0, err
	}
	defer cleanup()
	if !pinned.pinTransport(transport) {
		return nil, 0, fmt.Errorf("managed sender transport unavailable")
	}
	for i := 0; i+1 < len(transport); i++ {
		if transport[i] == "-e" && strings.HasPrefix(transport[i+1], "ssh ") {
			transport[i+1] = "ssh -o IdentitiesOnly=yes -o BatchMode=yes " + strings.TrimPrefix(transport[i+1], "ssh ")
			break
		}
	}
	for i := 0; i+1 < len(transport); i++ {
		if transport[i] == "--rsync-path" {
			transport = append(transport[:i], transport[i+2:]...)
			break
		}
	}
	transport = append(transport, "--rsync-path", command)
	if policy.Configured() {
		filtered := runtime[:0]
		for _, path := range runtime {
			if filepath.Clean(path) != pinned.original {
				filtered = append(filtered, path)
			}
		}
		runtime = append(filtered, pinned.file)
	}
	tmp, err := os.MkdirTemp("", "xirang-managed-probe-*")
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	var escaped strings.Builder
	escaped.WriteString(strings.TrimSuffix(operand, source))
	for _, character := range source {
		if character == '\\' || character == '*' || character == '?' || character == '[' {
			escaped.WriteByte('\\')
		}
		escaped.WriteRune(character)
	}
	args := []string{"--archive", "--checksum", "--hard-links", "--numeric-ids", "--fsync", "--protect-args", "--no-devices", "--no-specials", "--acls", "--xattrs", "--dry-run"}
	args = append(args, transport...)
	args = append(args, "--", escaped.String()+"/", tmp+"/")
	stdout := &rsyncCaptureOutputBuffer{limit: maxRsyncCaptureCommandBytes}
	stderr := &rsyncCaptureOutputBuffer{limit: maxRsyncCaptureCommandBytes}
	writer := &managedRsyncProofWriter{diagnostic: stderr, nonce: nonce}
	err = runComposedRsyncCommand(ctx, task, args, local, tmp, runtime, stdout, writer)
	finishErr := writer.finish()
	if err != nil || finishErr != nil || writer.identity == nil {
		return nil, 0, fmt.Errorf("managed remote sender proof unavailable")
	}
	for _, id := range writer.identity.Operands[0].FilesystemIDs {
		if id == fsid {
			return nil, 0, fmt.Errorf("managed remote sender overlaps managed filesystem")
		}
	}
	return writer.identity, fsid, nil
}
