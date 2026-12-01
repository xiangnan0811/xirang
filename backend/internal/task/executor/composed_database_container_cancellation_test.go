package executor

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// This uses a disposable database and the real stock PostgreSQL container.
// The lock holder is unrelated to the dump and must survive cancellation.
func TestComposedDatabaseRemoteDockerCancellation(t *testing.T) {
	task := databaseCancellationSSHFixture(t)
	container := os.Getenv("TEST_COMPOSED_POSTGRES_CONTAINER")
	if container == "" {
		t.Skip("Docker PostgreSQL fixture not configured")
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	database := "xirang_stop_" + hex.EncodeToString(random[:])
	docker := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx, "docker", append([]string{"exec", container}, args...)...).CombinedOutput()
		return string(output), err
	}
	psql := func(db, statement string) (string, error) {
		return docker("psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", db, "-c", statement)
	}
	if out, err := psql("postgres", "CREATE DATABASE "+database); err != nil {
		t.Fatalf("create fixture database: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if out, err := psql("postgres", "DROP DATABASE "+database); err != nil {
			t.Errorf("drop fixture database: %v: %s", err, out)
		}
	})
	if out, err := psql(database, "CREATE TABLE blocked (id integer)"); err != nil {
		t.Fatalf("create fixture table: %v: %s", err, out)
	}
	lockCtx, stopLock := context.WithCancel(context.Background())
	lock := exec.CommandContext(lockCtx, "docker", "exec", "-i", container, "psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", database)
	input, err := lock.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := lock.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = io.WriteString(input, "ROLLBACK;\n\\q\n")
		_ = input.Close()
		_ = lock.Wait()
		stopLock()
	})
	if _, err := io.WriteString(input, "BEGIN;\nLOCK TABLE blocked IN ACCESS EXCLUSIVE MODE;\n\\echo locked\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "locked" {
		t.Fatalf("lock fixture: %q %v", line, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- runComposedDatabaseAction(ctx, task, composedDatabaseRequest{Kind: "postgres", Type: "docker-postgres", Container: container, User: "postgres", Database: database}, io.Discard)
	}()
	const inspect = `exec 2>/dev/null
for p in /proc/[0-9]*; do
    [ -r "$p/environ" ] || continue
    tr '\000' '\n' < "$p/environ" | grep -Fx "PGDATABASE=$1" >/dev/null || continue
    case "$(readlink "$p/exe")" in
        */pg_dump)
            f=$(readlink "$p/fd/1")
            case "$f" in /tmp/xirang-composed-container-*/dump) printf '%s %s\n' "${p##*/}" "${f%/dump}";; esac;;
    esac
done`
	var pid, root string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-result:
			t.Fatalf("capture ended before blocked dump: %v", err)
		default:
		}
		out, err := docker("sh", "-c", inspect, "sh", database)
		if err != nil {
			t.Fatalf("inspect container worker: %v: %s", err, out)
		}
		fields := strings.Fields(out)
		if len(fields) == 2 {
			blocked, err := psql(database, "SELECT count(*) FROM pg_stat_activity WHERE datname = '"+database+"' AND application_name = 'pg_dump' AND wait_event_type = 'Lock'")
			if err == nil && strings.TrimSpace(blocked) == "1" {
				pid, root = fields[0], fields[1]
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	if _, err := strconv.Atoi(pid); err != nil || root == "" {
		processes, _ := docker("ps", "-o", "pid,ppid,args")
		activity, _ := psql(database, "SELECT application_name, coalesce(wait_event_type, ''), state FROM pg_stat_activity WHERE datname = '"+database+"'")
		observed, _ := docker("sh", "-c", inspect, "sh", database)
		t.Fatalf("blocked in-container pg_dump was not observed: inspect=%q activity=%q processes=%q", observed, activity, processes)
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("database cancellation did not join")
	}
	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		_, err := docker("sh", "-c", `test ! -e "/proc/$1" && test ! -e "$2"`, "sh", pid, root)
		if err == nil {
			if out, err := psql("postgres", "SELECT 1"); err != nil || strings.TrimSpace(out) != "1" {
				t.Fatalf("unrelated PostgreSQL process did not survive: %s %v", out, err)
			}
			if _, err := io.WriteString(input, "SELECT 42;\n\\echo still-alive\n"); err != nil {
				t.Fatalf("lock holder was interrupted: %v", err)
			}
			value, err := reader.ReadString('\n')
			if err != nil || strings.TrimSpace(value) != "42" {
				t.Fatalf("lock holder query failed: %q %v", value, err)
			}
			value, err = reader.ReadString('\n')
			if err != nil || strings.TrimSpace(value) != "still-alive" {
				t.Fatalf("lock holder session failed: %q %v", value, err)
			}
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("in-container worker or staging remains: pid=%s staging=%s", pid, root)
}
