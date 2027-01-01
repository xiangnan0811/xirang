package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/sshutil"
)

// ComposedBackupCapture owns the isolated tree for one backup attempt.
type ComposedBackupCapture struct {
	workspace *backupsource.Workspace
	tree      string
	namespace *composedNamespaceCapture
}

func (c *ComposedBackupCapture) Path() string { return c.tree }

func (c *ComposedBackupCapture) Close() error {
	if c == nil || c.workspace == nil {
		return nil
	}
	return c.workspace.Close()
}

type ComposedSourceProbe struct {
	ID      string            `json:"id"`
	Status  string            `json:"status"`
	Code    string            `json:"code,omitempty"`
	Compose *ComposeDiscovery `json:"compose,omitempty"`
}

type composedResolver func(context.Context, uint) (model.AppCredential, error)

func composedConfig(task model.Task) (backupsource.Config, error) {
	cfg, err := backupsource.Decode(task.BackupSourcesJSON)
	if err != nil {
		return cfg, fmt.Errorf("invalid composed source configuration")
	}
	for _, src := range cfg.Sources {
		if strings.Contains(src.Output, `\`) || (src.Kind == "postgres" && !composedValidDatabase(src.Database)) {
			return cfg, fmt.Errorf("invalid composed source")
		}
	}
	return cfg, nil
}

// PrepareComposedBackup completes every source before returning a publishable tree.
func PrepareComposedBackup(ctx context.Context, task model.Task, resolve func(context.Context, uint) (model.AppCredential, error), logf LogFunc, progressf ProgressFunc) (_ *ComposedBackupCapture, err error) {
	return PrepareComposedBackupWithNodes(ctx, task, resolve, logf, progressf, nil)
}

// PrepareComposedBackupWithNodes requires fresh node authorization for every v2 source.
func PrepareComposedBackupWithNodes(ctx context.Context, task model.Task, resolve composedResolver, logf LogFunc, progressf ProgressFunc, nodes ComposedNodeResolver) (_ *ComposedBackupCapture, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := composedConfig(task)
	if err != nil {
		return nil, err
	}
	if err := validateRecoverySources(ctx, task, cfg); err != nil {
		return nil, err
	}
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return nil, err
	}
	workspace, err := backupsource.CreateWorkspace()
	if err != nil {
		return nil, err
	}
	dir := workspace.Path()
	capture := &ComposedBackupCapture{workspace: workspace, tree: filepath.Join(dir, "tree")}
	capture.namespace = newComposedNamespaceCapture(task)
	defer func() {
		if err != nil {
			err = errors.Join(err, capture.Close())
		}
	}()
	if err = os.Mkdir(capture.tree, 0700); err != nil {
		return nil, err
	}
	inventory := backupsource.Inventory{Version: cfg.Version}
	stop := startRsyncCaptureHeartbeat(ctx, capture.tree, logf, progressf, rsyncCaptureHeartbeatInterval, rsyncCaptureProgressInterval)
	defer stop()
	batch := composedBatch{task: task, nodes: nodes, policy: policy, workspace: dir, capture: capture, resolve: resolve}
	if cfg.Version == 2 {
		defer func() { err = errors.Join(err, batch.resume()) }()
		if err = batch.begin(ctx, cfg); err != nil {
			return nil, err
		}
		ctx = withComposePGProof(ctx, batch.projects)
	}
	// Files precede SQLite replacements even when configured in the reverse order.
	ordered := make([]backupsource.Source, 0, len(cfg.Sources))
	for _, src := range cfg.Sources {
		if src.Kind == "files" {
			ordered = append(ordered, src)
		}
	}
	for _, src := range cfg.Sources {
		if src.Kind != "files" {
			ordered = append(ordered, src)
		}
	}
	for _, src := range ordered {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		output := filepath.Join(capture.tree, filepath.FromSlash(src.Output))
		if err = ensureComposedParents(capture.tree, src.Output); err != nil {
			return nil, err
		}
		reader, err := batch.reader(ctx, src)
		if err != nil {
			return nil, err
		}
		item := backupsource.InventoryItem{ID: src.ID, Kind: src.Kind, Output: src.Output}
		namespace := capture.namespace
		if cfg.Version == 2 {
			started := time.Now().UTC()
			item.StartedAt = &started
			namespace = newComposedNamespaceCapture(reader)
		}
		readerCtx := ctx
		if src.Kind == backupsource.KindFiles {
			_, recovered := ctx.Value(recoverySourceKey{}).(RecoverySourceEvidence)
			src = composedFileSelection(src, cfg.Sources, batch.projects[src.ID], recovered)
			if pgDirs := verifiedPGDataPaths(batch.projects[src.ID]); len(pgDirs) > 0 {
				readerCtx = context.WithValue(ctx, pgNamespaceDirsKey{}, pgDirs)
			}
		}
		namespaceProbe := namespace.before(readerCtx, src)
		var remoteProof composedRemoteProof
		switch src.Kind {
		case "files":
			err = captureComposedFiles(readerCtx, reader, policy, src, output, dir, &remoteProof)
		case "sqlite", "postgres":
			if len(policy.SourceRoots) != 0 {
				err = fmt.Errorf("database capture requires confined source helper")
			} else {
				err = captureComposedDatabase(ctx, reader, src, resolve, output, &remoteProof, &item)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("composed source %q: %w", src.ID, err)
		}
		if remoteProof.valid {
			namespace.acceptRemote(&namespaceProbe, remoteProof.operands)
		}
		namespace.after(readerCtx, namespaceProbe)
		if cfg.Version == 2 {
			if err := capture.mergeSourceEvidence(namespace, src); err != nil {
				return nil, err
			}
			if err := batch.completeSource(ctx, reader, src, output, &item); err != nil {
				return nil, err
			}
		}
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		item.CapturedAt, item.Verified = time.Now().UTC(), true
		if item.StartedAt != nil && item.CapturedAt.Before(*item.StartedAt) {
			return nil, fmt.Errorf("composed capture clock changed")
		}
		inventory.Sources = append(inventory.Sources, item)
	}
	if cfg.Version == 2 {
		if err := batch.finish(ctx, cfg, &inventory); err != nil {
			return nil, err
		}
	}
	inventoryPath := filepath.Join(capture.tree, filepath.FromSlash(backupsource.InventoryPath))
	if err = os.MkdirAll(filepath.Dir(inventoryPath), 0700); err != nil {
		return nil, err
	}
	if cfg.Version == 2 {
		var sealedTotal int64
		for _, item := range inventory.Sources {
			for _, name := range item.SealedConfigs {
				info, statErr := os.Lstat(filepath.Join(capture.tree, name))
				if statErr != nil || !info.Mode().IsRegular() || info.Size() > backupsource.MaxSealedConfigBytes {
					return nil, errors.New("invalid sealed configuration")
				}
				sealedTotal += info.Size()
			}
		}
		if sealedTotal > backupsource.MaxSealedTotalBytes {
			return nil, errors.New("sealed configuration exceeds supported size")
		}
	}
	var body []byte
	body, err = json.Marshal(inventory)
	if err != nil {
		return nil, err
	}
	if cfg.Version == 2 && len(body) > backupsource.MaxInventoryBytes {
		return nil, errors.New("composed source inventory exceeds supported size")
	}
	if err = os.WriteFile(inventoryPath, body, 0600); err != nil {
		return nil, err
	}
	return capture, nil
}

// Rsync escapes remote shell syntax itself, but deliberately leaves wildcards
// active. Escape those before rsync constructs the remote command so the
// remote helper receives the exact path as its final argv operand.
func composedRsyncOperand(operand, source string, remote bool) string {
	if !remote {
		return operand
	}
	var escaped strings.Builder
	escaped.WriteString(strings.TrimSuffix(operand, source))
	for _, r := range source {
		if r == '*' || r == '?' || r == '[' {
			escaped.WriteByte('\\')
		}
		escaped.WriteRune(r)
	}
	return escaped.String()
}

// Keep the operand quoting contract independent of rsync environment defaults.
func runComposedRsyncCommand(ctx context.Context, task model.Task, args []string, localSource, target string, runtime []string, stdout, stderr io.Writer) error {
	return runComposedRsyncCommandWithProof(ctx, task, args, localSource, target, runtime, stdout, stderr, "")
}

func runComposedRsyncCommandWithProof(ctx context.Context, task model.Task, args []string, localSource, target string, runtime []string, stdout, stderr io.Writer, nonce string) error {
	cmd, cleanup, err := rsyncconfinement.NewCommand(ctx, rsyncconfinement.CommandRequest{
		Binary: rsyncCommandBinary(task), Args: args, LocalSource: localSource,
		LocalTarget: target, RuntimeReadPaths: runtime, TrustedLocalTarget: true, NamespaceProofNonce: nonce,
	})
	if err != nil {
		return err
	}
	defer cleanup()
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C", "RSYNC_PROTECT_ARGS=0", "RSYNC_OLD_ARGS=0")
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		return errors.Join(err, ctx.Err())
	}
	return nil
}

func captureComposedFiles(ctx context.Context, task model.Task, policy rsyncconfinement.Policy, src backupsource.Source, output, parent string, proof *composedRemoteProof) error {
	source := src.Path
	if source == "/" {
		source = "//"
	}
	var pinned *composedPinnedHosts
	if strings.TrimSpace(task.Node.Host) != "" {
		pinned = prepareComposedPinnedHosts()
		if pinned != nil {
			defer pinned.cleanup()
		}
	}
	operand, local, transport, runtime, cleanup, err := prepareRsyncCaptureSourceForPurpose(ctx, task, source, policy, RsyncCaptureSourceRole, sshutil.PurposeTaskBackup)
	if err != nil {
		return err
	}
	defer cleanup()
	var proofNonce, localProofNonce string
	if local != "" && policy.Configured() {
		if nonce := composedProofNonce(); nonce != "" && localHelperProofCapability(ctx) {
			proofNonce, localProofNonce = nonce, nonce
		}
	} else if pinned != nil {
		nonce := composedProofNonce()
		command := ""
		if nonce != "" && len(policy.SourceRoots) == 0 {
			candidate := composedRsyncProofCommand(task, src.Path, nonce, pgNamespaceDirs(ctx))
			if pinned.preflightCommand(ctx, task.Node, candidate+" --version") {
				command = candidate
			}
		} else if nonce != "" && pinned.remoteHelperProofCapability(ctx, task.Node) {
			command, _ = rsyncconfinement.BuildRemoteRsyncPathWithProof("", rsyncCommandBinary(task), policy.SourceRoots, src.Path, NeedsSudo(task.Node), nonce)
		}
		if command != "" && pinned.pinTransport(transport) {
			proofNonce = nonce
			if policy.Configured() {
				filtered := runtime[:0]
				for _, path := range runtime {
					if filepath.Clean(path) != pinned.original {
						filtered = append(filtered, path)
					}
				}
				runtime = append(filtered, pinned.file)
			}
			replaced := false
			for i := 0; i+1 < len(transport); i++ {
				if transport[i] == "--rsync-path" {
					transport[i+1], replaced = command, true
					break
				}
			}
			if !replaced {
				transport = append(transport, "--rsync-path", command)
			}
		}
	}
	staging, err := os.MkdirTemp(parent, "source-*")
	if err != nil {
		return err
	}
	args := []string{"-a", "--chmod=" + rsyncconfinement.ReadableOwnerChmod}
	args = appendRsyncExcludeArgs(args, src.Excludes)
	args = append(args, transport...)
	if bw := resolveBwLimit(task); bw > 0 {
		args = append(args, "--bwlimit", fmt.Sprintf("%dk", bw*1000/8))
	}
	args = append(args, "--", composedRsyncOperand(operand, source, strings.TrimSpace(task.Node.Host) != ""), staging+string(filepath.Separator))
	stdout := &rsyncCaptureOutputBuffer{limit: maxRsyncCaptureCommandBytes}
	stderr := &rsyncCaptureOutputBuffer{limit: maxRsyncCaptureCommandBytes}
	proofWriter := &composedRsyncProofWriter{diagnostic: stderr, nonce: proofNonce}
	err = runComposedRsyncCommandWithProof(ctx, task, args, local, staging, runtime, stdout, proofWriter, localProofNonce)
	err = errors.Join(err, proofWriter.finish())
	if err != nil {
		return newRsyncCaptureFailure("composed file capture failed", err, stderr)
	}
	if strings.Contains(stderr.buf.String(), "skipping non-regular file") {
		return fmt.Errorf("composed source contains unsupported file types")
	}
	selected := staging
	if !strings.HasSuffix(src.Path, "/") {
		entries, readErr := os.ReadDir(staging)
		if readErr != nil {
			return readErr
		}
		if len(entries) != 1 || entries[0].Name() != filepath.Base(src.Path) {
			return fmt.Errorf("unexpected composed file capture layout")
		}
		selected = filepath.Join(staging, entries[0].Name())
	}
	if err = validateComposedTree(selected); err != nil {
		return err
	}
	if err := os.Rename(selected, output); err != nil {
		return err
	}
	if proof != nil {
		*proof = proofWriter.proof
	}
	return nil
}

func ensureComposedParents(root, output string) error {
	parent := filepath.Dir(filepath.FromSlash(output))
	if parent == "." {
		return nil
	}
	current := root
	for _, component := range strings.Split(parent, string(filepath.Separator)) {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err = os.Mkdir(current, 0700); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("composed output parent is not a real directory")
		}
	}
	return nil
}

func validateComposedTree(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("source root cannot be a symlink")
	}
	return filepath.WalkDir(root, func(p string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if filepath.IsAbs(target) {
				return fmt.Errorf("absolute symlink in composed source")
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(p), target))
			rel, err := filepath.Rel(root, resolved)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("escaping symlink in composed source")
			}
		} else if !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported file in composed source")
		}
		return nil
	})
}
