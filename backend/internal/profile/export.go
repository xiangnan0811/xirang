package profile

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// ExportStart and ExportEnd delimit a complete command payload. The receiver
// checks the exact boundaries, never searches inside binary data for a marker.
const (
	ExportStart = "XIRANG-EXPORT-1\n"
	ExportEnd   = "\nXIRANG-EXPORT-END-1\n"
	// Failure markers fit in the withheld trailer and are never part of an RDB.
	RedisDenied     = "REDIS-DENIED"
	RedisSaveFailed = "REDIS-SAVE-FAILED"
)

func frameExport(command string) string {
	return "printf '%s' " + shellQuote(ExportStart) + " || exit 1\n(\n" + command + "\n) || exit 1\nprintf '%s' " + shellQuote(ExportEnd) + "\n"
}

// ExportFilename returns the fixed export name for a supported built-in profile.
func ExportFilename(id string) (string, bool) {
	base := strings.TrimPrefix(id, "docker-")
	var extension string
	switch base {
	case "mysql", "postgres":
		extension = ".sql"
	case "mongodb":
		extension = ".archive"
	case "redis":
		extension = ".rdb"
	default:
		return "", false
	}
	return ".xirang-" + id + extension, true
}

// IsBuiltinExportFilename accepts only names produced by ExportFilename.
func IsBuiltinExportFilename(name string) bool {
	for _, id := range [...]string{"mysql", "postgres", "mongodb", "redis", "docker-mysql", "docker-postgres", "docker-mongodb", "docker-redis"} {
		if expected, ok := ExportFilename(id); ok && name == expected {
			return true
		}
	}
	return false
}

// ExportScript returns a POSIX shell script that frames the export on stdout.
// The caller supplies the script on stdin to a non-PTY SSH session and must discard
// all output if the script or its transport fails.
func ExportScript(id string, config map[string]interface{}) (script, filename string, err error) {
	if _, ok := GetProfile(id); !ok {
		return "", "", fmt.Errorf("unknown profile")
	}
	values := make(map[string]string, 5)
	for _, key := range []string{"host", "port", "user", "password", "container_name"} {
		value := config[key]
		switch v := value.(type) {
		case nil:
		case string:
			values[key] = v
		case json.Number:
			values[key] = string(v)
		case float64:
			values[key] = strconv.FormatFloat(v, 'f', -1, 64)
		default:
			return "", "", fmt.Errorf("invalid profile configuration field %s", key)
		}
		if strings.ContainsRune(values[key], '\x00') {
			return "", "", fmt.Errorf("invalid profile configuration field %s", key)
		}
	}
	isDocker := strings.HasPrefix(id, "docker-")
	if isDocker && (values["container_name"] == "" || strings.HasPrefix(values["container_name"], "-")) {
		return "", "", fmt.Errorf("invalid profile container name")
	}
	base := strings.TrimPrefix(id, "docker-")
	filename, _ = ExportFilename(id)
	args := []string{}
	add := func(flag, key string) {
		if values[key] != "" {
			args = append(args, flag, values[key])
		}
	}
	var command string
	switch base {
	case "mysql":
		// Short options with attached values cannot be mistaken for another option.
		for _, field := range []struct{ flag, key string }{{"-u", "user"}, {"-p", "password"}} {
			if values[field.key] != "" {
				args = append(args, field.flag+values[field.key])
			}
		}
		if !isDocker {
			for _, field := range []struct{ flag, key string }{{"-h", "host"}, {"-P", "port"}} {
				if values[field.key] != "" {
					args = append(args, field.flag+values[field.key])
				}
			}
		}
		args = append(args, "--all-databases", "--single-transaction", "--routines", "--triggers")
		command = shellCommand("mysqldump", args)
	case "postgres":
		if !isDocker {
			add("-h", "host")
			add("-p", "port")
		}
		add("-U", "user")
		command = shellCommand("pg_dumpall", args)
		if !isDocker {
			if values["password"] != "" {
				command = "PGPASSWORD=" + shellQuote(values["password"]) + " " + command
			}
			// Login profiles run before this command. Any banner must appear
			// outside the frame so it cannot silently corrupt the SQL.
			return "exec su - postgres -c " + shellQuote(frameExport(command)) + "\n", filename, nil
		}
	case "mongodb":
		if !isDocker {
			add("--host", "host")
			add("--port", "port")
		}
		add("--username", "user")
		add("--password", "password")
		args = append(args, "--archive")
		command = shellCommand("mongodump", args)
	case "redis":
		if !isDocker {
			host := values["host"]
			switch host {
			case "", "127.0.0.1", "::1":
			case "localhost":
				values["host"] = "127.0.0.1"
			default:
				return "", "", fmt.Errorf("redis export requires a local loopback host")
			}
			add("-h", "host")
			add("-p", "port")
		}
		add("--user", "user")
		add("-a", "password")
		path := "/var/lib/redis/dump.rdb"
		if isDocker {
			path = "/data/dump.rdb"
		}
		command = redisExportScript(shellCommand("redis-cli", append([]string{"--raw"}, args...)), path)
	}
	if isDocker {
		if base == "redis" || (base == "postgres" && values["password"] != "") {
			if base == "postgres" {
				command = "PGPASSWORD=" + shellQuote(values["password"]) + " " + command + "\n"
			}
			// Supply the script over stdin, so its credentials are not docker argv.
			return "printf '%s' " + shellQuote(frameExport(command)) + " | " + shellCommand("docker", []string{"exec", "-i", values["container_name"], "sh", "-s"}) + "\n", filename, nil
		}
		command = "docker exec " + shellQuote(values["container_name"]) + " " + command
	}
	return frameExport(command), filename, nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func shellCommand(name string, args []string) string {
	var b strings.Builder
	b.WriteString(name)
	for _, arg := range args {
		b.WriteByte(' ')
		b.WriteString(shellQuote(arg))
	}
	return b.String()
}

// Redis writes a new RDB by rename. Check the instance and its configured path,
// wait for a successful accepted save, then open and pin the replaced inode.
// Only fixed markers may cross the command boundary on failure. Keep the
// checks in the current shell so nested substitutions cannot swallow them.
func redisExportScript(cli, path string) string {
	return `set -eu
fail() { exit 1; }
redis() {
    reply=$(` + cli + ` "$@" 2>/dev/null) || fail
    case "$reply" in
        NOPERM|NOPERM\ *|'(error) NOPERM'|'(error) NOPERM '*) printf '%s' '` + RedisDenied + `'; fail;;
    esac
}
field() { printf '%s\n' "$1" | tr -d '\r' | sed -n "s/^$2://p"; }
server_id() {
    redis INFO server
    id=$(field "$reply" run_id)
    case "$id" in ''|*[!0-9a-f]*) fail;; esac
    [ "${#id}" -eq 40 ] || fail
}
check_path() {
    redis CONFIG GET dir
    [ "$(printf '%s' "$reply" | tr -d '\r')" = "$(printf 'dir\n%s' "$expected_dir")" ] || fail
    redis CONFIG GET dbfilename
    [ "$(printf '%s' "$reply" | tr -d '\r')" = "$(printf 'dbfilename\ndump.rdb')" ] || fail
}
rdb=` + shellQuote(path) + `
expected_dir=` + shellQuote(strings.TrimSuffix(path, "/dump.rdb")) + `
check_path
server_id
before_id=$id
[ ! -L "$rdb" ] || fail
if [ -f "$rdb" ]; then
    old=$(stat -Lc '%d:%i' "$rdb") || fail
else
    old=missing
fi
redis BGSAVE
[ "$reply" = 'Background saving started' ] || fail
remaining=3600
while :; do
    redis INFO persistence
    active=$(field "$reply" rdb_bgsave_in_progress)
    case "$active" in
        0) break;;
        1) ;;
        *) fail;;
    esac
    [ "$remaining" -gt 0 ] || fail
    remaining=$((remaining - 1))
    sleep 1
done
status=$(field "$reply" rdb_last_bgsave_status)
server_id
[ "$id" = "$before_id" ] || fail
case "$status" in
    ok) ;;
    err) printf '%s' '` + RedisSaveFailed + `'; fail;;
    *) fail;;
esac
check_path
[ ! -L "$rdb" ] || fail
exec 3< "$rdb" || fail
[ -f /proc/self/fd/3 ] || fail
pinned=$(stat -Lc '%d:%i' /proc/self/fd/3) || fail
current=$(stat -Lc '%d:%i' "$rdb") || fail
[ "$pinned" = "$current" ] && [ "$pinned" != "$old" ] || fail
cat <&3 || fail
server_id
[ "$id" = "$before_id" ] || fail
`
}
