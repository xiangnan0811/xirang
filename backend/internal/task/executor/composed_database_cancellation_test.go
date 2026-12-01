package executor

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
)

func cancellationSQLiteFixture(t *testing.T) (string, *sql.Conn) {
	t.Helper()
	dir, err := os.MkdirTemp(os.Getenv("XIRANG_COMPOSED_SSH_PROOF_ROOT"), "database-stop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "source.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("CREATE TABLE data (value TEXT); INSERT INTO data VALUES ('value')"); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(context.Background(), "BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") })
	return path, conn
}

func databaseCancellationSSHFixture(t *testing.T) model.Task {
	t.Helper()
	keyPath := os.Getenv("XIRANG_COMPOSED_SSH_PROOF_KEY")
	if keyPath == "" {
		t.Skip("isolated SSH fixture not configured")
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(os.Getenv("XIRANG_COMPOSED_SSH_PROOF_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	t.Setenv("SSH_KNOWN_HOSTS_PATH", os.Getenv("XIRANG_COMPOSED_SSH_PROOF_KNOWN_HOSTS"))
	return model.Task{Node: model.Node{Host: os.Getenv("XIRANG_COMPOSED_SSH_PROOF_HOST"), Port: port, Username: os.Getenv("XIRANG_COMPOSED_SSH_PROOF_USER"), AuthType: "key", PrivateKey: string(key)}}
}

// This fixture uses a real SSH server on the same host so its exact worker and
// staging directory can be observed independently of the SSH client's exit.
func databaseWaitForSQLiteWorker(t *testing.T, path string, result <-chan error) (string, string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-result:
			t.Fatalf("database action ended before the worker was observed: %v", err)
		default:
		}
		entries, err := os.ReadDir("/proc")
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if _, err := strconv.Atoi(entry.Name()); err != nil {
				continue
			}
			base := filepath.Join("/proc", entry.Name())
			cmd, err := os.ReadFile(filepath.Join(base, "cmdline"))
			if err != nil || !strings.Contains(string(cmd), "source.backup(dest") {
				continue
			}
			fds, _ := os.ReadDir(filepath.Join(base, "fd"))
			for _, fd := range fds {
				target, _ := os.Readlink(filepath.Join(base, "fd", fd.Name()))
				if target != path {
					continue
				}
				env, _ := os.ReadFile(filepath.Join(base, "environ"))
				for _, field := range strings.Split(string(env), "\x00") {
					if strings.HasPrefix(field, "TMPDIR=") {
						return base, strings.TrimPrefix(field, "TMPDIR=")
					}
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("blocked SQLite worker was not observed")
	return "", ""
}

func databaseWaitForCleanup(t *testing.T, task model.Task, process, root string) {
	t.Helper()
	client, err := DialSSHForNodePurpose(context.Background(), task.Node, sshutil.PurposeTaskBackup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		_, processErr := os.Stat(process)
		session, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		rootErr := session.Run("test ! -e " + ShellEscape(root))
		_ = session.Close()
		if os.IsNotExist(processErr) && rootErr == nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("worker or owned staging remains: worker=%s staging=%s", process, root)
}

func TestComposedDatabaseSQLiteLocalProof(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.Exec("CREATE TABLE data (value TEXT)"); err != nil {
		t.Fatal(err)
	}
	var proof composedRemoteProof
	err = runComposedDatabaseActionWithProof(context.Background(), model.Task{}, composedDatabaseRequest{Kind: "sqlite", Path: path}, io.Discard, &proof)
	if err != nil || !proof.valid || len(proof.operands) != 4 || proof.operands[0].Path != path {
		t.Fatalf("local SQLite proof: valid=%v operands=%d error=%v", proof.valid, len(proof.operands), err)
	}
}

func TestComposedDatabaseRemoteSQLiteCancellation(t *testing.T) {
	task := databaseCancellationSSHFixture(t)
	path, _ := cancellationSQLiteFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- runComposedDatabaseAction(ctx, task, composedDatabaseRequest{Kind: "sqlite", Path: path}, io.Discard)
	}()
	process, root := databaseWaitForSQLiteWorker(t, path, result)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("cancellation did not join")
	}
	databaseWaitForCleanup(t, task, process, root)
}

func TestComposedDatabaseRemoteSQLiteTransportLoss(t *testing.T) {
	task := databaseCancellationSSHFixture(t)
	path, _ := cancellationSQLiteFixture(t)
	client, err := DialSSHForNodePurpose(context.Background(), task.Node, sshutil.PurposeTaskBackup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }() // The test intentionally closes the transport below.
	payload, err := json.Marshal(composedDatabaseRequest{Kind: "sqlite", Path: path, BudgetMillis: 10000})
	if err != nil {
		t.Fatal(err)
	}
	runner := sshutil.NewSSHCommandRunnerWithGracefulLease(client, 1, 5*time.Second)
	stream, err := runner.OpenRawExecution(context.Background(), sshutil.RawCommandSpec{Command: "exec python3 -c " + ShellEscape(composedDatabaseSupervisor), SecretStdin: &sshutil.SecretStdin{Value: payload, AppendNewline: true, HoldOpen: true}})
	if err != nil {
		t.Fatal(err)
	}
	process, root := databaseWaitForSQLiteWorker(t, path, nil)
	_ = client.Close()
	_, _ = io.Copy(io.Discard, stream)
	_, _ = stream.Join()
	databaseWaitForCleanup(t, task, process, root)
}

func TestComposedDatabaseRemoteSupervisorProbe(t *testing.T) {
	task := databaseCancellationSSHFixture(t)
	dir, err := os.MkdirTemp(os.Getenv("XIRANG_COMPOSED_SSH_PROOF_ROOT"), "database-probe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "source.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE fixture (value TEXT)"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	client, err := DialSSHForNodePurpose(context.Background(), task.Node, sshutil.PurposeTaskBackup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	payload, err := json.Marshal(composedDatabaseRequest{Kind: "sqlite", Path: path, Probe: true, BudgetMillis: 10000})
	if err != nil {
		t.Fatal(err)
	}
	runner := sshutil.NewSSHCommandRunnerWithGracefulLease(client, 1, 5*time.Second)
	stream, err := runner.OpenRawExecution(context.Background(), sshutil.RawCommandSpec{Command: "exec python3 -c " + ShellEscape(composedDatabaseSupervisor), SecretStdin: &sshutil.SecretStdin{Value: payload, AppendNewline: true, HoldOpen: true}})
	if err != nil {
		t.Fatal(err)
	}
	response, readErr := io.ReadAll(stream)
	completion, err := stream.Join()
	if err != nil || readErr != nil || !completion.ExitCodeKnown || completion.ExitCode != 0 || string(response) != "XIRANG-COMPOSED-PROBE-1\n" {
		t.Fatalf("supervisor probe: stdout=%q stderr=%q status=%d known=%v read=%v join=%v", response, completion.Stderr, completion.ExitCode, completion.ExitCodeKnown, readErr, err)
	}
}

func TestComposedDatabaseRemoteSQLiteLeaseExpiry(t *testing.T) {
	task := databaseCancellationSSHFixture(t)
	path, _ := cancellationSQLiteFixture(t)
	client, err := DialSSHForNodePurpose(context.Background(), task.Node, sshutil.PurposeTaskBackup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	payload, err := json.Marshal(composedDatabaseRequest{Kind: "sqlite", Path: path, BudgetMillis: 15000})
	if err != nil {
		t.Fatal(err)
	}
	runner := sshutil.NewSSHCommandRunnerWithGracefulLease(client, 1, 5*time.Second)
	stream, err := runner.OpenRawExecution(context.Background(), sshutil.RawCommandSpec{Command: "exec python3 -c " + ShellEscape(composedDatabaseSupervisor), SecretStdin: &sshutil.SecretStdin{Value: payload, AppendNewline: true, HoldOpen: true}})
	if err != nil {
		t.Fatal(err)
	}
	process, root := databaseWaitForSQLiteWorker(t, path, nil)
	_, readErr := io.Copy(io.Discard, stream)
	completion, joinErr := stream.Join()
	if readErr != nil || !completion.ExitCodeKnown || completion.ExitCode != 75 {
		t.Fatalf("expired lease: status=%d known=%v read=%v join=%v", completion.ExitCode, completion.ExitCodeKnown, readErr, joinErr)
	}
	databaseWaitForCleanup(t, task, process, root)
}

func TestComposedDatabaseLocalSQLiteCancellation(t *testing.T) {
	path, _ := cancellationSQLiteFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- runComposedDatabaseAction(ctx, model.Task{}, composedDatabaseRequest{Kind: "sqlite", Path: path}, io.Discard)
	}()
	process, root := databaseWaitForSQLiteWorker(t, path, result)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("local database cancellation did not join")
	}
	if _, err := os.Stat(process); !os.IsNotExist(err) {
		t.Fatalf("local database worker remains: %s", process)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("local database staging remains: %s", root)
	}
}

func TestComposedDatabaseRemoteSQLiteLeaseRenewal(t *testing.T) {
	task := databaseCancellationSSHFixture(t)
	path, _ := cancellationSQLiteFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- runComposedDatabaseAction(ctx, task, composedDatabaseRequest{Kind: "sqlite", Path: path}, io.Discard)
	}()
	process, root := databaseWaitForSQLiteWorker(t, path, result)
	select {
	case err := <-result:
		t.Fatalf("renewed lease ended early: %v", err)
	case <-time.After(5 * time.Second):
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("renewed lease did not stop")
	}
	databaseWaitForCleanup(t, task, process, root)
}
