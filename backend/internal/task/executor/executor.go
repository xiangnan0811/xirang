package executor

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/bandwidth"
	"xirang/backend/internal/credentialaudit"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/util"
)

// tempKeyDir 专用临时目录，用于存放 SSH 私钥临时文件。
// 进程 crash 时 os.TempDir() 中的文件不会被清理，
// 使用专用目录可以在下次启动时统一清理残留文件。
var (
	tempKeyDir     string
	tempKeyDirOnce sync.Once
	tempKeyDirErr  error
)

// ensureTempKeyDir 确保 tempKeyDir 存在（仅创建一次），
// 并清理上一次 crash 残留的密钥文件。
func ensureTempKeyDir() error {
	tempKeyDirOnce.Do(func() {
		tempKeyDir, tempKeyDirErr = os.MkdirTemp("", "xirang-ssh-keys-")
		if tempKeyDirErr != nil {
			return
		}
		_ = os.Chmod(tempKeyDir, 0o700)
	})
	return tempKeyDirErr
}

// CleanupTempKeyDir 清理 tempKeyDir 及其所有内容。
// 应在进程优雅关闭时调用，作为 defers 之外的兜底。
func CleanupTempKeyDir() {
	if tempKeyDir == "" {
		return
	}
	_ = os.RemoveAll(tempKeyDir)
}

type LogFunc func(level, message string)

type ProgressSample struct {
	ObservedAt     time.Time
	ThroughputMbps float64
	Percent        int
}

type ProgressFunc func(sample ProgressSample)

type Executor interface {
	Run(ctx context.Context, task model.Task, logf LogFunc, progressf ProgressFunc) (int, error)
}

// RestoreExecutor supports executor-specific restore operations. Each
// implementation owns the source/target topology and must preserve its
// provider's safety boundary.
type RestoreExecutor interface {
	RunRestore(ctx context.Context, task model.Task, logf LogFunc, progressf ProgressFunc) (int, error)
}

// RsyncBinaryProvider exposes the exact local compatibility binary selected by
// the factory. Capture and verification use this value rather than rereading
// process configuration, so they cannot diverge from Run.
type RsyncBinaryProvider interface {
	RsyncBinary() string
}

type Factory interface {
	Resolve(executorType string) Executor
}

type factory struct {
	rsync   Executor
	command Executor
	restic  Executor
	rclone  Executor
}

func NewFactory(rsyncBinary string) Factory {
	return &factory{
		rsync:   &RsyncExecutor{binary: rsyncBinary},
		command: &CommandExecutor{},
		restic:  &ResticExecutor{},
		rclone:  &RcloneExecutor{},
	}
}

// NewFactoryWithResticPublicationStrategy creates the usual compatibility
// factory while exposing managed publication only through its Restic instance.
// The strategy is the sole route from task execution into Provider commands.
func NewFactoryWithResticPublicationStrategy(rsyncBinary string, strategy provider.PublicationStrategy) Factory {
	return NewFactoryWithPublicationStrategies(rsyncBinary, strategy, nil)
}

// NewFactoryWithPublicationStrategies adds provider-owned managed publication
// lanes without changing the compatibility executors selected by NewFactory.
// The Rsync wrapper retains the legacy Run and RunRestore implementations;
// only an exact tagged Rsync attempt can enter RunWithPublication.
func NewFactoryWithPublicationStrategies(rsyncBinary string, resticStrategy, rsyncStrategy provider.PublicationStrategy, rcloneStrategies ...provider.PublicationStrategy) Factory {
	legacyRsync := &RsyncExecutor{binary: rsyncBinary}
	var rsync Executor = legacyRsync
	if rsyncStrategy != nil {
		rsync = &RsyncPublicationExecutor{legacy: legacyRsync, strategy: rsyncStrategy}
	}
	legacyRclone := &RcloneExecutor{}
	var rclone Executor = legacyRclone
	if len(rcloneStrategies) == 1 && rcloneStrategies[0] != nil {
		rclone = &RclonePublicationExecutor{legacy: legacyRclone, strategy: rcloneStrategies[0]}
	}
	return &factory{
		rsync:   rsync,
		command: &CommandExecutor{},
		restic:  &ResticExecutor{strategy: resticStrategy},
		rclone:  rclone,
	}
}

func (f *factory) Resolve(executorType string) Executor {
	normalized := strings.ToLower(strings.TrimSpace(executorType))
	switch normalized {
	case "rsync":
		return f.rsync
	case "command":
		return f.command
	case "restic":
		return f.restic
	case "rclone":
		return f.rclone
	default:
		return &DisabledExecutor{executorType: normalized}
	}
}

type DisabledExecutor struct {
	executorType string
}

func (e *DisabledExecutor) Run(_ context.Context, _ model.Task, _ LogFunc, _ ProgressFunc) (int, error) {
	if e.executorType == "" || e.executorType == "local" {
		return -1, fmt.Errorf("本地执行器已禁用")
	}
	return -1, fmt.Errorf("不支持的执行器类型")
}

// NoProcessStartError marks a compatibility command failure for which no child
// process was launched. The runner may clear its pre-launch generation fence
// only for this authoritative outcome; all ordinary execution errors remain
// fail-closed.
type NoProcessStartError struct {
	Err error
}

func (e *NoProcessStartError) Error() string {
	if e == nil || e.Err == nil {
		return "rsync process did not start"
	}
	return e.Err.Error()
}

func (e *NoProcessStartError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// RemoteExecutionUnknownError marks a command that reached the remote SSH
// session but whose final remote completion cannot be trusted. In particular,
// cancellation or a transport close may have interrupted a mutable write
// after some output was emitted. Callers must not classify this as a
// definitive no-start or immediately retry it as though the remote stopped
// cleanly.
type RemoteExecutionUnknownError struct {
	Err error
}

func (e *RemoteExecutionUnknownError) Error() string {
	if e == nil || e.Err == nil {
		return "remote execution outcome unknown"
	}
	return "remote execution outcome unknown: " + e.Err.Error()
}

func (e *RemoteExecutionUnknownError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func markRemoteExecutionUnknown(err error) error {
	if err == nil {
		err = fmt.Errorf("remote execution did not report a final exit status")
	}
	return &RemoteExecutionUnknownError{Err: err}
}

func markNoProcessStart(err error) error {
	if err == nil {
		return nil
	}
	return &NoProcessStartError{Err: err}
}

var progressLinePattern = regexp.MustCompile(`(?i)^\s*[0-9][0-9,]*(?:\.[0-9]+)?(?:[kmgt]i?)?b?\s+([0-9]+)%\s+([0-9][0-9,]*(?:\.[0-9]+)?)([kmgt]?)i?b/s\s+`)

type RsyncExecutor struct {
	binary string
}

func (e *RsyncExecutor) RsyncBinary() string {
	if e == nil || strings.TrimSpace(e.binary) == "" {
		return "rsync"
	}
	return e.binary
}

func (e *RsyncExecutor) Run(ctx context.Context, task model.Task, logf LogFunc, progressf ProgressFunc) (int, error) {
	if strings.TrimSpace(task.RsyncSource) == "" || strings.TrimSpace(task.RsyncTarget) == "" {
		return -1, markNoProcessStart(fmt.Errorf("同步任务缺少源路径或目标路径"))
	}
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return -1, markNoProcessStart(err)
	}

	sourceRemote := util.IsRemotePathSpec(task.RsyncSource)
	if strings.TrimSpace(task.Node.Host) != "" {
		sourceRemote = true
	}
	targetRemote := util.IsRemotePathSpec(task.RsyncTarget)
	if !sourceRemote {
		if err := policy.ValidateSource(task.RsyncSource, "rsync_source"); err != nil {
			return -1, markNoProcessStart(err)
		}
	}
	if !targetRemote {
		if err := policy.ValidateTarget(task.RsyncTarget, "rsync_target"); err != nil {
			return -1, markNoProcessStart(err)
		}
	}

	if !targetRemote {
		if err := EnsureLocalTargetReady(task.RsyncTarget); err != nil {
			return -1, markNoProcessStart(err)
		}
	}

	args := []string{"-avz", "--info=progress2"}
	excludes, err := parseRsyncExcludeRules(task.Policy)
	if err != nil {
		return -1, markNoProcessStart(err)
	}
	args = appendRsyncExcludeArgs(args, excludes)
	source := task.RsyncSource
	cleanup := func() {}
	runtimeReadPaths := []string(nil)
	if strings.TrimSpace(task.Node.Host) != "" {
		sshParts, sshCleanup, err := buildRsyncSSHArgs(ctx, task.Node, sshutil.PurposeTaskBackup)
		if err != nil {
			return -1, markNoProcessStart(err)
		}
		cleanup = sshCleanup
		runtimeReadPaths = rsyncSSHRuntimeReadPaths(sshParts)
		args = append(args, "-e", strings.Join(sshParts, " "))
		source = fmt.Sprintf("%s@%s:%s", ResolveSSHUser(task.Node), formatRsyncHost(task.Node.Host), task.RsyncSource)
	}
	defer cleanup()

	remotePathConfigured := false
	if sourceRemote && len(policy.SourceRoots) > 0 {
		remotePath, ok := rsyncRemotePath(source, task.RsyncSource, strings.TrimSpace(task.Node.Host) != "")
		if !ok {
			return -1, markNoProcessStart(fmt.Errorf("rsync 远程源路径格式不受支持"))
		}
		remoteCommand, remoteErr := rsyncconfinement.BuildRemoteRsyncPath(
			"read", "", "rsync", policy.SourceRoots, remotePath, NeedsSudo(task.Node),
		)
		if remoteErr != nil {
			return -1, markNoProcessStart(remoteErr)
		}
		args = append(args, "--rsync-path", remoteCommand)
		remotePathConfigured = true
	} else if targetRemote && len(policy.TargetRoots) > 0 {
		remotePath, ok := rsyncRemotePath(task.RsyncTarget, task.RsyncTarget, true)
		if !ok {
			return -1, markNoProcessStart(fmt.Errorf("rsync 远程目标路径格式不受支持"))
		}
		remoteCommand, remoteErr := rsyncconfinement.BuildRemoteRsyncPath(
			"write", "", "rsync", policy.TargetRoots, remotePath, NeedsSudo(task.Node),
		)
		if remoteErr != nil {
			return -1, markNoProcessStart(remoteErr)
		}
		args = append(args, "--rsync-path", remoteCommand)
		remotePathConfigured = true
	}
	if NeedsSudo(task.Node) && !remotePathConfigured {
		args = append(args, "--rsync-path", "sudo rsync")
	}

	if bwLimit := resolveBwLimit(task); bwLimit > 0 {
		args = append(args, "--bwlimit", fmt.Sprintf("%dk", bwLimit*1000/8))
	}

	localSource := ""
	if !sourceRemote {
		localSource = task.RsyncSource
	}
	localTarget := ""
	if !targetRemote {
		localTarget = task.RsyncTarget
	}
	args = append(args, "--", source, task.RsyncTarget)
	return e.runRsyncCommandWithOptions(ctx, args, rsyncCommandOptions{
		localSource:      localSource,
		localTarget:      localTarget,
		runtimeReadPaths: runtimeReadPaths,
	}, logf, progressf)
}
func rsyncRemotePath(spec, fallback string, nodeOwned bool) (string, bool) {
	value := strings.TrimSpace(spec)
	if nodeOwned {
		value = strings.TrimSpace(fallback)
		if value == "" || strings.HasPrefix(value, "rsync://") {
			return "", false
		}
		path := filepath.Clean(value)
		if !filepath.IsAbs(path) {
			return "", false
		}
		return path, true
	}
	if value == "" || strings.HasPrefix(value, "rsync://") {
		return "", false
	}
	colon := strings.IndexByte(value, ':')
	if strings.HasPrefix(value, "[") {
		if close := strings.Index(value, "]:"); close >= 0 {
			colon = close + 1
		}
	}
	if colon <= 0 || colon+1 >= len(value) {
		return "", false
	}
	path := filepath.Clean(value[colon+1:])
	if !filepath.IsAbs(path) {
		return "", false
	}
	return path, true
}

type rsyncCommandOptions struct {
	localSource        string
	localTarget        string
	trustedLocalSource bool
	trustedLocalTarget bool
	runtimeReadPaths   []string
}

func (e *RsyncExecutor) runRsyncCommandWithOptions(
	ctx context.Context,
	args []string,
	options rsyncCommandOptions,
	logf LogFunc,
	progressf ProgressFunc,
) (int, error) {
	cmd, cleanup, err := rsyncconfinement.NewCommand(ctx, rsyncconfinement.CommandRequest{
		Binary:             e.RsyncBinary(),
		Args:               args,
		LocalSource:        options.localSource,
		LocalTarget:        options.localTarget,
		RuntimeReadPaths:   append([]string(nil), options.runtimeReadPaths...),
		TrustedLocalSource: options.trustedLocalSource,
		TrustedLocalTarget: options.trustedLocalTarget,
	})
	if err != nil {
		return -1, &NoProcessStartError{Err: err}
	}
	defer cleanup()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return -1, &NoProcessStartError{Err: err}
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return -1, &NoProcessStartError{Err: err}
	}

	if err := cmd.Start(); err != nil {
		return -1, &NoProcessStartError{Err: err}
	}
	cleanup()

	var wg sync.WaitGroup
	stream := func(scanner *bufio.Scanner, level string) {
		defer wg.Done()
		for scanner.Scan() {
			message := scanner.Text()
			if strings.TrimSpace(message) == "" {
				continue
			}
			if logf != nil {
				logf(level, sanitizeExecutorRuntimeEvidence(message))
			}
			if level == "info" && progressf != nil {
				if sample, ok := parseProgressSample(message); ok {
					progressf(sample)
				}
			}
		}
	}

	wg.Add(2)
	go stream(newProgressScanner(stdout), "info")
	go stream(newProgressScanner(stderr), "error")

	wg.Wait()
	waitErr := cmd.Wait()
	if waitErr == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if ok := AsExitError(waitErr, &exitErr); ok {
		return exitErr.ExitCode(), waitErr
	}
	return -1, waitErr
}

func newProgressScanner(reader io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	scanner.Split(splitProgressTokens)
	return scanner
}

// RunRestore implements RestoreExecutor for legacy Rsync. The backup source
// lives on Core, while the destination lives on the selected managed node.
// It must never reinterpret the Core path as a path on the node.
func (e *RsyncExecutor) RunRestore(ctx context.Context, task model.Task, logf LogFunc, progressf ProgressFunc) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	source := task.RsyncSource
	target := task.RsyncTarget
	if strings.TrimSpace(source) == "" || strings.TrimSpace(target) == "" {
		return -1, fmt.Errorf("rsync 恢复任务缺少 Core 备份源或节点目标路径")
	}
	if strings.ContainsRune(source, '\x00') || util.IsRemotePathSpec(source) || !filepath.IsAbs(source) {
		return -1, fmt.Errorf("rsync 恢复源必须是 Core 上的本地绝对路径")
	}
	sourceInfo, err := os.Lstat(source)
	if err != nil {
		return -1, fmt.Errorf("core 备份源不存在或不可读")
	}
	manifest, err := model.DecodeRsyncCaptureManifest(task.RsyncCaptureManifest)
	if err != nil {
		return -1, fmt.Errorf("rsync 恢复缺少有效捕获证据")
	}
	if task.RsyncCaptureLayout != manifest.Layout || task.RsyncCaptureRoot != manifest.Root {
		return -1, fmt.Errorf("rsync capture metadata mismatch")
	}
	if err := validateRsyncCaptureEntries(manifest.Entries, manifest.Layout, manifest.Root, true); err != nil {
		return -1, fmt.Errorf("rsync 恢复捕获证据无效")
	}
	if manifest.Layout == model.TaskRunCaptureLayoutSingleFile &&
		(len(manifest.Entries) != 1 || manifest.Entries[0].Path != "" ||
			(manifest.Entries[0].Kind != "file" && manifest.Entries[0].Kind != "symlink")) {
		return -1, fmt.Errorf("rsync capture single-file evidence is invalid")
	}
	source, err = ResolveRsyncRestoreSource(source, sourceInfo, manifest.Layout, manifest.Root)
	if err != nil {
		return -1, err
	}
	if strings.ContainsRune(target, '\x00') || util.IsRemotePathSpec(target) || !filepath.IsAbs(target) {
		return -1, fmt.Errorf("rsync 恢复目标必须是节点上的本地绝对路径")
	}
	if strings.TrimSpace(task.Node.Host) == "" {
		return -1, fmt.Errorf("节点地址不能为空")
	}
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return -1, markNoProcessStart(err)
	}

	stagedSource, stageCleanup, err := stageRsyncRestoreSource(ctx, source, manifest)
	if err != nil {
		return -1, err
	}
	defer stageCleanup()

	sshParts, cleanup, err := buildRsyncSSHArgs(ctx, task.Node, sshutil.PurposeTaskRestore)
	if err != nil {
		return -1, err
	}
	defer cleanup()
	args := []string{"-avz", "--checksum", "--info=progress2"}
	args = append(args, "-e", strings.Join(sshParts, " "))
	remotePathConfigured := false
	if len(policy.TargetRoots) > 0 {
		remoteCommand, remoteErr := rsyncconfinement.BuildRemoteRsyncPath(
			"write", "", "rsync", policy.TargetRoots, target, NeedsSudo(task.Node),
		)
		if remoteErr != nil {
			return -1, markNoProcessStart(remoteErr)
		}
		args = append(args, "--rsync-path", remoteCommand)
		remotePathConfigured = true
	}
	if NeedsSudo(task.Node) && !remotePathConfigured {
		args = append(args, "--rsync-path", "sudo rsync")
	}
	if bwLimit := resolveBwLimit(task); bwLimit > 0 {
		args = append(args, "--bwlimit", fmt.Sprintf("%dk", bwLimit*1000/8))
	}
	destination := fmt.Sprintf("%s@%s:%s", ResolveSSHUser(task.Node), formatRsyncHost(task.Node.Host), target)
	args = append(args, "--", stagedSource, destination)
	if logf != nil {
		logf("info", "从 Core 向远程节点执行恢复命令")
	}
	return e.runRsyncCommandWithOptions(ctx, args, rsyncCommandOptions{
		localSource:        stagedSource,
		trustedLocalSource: true,
		runtimeReadPaths:   rsyncSSHRuntimeReadPaths(sshParts),
	}, logf, progressf)
}

const maxRsyncExcludeRuleBytes = 4096

func parseRsyncExcludeRules(policy *model.Policy) ([]string, error) {
	if policy == nil {
		return nil, nil
	}
	raw := strings.TrimSpace(policy.ExcludeRules)
	if raw == "" {
		return nil, nil
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	rules := make([]string, 0, len(lines))
	for _, rule := range lines {
		if strings.TrimSpace(rule) == "" {
			continue
		}
		if !validRsyncExcludeRule(rule) {
			return nil, fmt.Errorf("rsync 排除规则无效")
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func validRsyncExcludeRule(rule string) bool {
	return rule != "" &&
		strings.TrimSpace(rule) == rule &&
		len(rule) <= maxRsyncExcludeRuleBytes &&
		!strings.ContainsRune(rule, '\x00')
}

func appendRsyncExcludeArgs(args, rules []string) []string {
	for _, rule := range rules {
		args = append(args, "--exclude", rule)
	}
	return args
}

func formatRsyncHost(host string) string {
	host = strings.TrimSpace(host)
	if parsedIP := net.ParseIP(host); parsedIP != nil && strings.Contains(host, ":") {
		return "[" + parsedIP.String() + "]"
	}
	return host
}

func buildRsyncSSHArgs(ctx context.Context, node model.Node, purpose string) ([]string, func(), error) {
	port := node.Port
	if port == 0 {
		port = 22
	}
	authType := strings.ToLower(strings.TrimSpace(node.AuthType))
	if authType == "password" {
		return nil, func() {}, fmt.Errorf("rsync 远程执行暂不支持密码认证，请为节点配置 SSH key")
	}
	if authType != "key" {
		return nil, func() {}, fmt.Errorf("不支持的认证方式")
	}

	keyContent, _, credential, keyResolveErr := resolveNodePrivateKeyForPurpose(node, purpose)
	if keyResolveErr != nil {
		writeRsyncCredentialAuditForPurpose(ctx, node, credential, purpose, credentialaudit.OutcomeBlocked, "key_resolve", keyResolveErr)
		return nil, func() {}, keyResolveErr
	}
	if keyContent == "" {
		err := fmt.Errorf("密钥认证未配置，请为节点设置密钥")
		writeRsyncCredentialAuditForPurpose(ctx, node, credential, purpose, credentialaudit.OutcomeBlocked, "key_resolve", err)
		return nil, func() {}, err
	}

	normalizedKey, _, err := sshutil.ValidateAndPreparePrivateKey(keyContent, sshutil.SSHKeyTypeAuto)
	if err != nil {
		auditErr := fmt.Errorf("私钥校验失败，请检查密钥内容是否正确")
		writeRsyncCredentialAuditForPurpose(ctx, node, credential, purpose, credentialaudit.OutcomeFailure, "key_prepare", auditErr)
		return nil, func() {}, auditErr
	}
	writeRsyncCredentialAuditForPurpose(ctx, node, credential, purpose, credentialaudit.OutcomeSuccess, "key_prepare", nil)

	confinementPolicy, policyErr := rsyncconfinement.LoadPolicyFromEnv()
	if policyErr != nil {
		return nil, func() {}, policyErr
	}
	sshParts := rsyncOpenSSHBase(confinementPolicy.Configured(), port)
	strictHostCheck, err := util.ReadBoolEnv("SSH_STRICT_HOST_KEY_CHECKING", true)
	if err != nil {
		return nil, func() {}, err
	}
	if strictHostCheck {
		knownHosts := util.GetEnvOrDefault("SSH_KNOWN_HOSTS_PATH", "~/.ssh/known_hosts")
		expandedKnownHosts, err := util.ExpandHomePath(knownHosts)
		if err != nil {
			return nil, func() {}, fmt.Errorf("SSH 主机密钥配置异常，请联系管理员")
		}
		// OpenSSH never writes known_hosts itself; with auto-accept the host is
		// first registered over the same ssh route under the Go write lock.
		if autoAccept, _ := sshutil.AutoAcceptNewHosts(); autoAccept {
			if err := sshutil.RegisterNewHostKeyWithOpenSSH(ctx, sshParts, ResolveSSHUser(node), strings.TrimSpace(node.Host)); err != nil {
				return nil, func() {}, err
			}
		}
		sshParts = append(sshParts, sshutil.OpenSSHKnownHostsWriteGuard(expandedKnownHosts)...)
	} else {
		sshParts = append(sshParts, "-o", "StrictHostKeyChecking=no")
		if confinementPolicy.Configured() {
			sshParts = append(sshParts, "-o", "UserKnownHostsFile=/dev/null")
		}
	}
	// A silently dropped connection otherwise leaves rsync blocked until the
	// task-level timeout (24h by default) with no further output.
	sshParts = append(sshParts, rsyncSSHLivenessOptions...)

	cleanup := func() {}
	if normalizedKey != "" {
		if err := ensureTempKeyDir(); err != nil {
			return nil, func() {}, fmt.Errorf("准备临时目录失败，请稍候重试")
		}
		keyFile, err := os.CreateTemp(tempKeyDir, "xirang-key-*.pem")
		if err != nil {
			return nil, func() {}, fmt.Errorf("准备密钥文件失败，请稍候重试")
		}
		if _, err = keyFile.WriteString(normalizedKey); err != nil {
			_ = keyFile.Close()
			_ = os.Remove(keyFile.Name())
			return nil, func() {}, fmt.Errorf("准备密钥文件失败，请稍候重试")
		}
		if err := keyFile.Close(); err != nil {
			_ = os.Remove(keyFile.Name())
			return nil, func() {}, fmt.Errorf("准备密钥文件失败，请稍候重试")
		}
		if err := os.Chmod(keyFile.Name(), 0o600); err != nil {
			_ = os.Remove(keyFile.Name())
			return nil, func() {}, fmt.Errorf("准备密钥文件失败，请稍候重试")
		}
		sshParts = append(sshParts, "-i", keyFile.Name())
		cleanup = func() { _ = os.Remove(keyFile.Name()) }
	}
	return sshParts, cleanup, nil
}

// Probe the peer every 15s and give up after 4 missed replies, so a dead
// route fails the transfer within about a minute instead of hanging.
var rsyncSSHLivenessOptions = []string{
	"-o", "ConnectTimeout=30",
	"-o", "ServerAliveInterval=15",
	"-o", "ServerAliveCountMax=4",
}

// rsyncOpenSSHBase is the ssh command prefix (binary, config isolation, port)
// shared by the rsync transport and its first-registration probe, so both take
// the same route (including ProxyJump/ProxyCommand from ~/.ssh/config).
func rsyncOpenSSHBase(disableUserConfig bool, port int) []string {
	parts := []string{"ssh"}
	if disableUserConfig {
		// Do not consult the account's implicit ~/.ssh/config while the
		// confined process is granted only bounded runtime-read exceptions.
		parts = append(parts, "-F", "/dev/null")
	}
	return append(parts, "-p", strconv.Itoa(port))
}

func rsyncSSHRuntimeReadPaths(parts []string) []string {
	paths := make([]string, 0, 4)
	seen := make(map[string]struct{}, 4)
	appendPath := func(raw string) {
		path := filepath.Clean(strings.TrimSpace(raw))
		if path == "" || path == "." || path == "/dev/null" || !filepath.IsAbs(path) {
			return
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	appendFile := func(raw string) {
		appendPath(raw)
	}
	for index := 0; index < len(parts); index++ {
		switch parts[index] {
		case "-i":
			if index+1 < len(parts) {
				appendFile(parts[index+1])
				index++
			}
		case "-o":
			if index+1 < len(parts) {
				option := parts[index+1]
				if value, ok := strings.CutPrefix(option, "UserKnownHostsFile="); ok {
					appendFile(value)
				}
				index++
			}
		}
	}
	return paths
}

// ShellEscape 对 shell 参数进行转义，防止命令注入（导出供其他包使用）。
func ShellEscape(s string) string {
	// 使用单引号包裹，并转义内部的单引号
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func splitProgressTokens(data []byte, atEOF bool) (advance int, token []byte, err error) {
	start := 0
	for start < len(data) && (data[start] == '\r' || data[start] == '\n') {
		start += 1
	}
	if start > 0 {
		if start == len(data) && !atEOF {
			return start, nil, nil
		}
		data = data[start:]
		advance += start
	}
	for index, value := range data {
		if value == '\r' || value == '\n' {
			if index == 0 {
				return advance + 1, nil, nil
			}
			return advance + index + 1, data[:index], nil
		}
	}
	if atEOF && len(data) > 0 {
		return advance + len(data), data, nil
	}
	return advance, nil, nil
}

func parseProgressSample(message string) (ProgressSample, bool) {
	normalized := strings.TrimSpace(message)
	matches := progressLinePattern.FindStringSubmatch(normalized)
	if len(matches) != 4 {
		return ProgressSample{}, false
	}
	percent, err := strconv.Atoi(matches[1])
	if err != nil {
		return ProgressSample{}, false
	}
	throughputMbps, ok := parseThroughputMbps(matches[2], matches[3])
	if !ok {
		return ProgressSample{}, false
	}
	return ProgressSample{
		ObservedAt:     time.Now().UTC(),
		ThroughputMbps: throughputMbps,
		Percent:        percent,
	}, true
}

func parseThroughputMbps(valueField string, unitField string) (float64, bool) {
	value, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(valueField), ",", ""), 64)
	if err != nil {
		return 0, false
	}
	multiplier := 1.0
	switch strings.ToLower(strings.TrimSpace(unitField)) {
	case "k":
		multiplier = 1_000
	case "m":
		multiplier = 1_000_000
	case "g":
		multiplier = 1_000_000_000
	case "t":
		multiplier = 1_000_000_000_000
	}
	bytesPerSecond := value * multiplier
	return bytesPerSecond * 8 / 1_000_000, true
}

// resolveBwLimit 解析任务关联策略的带宽限制（Mbps）。
// 优先使用 BandwidthSchedule 时间段规则，其次使用 BwLimit 静态限制。
// 返回 0 表示不限速。
func resolveBwLimit(task model.Task) int {
	if task.Policy == nil {
		return 0
	}
	if task.Policy.BandwidthSchedule != "" {
		if limit := bandwidth.ResolveLimit(task.Policy.BandwidthSchedule, time.Now()); limit > 0 {
			return limit
		}
	}
	return task.Policy.BwLimit
}

func EnsureLocalTargetReady(target string) error {
	dir := strings.TrimSpace(target)
	if dir == "" {
		return fmt.Errorf("目标路径不能为空")
	}
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return err
	}
	if len(policy.TargetRoots) > 0 {
		if err := policy.ValidateTarget(dir, "rsync_target"); err != nil {
			return err
		}
		// The confined child owns destination creation. Creating or probing
		// here would bypass the target filesystem boundary and reintroduce a
		// check-then-use race.
		return nil
	}

	cleanPath := filepath.Clean(dir)
	if info, err := os.Stat(cleanPath); err == nil {
		if !info.IsDir() {
			cleanPath = filepath.Dir(cleanPath)
		}
	} else {
		cleanPath = filepath.Dir(cleanPath)
	}
	if cleanPath == "." || cleanPath == "" {
		cleanPath = "/tmp"
	}

	if err := os.MkdirAll(cleanPath, 0o755); err != nil {
		return fmt.Errorf("目标目录不可用，请检查路径是否正确")
	}

	probe, err := os.CreateTemp(cleanPath, ".xirang-rsync-write-check-*")
	if err != nil {
		return fmt.Errorf("目标目录不可写，请检查权限")
	}
	probePath := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probePath)

	minFreeGB, err := readIntEnvWithDefault("RSYNC_MIN_FREE_GB", 0)
	if err != nil {
		return err
	}
	if minFreeGB <= 0 {
		return nil
	}

	var stat syscall.Statfs_t
	if err := syscall.Statfs(cleanPath, &stat); err != nil {
		return fmt.Errorf("读取目标目录磁盘信息失败")
	}
	freeBytes := uint64(stat.Bavail) * uint64(stat.Bsize)
	freeGB := int(freeBytes / (1024 * 1024 * 1024))
	if freeGB < minFreeGB {
		return fmt.Errorf("目标目录可用空间不足，当前 %dGB，要求至少 %dGB", freeGB, minFreeGB)
	}
	return nil
}

func readIntEnvWithDefault(key string, defaultValue int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return defaultValue, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s 必须是整数", key)
	}
	if value < 0 {
		return 0, fmt.Errorf("%s 不能为负数", key)
	}
	return value, nil
}

func resolveNodePrivateKeyForPurpose(node model.Node, purpose string) (string, string, sshutil.ResolvedCredential, error) {
	return sshutil.ResolveKeyContentForPurpose(node, nil, purpose)
}

func writeRsyncCredentialAudit(ctx context.Context, node model.Node, credential sshutil.ResolvedCredential, outcome string, stage string, err error) {
	writeRsyncCredentialAuditForPurpose(ctx, node, credential, sshutil.PurposeTaskBackup, outcome, stage, err)
}

func writeRsyncCredentialAuditForPurpose(
	ctx context.Context,
	node model.Node,
	credential sshutil.ResolvedCredential,
	purpose string,
	outcome string,
	stage string,
	err error,
) {
	if _, ok := credentialaudit.RuntimeEvent(ctx); !ok {
		return
	}
	event := credentialaudit.Event{
		Action:           "task.credential.use",
		Purpose:          purpose,
		CredentialKind:   credential.Kind,
		CredentialSource: credential.Source,
		SSHKeyID:         credential.KeyID,
		NodeID:           credentialaudit.PtrUint(node.ID),
		Outcome:          outcome,
		Metadata: map[string]any{
			"stage":     stage,
			"auth_type": strings.ToLower(strings.TrimSpace(node.AuthType)),
		},
	}
	if strings.TrimSpace(credential.Provider) != "" {
		event.Metadata["provider"] = credential.Provider
	}
	if event.CredentialKind == "" {
		event.CredentialKind = "unknown"
	}
	if event.CredentialSource == "" {
		event.CredentialSource = "unknown"
	}
	if err != nil {
		event.ErrorMessage = runtimeCredentialAuditSafeError(stage, err)
	}
	if writeErr := credentialaudit.WriteRuntime(ctx, event); writeErr != nil {
		logger.Module("credential_audit").Warn().Err(writeErr).
			Str("action", event.Action).
			Str("purpose", event.Purpose).
			Msg("rsync 凭据审计事件写入失败")
	}
}

func AsExitError(err error, target **exec.ExitError) bool {
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		return false
	}
	*target = exitErr
	return true
}

// ensureRemoteTargetReady 通过 SSH 检查远程目标路径是否存在且有足够磁盘空间。
func EnsureRemoteTargetReady(ctx context.Context, node model.Node, targetPath string) error {
	return EnsureRemoteTargetReadyForPurpose(ctx, node, targetPath, sshutil.PurposeTaskRestore)
}

func EnsureRemoteTargetReadyForPurpose(ctx context.Context, node model.Node, targetPath string, purpose string) error {
	if strings.TrimSpace(node.Host) == "" {
		return fmt.Errorf("节点地址不能为空")
	}
	targetPath = strings.TrimSpace(targetPath)
	if targetPath == "" {
		return fmt.Errorf("目标路径不能为空")
	}
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return err
	}
	restricted := len(policy.TargetRoots) > 0
	if restricted {
		if err := policy.ValidateTarget(targetPath, "rsync_target"); err != nil {
			return err
		}
	}

	client, err := DialSSHForNodePurpose(ctx, node, purpose)
	if err != nil {
		return fmt.Errorf("SSH 连接失败: %w", err)
	}
	defer client.Close() //nolint:errcheck // close error not actionable on deferred cleanup

	sudoPrefix := ""
	if NeedsSudo(node) {
		sudoPrefix = "sudo "
	}
	spacePath := targetPath
	var checkCmd string
	if restricted {
		// Do not create the destination here. The remote confined helper pins
		// and creates it under the configured target root, closing the
		// check-then-use race this readiness probe used to introduce.
		root := policy.TargetRoots[0]
		checkCmd = fmt.Sprintf("%stest -d %s", sudoPrefix, ShellEscape(root))
		spacePath = root
	} else {
		quoted := ShellEscape(targetPath)
		checkCmd = fmt.Sprintf("%stest -d %s || %smkdir -p %s", sudoPrefix, quoted, sudoPrefix, quoted)
	}
	session, err := client.NewSession()
	if err != nil {
		return fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	if err := session.Run(checkCmd); err != nil {
		_ = session.Close()
		return fmt.Errorf("目标路径不可用: %w", err)
	}
	_ = session.Close()

	minFreeGB, err := readIntEnvWithDefault("RSYNC_MIN_FREE_GB", 0)
	if err != nil {
		return err
	}
	if minFreeGB > 0 {
		spaceCmd := fmt.Sprintf("df -BG %s | tail -1 | awk '{print $4}' | sed 's/G//'", ShellEscape(spacePath))
		session2, err := client.NewSession()
		if err != nil {
			return fmt.Errorf("创建 SSH 会话失败: %w", err)
		}
		output, err := session2.Output(spaceCmd)
		_ = session2.Close()
		if err != nil {
			return fmt.Errorf("读取目标目录磁盘信息失败: %w", err)
		}
		freeGB, err := strconv.Atoi(strings.TrimSpace(string(output)))
		if err != nil {
			return fmt.Errorf("解析磁盘空间失败")
		}
		if freeGB < minFreeGB {
			return fmt.Errorf("目标目录可用空间不足，当前 %dGB，要求至少 %dGB", freeGB, minFreeGB)
		}
	}

	return nil
}
