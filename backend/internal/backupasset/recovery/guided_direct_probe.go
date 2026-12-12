package recovery

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/fileaccess"
	"xirang/backend/internal/util"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"gorm.io/gorm"
)

// The script only reads metadata. Descriptor 3 pins the parent throughout the
// check; fdinfo supplies the same Linux mount ID used by the publication helper.
const guidedDirectProbeScript = `set -eu
export LC_ALL=C
parent=$1
leaf=$2
absent=$3
uid=$(id -u)
check_ancestry() {
  p=$parent
  while :; do
    [ ! -L "$p" ] && [ -d "$p" ] || exit 1
    meta=$(stat -c '%u %a' -- "$p") || exit 1
    owner=${meta%% *}; mode=${meta#* }
    [ "$owner" = 0 ] || [ "$owner" = "$uid" ] || exit 1
    case "$mode" in
      *[2367][0-7]|*[0-7][2367])
        case "$mode" in [1357][0-7][0-7][0-7]) [ "$owner" = 0 ] && [ "$p" != "$parent" ] || exit 1;; *) exit 1;; esac;;
    esac
    [ "$p" = / ] && break
    p=${p%/*}; [ -n "$p" ] || p=/
  done
}
check_ancestry
[ -w "$parent" ] && [ -x "$parent" ] || exit 1
exec 3< "$parent"
held=$(stat -Lc '%d %i' /proc/self/fd/3) || exit 1
mount=$(awk '$1 == "mnt_id:" { print $2; found=1 } END { if (!found) exit 1 }' /proc/self/fdinfo/3) || exit 1
leafid='0 0'; leafmount=0; exists=0
if [ -e "/proc/self/fd/3/$leaf" ] || [ -L "/proc/self/fd/3/$leaf" ]; then
  [ "$absent" = 0 ] && [ ! -L "/proc/self/fd/3/$leaf" ] && [ -d "/proc/self/fd/3/$leaf" ] || exit 42
  exec 5< "/proc/self/fd/3/$leaf"
  leafid=$(stat -Lc '%d %i' /proc/self/fd/5) || exit 1
  leafmount=$(awk '$1 == "mnt_id:" { print $2; found=1 } END { if (!found) exit 1 }' /proc/self/fdinfo/5) || exit 1
  [ "$(stat -c '%d %i' -- "/proc/self/fd/3/$leaf")" = "$leafid" ] || exit 42
  exists=1
fi
blocks=$(df -Pk /proc/self/fd/3 | awk 'NR == 2 { print $4; found=1 } END { if (!found) exit 1 }') || exit 1
fs=$(stat -f -L -c '%t %c %d' /proc/self/fd/3) || exit 1
check_ancestry
exec 4< "$parent"
[ "$(stat -Lc '%d %i' /proc/self/fd/4)" = "$held" ] || exit 1
[ "$(awk '$1 == "mnt_id:" { print $2; found=1 } END { if (!found) exit 1 }' /proc/self/fdinfo/4)" = "$mount" ] || exit 1
[ -w "$parent" ] && [ -x "$parent" ] || exit 1
if [ "$exists" = 1 ]; then
  [ ! -L "/proc/self/fd/3/$leaf" ] && [ -d "/proc/self/fd/3/$leaf" ] || exit 42
  exec 6< "/proc/self/fd/3/$leaf"
  [ "$(stat -c '%d %i' -- "/proc/self/fd/3/$leaf")" = "$leafid" ] || exit 42
  [ "$(stat -Lc '%d %i' /proc/self/fd/6)" = "$leafid" ] || exit 42
  [ "$(awk '$1 == "mnt_id:" { print $2; found=1 } END { if (!found) exit 1 }' /proc/self/fdinfo/6)" = "$leafmount" ] || exit 42
else
  [ ! -e "/proc/self/fd/3/$leaf" ] && [ ! -L "/proc/self/fd/3/$leaf" ] || exit 42
fi
printf '%s %s %s %s %s %s\n' "$held" "$mount" "$blocks" "$fs" "$leafid" "$leafmount"
`

func guidedShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

type guidedBoundedOutput struct{ bytes.Buffer }

func (output *guidedBoundedOutput) Write(p []byte) (int, error) {
	if len(p) > 256-output.Len() {
		return 0, io.ErrShortWrite
	}
	return output.Buffer.Write(p)
}

type guidedLimitedDiscard struct{ count int }

func (discard *guidedLimitedDiscard) Write(p []byte) (int, error) {
	if len(p) > 256-discard.count {
		return 0, io.ErrShortWrite
	}
	discard.count += len(p)
	return len(p), nil
}

// probeGuidedDirectSSH never writes remotely and returns only bounded numeric
// evidence, never the command, path, stderr, or remote diagnostic text.
func probeGuidedDirectSSH(ctx context.Context, client *ssh.Client, parent, leaf string, requireAbsent bool) (recoverytarget.Identity, uint64, uint64, error) {
	return probeGuidedDirectSSHEvidence(ctx, client, parent, leaf, requireAbsent, nil)
}

func probeGuidedDirectSSHEvidence(ctx context.Context, client *ssh.Client, parent, leaf string, requireAbsent bool, leafIdentity *recoverytarget.Identity) (recoverytarget.Identity, uint64, uint64, error) {
	var zero recoverytarget.Identity
	parsedParent, parsedLeaf, ok := splitGuidedAbsoluteDestination(parent + "/" + leaf)
	if !ok || parent == "/" || parsedParent != parent || parsedLeaf != leaf || client == nil {
		return zero, 0, 0, ErrRecoveryTargetUnavailable
	}
	session, err := client.NewSession()
	if err != nil {
		return zero, 0, 0, diagnosePreflightFailure(ctx, "", "ssh_session", err, ErrRecoveryTargetUnavailable)
	}
	defer func() { _ = session.Close() }()
	var output guidedBoundedOutput
	session.Stdout, session.Stderr = &output, &guidedLimitedDiscard{}
	absent := "0"
	if requireAbsent {
		absent = "1"
	}
	command := "sh -c " + guidedShellQuote(guidedDirectProbeScript) + " sh " + guidedShellQuote(parent) + " " + guidedShellQuote(leaf) + " " + absent
	if err := session.Start(command); err != nil {
		return zero, 0, 0, diagnosePreflightFailure(ctx, "", "target_probe", err, ErrRecoveryTargetUnavailable)
	}
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	select {
	case <-ctx.Done():
		_ = session.Close()
		return zero, 0, 0, diagnosePreflightFailure(ctx, "", "", ctx.Err(), ErrRecoveryTargetUnavailable)
	case err = <-done:
		if err != nil {
			var exitErr *ssh.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitStatus() == 42 {
				return zero, 0, 0, ErrRecoveryTargetChanged
			}
			return zero, 0, 0, diagnosePreflightFailure(ctx, "", "target_probe", err, ErrRecoveryTargetUnavailable)
		}
	}
	return parseGuidedDirectProbeOutput(output.String(), requireAbsent, leafIdentity)
}

func parseGuidedDirectProbeOutput(output string, requireAbsent bool, leafIdentity *recoverytarget.Identity) (recoverytarget.Identity, uint64, uint64, error) {
	var zero recoverytarget.Identity
	parts := strings.Fields(output)
	if len(parts) != 10 {
		return zero, 0, 0, ErrRecoveryTargetUnavailable
	}
	var numbers [10]uint64
	for i, part := range parts {
		base := 10
		if i == 4 {
			base = 16
		}
		value, err := strconv.ParseUint(part, base, 64)
		if err != nil {
			return zero, 0, 0, ErrRecoveryTargetUnavailable
		}
		numbers[i] = value
	}
	if numbers[1] == 0 || numbers[2] == 0 || numbers[3] > math.MaxUint64/1024 {
		return zero, 0, 0, ErrRecoveryTargetUnavailable
	}
	if (numbers[8] == 0) != (numbers[9] == 0) || (numbers[8] == 0 && numbers[7] != 0) || (requireAbsent && numbers[8] != 0) {
		return zero, 0, 0, ErrRecoveryTargetUnavailable
	}
	if leafIdentity != nil {
		*leafIdentity = recoverytarget.Identity{Device: numbers[7], Inode: numbers[8], MountID: numbers[9]}
	}
	freeInodes := numbers[6]
	// Btrfs reports no fixed inode pool; zero/zero does not mean exhaustion.
	if numbers[4] == 0x9123683e && numbers[5] == 0 && freeInodes == 0 {
		freeInodes = math.MaxInt64
	}
	return recoverytarget.Identity{Device: numbers[0], Inode: numbers[1], MountID: numbers[2]}, numbers[3] * 1024, freeInodes, nil
}

func dialGuidedDirectSSHWithIdentity(ctx context.Context, candidate guidedCredentialCandidate) (*ssh.Client, string, error) {
	node := candidate.node
	if node.ID == 0 || node.Archived || strings.TrimSpace(node.Host) == "" || strings.TrimSpace(node.Username) == "" || len(candidate.auth) == 0 {
		return nil, "", ErrRecoveryTargetUnavailable
	}
	knownHostsPath, err := util.ExpandHomePath(strings.TrimSpace(util.GetEnvOrDefault("SSH_KNOWN_HOSTS_PATH", "~/.ssh/known_hosts")))
	if err != nil || strings.TrimSpace(knownHostsPath) == "" {
		return nil, "", ErrRecoveryTargetUnavailable
	}
	verifier, err := newRecoverySourceStrictKnownHostVerifier(knownHostsPath)
	if err != nil || verifier == nil {
		return nil, "", ErrRecoveryTargetUnavailable
	}
	port := node.Port
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		return nil, "", ErrRecoveryTargetUnavailable
	}
	endpoint := net.JoinHostPort(strings.TrimSpace(node.Host), strconv.Itoa(port))
	callback := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if err := verifier.Verify(hostname, remote, key); err != nil {
			return ErrRecoveryTargetUnavailable
		}
		if candidate.planID != "" {
			identity, ok := recoverySourceAuthenticatedNodeIdentity(verifier.Proof(), node.ID, endpoint)
			if !ok || guidedDirectRootRevision(candidate.rootLocatorDigest, candidate.parentIdentity, identity) != candidate.rootRevision {
				return ErrRecoveryTargetChanged
			}
		}
		return nil
	}
	client, err := dialGuidedCredential(ctx, candidate, callback)
	if err != nil || client == nil {
		if client != nil {
			_ = client.Close()
		}
		return nil, "", diagnosePreflightFailure(ctx, "", "ssh_dial", err, ErrRecoveryTargetUnavailable)
	}
	identity, ok := recoverySourceAuthenticatedNodeIdentity(verifier.Proof(), node.ID, endpoint)
	if !ok {
		_ = client.Close()
		return nil, "", ErrRecoveryTargetUnavailable
	}
	return client, identity, nil
}

type guidedDirectObservation struct {
	identity                  recoverytarget.Identity
	filesystemID              uint64
	authenticatedNodeIdentity string
	leafExists                bool
	publishedIdentity         recoverytarget.Identity
	freeBytes, freeInodes     uint64
}

func observeGuidedDirectTarget(ctx context.Context, candidate guidedCredentialCandidate, parent, leaf string) (guidedDirectObservation, error) {
	return observeGuidedDirectTargetWithLeafPolicy(ctx, candidate, parent, leaf, true)
}

// The caller must verify exact durable job and payload or receipt provenance.
func observePublishedGuidedDirectTarget(ctx context.Context, candidate guidedCredentialCandidate, parent, leaf string) (guidedDirectObservation, error) {
	return observeGuidedDirectTargetWithLeafPolicy(ctx, candidate, parent, leaf, false)
}

func observeGuidedDirectTargetWithLeafPolicy(ctx context.Context, candidate guidedCredentialCandidate, parent, leaf string, requireAbsent bool) (guidedDirectObservation, error) {
	var zero guidedDirectObservation
	client, authenticated, shared, err := acquireGuidedSSH(ctx, candidate)
	if err != nil {
		return zero, err
	}
	if !shared {
		defer func() { _ = client.Close() }()
	}
	node := candidate.node
	stop := make(chan struct{})
	watchDone := make(chan struct{})
	defer func() {
		close(stop)
		<-watchDone
	}()
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = client.Close()
		case <-stop:
		}
	}()
	sftpClient, err := sftp.NewClient(client)
	if err != nil || sftpClient == nil {
		if err != nil {
			guidedNetworkError(ctx, err)
		}
		if sftpClient != nil {
			_ = sftpClient.Close()
		}
		if shared && evictClosedGuidedSSH(ctx, client) {
			if candidate.db == nil {
				return zero, ErrRecoveryTargetUnavailable
			}
			if err := candidate.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				return candidate.revalidateTx(ctx, tx, time.Now().UTC())
			}); err != nil {
				return zero, recoveryTargetUnavailableForContext(ctx)
			}
			return observeGuidedDirectTargetWithLeafPolicy(context.WithValue(ctx, guidedTransportRetryKey{}, true), candidate, parent, leaf, requireAbsent)
		}
		return zero, diagnosePreflightFailure(ctx, "", "sftp_init", err, ErrRecoveryTargetUnavailable)
	}
	defer func() { _ = sftpClient.Close() }()
	base, backup := strings.TrimSpace(node.BasePath), strings.TrimSpace(node.BackupDir)
	backupBase := base
	if backup != "" && !strings.HasPrefix(backup, "/") && backupBase == "" {
		backupBase, err = sftpClient.RealPath(".")
		if err != nil || !strings.HasPrefix(backupBase, "/") || path.Clean(backupBase) != backupBase {
			return zero, diagnosePreflightFailure(ctx, "", "target_state", err, ErrRecoveryTargetUnavailable)
		}
	}
	if backup != "" && !strings.HasPrefix(backup, "/") {
		backup = path.Join(backupBase, backup)
	}
	protectedBase := base
	if protectedBase == "/" {
		protectedBase = ""
	}
	protectedPaths := []string{protectedBase, backup}
	for _, protected := range protectedPaths {
		if protected != "" && (fileaccess.Contains(protected, parent) || fileaccess.Contains(parent, protected)) {
			return zero, diagnosePreflightFailure(ctx, "", "target_state", nil, ErrRecoveryTargetUnavailable)
		}
	}
	var protectedSafe [2]bool
	var protectedChecks sync.WaitGroup
	for i, protected := range protectedPaths {
		if protected == "" {
			protectedSafe[i] = true
			continue
		}
		protectedChecks.Add(1)
		go func(i int, value string) {
			defer protectedChecks.Done()
			protectedSafe[i] = guidedProtectedPathSafe(ctx, sftpClient, value)
		}(i, protected)
	}
	protectedChecks.Wait()
	if !protectedSafe[0] || !protectedSafe[1] {
		return zero, diagnosePreflightFailure(ctx, "", "target_state", nil, ErrRecoveryTargetUnavailable)
	}
	var firstLeaf, secondLeaf recoverytarget.Identity
	identity, _, _, err := probeGuidedDirectSSHEvidence(ctx, client, parent, leaf, requireAbsent, &firstLeaf)
	if err != nil {
		return zero, err
	}
	vfs, err := sftpClient.StatVFS(parent)
	if err != nil || vfs == nil || vfs.Fsid == 0 {
		return zero, diagnosePreflightFailure(ctx, "", "sftp_statvfs", err, ErrRecoveryTargetUnavailable)
	}
	confirmed, freeBytes, freeInodes, err := probeGuidedDirectSSHEvidence(ctx, client, parent, leaf, requireAbsent, &secondLeaf)
	if err != nil {
		return zero, err
	}
	if identity != confirmed || firstLeaf != secondLeaf {
		return zero, ErrRecoveryTargetChanged
	}
	return guidedDirectObservation{identity: identity, filesystemID: vfs.Fsid, authenticatedNodeIdentity: authenticated, freeBytes: freeBytes, freeInodes: freeInodes, leafExists: firstLeaf.Inode != 0, publishedIdentity: firstLeaf}, nil
}

// A fresh node may not have created its configured backup directory yet.
// Existing components must still be canonical, so a symlink cannot hide an
// overlap; once a component is absent, all remaining components are absent.
func guidedProtectedPathSafe(ctx context.Context, client recoveryEligibilityTargetSFTP, value string) bool {
	prefixes, ok := recoveryAbsolutePathPrefixes(value)
	if !ok {
		return false
	}
	for _, prefix := range prefixes {
		if ctx.Err() != nil {
			return false
		}
		info, err := client.Lstat(prefix)
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		if err != nil || info == nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		canonical, err := client.RealPath(prefix)
		if err != nil || canonical != prefix {
			return false
		}
	}
	return true
}

// Each component is checked before the next is touched. The final marker is
// emitted only after all checks, so partial or malformed output is rejected.
const guidedDirectDirectoryScript = `set -eu
export LC_ALL=C
base=$1
rest=$2
checks=$3
p=$base
while :; do
  check=${checks%%,*}
  case "$checks" in *,*) checks=${checks#*,};; *) checks=;; esac
  if [ "$check" != - ]; then
    if ! raw=$(stat -c '%f' -- "$p"); then
      if [ ! -e "$p" ] && [ ! -L "$p" ]; then exit 42; fi
      exit 1
    fi
    case "$raw" in ''|*[!0123456789abcdefABCDEF]*) exit 1;; esac
    n=$((0x$raw))
    [ $((n & 61440)) -eq 16384 ] || exit 42
    case "$check" in
      any|private|e*|p*) ;;
      *) exit 1;;
    esac
    case "$check" in private|p*) [ $((n & 511)) -eq 448 ] || exit 42;; esac
    physical=$(CDPATH= cd -P "$p" && printf '%sX' "$PWD") || exit 1
    [ "$physical" = "${p}X" ] || exit 42
    case "$check" in private) :;; e*|p*) expected=${check#?}; [ $((n & 4095)) -eq "$((0$expected))" ] || exit 42;; esac
  fi
  if [ -z "$rest" ]; then
    [ -z "$checks" ] || exit 1
    break
  fi
  [ -n "$checks" ] || exit 1
  part=${rest%%/*}
  case "$rest" in */*) rest=${rest#*/};; *) rest=;; esac
  if [ "$p" = / ]; then p=/$part; else p=$p/$part; fi
done
printf 'ok\n'
`

func runGuidedDirectDirectoryProbe(client *ssh.Client, base, relative string, checks []string) error {
	if client == nil || base == "" || len(base) > 4096 || len(relative) > 8192 ||
		len(checks) == 0 || len(checks) > 4098 {
		return ErrRecoveryTargetUnavailable
	}
	session, err := client.NewSession()
	if err != nil {
		return ErrRecoveryTargetUnavailable
	}
	defer func() { _ = session.Close() }()
	var output guidedBoundedOutput
	session.Stdout, session.Stderr = &output, &guidedLimitedDiscard{}
	command := "sh -c " + guidedShellQuote(guidedDirectDirectoryScript) + " sh " +
		guidedShellQuote(base) + " " + guidedShellQuote(relative) + " " + guidedShellQuote(strings.Join(checks, ","))
	if err := session.Start(command); err != nil {
		return ErrRecoveryTargetUnavailable
	}
	if err := session.Wait(); err != nil {
		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitStatus() == 42 {
			return ErrRecoveryTargetChanged
		}
		return ErrRecoveryTargetUnavailable
	}
	if output.String() != "ok\n" {
		return ErrRecoveryTargetUnavailable
	}
	return nil
}
