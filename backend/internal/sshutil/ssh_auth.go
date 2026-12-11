package sshutil

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/util"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"gorm.io/gorm"
)

var knownHostsWriteMu sync.Mutex

// ResolveKeyContentForPurpose resolves private key content and enforces managed
// SSHKey least-privilege metadata when the key comes from ssh_keys.
func ResolveKeyContentForPurpose(node model.Node, db *gorm.DB, purpose string) (string, string, ResolvedCredential, error) {
	return DefaultCredentialProvider().ResolveKeyContentForPurpose(node, db, purpose)
}

func BuildSSHAuthForPurpose(node model.Node, db *gorm.DB, purpose string) ([]ssh.AuthMethod, ResolvedCredential, error) {
	return BuildSSHAuthWithCredential(node, db, purpose)
}

func BuildSSHAuthWithKeyForPurpose(node model.Node, db *gorm.DB, purpose string) ([]ssh.AuthMethod, string, ResolvedCredential, error) {
	return DefaultCredentialProvider().BuildSSHAuthWithKeyForPurpose(node, db, purpose)
}

func BuildSSHAuthWithCredential(node model.Node, db *gorm.DB, purpose string) ([]ssh.AuthMethod, ResolvedCredential, error) {
	authMethods, _, credential, err := BuildSSHAuthWithKeyForPurpose(node, db, purpose)
	return authMethods, credential, err
}

func markSSHKeyLastUsed(db *gorm.DB, credential ResolvedCredential) {
	if db == nil || credential.KeyID == nil {
		return
	}
	now := time.Now().UTC()
	_ = db.Model(&model.SSHKey{}).Where("id = ?", *credential.KeyID).UpdateColumn("last_used_at", now).Error
}

func credentialFromSSHKey(nodeSSHKeyID *uint, keyID uint) ResolvedCredential {
	resolvedID := keyID
	if nodeSSHKeyID != nil && *nodeSSHKeyID != 0 {
		resolvedID = *nodeSSHKeyID
	}
	return ResolvedCredential{Kind: "ssh_key", Source: fmt.Sprintf("ssh_key_id=%d", resolvedID), Provider: CredentialProviderLocal, KeyID: &resolvedID}
}

// AutoAcceptNewHostsSettingKey is the dynamic setting controlling whether
// unknown SSH host keys are appended to known_hosts on first connection.
const AutoAcceptNewHostsSettingKey = "ssh.auto_accept_new_hosts"

var autoAcceptNewHostsSource atomic.Pointer[func() string]

// SetAutoAcceptNewHostsSource installs the effective-value reader
// (settings.Service.GetEffective) at startup; nil restores env fallback.
func SetAutoAcceptNewHostsSource(source func() string) {
	if source == nil {
		autoAcceptNewHostsSource.Store(nil)
		return
	}
	autoAcceptNewHostsSource.Store(&source)
}

// AutoAcceptNewHosts parses the effective ssh.auto_accept_new_hosts value
// (DB > SSH_AUTO_ACCEPT_NEW_HOSTS > false). Empty means false.
func AutoAcceptNewHosts() (bool, error) {
	var raw string
	if source := autoAcceptNewHostsSource.Load(); source != nil {
		raw = (*source)()
	} else {
		raw = os.Getenv("SSH_AUTO_ACCEPT_NEW_HOSTS")
	}
	return ParseAutoAcceptNewHosts(raw)
}

// ParseAutoAcceptNewHosts parses a raw ssh.auto_accept_new_hosts value.
func ParseAutoAcceptNewHosts(raw string) (bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false, nil
	}
	value, err := strconv.ParseBool(trimmed)
	if err != nil {
		return false, errors.New("SSH 自动接受未知主机密钥配置值无效")
	}
	return value, nil
}

// HostKeyErrorKind classifies a rejected SSH host key.
type HostKeyErrorKind string

const (
	HostKeyUnknown  HostKeyErrorKind = "unknown"
	HostKeyMismatch HostKeyErrorKind = "mismatch"
)

// HostKeyError reports a host key rejected by known_hosts verification. Its
// message never contains the host name or address.
type HostKeyError struct {
	Kind HostKeyErrorKind
	Key  ssh.PublicKey
}

func (e *HostKeyError) Error() string {
	if e.Kind == HostKeyMismatch {
		return "主机密钥与 known_hosts 记录不一致，已拒绝连接：请先核实服务器是否重装或存在中间人攻击，确认可信后由管理员更新 known_hosts"
	}
	return "未知主机密钥被拒绝：请在节点页「测试连接」中核对并信任主机指纹，或由管理员在 系统设置 → 安全 中开启“自动接受新主机密钥”"
}

// Algorithm returns the presented host key algorithm.
func (e *HostKeyError) Algorithm() string {
	if e.Key == nil {
		return ""
	}
	return e.Key.Type()
}

// Fingerprint returns the presented host key SHA256 fingerprint.
func (e *HostKeyError) Fingerprint() string {
	if e.Key == nil {
		return ""
	}
	return ssh.FingerprintSHA256(e.Key)
}

// knownHostsPathFromEnv resolves SSH_KNOWN_HOSTS_PATH without touching disk.
func knownHostsPathFromEnv() (string, error) {
	rawPath := strings.TrimSpace(util.GetEnvOrDefault("SSH_KNOWN_HOSTS_PATH", "~/.ssh/known_hosts"))
	knownHostsPath, err := util.ExpandHomePath(rawPath)
	if err != nil {
		return "", fmt.Errorf("解析 SSH_KNOWN_HOSTS_PATH 失败")
	}
	if strings.TrimSpace(knownHostsPath) == "" {
		return "", fmt.Errorf("SSH_KNOWN_HOSTS_PATH 不能为空")
	}
	return knownHostsPath, nil
}

// resolveKnownHostsPath resolves SSH_KNOWN_HOSTS_PATH and ensures the file exists.
func resolveKnownHostsPath() (string, error) {
	knownHostsPath, err := knownHostsPathFromEnv()
	if err != nil {
		return "", err
	}
	if err := ensureKnownHostsFile(knownHostsPath); err != nil {
		return "", fmt.Errorf("准备 known_hosts 失败")
	}
	return knownHostsPath, nil
}

// knownHostsLookupKey is an all-zero Ed25519 key that never matches a real
// record; checking it yields the KeyError listing every key recorded for a host.
var knownHostsLookupKey = func() ssh.PublicKey {
	key, err := ssh.NewPublicKey(ed25519.PublicKey(make([]byte, ed25519.PublicKeySize)))
	if err != nil {
		panic(err)
	}
	return key
}()

// HostKeyAlgorithmsForAddress returns a ClientConfig.HostKeyAlgorithms list
// that prefers the key types already recorded in known_hosts for address and
// then offers every other algorithm, mirroring OpenSSH. Without it, a server
// offering several host keys negotiates Go's default (ECDSA first) and a host
// recorded with, e.g., its Ed25519 key would be reported as a mismatch. A
// matching @cert-authority record keeps certificate algorithms first (a CA's
// own key type says nothing about the server's raw key). It returns nil (Go
// defaults) when strict checking is off or the host has no record.
func HostKeyAlgorithmsForAddress(address string) []string {
	strictHostCheck, err := util.ReadBoolEnv("SSH_STRICT_HOST_KEY_CHECKING", true)
	if err != nil || !strictHostCheck {
		return nil
	}
	return hostKeyAlgorithmsForKnownHosts(address)
}

// HostKeyAlgorithmsForRotationAddress returns the algorithm preference derived
// from the existing known_hosts record without consulting global strict-mode
// settings. Rotation installs its own strict, read-only verifier and must
// negotiate the recorded key type even when ordinary dialing is permissive.
func HostKeyAlgorithmsForRotationAddress(address string) []string {
	return hostKeyAlgorithmsForKnownHosts(address)
}

func hostKeyAlgorithmsForKnownHosts(address string) []string {
	knownHostsPath, err := knownHostsPathFromEnv()
	if err != nil {
		return nil
	}
	content, err := os.ReadFile(knownHostsPath)
	if err != nil {
		return nil
	}
	verify, err := knownhosts.New(knownHostsPath)
	if err != nil {
		return nil
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(verify(address, &net.TCPAddr{IP: net.IPv4zero}, knownHostsLookupKey), &keyErr) || len(keyErr.Want) == 0 {
		return nil
	}
	certAuthorityLines := knownHostsCertAuthorityLines(content)
	allAlgorithms := slices.Concat(ssh.SupportedAlgorithms().HostKeys, ssh.InsecureAlgorithms().HostKeys)
	preferred := make([]string, 0, len(allAlgorithms))
	for _, known := range keyErr.Want {
		if certAuthorityLines[known.Line] {
			for _, algorithm := range allAlgorithms {
				if strings.Contains(algorithm, "-cert-") {
					preferred = append(preferred, algorithm)
				}
			}
			continue
		}
		if known.Key.Type() == ssh.KeyAlgoRSA {
			preferred = append(preferred, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA)
			continue
		}
		preferred = append(preferred, known.Key.Type())
	}
	algorithms := make([]string, 0, len(allAlgorithms))
	for _, algorithm := range slices.Concat(preferred, allAlgorithms) {
		if !slices.Contains(algorithms, algorithm) {
			algorithms = append(algorithms, algorithm)
		}
	}
	return algorithms
}

// knownHostsCertAuthorityLines returns the 1-based numbers of @cert-authority
// lines, numbered exactly as knownhosts.KnownKey.Line reports them.
func knownHostsCertAuthorityLines(content []byte) map[int]bool {
	lines := make(map[int]bool)
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		if fields := strings.Fields(scanner.Text()); len(fields) > 0 && fields[0] == "@cert-authority" {
			lines[lineNumber] = true
		}
	}
	return lines
}

// ResolveSSHHostKeyCallback returns the host key callback based on env config
// and the dynamic ssh.auto_accept_new_hosts setting.
func ResolveSSHHostKeyCallback() (ssh.HostKeyCallback, error) {
	return ResolveSSHHostKeyCallbackWithGuard(nil)
}

// KnownHostsWriteGuard runs prepare while holding the caller's identity locks,
// then checks authority before invoking write under those same locks.
type KnownHostsWriteGuard func(prepare, write func() error) error

// ResolveSSHHostKeyCallbackWithGuard serializes automatic acceptance with the
// caller's identity check.
func ResolveSSHHostKeyCallbackWithGuard(guard KnownHostsWriteGuard) (ssh.HostKeyCallback, error) {
	strictHostCheck, err := util.ReadBoolEnv("SSH_STRICT_HOST_KEY_CHECKING", true)
	if err != nil {
		return nil, err
	}
	if !strictHostCheck {
		log.Printf("warn: SSH 主机密钥校验已禁用，建议在生产环境启用 SSH_STRICT_HOST_KEY_CHECKING=true")
		return ssh.InsecureIgnoreHostKey(), nil
	}

	knownHostsPath, err := resolveKnownHostsPath()
	if err != nil {
		return nil, err
	}

	callback, err := knownhosts.New(knownHostsPath)
	if err != nil {
		return nil, fmt.Errorf("加载 known_hosts 失败")
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if callbackErr := callback(hostname, remote, key); callbackErr != nil {
			callbackErr = knownHostVerificationError(knownHostsPath, hostname, remote, key, callbackErr)
			var keyErr *knownhosts.KeyError
			if errors.As(callbackErr, &keyErr) {
				autoAccept, autoAcceptErr := AutoAcceptNewHosts()
				if autoAcceptErr != nil || !autoAccept {
					return &HostKeyError{Kind: HostKeyUnknown, Key: key}
				}
				log.Printf("info: 自动接受未知主机密钥并写入 known_hosts；可在 系统设置 → 安全 中关闭")
				_, recordErr := recordNewKnownHostWithGuard(knownHostsPath, hostname, remote, key, guard)
				if recordErr != nil {
					return recordErr
				}
				refreshedCallback, refreshErr := verifyCurrentKnownHost(hostname, remote, key)
				if refreshErr != nil {
					return refreshErr
				}
				callback = refreshedCallback
				return nil
			}
			var hostKeyErr *HostKeyError
			if errors.As(callbackErr, &hostKeyErr) {
				return hostKeyErr
			}
			return fmt.Errorf("knownhosts: host key verification failed")
		}
		return nil
	}, nil
}

// DialSSH 建立 SSH 连接，支持 context 取消。
func DialSSH(ctx context.Context, addr, user string, auth []ssh.AuthMethod, hostKey ssh.HostKeyCallback) (*ssh.Client, error) {
	return dialSSH(ctx, addr, user, auth, hostKey, HostKeyAlgorithmsForAddress(addr))
}

// DialSSHForRotation uses the strict, read-only known_hosts negotiation
// preference required by SSH key rotation while sharing DialSSH's cancellable
// transport implementation.
func DialSSHForRotation(ctx context.Context, addr, user string, auth []ssh.AuthMethod, hostKey ssh.HostKeyCallback) (*ssh.Client, error) {
	return dialSSH(ctx, addr, user, auth, hostKey, HostKeyAlgorithmsForRotationAddress(addr))
}

func dialSSH(ctx context.Context, addr, user string, auth []ssh.AuthMethod, hostKey ssh.HostKeyCallback, hostKeyAlgorithms []string) (*ssh.Client, error) {
	config := &ssh.ClientConfig{
		User:              user,
		Auth:              auth,
		HostKeyCallback:   hostKey,
		HostKeyAlgorithms: hostKeyAlgorithms,
		Timeout:           5 * time.Second,
	}

	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("SSH 连接失败: %w", err)
	}

	sshConn, chans, reqs, err := newClientConnWithContext(ctx, conn, addr, config)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SSH 握手失败: %w", err)
	}

	return ssh.NewClient(sshConn, chans, reqs), nil
}

func newClientConnWithContext(ctx context.Context, conn net.Conn, addr string, config *ssh.ClientConfig) (ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else if config != nil && config.Timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(config.Timeout))
	}
	gate := &setupCancellation{transportClose: func() { _ = conn.Close() }}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			gate.cancelTransport()
		case <-done:
		}
	}()
	sshConn, channels, requests, err := ssh.NewClientConn(conn, addr, config)
	// Revoke the handshake watchdog before releasing the connection to its
	// caller. A cancellation that claimed first may still be closing conn, so
	// it must never be published as a usable client.
	handoff := gate.disarm()
	close(done)
	ctxErr := ctx.Err()
	if err != nil {
		if ctxErr != nil {
			return nil, nil, nil, ctxErr
		}
		return nil, nil, nil, err
	}
	if !handoff {
		if ctxErr != nil {
			return nil, nil, nil, ctxErr
		}
		return nil, nil, nil, errors.New("SSH handshake cancellation claimed without context error")
	}
	if ctxErr != nil {
		_ = sshConn.Close()
		return nil, nil, nil, ctxErr
	}
	_ = conn.SetDeadline(time.Time{})
	return sshConn, channels, requests, nil
}

func ensureKnownHostsFile(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	return file.Close()
}

func AppendKnownHost(path, hostname string, key ssh.PublicKey) error {
	knownHostsWriteMu.Lock()
	defer knownHostsWriteMu.Unlock()
	return appendKnownHostLocked(path, hostname, key)
}

// recordNewKnownHost re-reads known_hosts while holding the write lock and
// appends key only when the file has no entry for hostname yet, so concurrent
// writers can never record two different keys for the same host. It reports
// alreadyTrusted when the exact key is already recorded and a mismatch
// HostKeyError when a different key is.
func recordNewKnownHost(path, hostname string, remote net.Addr, key ssh.PublicKey) (alreadyTrusted bool, err error) {
	return recordNewKnownHostWithGuard(path, hostname, remote, key, nil)
}

// The file mutex precedes the caller's identity lock, and remains held through
// the conflict check and guarded append. Other mutex holders never acquire DB locks.
func recordNewKnownHostWithGuard(path, hostname string, remote net.Addr, key ssh.PublicKey, guard KnownHostsWriteGuard) (alreadyTrusted bool, err error) {
	knownHostsWriteMu.Lock()
	defer knownHostsWriteMu.Unlock()

	if err := ensureKnownHostsFile(path); err != nil {
		return false, fmt.Errorf("准备 known_hosts 失败")
	}
	var file *os.File
	var initial os.FileInfo
	if guard != nil {
		file, err = os.Open(path)
		if err != nil {
			return false, fmt.Errorf("准备 known_hosts 失败")
		}
		defer file.Close() //nolint:errcheck
		initial, err = file.Stat()
		if err != nil {
			return false, fmt.Errorf("准备 known_hosts 失败")
		}
	}
	verify, err := knownhosts.New(path)
	if err != nil {
		return false, fmt.Errorf("加载 known_hosts 失败")
	}
	verifyErr := verify(hostname, remote, key)
	alreadyTrusted = verifyErr == nil
	if verifyErr != nil {
		verifyErr = knownHostVerificationError(path, hostname, remote, key, verifyErr)
		var keyErr *knownhosts.KeyError
		if !errors.As(verifyErr, &keyErr) {
			var hostKeyErr *HostKeyError
			if errors.As(verifyErr, &hostKeyErr) {
				return false, hostKeyErr
			}
			return false, fmt.Errorf("knownhosts: host key verification failed")
		}
	}
	if guard == nil {
		if !alreadyTrusted {
			if err := appendKnownHostLocked(path, hostname, key); err != nil {
				return false, fmt.Errorf("写入 known_hosts 失败")
			}
			if _, err := verifyCurrentKnownHost(hostname, remote, key); err != nil {
				return false, err
			}
		}
		return alreadyTrusted, nil
	}
	// Prepare the append before taking the identity locks. The preflight checks
	// that both the selected descriptor and the active path match the snapshot.
	var entry string
	if !alreadyTrusted {
		prefix := ""
		if initial.Size() > 0 {
			var last [1]byte
			if _, err := file.ReadAt(last[:], initial.Size()-1); err != nil {
				return false, fmt.Errorf("准备 known_hosts 失败")
			}
			if last[0] != '\n' {
				prefix = "\n"
			}
		}
		entry = prefix + knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key) + "\n"
		file, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return false, fmt.Errorf("准备 known_hosts 失败")
		}
		defer file.Close() //nolint:errcheck
	}
	prepare := func() error {
		currentPath, err := knownHostsPathFromEnv()
		if err != nil {
			return fmt.Errorf("known_hosts 在操作期间发生变化，操作已取消")
		}
		fdInfo, fdErr := file.Stat()
		pathInfo, pathErr := os.Stat(currentPath)
		if fdErr != nil || pathErr != nil || !os.SameFile(initial, fdInfo) || !os.SameFile(initial, pathInfo) ||
			initial.Size() != fdInfo.Size() || initial.Size() != pathInfo.Size() ||
			!initial.ModTime().Equal(fdInfo.ModTime()) || !initial.ModTime().Equal(pathInfo.ModTime()) {
			return fmt.Errorf("known_hosts 在操作期间发生变化，操作已取消")
		}
		return nil
	}
	write := func() error {
		if !alreadyTrusted {
			if _, err := file.WriteString(entry); err != nil {
				return fmt.Errorf("写入 known_hosts 失败")
			}
		}
		return nil
	}
	if err := guard(prepare, write); err != nil {
		return false, err
	}
	if _, err := verifyCurrentKnownHost(hostname, remote, key); err != nil {
		return false, err
	}
	return alreadyTrusted, nil
}

// verifyCurrentKnownHost reloads the configured file without creating it and
// verifies the presented key using the normal known_hosts callback.
func verifyCurrentKnownHost(hostname string, remote net.Addr, key ssh.PublicKey) (ssh.HostKeyCallback, error) {
	path, err := knownHostsPathFromEnv()
	if err != nil {
		return nil, fmt.Errorf("加载 known_hosts 失败")
	}
	verify, err := knownhosts.New(path)
	if err != nil {
		return nil, fmt.Errorf("加载 known_hosts 失败")
	}
	if err := verify(hostname, remote, key); err != nil {
		err = knownHostVerificationError(path, hostname, remote, key, err)
		var hostKeyErr *HostKeyError
		if errors.As(err, &hostKeyErr) {
			return nil, hostKeyErr
		}
		return nil, fmt.Errorf("knownhosts: host key verification failed")
	}
	return verify, nil
}

func appendKnownHostLocked(path, hostname string, key ssh.PublicKey) error {
	if err := ensureKnownHostsFile(path); err != nil {
		return err
	}
	entry := knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key)
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if knownHostEntryExists(content, hostname, key) {
		return nil
	}
	prefix := ""
	if len(content) > 0 && content[len(content)-1] != '\n' {
		prefix = "\n"
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close() //nolint:errcheck
	_, err = file.WriteString(prefix + entry + "\n")
	return err
}

func knownHostEntryExists(content []byte, hostname string, key ssh.PublicKey) bool {
	normalizedHost := knownhosts.Normalize(hostname)
	keyFields := strings.Fields(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))))
	if len(keyFields) < 2 {
		return false
	}

	for _, rawLine := range strings.Split(string(content), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		hosts := strings.Split(fields[0], ",")
		if !slices.Contains(hosts, normalizedHost) {
			continue
		}
		if fields[1] == keyFields[0] && fields[2] == keyFields[1] {
			return true
		}
	}
	return false
}
