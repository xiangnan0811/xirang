package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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
)

func requireConfirmedDatabaseFailure(t *testing.T, err error) {
	t.Helper()
	var unknown *RemoteExecutionUnknownError
	if err == nil || errors.As(err, &unknown) {
		t.Fatalf("expected confirmed database failure, got %v", err)
	}
}

func runDatabaseFailureSupervisor(t *testing.T, req composedDatabaseRequest, container string) {
	t.Helper()
	req.BudgetMillis = 10000
	payload, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	root := t.TempDir()
	if container == "" {
		cmd = exec.CommandContext(ctx, "python3", "-c", composedDatabaseSupervisor)
		cmd.Env = append(os.Environ(), "TMPDIR="+root)
	} else {
		cmd = exec.CommandContext(ctx, "docker", "exec", "-i", container, "python3", "-c", composedDatabaseSupervisor)
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Write(append(payload, '\n')); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	_ = input.Close()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 75 || output.Len() != 0 {
		t.Fatalf("supervisor: exit=%v output=%q", err, output.String())
	}
	if container == "" {
		entries, err := os.ReadDir(root)
		if err != nil || len(entries) != 0 {
			t.Fatalf("supervisor staging not removed: %v %v", entries, err)
		}
	}
}

func TestComposedDatabaseNaturalSQLiteFailure(t *testing.T) {
	req := composedDatabaseRequest{Kind: "sqlite", Path: filepath.Join(t.TempDir(), "missing.sqlite")}
	t.Run("local-supervisor", func(t *testing.T) { runDatabaseFailureSupervisor(t, req, "") })
	t.Run("local-action", func(t *testing.T) {
		requireConfirmedDatabaseFailure(t, runComposedDatabaseAction(context.Background(), model.Task{}, req, io.Discard))
	})
	t.Run("strict-ssh", func(t *testing.T) {
		task := databaseCancellationSSHFixture(t)
		payload, err := json.Marshal(composedDatabaseRequest{Kind: "sqlite", Path: req.Path, BudgetMillis: 10000})
		if err != nil {
			t.Fatal(err)
		}
		client, err := DialSSHForNodePurpose(context.Background(), task.Node, sshutil.PurposeTaskBackup)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = client.Close() }()
		runner := sshutil.NewSSHCommandRunnerWithGracefulLease(client, 1, 5*time.Second)
		stream, err := runner.OpenRawExecution(context.Background(), sshutil.RawCommandSpec{Command: "exec python3 -c " + ShellEscape(composedDatabaseSupervisor), SecretStdin: &sshutil.SecretStdin{Value: payload, AppendNewline: true, HoldOpen: true}})
		if err != nil {
			t.Fatal(err)
		}
		output, readErr := io.ReadAll(stream)
		completion, _ := stream.Join()
		if readErr != nil || len(output) != 0 || !completion.ExitCodeKnown || completion.ExitCode != 75 {
			t.Fatalf("SSH supervisor: output=%q completion=%+v read=%v", output, completion, readErr)
		}
		requireConfirmedDatabaseFailure(t, runComposedDatabaseAction(context.Background(), task, req, io.Discard))
	})
}

func TestComposedDatabaseNaturalPostgresFailure(t *testing.T) {
	req := composedDatabaseRequest{Kind: "postgres", Type: "postgres", Host: "127.0.0.1", Port: "1", User: "xirang_failure", Database: "xirang_failure"}
	if _, err := exec.LookPath("pg_dump"); err == nil {
		t.Run("native-local", func(t *testing.T) { runDatabaseFailureSupervisor(t, req, "") })
	}
	if container := os.Getenv("TEST_COMPOSED_NATIVE_POSTGRES_CONTAINER"); container != "" {
		t.Run("native-container", func(t *testing.T) { runDatabaseFailureSupervisor(t, req, container) })
	}
	container := os.Getenv("TEST_COMPOSED_POSTGRES_CONTAINER")
	if container == "" {
		t.Skip("stock Docker PostgreSQL fixture not configured")
	}
	req.Type = "docker-postgres"
	req.Container = container
	t.Run("docker-supervisor", func(t *testing.T) { runDatabaseFailureSupervisor(t, req, "") })
	t.Run("docker-local", func(t *testing.T) {
		requireConfirmedDatabaseFailure(t, runComposedDatabaseAction(context.Background(), model.Task{}, req, io.Discard))
	})
	t.Run("docker-strict-ssh", func(t *testing.T) {
		task := databaseCancellationSSHFixture(t)
		requireConfirmedDatabaseFailure(t, runComposedDatabaseAction(context.Background(), task, req, io.Discard))
	})
	t.Run("docker-missing-receipt", func(t *testing.T) {
		req.Container = "xirang-composed-container-that-does-not-exist"
		err := runComposedDatabaseAction(context.Background(), model.Task{}, req, io.Discard)
		var unknown *RemoteExecutionUnknownError
		if !errors.As(err, &unknown) {
			t.Fatalf("missing receipt must be unknown, got %v", err)
		}
	})
}

func TestComposedDatabaseSupervisorActiveGroupIsUnknown(t *testing.T) {
	root := t.TempDir()
	pidFile := filepath.Join(root, "pid")
	worker := "import os, subprocess, sys\np = subprocess.Popen(['sleep', '30'], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)\nopen(" + strconv.Quote(pidFile) + ", 'w').write(str(p.pid))\nsys.exit(1)\n"
	original := "worker_code = " + strconv.Quote(composedDatabaseAction)
	supervisor := strings.Replace(composedDatabaseSupervisor, original, "worker_code = "+strconv.Quote(worker), 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-c", supervisor)
	cmd.Env = append(os.Environ(), "TMPDIR="+root)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(input, `{"kind":"sqlite","budget_millis":5000}`+"\n")
	err = cmd.Wait()
	_ = input.Close()
	stages, stageErr := filepath.Glob(filepath.Join(root, "xirang-composed-owner-*"))
	pidBytes, readErr := os.ReadFile(pidFile)
	if readErr == nil {
		pid, _ := strconv.Atoi(string(pidBytes))
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	var exit *exec.ExitError
	if readErr != nil || stageErr != nil || len(stages) != 1 || !errors.As(err, &exit) || exit.ExitCode() != 76 {
		t.Fatalf("active group: exit=%v pid error=%v retained stages=%v stage error=%v", err, readErr, stages, stageErr)
	}
}

func TestComposedDatabaseDockerExitWithoutReceiptIsUnknown(t *testing.T) {
	shim := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(shim, []byte("#!/bin/sh\nprintf 'XIRANG-COMPOSED-CLEAN:wrong\\n' >&2\nexit 75\n"), 0700); err != nil {
		t.Fatal(err)
	}
	needle := `args = ["docker", "exec"`
	worker := strings.Replace(composedDatabaseAction, needle, "args = ["+strconv.Quote(shim)+`, "exec"`, 1)
	if worker == composedDatabaseAction {
		t.Fatal("Docker worker command not found")
	}
	req, err := json.Marshal(composedDatabaseRequest{Kind: "postgres", Type: "docker-postgres", Container: "unused", User: "unused", Database: "unused", BudgetMillis: 5000})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-c", worker)
	cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
	cmd.Stdin = bytes.NewReader(req)
	err = cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 76 {
		t.Fatalf("Docker exit without matching receipt: %v", err)
	}
}

func TestComposedDatabaseDockerActiveGroupRetainsStage(t *testing.T) {
	container := os.Getenv("TEST_COMPOSED_POSTGRES_CONTAINER")
	if container == "" {
		t.Skip("stock Docker PostgreSQL fixture not configured")
	}
	stage := "/tmp/xirang-composed-active-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	t.Cleanup(func() {
		_ = exec.Command("docker", "exec", container, "sh", "-c", `if [ -f "$1/survivor" ]; then kill "$(cat "$1/survivor")" 2>/dev/null || :; fi; rm -rf "$1"`, "sh", stage).Run()
	})
	stageSetup := `d=$(mktemp -d "${TMPDIR:-/tmp}/xirang-composed-container-XXXXXXXX") || exit 76`
	// Intercept the executable in the leased worker, independent of dump
	// options. Both injections must match before running the fixture.
	const launch = `"$@" & child=$!`
	if strings.Count(composedDatabaseAction, stageSetup) != 1 || strings.Count(composedDatabaseAction, launch) != 1 {
		t.Fatal("container worker test hooks missing or ambiguous")
	}
	worker := strings.Replace(composedDatabaseAction, stageSetup, "d="+stage+`; mkdir "$d" || exit 76`, 1)
	worker = strings.Replace(worker, launch, `if [ "$1" = pg_dump ]; then
            sleep 30 </dev/null >/dev/null 2>&1 &
            printf "%s\n" "$!" > "$d/survivor"
            return 1
        fi
        `+launch, 1)
	req, err := json.Marshal(composedDatabaseRequest{Kind: "postgres", Type: "docker-postgres", Container: container, User: "postgres", Database: "postgres", BudgetMillis: 5000})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-c", worker)
	cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
	cmd.Stdin = bytes.NewReader(req)
	err = cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 76 {
		t.Fatalf("active container group: %v", err)
	}
	if err := exec.Command("docker", "exec", container, "sh", "-c", `test -f "$1/survivor" && kill -0 "$(cat "$1/survivor")"`, "sh", stage).Run(); err != nil {
		t.Fatalf("active container stage or worker missing: %v", err)
	}
}
