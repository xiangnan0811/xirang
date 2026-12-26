package executor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/task/testutil"
)

func TestResticBootstrapNeverBacksUpAfterFailedInit(t *testing.T) {
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("sshd unavailable")
	}
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	node := testutil.StartRsyncSSHServer(t, sshd)
	root := t.TempDir()
	marker := filepath.Join(root, "commands")
	binary := filepath.Join(root, "restic")
	script := fmt.Sprintf(`#!/bin/sh
for arg do
  case "$arg" in
    snapshots) echo snapshots >> %s; exit 10 ;;
    init) echo init >> %s; exit 1 ;;
    backup) echo backup >> %s; exit 0 ;;
  esac
done
exit 1
`, ShellEscape(marker), ShellEscape(marker), ShellEscape(marker))
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	runner := &ResticExecutor{binary: binary}
	task := model.Task{
		Node: node, RsyncSource: filepath.Join(root, "source"), RsyncTarget: filepath.Join(root, "target"),
		ExecutorConfig: `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`, ResticBootstrapOnly: true,
		ConfirmResticBootstrap: func(context.Context, string) error { t.Fatal("unexpected confirmation"); return nil },
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := runner.Run(ctx, task, func(string, string) {}, nil); err == nil {
		t.Fatal("failed initialization unexpectedly succeeded")
	}
	commands, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(commands) != "snapshots\ninit\n" || strings.Contains(string(commands), "backup") {
		t.Fatalf("unexpected commands: %q", commands)
	}
}
