package executor

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

func TestComposedDatabaseVerifyExport(t *testing.T) {
	if testing.Short() {
		t.Skip("isolated local PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	local, err := os.Stat("/run/docker.sock")
	actual, otherErr := os.Stat("/var/run/docker.sock")
	if err != nil || otherErr != nil || !os.SameFile(local, actual) {
		t.Skip("local daemon unavailable")
	}
	for _, key := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH"} {
		t.Setenv(key, "")
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	run := func(ctx context.Context, input io.Reader, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Stdin = input
		buf, err := cmd.Output()
		return strings.TrimSpace(string(buf)), err
	}
	var image string
	if dedicated := os.Getenv("TEST_COMPOSED_POSTGRES_CONTAINER"); dedicated != "" {
		image, err = run(ctx, nil, "container", "inspect", "--format", "{{.Image}}", "--", dedicated)
	} else {
		image, err = run(ctx, nil, "image", "inspect", "--format", "{{.Id}}", "postgres:17-alpine")
		if err != nil {
			t.Skip("local PostgreSQL image unavailable")
		}
	}
	if err != nil || !strings.HasPrefix(image, "sha256:") {
		t.Fatal("isolated image unavailable")
	}
	id, err := run(ctx, nil, "run", "-d", "--network=none", "--pull=never", "--log-driver=none", "-e", "POSTGRES_PASSWORD="+rand.Text(), image)
	if err != nil || !composeFullID.MatchString(id) {
		t.Fatal("isolated server unavailable")
	}
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if _, err := run(clean, nil, "rm", "-fv", id); err != nil {
			t.Error("isolated instance cleanup failed")
		}
	})
	if _, err := run(ctx, nil, "exec", id, "sh", "-ec", `until pg_isready -q -h 127.0.0.1 -U postgres;do sleep 0.2;done`); err != nil {
		t.Fatal("fixture readiness failed")
	}
	sql := func(q string) {
		t.Helper()
		if _, err := run(ctx, strings.NewReader(q), "exec", "-i", id, "psql", "-X", "-qAt", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-f", "-"); err != nil {
			t.Fatal("fixture SQL failed")
		}
	}
	sql(`CREATE ROLE writer LOGIN; CREATE TABLE records(id integer); CREATE TABLE audit_guard(id integer); INSERT INTO records VALUES(1); INSERT INTO audit_guard VALUES(2); GRANT SELECT,INSERT,UPDATE ON records TO writer;`)
	req := composedDatabaseRequest{Kind: backupsource.KindPostgres, Type: "docker-postgres", Database: "postgres", Container: id, User: "writer", Probe: true}
	task := model.Task{}
	var output bytes.Buffer
	if err := runComposedDatabaseAction(ctx, task, req, &output); err != nil {
		t.Fatal("normal application probe unexpectedly failed", err)
	}
	req.VerifyExport = true
	if err := runComposedDatabaseAction(ctx, task, req, &output); err == nil || strings.Contains(err.Error(), "audit_guard") || output.Len() != 0 {
		t.Fatal("limited user accepted or private diagnostics leaked")
	}
	sql(`GRANT SELECT ON audit_guard TO writer;`)
	if err := runComposedDatabaseAction(ctx, task, req, &output); err != nil || output.Len() != 0 {
		t.Fatal("authorized verification failed or returned database content", err)
	}
	req.Probe = false
	req.VerifyExport = false
	if err := runComposedDatabaseAction(ctx, task, req, &output); err != nil {
		t.Fatal("actual capture failed", err)
	}
	listing, err := run(ctx, &output, "exec", "-i", id, "pg_restore", "--list")
	if err != nil || !strings.Contains(listing, "TABLE DATA public audit_guard ") || !strings.Contains(listing, "TABLE DATA public records ") {
		t.Fatal("authorized archive did not contain both application and audit data")
	}
	if _, err := run(ctx, nil, "exec", id, "sh", "-ec", `for file in /tmp/xirang-composed-container-*; do test ! -e "$file"; done`); err != nil {
		t.Fatal("verification retained temporary database content")
	}
}
