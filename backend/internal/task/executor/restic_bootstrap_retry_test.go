package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/task/testutil"
)

func TestResticBootstrapCanceledAfterProofCanRetry(t *testing.T) {
	binary := os.Getenv("RESTIC_TEST_BINARY")
	if binary == "" {
		t.Skip("set RESTIC_TEST_BINARY to a local Restic executable")
	}
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("sshd unavailable")
	}
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	node := testutil.StartRsyncSSHServer(t, sshd)
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "payload"), []byte("retry"), 0600); err != nil {
		t.Fatal(err)
	}
	runner := &ResticExecutor{binary: binary}
	task := model.Task{Node: node, RsyncSource: source, RsyncTarget: filepath.Join(root, "repository"), ExecutorConfig: `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`, ResticBootstrapOnly: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var identity string
	task.ConfirmResticBootstrap = func(_ context.Context, value string) error { identity = value; cancel(); return nil }
	if _, err := runner.Run(ctx, task, func(string, string) {}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("first run error=%v", err)
	}
	if !strings.HasPrefix(identity, "restic:") || !validResticBootstrapID(strings.TrimPrefix(identity, "restic:")) {
		t.Fatalf("invalid identity %q", identity)
	}
	task.ResticBootstrapIdentity = identity
	task.ConfirmResticBootstrap = func(_ context.Context, value string) error {
		if value != identity {
			t.Fatalf("unexpected retry identity %q", value)
		}
		return nil
	}
	retryCtx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	if exit, err := runner.Run(retryCtx, task, func(string, string) {}, nil); err != nil || exit != 0 {
		t.Fatalf("retry exit=%d error=%v", exit, err)
	}
}
