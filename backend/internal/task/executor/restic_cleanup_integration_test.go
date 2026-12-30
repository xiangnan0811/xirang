package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task/testutil"
)

func TestResticRunCancellationCleansPasswordViaIndependentSSH(t *testing.T) {
	testResticLegacyCancellationCleansPassword(t, false)
}

func TestResticRestoreCancellationCleansPasswordViaIndependentSSH(t *testing.T) {
	testResticLegacyCancellationCleansPassword(t, true)
}
func TestCreateResticPasswordFileSSHUsesExactSecretBytes(t *testing.T) {
	sshdBinary, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("sshd is not installed")
	}
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	node := testutil.StartRsyncSSHServer(t, sshdBinary)

	for _, test := range []struct {
		name     string
		password []byte
	}{
		{name: "empty", password: []byte{}},
		{name: "special-bytes", password: []byte("line-one\nline-two'\"$HOME")},
	} {
		t.Run(test.name, func(t *testing.T) {
			passwordFilePath := filepath.Join(t.TempDir(), "private", "password")
			command := BuildCreateResticPasswordFileCmd(passwordFilePath)
			if len(test.password) > 0 && strings.Contains(command, string(test.password)) {
				t.Fatalf("password appeared in creator command")
			}
			client, err := DialSSHForNodePurpose(context.Background(), node, sshutil.PurposeTaskBackup)
			if err != nil {
				t.Fatalf("dial SSH: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err = CreateResticPasswordFile(ctx, client, passwordFilePath, NewResticRepositoryAccess(string(test.password)))
			cancel()
			_ = client.Close()
			if err != nil {
				t.Fatalf("create password file: %v", err)
			}
			got, err := os.ReadFile(passwordFilePath)
			if err != nil {
				t.Fatalf("read password file: %v", err)
			}
			if !bytes.Equal(got, test.password) {
				t.Fatalf("password bytes=%q, want=%q", got, test.password)
			}
			if err := CleanupResticPasswordFile(node, passwordFilePath, sshutil.PurposeTaskBackup); err != nil {
				t.Fatalf("cleanup password file: %v", err)
			}
			if _, err := os.Lstat(passwordFilePath); !os.IsNotExist(err) {
				t.Fatalf("password file remains after cleanup: %v", err)
			}
		})
	}
}

func testResticLegacyCancellationCleansPassword(t *testing.T, restore bool) {
	t.Helper()
	sshdBinary, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("sshd is not installed")
	}
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	node := testutil.StartRsyncSSHServer(t, sshdBinary)

	markerDir := t.TempDir()
	resticBinary := filepath.Join(t.TempDir(), "restic-noncooperative")
	writeNonCooperativeRestic(t, resticBinary, markerDir)
	repo := filepath.Join(t.TempDir(), "repository")
	target := filepath.Join(t.TempDir(), "restore-target")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	task := model.Task{
		ExecutorType:   "restic",
		RsyncSource:    filepath.Join(t.TempDir(), "source"),
		RsyncTarget:    repo,
		ExecutorConfig: `{"repository_password":"FAKE_RESTIC_CLEANUP_PASSWORD_FOR_TEST_ONLY"}`,
		Node:           node,
	}
	if restore {
		task.RsyncSource = repo
		task.RsyncTarget = target
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type runResult struct {
		exitCode int
		err      error
	}
	resultCh := make(chan runResult, 1)
	runner := &ResticExecutor{binary: resticBinary}
	go func() {
		var exitCode int
		var runErr error
		if restore {
			exitCode, runErr = runner.RunRestore(ctx, task, func(string, string) {}, nil)
		} else {
			exitCode, runErr = runner.Run(ctx, task, func(string, string) {}, nil)
		}
		resultCh <- runResult{exitCode: exitCode, err: runErr}
	}()

	operation := "backup"
	if restore {
		operation = "restore"
	}
	passwordPath := waitForResticPasswordMarker(t, filepath.Join(markerDir, operation))
	passwordContents, err := os.ReadFile(passwordPath)
	if err != nil {
		t.Fatalf("read published fake password: %v", err)
	}
	if string(passwordContents) != "FAKE_RESTIC_CLEANUP_PASSWORD_FOR_TEST_ONLY" {
		t.Fatalf("published password=%q", passwordContents)
	}
	passwordInfo, err := os.Stat(passwordPath)
	if err != nil {
		t.Fatalf("stat published password: %v", err)
	}
	if got := passwordInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("published password mode=%04o, want 0600", got)
	}
	passwordDir := filepath.Dir(passwordPath)
	dirInfo, err := os.Stat(passwordDir)
	if err != nil {
		t.Fatalf("stat published password directory: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("published password directory mode=%04o, want 0700", got)
	}

	cancel()
	select {
	case result := <-resultCh:
		if result.exitCode != -1 {
			t.Fatalf("canceled %s exit=%d, want -1 (err=%v)", operation, result.exitCode, result.err)
		}
		if result.err == nil || !errors.Is(result.err, context.Canceled) {
			t.Fatalf("canceled %s error=%v, want context cancellation", operation, result.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("canceled %s did not join bounded operation lifecycle", operation)
	}
	if _, err := os.Lstat(passwordPath); !os.IsNotExist(err) {
		t.Fatalf("password path after independent cleanup err=%v", err)
	}
	if _, err := os.Lstat(passwordDir); !os.IsNotExist(err) {
		t.Fatalf("password directory after independent cleanup err=%v", err)
	}
}

func writeNonCooperativeRestic(t *testing.T, binary, markerDir string) {
	t.Helper()
	// SSH cancellation can leave the remote shell running. Retire this fixture
	// only after the independent password cleanup assertions have completed.
	live := filepath.Join(markerDir, "live")
	if err := os.Mkdir(live, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		retired := filepath.Join(markerDir, "retired")
		if err := os.Rename(live, retired); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(retired)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil || pid <= 0 {
				t.Fatalf("invalid Restic fixture PID %q", entry.Name())
			}
			for {
				err := syscall.Kill(pid, 0)
				if errors.Is(err, syscall.ESRCH) {
					break
				}
				if err != nil || time.Now().After(deadline) {
					t.Errorf("Restic fixture PID %d did not exit: %v", pid, err)
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
	})
	markerDirArg := ShellEscape(markerDir)
	script := fmt.Sprintf(`#!/bin/sh
marker_dir=%s
password_file=
operation=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --password-file)
      password_file=$2
      shift 2
      continue
      ;;
    backup|restore|snapshots|ls)
      operation=$1
      ;;
  esac
  shift
done
case "$operation" in
  backup|restore|ls)
    trap '' TERM INT HUP
    : > "$marker_dir/live/$$" || exit 1
    ;;
esac
if [ -n "$operation" ] && [ -n "$password_file" ] && [ -f "$password_file" ]; then
  printf '%%s\n' "$password_file" > "$marker_dir/$operation"
fi
case "$operation" in
  snapshots)
    printf '[]\n'
    ;;
  backup|restore|ls)
    printf '{"message_type":"status","total_bytes":1,"bytes_done":0}\n'
    # Bound the lifetime even if the test process dies without running cleanup.
    remaining=60
    while [ -d "$marker_dir/live" ] && [ "$remaining" -gt 0 ]; do
      sleep 1 || exit 1
      remaining=$((remaining - 1))
    done
    ;;
esac
`, markerDirArg)
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatalf("write non-cooperative Restic: %v", err)
	}
}

func waitForResticPasswordMarker(t *testing.T, markerPath string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		contents, err := os.ReadFile(markerPath)
		if err == nil && strings.TrimSpace(string(contents)) != "" {
			return strings.TrimSpace(string(contents))
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("Restic operation did not publish password marker %q", markerPath)
	return ""
}
