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

func TestResticBootstrapRejectsMismatchedInitIdentity(t *testing.T) {
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("sshd unavailable")
	}
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	node := testutil.StartRsyncSSHServer(t, sshd)
	root := t.TempDir()
	marker := filepath.Join(root, "backup")
	binary := filepath.Join(root, "restic")
	script := fmt.Sprintf(`#!/bin/sh
for arg do
  case "$arg" in
    snapshots) exit 10 ;;
    init) echo '{"message_type":"initialized","id":"%s"}'; exit 0 ;;
    cat) echo '{"version":2,"id":"%s"}'; exit 0 ;;
    backup) touch %s; exit 0 ;;
  esac
done
exit 1
`, strings.Repeat("a", 64), strings.Repeat("b", 64), ShellEscape(marker))
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	runner := &ResticExecutor{binary: binary}
	task := model.Task{Node: node, RsyncSource: filepath.Join(root, "source"), RsyncTarget: filepath.Join(root, "target"), ExecutorConfig: `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`, ResticBootstrapOnly: true,
		ConfirmResticBootstrap: func(_ context.Context, value string) error {
			if value != "restic:"+strings.Repeat("a", 64) {
				t.Fatal("mismatched identity was recorded")
			}
			return nil
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := runner.Run(ctx, task, func(string, string) {}, nil); err == nil || !strings.Contains(err.Error(), "身份已变化") {
		t.Fatalf("run error=%v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("backup was invoked: %v", err)
	}
}
