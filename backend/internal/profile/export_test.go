package profile

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// These programs model the external commands while keeping all files in t.TempDir.
func exportFixtures(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	programs := map[string]string{
		"mysqldump": `#!/bin/sh
printf '%s\n' "$@" > "$TEST_DIR/args"
printf 'DUMP\000payload\n'
`,
		"pg_dumpall": `#!/bin/sh
printf '%s\n' "$@" > "$TEST_DIR/args"
printf '%s' "${PGPASSWORD-}" > "$TEST_DIR/pgpassword"
printf 'DUMP\000payload\n'
`,
		"mongodump": `#!/bin/sh
printf '%s\n' "$@" > "$TEST_DIR/args"
printf 'DUMP\000payload\n'
`,
		"su": `#!/bin/sh
printf '%s\n' "$1" "$2" "$3" > "$TEST_DIR/su-args"
[ "$1" = - ] && [ "$2" = postgres ] && [ "$3" = -c ] || exit 1
shift 3
exec sh -c "$1"
`,
		"docker": `#!/bin/sh
printf '%s\n' "$@" > "$TEST_DIR/docker-args"
[ "$1" = exec ] || exit 1
shift
if [ "$1" = -i ]; then shift; fi
[ "$1" = test-container ] || exit 1
shift
exec "$@"
`,
		"redis-cli": `#!/bin/sh
printf '%s\n' "$@" >> "$TEST_DIR/redis-args"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --raw) shift;;
        --user|-a|-h|-p) shift 2;;
        *) break;;
    esac
done
case "$1 $2 $3" in
    'CONFIG GET dir')
        case "$REDIS_CASE" in
            denied) printf '%s\n' '(error) NOPERM';;
            mismatch) printf 'dir\n%s\n' /different-instance;;
            *) printf 'dir\n%s\n' "$TEST_DIR";;
        esac;;
    'CONFIG GET dbfilename') printf 'dbfilename\ndump.rdb\n';;
    'INFO server ')
        if [ "$REDIS_CASE" = changed ] && [ -f "$TEST_DIR/state" ] && [ "$(cat "$TEST_DIR/state")" = done ]; then
            printf 'run_id:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\r\n'
        else
            printf 'run_id:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\r\n'
        fi;;
    'INFO persistence ')
        if [ "$REDIS_CASE" = info-denied ]; then printf '%s\n' '(error) NOPERM'; exit 0; fi
        state=$(cat "$TEST_DIR/state")
        case "$state" in
            active) printf 'rdb_bgsave_in_progress:1\r\nrdb_last_bgsave_status:ok\r\n';;
            done) printf 'rdb_bgsave_in_progress:0\r\nrdb_last_bgsave_status:ok\r\n';;
            failed) printf 'rdb_bgsave_in_progress:0\r\nrdb_last_bgsave_status:err\r\n';;
        esac;;
    'BGSAVE  ')
        case "$REDIS_CASE" in
            rejected) printf '%s\n' '(error) Background save already in progress';;
            bgsave-denied) printf '%s\n' 'NOPERM User PRIVATE_USER has no permissions';;
            unknown) printf '%s\n' 'ERR PRIVATE_USER NOPERM err';;
            failed|info-denied) printf 'failed' > "$TEST_DIR/state"; printf '%s\n' 'Background saving started';;
            *)
                printf 'active' > "$TEST_DIR/state"
                (sleep 3; printf 'NEW-RDB' > "$TEST_DIR/new.rdb"; mv "$TEST_DIR/new.rdb" "$TEST_DIR/dump.rdb"; printf 'done' > "$TEST_DIR/state") >/dev/null 2>&1 &
                printf '%s\n' 'Background saving started';;
        esac;;
    *) exit 1;;
esac
`,
	}
	for name, content := range programs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runExport(t *testing.T, dir, script, redisCase string) ([]byte, []byte, error) {
	t.Helper()
	cmd := exec.Command("sh", "-s")
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = append(os.Environ(), "TEST_DIR="+dir, "REDIS_CASE="+redisCase, "PATH="+dir+":"+os.Getenv("PATH"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func fixtureFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestExportScriptDatabaseStreamsAndShellQuoting(t *testing.T) {
	for _, tc := range []struct {
		id, extension string
	}{
		{"mysql", ".sql"}, {"postgres", ".sql"}, {"mongodb", ".archive"},
		{"docker-mysql", ".sql"}, {"docker-postgres", ".sql"}, {"docker-mongodb", ".archive"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			dir := exportFixtures(t)
			marker := filepath.Join(dir, "injected")
			value := "'$(touch " + marker + ");$HOME"
			user := "user" + value
			config := map[string]interface{}{"host": "127.0.0.1", "port": "1234", "user": user, "password": value, "container_name": "test-container"}
			script, filename, err := ExportScript(tc.id, config)
			if err != nil {
				t.Fatal(err)
			}
			if filename != ".xirang-"+tc.id+tc.extension {
				t.Fatalf("unexpected filename %q", filename)
			}
			stdout, stderr, err := runExport(t, dir, script, "")
			if err != nil {
				t.Fatalf("export failed: %v, stderr %q", err, stderr)
			}
			if !bytes.Equal(stdout, []byte(ExportStart+"DUMP\x00payload\n"+ExportEnd)) {
				t.Fatalf("unexpected export bytes %q", stdout)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("shell metacharacters were executed: %v", err)
			}
			args := fixtureFile(t, dir, "args")
			if !strings.Contains(args, user) {
				t.Fatal("database user was not passed as an intact argument")
			}
			if strings.Contains(tc.id, "postgres") {
				if got := fixtureFile(t, dir, "pgpassword"); got != value {
					t.Fatal("PostgreSQL password did not reach the dump process intact")
				}
				if tc.id == "postgres" && fixtureFile(t, dir, "su-args") != "-\npostgres\n-c\n" {
					t.Fatal("host PostgreSQL must run as the postgres login user")
				}
			} else if !strings.Contains(args, value) {
				t.Fatal("database credentials were not passed intact")
			}
			if strings.HasPrefix(tc.id, "docker-") {
				dockerArgs := fixtureFile(t, dir, "docker-args")
				if strings.Contains(dockerArgs, "-t\n") {
					t.Fatal("docker export requested a tty")
				}
				if tc.id == "docker-postgres" && strings.Contains(dockerArgs, value) {
					t.Fatal("PostgreSQL secret was exposed in docker arguments")
				}
			}
		})
	}
}

func TestExportScriptRedisSaveAndFailures(t *testing.T) {
	for _, tc := range []struct {
		name, id, result string
		wantSuccess      bool
	}{
		{"host slow save", "redis", "success", true},
		{"docker slow save", "docker-redis", "success", true},
		{"failed save preserves old rdb", "redis", "failed", false},
		{"docker failed save", "docker-redis", "failed", false},
		{"docker bgsave permission denied", "docker-redis", "bgsave-denied", false},
		{"unknown server error", "redis", "unknown", false},
		{"rejected save", "redis", "rejected", false},
		{"config permission denied", "redis", "denied", false},
		{"configured path mismatch", "redis", "mismatch", false},
		{"info permission denied", "redis", "info-denied", false},
		{"server restarted", "redis", "changed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := exportFixtures(t)
			if err := os.WriteFile(filepath.Join(dir, "dump.rdb"), []byte("OLD-RDB"), 0o600); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(dir, "injected")
			password := "'$(touch " + marker + ");$HOME"
			config := map[string]interface{}{"host": "127.0.0.1", "user": "test-user", "password": password, "container_name": "test-container"}
			script, filename, err := ExportScript(tc.id, config)
			if err != nil {
				t.Fatal(err)
			}
			if filename != ".xirang-"+tc.id+".rdb" {
				t.Fatalf("unexpected filename %q", filename)
			}
			// Redirect the fixed production path into this fixture's private directory.
			script = strings.ReplaceAll(script, "/var/lib/redis", dir)
			script = strings.ReplaceAll(script, "/data", dir)
			stdout, stderr, err := runExport(t, dir, script, tc.result)
			if tc.wantSuccess {
				if err != nil || string(stdout) != ExportStart+"NEW-RDB"+ExportEnd {
					t.Fatalf("expected newly saved RDB, got %q, %v, stderr %q", stdout, err, stderr)
				}
			} else {
				want := ExportStart
				switch tc.result {
				case "failed":
					want += RedisSaveFailed
				case "denied", "info-denied", "bgsave-denied":
					want += RedisDenied
				}
				if err == nil || string(stdout) != want || len(stderr) != 0 {
					t.Fatalf("unexpected Redis failure framing or leaked response: %v", err)
				}
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("shell metacharacters were executed: %v", err)
			}
			if tc.result == "failed" && fixtureFile(t, dir, "dump.rdb") != "OLD-RDB" {
				t.Fatal("failed save changed the previous RDB")
			}
			args := fixtureFile(t, dir, "redis-args")
			if !strings.Contains(args, "--user\ntest-user\n") || !strings.Contains(args, password) {
				t.Fatal("Redis credentials were not passed intact")
			}
			if tc.id == "docker-redis" {
				dockerArgs := fixtureFile(t, dir, "docker-args")
				if strings.Contains(dockerArgs, password) || !strings.Contains(dockerArgs, "-i\n") || strings.Contains(dockerArgs, "-t\n") {
					t.Fatal("Docker Redis must receive its script on stdin without a tty or secret in argv")
				}
			}
		})
	}
}

func TestExportScriptConcurrentStreams(t *testing.T) {
	dir := exportFixtures(t)
	// Each command emits its own arguments and shares no writable fixture state.
	program := "#!/bin/sh\nprintf '%s\\n' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "mysqldump"), []byte(program), 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		user := "concurrent-" + strconv.Itoa(i)
		t.Run(user, func(t *testing.T) {
			t.Parallel()
			script, _, err := ExportScript("mysql", map[string]interface{}{"user": user})
			if err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := runExport(t, dir, script, "")
			if err != nil {
				t.Fatalf("export failed: %v, stderr %q", err, stderr)
			}
			want := "-u" + user + "\n--all-databases\n--single-transaction\n--routines\n--triggers\n"
			if string(stdout) != ExportStart+want+ExportEnd {
				t.Fatalf("concurrent export contained unexpected bytes %q", stdout)
			}
		})
	}
}

func TestExportScriptRejectsRemoteRedisAndInvalidInputs(t *testing.T) {
	for _, tc := range []struct {
		id     string
		config map[string]interface{}
	}{
		{"redis", map[string]interface{}{"host": "192.0.2.1"}},
		{"docker-redis", map[string]interface{}{"container_name": "-bad"}},
		{"mysql", map[string]interface{}{"password": "bad\x00value"}},
		{"unknown", nil},
	} {
		if _, _, err := ExportScript(tc.id, tc.config); err == nil {
			t.Fatalf("expected invalid %s configuration to fail", tc.id)
		}
	}
}
