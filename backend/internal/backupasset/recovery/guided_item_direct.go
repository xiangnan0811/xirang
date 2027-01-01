package recovery

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Observe the entire existing parent chain in one read-only SSH command. On a
// missing or conflicting component the caller uses the ordinary SFTP path,
// which owns creation and its live authorization checks.
const guidedCreateParentsScript = `set -eu
export LC_ALL=C
rest=$1
rootdepth=$2
private=$3
p=/
index=0
while :; do
  if ! raw=$(stat -c '%f' -- "$p"); then exit 42; fi
  case "$raw" in ''|*[!0123456789abcdefABCDEF]*) exit 1;; esac
  n=$((0x$raw))
  [ $((n & 61440)) -eq 16384 ] || exit 42
  if [ "$index" -gt "$rootdepth" ] && [ "$private" = 1 ]; then
    [ $((n & 4095)) -eq 448 ] || exit 43
  fi
  physical=$(CDPATH= cd -P "$p" && printf '%sX' "$PWD") || exit 42
  [ "$physical" = "${p}X" ] || exit 42
  if [ "$index" -gt "$rootdepth" ]; then printf '%s\n' "$raw"; fi
  [ -n "$rest" ] || break
  part=${rest%%/*}
  case "$rest" in */*) rest=${rest#*/};; *) rest=;; esac
  if [ "$p" = / ]; then p=/$part; else p=$p/$part; fi
  index=$((index + 1))
done
`

type guidedItemOutput struct{ bytes.Buffer }

func (output *guidedItemOutput) Write(p []byte) (int, error) {
	if len(p) > 32768-output.Len() {
		return 0, io.ErrShortWrite
	}
	return output.Buffer.Write(p)
}

func observeDirectCreateParents(client recoveryTargetSFTPClient, root string, components []string, private bool) ([]recoveryCreateParentSnapshot, bool, error) {
	sshClient := directRecoveryMetadataClient(client)
	if sshClient == nil {
		return nil, false, nil
	}
	if !path.IsAbs(root) || path.Clean(root) != root || root == "/" || len(root) > 4096 {
		return nil, true, ErrRecoveryTargetChanged
	}
	for _, component := range components {
		if component == "" || component == "." || component == ".." || strings.ContainsAny(component, "/\x00") {
			return nil, true, ErrRecoveryTargetChanged
		}
	}
	full := root
	for _, component := range components {
		full = path.Join(full, component)
	}
	if len(full) > 8192 {
		return nil, false, nil
	}
	session, err := sshClient.NewSession()
	if err != nil {
		return nil, true, ErrRecoveryTargetUnavailable
	}
	defer func() { _ = session.Close() }()
	var output guidedItemOutput
	session.Stdout, session.Stderr = &output, &guidedLimitedDiscard{}
	privateArg := "0"
	if private {
		privateArg = "1"
	}
	command := "sh -c " + guidedShellQuote(guidedCreateParentsScript) + " sh " +
		guidedShellQuote(strings.TrimPrefix(full, "/")) + " " + strconv.Itoa(strings.Count(root, "/")) + " " + privateArg
	if err := session.Start(command); err != nil {
		return nil, true, ErrRecoveryTargetUnavailable
	}
	if err := session.Wait(); err != nil {
		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) {
			switch exitErr.ExitStatus() {
			case 42:
				return nil, false, nil
			case 43:
				// Never adopt a changed private parent via the missing-path fallback.
				return nil, true, ErrRecoveryTargetChanged
			}
		}
		return nil, true, ErrRecoveryTargetUnavailable
	}
	lines := strings.Split(output.String(), "\n")
	if len(lines) != len(components)+1 || lines[len(lines)-1] != "" {
		return nil, true, ErrRecoveryTargetUnavailable
	}
	parents := make([]recoveryCreateParentSnapshot, 0, len(components))
	current := root
	for i, component := range components {
		raw, err := strconv.ParseUint(lines[i], 16, 32)
		if err != nil || raw&0xf000 != 0x4000 || (private && raw&0o7777 != 0o700) {
			return nil, true, ErrRecoveryTargetUnavailable
		}
		mode := os.ModeDir | os.FileMode(raw&0o777)
		if raw&0o4000 != 0 {
			mode |= os.ModeSetuid
		}
		if raw&0o2000 != 0 {
			mode |= os.ModeSetgid
		}
		if raw&0o1000 != 0 {
			mode |= os.ModeSticky
		}
		current = path.Join(current, component)
		parents = append(parents, recoveryCreateParentSnapshot{path: current, mode: mode})
	}
	return parents, true, nil
}

func validateRecoveryWorkspaceDirectories(client recoveryTargetSFTPClient, binding recoveryTargetSessionBinding, jobsPath, jobPath string) error {
	jobs, job := path.Base(jobsPath), path.Base(jobPath)
	if binding.Direct && jobsPath == path.Join(binding.RootLocator, jobs) && jobPath == path.Join(jobsPath, job) {
		if handled, err := validateDirectRecoveryDirectories(client, binding.RootLocator, []string{jobs, job}, []string{"private", "private"}, true); handled {
			return err
		}
	}
	if err := validateRecoveryRootPrefixes(client, binding.RootLocator); err != nil {
		return err
	}
	if err := validateRecoveryCanonicalDirectory(client, jobsPath, true); err != nil {
		return err
	}
	return validateRecoveryCanonicalDirectory(client, jobPath, true)
}
