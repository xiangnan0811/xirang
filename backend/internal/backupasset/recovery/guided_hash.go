package recovery

import (
	"context"
	"errors"
	"path"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

// The pathname is supplied only as a separately quoted argument. The open
// descriptor pins the object while both its metadata and the directory entry
// are checked around the complete local read. ctime is included so a write
// cannot be hidden merely by restoring mtime.
const guidedLocalHashScript = `set -eu
export LC_ALL=C
command -v sha256sum >/dev/null 2>&1 || exit 77
command -v stat >/dev/null 2>&1 || exit 77
[ -d /proc/self/fd ] || exit 77
file=$1
size=$2
[ ! -L "$file" ] && [ -f "$file" ] || exit 42
before=$(stat -c '%d:%i:%f:%u:%g:%h:%s:%y:%z' -- "$file") || exit 42
[ "$(stat -c '%s' -- "$file")" = "$size" ] || exit 42
exec 3< "$file"
held=$(stat -Lc '%d:%i:%f:%u:%g:%h:%s:%y:%z' /proc/self/fd/3) || exit 1
[ "$held" = "$before" ] || exit 42
sum=$(sha256sum <&3) || exit 1
[ "$(stat -Lc '%d:%i:%f:%u:%g:%h:%s:%y:%z' /proc/self/fd/3)" = "$held" ] || exit 42
[ ! -L "$file" ] && [ -f "$file" ] || exit 42
[ "$(stat -c '%d:%i:%f:%u:%g:%h:%s:%y:%z' -- "$file")" = "$held" ] || exit 42
printf '%s\n' "$sum"
`

func guidedRecordVerifiedRead(client recoveryTargetSFTPClient, expectation PresentExpectation, digest string, bytes int64) {
	if expectation.IdentityDigest == "" || digest != expectation.IdentityDigest || bytes != expectation.Bytes {
		return
	}
	for {
		switch current := client.(type) {
		case *recoveryResultTrackedSFTPClient:
			client = current.recoveryTargetSFTPClient
		case guidedObservedReadClient:
			guidedVerified(current.ctx, bytes)
			return
		default:
			return
		}
	}
}

// guidedHashContext restricts this optimization to the existing authenticated
// direct session. Registered targets and test doubles retain their SFTP path.
func guidedHashContext(client recoveryTargetSFTPClient) (context.Context, *ssh.Client) {
	var ctx context.Context
	for {
		switch current := client.(type) {
		case *recoveryResultTrackedSFTPClient:
			client = current.recoveryTargetSFTPClient
		case guidedObservedReadClient:
			ctx = current.ctx
			client = current.recoveryTargetSFTPClient
		case *recoverySFTPClient:
			return ctx, current.directMetadata
		default:
			return nil, nil
		}
	}
}

// guidedLocalHash returns handled=false only when this is not a direct session
// or a required local utility is absent. All other failures are closed.
func guidedLocalHash(client recoveryTargetSFTPClient, value string, size int64) (digest string, handled bool, resultErr error) {
	ctx, sshClient := guidedHashContext(client)
	if ctx == nil || sshClient == nil {
		return "", false, nil
	}
	if size < 0 || !path.IsAbs(value) || path.Clean(value) != value || value == "/" || strings.ContainsRune(value, '\x00') {
		return "", true, ErrRecoveryTargetChanged
	}
	if err := ctx.Err(); err != nil {
		return "", true, err
	}
	session, err := sshClient.NewSession()
	if err != nil {
		guidedNetworkError(ctx, err)
		return "", true, ErrRecoveryTargetUnavailable
	}
	defer func() { _ = session.Close() }()
	var output guidedBoundedOutput
	session.Stdout, session.Stderr = &output, &guidedLimitedDiscard{}
	command := "sh -c " + guidedShellQuote(guidedLocalHashScript) + " sh " + guidedShellQuote(value) + " " + strconv.FormatInt(size, 10)
	if err := session.Start(command); err != nil {
		guidedNetworkError(ctx, err)
		return "", true, ErrRecoveryTargetUnavailable
	}
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	select {
	case <-ctx.Done():
		_ = session.Close()
		<-done
		return "", true, ctx.Err()
	case err = <-done:
	}
	if err != nil {
		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) {
			switch exitErr.ExitStatus() {
			case 77:
				return "", false, nil
			case 42:
				return "", true, ErrRecoveryTargetChanged
			}
		}
		guidedNetworkError(ctx, err)
		return "", true, ErrRecoveryTargetUnavailable
	}
	result := output.String()
	if len(result) != 68 || result[64:] != "  -\n" {
		return "", true, ErrRecoveryTargetUnavailable
	}
	for _, c := range result[:64] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", true, ErrRecoveryTargetUnavailable
		}
	}
	return result[:64], true, nil
}
