package executor

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
)

// Start at owners, ACLs and policies referenced by this database, never at
// the cluster's login list. Walk only inherited grants down to their members.
// PG16 moved inheritance from the member role to each membership edge.
const composedPGMemberships = `SET search_path = pg_catalog;
WITH RECURSIVE db AS (SELECT oid FROM pg_database WHERE datname=current_database()),
roots(id) AS (
 SELECT DISTINCT d.refobjid FROM pg_shdepend d, db
 WHERE d.refclassid='pg_authid'::regclass AND
 (d.dbid=db.oid OR (d.dbid=0 AND d.classid='pg_database'::regclass AND d.objid=db.oid))
 UNION SELECT datdba FROM pg_database WHERE datname=current_database()
 UNION SELECT setrole FROM pg_db_role_setting,db WHERE setdatabase=db.oid AND setrole<>0
), inherited AS (
 SELECT DISTINCT m.roleid, m.member FROM pg_auth_members m
 JOIN pg_roles child ON child.oid=m.member JOIN pg_roles parent ON parent.oid=m.roleid
 WHERE parent.rolname !~ '^pg_' AND child.rolname !~ '^pg_'
 AND COALESCE((to_jsonb(m)->>'inherit_option')::boolean,child.rolinherit)
), needed(id) AS (
 SELECT id FROM roots UNION SELECT m.member FROM needed n JOIN inherited m ON m.roleid=n.id
), roles AS (
 SELECT r.oid,r.rolname,r.rolcanlogin FROM needed n JOIN pg_roles r ON r.oid=n.id WHERE r.rolname !~ '^pg_'
)
SELECT json_build_object('database',current_database(),
 'properties',CASE WHEN current_database()='postgres' THEN ` + recoverylaunch.PGDatabaseProperties + ` END,
 'roots',COALESCE((SELECT json_agg(rolname ORDER BY rolname) FROM roles JOIN roots ON roots.id=roles.oid),'[]'),
 'logins',COALESCE((SELECT json_agg(rolname ORDER BY rolname) FROM roles WHERE rolcanlogin),'[]'),
 'edges',COALESCE((SELECT json_agg(json_build_array(p.rolname,c.rolname) ORDER BY p.rolname,c.rolname)
 FROM inherited m JOIN roles p ON p.oid=m.roleid JOIN roles c ON c.oid=m.member),'[]'))`

// This action is owned by Xirang. The request is delivered on stdin, never as
// shell text or process arguments. The snapshot and dump are validated before
// any bytes are streamed to Core.
const composedDatabaseAction = composedNamespacePython + `
import hashlib, json, os, pathlib, shutil, signal, sqlite3, subprocess, sys, tempfile, threading, urllib.parse
from contextlib import closing, nullcontext
r = json.load(sys.stdin)
os.umask(0o077)
def stop(sig, frame):
    raise SystemExit(1)
signal.signal(signal.SIGTERM, stop)
signal.signal(signal.SIGHUP, stop)
# The outer owner removes this directory only after its worker group is gone.
with nullcontext(tempfile.mkdtemp(prefix="xirang-composed-")) as d:
    namespace_before = None
    namespace_after = None
    output = os.path.join(d, "capture")
    prefix = b""
    if r["kind"] == "sqlite":
        if r.get("proof_nonce"):
            namespace_before = namespace_try("sqlite", r["path"])
        p = r["path"]
        if os.path.realpath(p) != os.path.normpath(p):
            raise ValueError("database path contains symlinks")
        for suffix in ("", "-wal", "-shm", "-journal"):
            candidate = p + suffix
            if os.path.islink(candidate):
                raise ValueError("database sidecar is a symlink")
        uri = "file:" + urllib.parse.quote(p, safe="/") + "?mode=ro"
        with closing(sqlite3.connect(uri, uri=True, timeout=10)) as source:
            if r.get("probe"):
                source.execute("PRAGMA schema_version").fetchone()
                sys.stdout.buffer.write(b"XIRANG-COMPOSED-PROBE-1\n")
                sys.exit(0)
            with closing(sqlite3.connect(output)) as dest:
                source.backup(dest, pages=128, sleep=0.05)
                if dest.execute("PRAGMA journal_mode=DELETE").fetchone() != ("delete",):
                    raise ValueError("SQLite snapshot could not be closed as a standalone file")
            if r.get("proof_nonce"):
                namespace_after = namespace_try("sqlite", r["path"])
        with closing(sqlite3.connect(pathlib.Path(output).as_uri() + "?mode=ro&immutable=1", uri=True)) as check:
            if check.execute("PRAGMA integrity_check").fetchall() != [("ok",)]:
                raise ValueError("SQLite integrity check failed")
    else:
        env = {"PATH": "/usr/local/bin:/usr/bin:/bin", "LC_ALL": "C", "PGCONNECT_TIMEOUT": "10", "PGPASSWORD": r.get("password", ""), "PGUSER": r["user"], "PGDATABASE": r["database"]}
        env["XIRANG_ROLE_QUERY"] = r.get("role_query", "")
        if r["type"] == "docker-postgres":
            # This owner uses only tools present in supported stock PostgreSQL
            # images. Its input remains open as a lease; no shell text comes
            # from the request. The group leader remains alive until both
            # watchdogs are joined, so its process-group ID cannot be reused.
            script = r'''
unset BASH_ENV ENV
if ! (read -t 0 ignored </dev/null; [ "$?" -lt 2 ]) 2>/dev/null; then
    command -v bash >/dev/null 2>&1 || exit 76
    exec bash -c "$0" "$0" "$@"
fi
set -u
set +m
umask 077
exec 3<&0
for c in sh setsid mktemp mkfifo rm cat pg_dump pg_restore psql; do
    command -v "$c" >/dev/null 2>&1 || exit 76
done
d=$(mktemp -d "${TMPDIR:-/tmp}/xirang-composed-container-XXXXXXXX") || exit 76
mkfifo "$d/events" "$d/release" "$d/timer" || { rm -rf "$d"; exit 76; }
exec 4<>"$d/events"
exec 5<>"$d/timer"
setsid sh -c '
    d=$1
    mode=$2
    stopping=0
    trap '\''stopping=1'\'' TERM HUP
    if ! kill -0 -$$ 2>/dev/null; then
        printf "bad\n" > "$d/events"
        IFS= read -r release < "$d/release" || :
        exit 76
    fi
    printf "%s\n" "$$" > "$d/group-ready"
    run() {
        [ "$stopping" -eq 0 ] || return 1
        "$@" & child=$!
        if [ "$stopping" -ne 0 ]; then kill -TERM -$$ 2>/dev/null || :; fi
        wait "$child"; status=$?
        if [ "$stopping" -ne 0 ]; then
            while kill -0 "$child" 2>/dev/null; do wait "$child" 2>/dev/null || :; done
            return 1
        fi
        return "$status"
    }
    if [ "$mode" = probe ]; then
        run psql -X --no-password --tuples-only --command="SELECT 1" >/dev/null 2>&1 &&
        run pg_dump --version >/dev/null 2>&1 && run pg_restore --version >/dev/null 2>&1
    else
        roles() {
            [ -z "$XIRANG_ROLE_QUERY" ] || run psql -X -w -qAt -v ON_ERROR_STOP=1 --command="$XIRANG_ROLE_QUERY" 2>/dev/null
        }
        roles && run pg_dump --no-password --format=custom --quote-all-identifiers --no-tablespaces > "$d/dump" 2>/dev/null &&
        run pg_restore --list "$d/dump" >/dev/null 2>&1 && roles &&
        { [ "$mode" = verify-export ] || run cat "$d/dump"; }
    fi
    result=$?
    printf "done:%s\n" "$result" > "$d/events"
    IFS= read -r release < "$d/release" || exit 76
    exit "$result"
' sh "$d" "$1" &
worker=$!
(
    while :; do
        if IFS= read -r -t 2 unused <&3; then
            [ -e "$d/lease-stop" ] && break
            continue
        fi
        [ -e "$d/lease-stop" ] || printf 'stop\n' > "$d/events"
        break
    done
) &
lease=$!
(
    if ! IFS= read -r -t "$2" unused <&5; then
        [ "$(cat "$d/group-ready" 2>/dev/null)" != "$worker" ] || kill -TERM -"$worker" 2>/dev/null || :
        printf 'stop\n' > "$d/events"
        IFS= read -r -t 3 unused <&5 || :
    fi
) &
timer=$!
IFS= read -r event <&4 || event=bad
printf 'cancel\n' >&5
: > "$d/lease-stop"
wait "$lease" 2>/dev/null || :
wait "$timer" 2>/dev/null || :
case "$event" in
    done:*)
        printf 'release\n' > "$d/release"
        wait "$worker"; result=$?
        if [ "$event" != "done:$result" ]; then
            result=76
        elif [ "$result" -ne 0 ]; then
            result=75
        fi
        ;;
    bad)
        printf 'release\n' > "$d/release"
        wait "$worker" 2>/dev/null || :
        result=76
        ;;
    *)
        [ "$(cat "$d/group-ready" 2>/dev/null)" != "$worker" ] || kill -TERM -"$worker" 2>/dev/null || :
        confirmed=1
        while :; do
            if ! IFS= read -r -t 2 event <&4; then
                confirmed=0
                IFS= read -r event <&4 || event=bad
            fi
            case "$event" in done:*|bad) break;; esac
        done
        if [ "$event" = bad ]; then
            printf 'release\n' > "$d/release"
            wait "$worker" 2>/dev/null || :
            result=76
        else
            printf 'release\n' > "$d/release"
            wait "$worker" 2>/dev/null || :
            if [ "$confirmed" -eq 1 ]; then result=75; else result=76; fi
        fi
        ;;
esac
if kill -0 -"$worker" 2>/dev/null; then
    result=76
else
    rm -rf "$d" || result=76
    [ ! -e "$d" ] || result=76
fi
if [ "$result" -eq 75 ]; then printf 'XIRANG-COMPOSED-CLEAN:%s\n' "$3" >&2; fi
exit "$result"
'''
            seconds = max(1, (r.get("budget_millis", 1800000) + 999) // 1000)
            receipt = os.urandom(16).hex()
            mode = "verify-export" if r.get("verify_export") else "probe" if r.get("probe") else "capture"
            args = ["docker", "exec", "-i", "-e", "PGPASSWORD", "-e", "PGCONNECT_TIMEOUT", "-e", "PGUSER", "-e", "PGDATABASE", "-e", "XIRANG_ROLE_QUERY", r["container"], "sh", "-c", script, script, mode, str(seconds), receipt]
            with open(output, "xb") as f, tempfile.TemporaryFile() as errors:
                child = subprocess.Popen(args, env=env, stdin=subprocess.PIPE, stdout=f, stderr=errors)
                def clean_failure(status):
                    if status != 75:
                        return False
                    errors.seek(0, os.SEEK_END)
                    errors.seek(max(0, errors.tell() - 8192))
                    return ("XIRANG-COMPOSED-CLEAN:" + receipt).encode() in errors.read().splitlines()
                os.set_blocking(child.stdin.fileno(), False)
                lease_stop = threading.Event()
                def renew():
                    while not lease_stop.wait(0.5):
                        try:
                            os.write(child.stdin.fileno(), b'\n')
                        except (OSError, ValueError):
                            return
                lease_thread = threading.Thread(target=renew, daemon=True)
                lease_thread.start()
                try:
                    status = child.wait()
                except SystemExit:
                    lease_stop.set()
                    lease_thread.join()
                    child.stdin.close()
                    try:
                        status = child.wait(timeout=3)
                    except subprocess.TimeoutExpired:
                        sys.exit(76)
                    sys.exit(75 if clean_failure(status) else 76)
                finally:
                    lease_stop.set()
                    lease_thread.join()
                    child.stdin.close()
                if status != 0:
                    sys.exit(75 if clean_failure(status) else 76)
            if mode == "verify-export":
                # Only two role snapshots leave the leased container. The
                # archive remains private there and has already been removed.
                with open(output, "rb") as f:
                    before = f.readline(256 * 1024)
                    if not before.endswith(b"\n") or before != f.readline(256 * 1024) or f.read(1) or json.loads(before)["database"] != r["database"]:
                        sys.exit(75)
        else:
            env.update(PGHOST=r["host"], PGPORT=r["port"])
            def run(args, out=None):
                subprocess.run(args, env=env, stdin=subprocess.DEVNULL, stdout=out or subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=True)
            if r.get("probe"):
                run(["psql", "-X", "--no-password", "--tuples-only", "--command=SELECT 1"])
                run(["pg_dump", "--version"])
                run(["pg_restore", "--version"])
            else:
                query = env["XIRANG_ROLE_QUERY"]
                def roles():
                    if not query:
                        return b""
                    return subprocess.check_output(["psql", "-X", "-w", "-qAt", "-v", "ON_ERROR_STOP=1", "--command=" + query], env=env, stdin=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                before = roles()
                with open(output, "xb") as f:
                    run(["pg_dump", "--no-password", "--format=custom", "--quote-all-identifiers", "--no-tablespaces"], f)
                run(["pg_restore", "--list", output])
                # Keep the dump native. The prefix is only on the leased wire.
                prefix = before + roles()
        if r.get("probe"):
            sys.stdout.buffer.write(b"XIRANG-COMPOSED-PROBE-1\n")
            sys.exit(0)
    with open(output, "rb") as f:
        digest = hashlib.sha256(prefix)
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            digest.update(chunk)
        size = f.tell() + len(prefix)
        if size <= 0:
            raise ValueError("empty database capture")
        if r.get("proof_nonce"):
            evidence = namespace_before[2] if namespace_before is not None and namespace_before == namespace_after else b""
            sys.stdout.buffer.write(("XIRANG-COMPOSED-2 %d %s %s %d %s\n" % (size, digest.hexdigest(), r["proof_nonce"], len(evidence), hashlib.sha256(evidence).hexdigest())).encode("ascii"))
            sys.stdout.buffer.write(evidence)
        else:
            sys.stdout.buffer.write(("XIRANG-COMPOSED-1 %d %s\n" % (size, digest.hexdigest())).encode("ascii"))
        sys.stdout.buffer.write(prefix)
        f.seek(0)
        shutil.copyfileobj(f, sys.stdout.buffer, 1024 * 1024)
`

// The SSH owner stays responsive even while SQLite is blocked inside C or a
// PostgreSQL tool is blocked. Its stdin is an owned lease; EOF and signals
// revoke it. The request and credentials never appear in a command argument.
var composedDatabaseSupervisor = `
import json, os, select, shutil, signal, subprocess, sys, tempfile, time
worker_code = ` + strconv.Quote(composedDatabaseAction) + `
stopping = False
def stop(sig, frame):
    global stopping
    stopping = True
signal.signal(signal.SIGTERM, stop)
signal.signal(signal.SIGHUP, stop)
raw = bytearray()
while len(raw) <= 65536 and not stopping:
    b = os.read(0, 1)
    if not b:
        sys.exit(76)
    if b == b'\n':
        break
    raw.extend(b)
else:
    sys.exit(76)
r = json.loads(raw)
budget = r.get('budget_millis', 0)
if not isinstance(budget, int) or budget <= 0 or budget > 1800000:
    sys.exit(76)
deadline = time.monotonic() + budget / 1000.0
root = tempfile.mkdtemp(prefix='xirang-composed-owner-')
worker = None
code = 76
try:
    env = os.environ.copy()
    env['TMPDIR'] = root
    worker = subprocess.Popen([sys.executable, '-c', worker_code], stdin=subprocess.PIPE,
                              stdout=sys.stdout.buffer, stderr=subprocess.DEVNULL,
                              env=env, start_new_session=True)
    worker.stdin.write(json.dumps(r).encode())
    worker.stdin.close()
    def exited():
        return os.waitid(os.P_PID, worker.pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None
    lease_until = time.monotonic() + 4.0
    while not exited() and not stopping:
        remaining = min(deadline, lease_until) - time.monotonic()
        if remaining <= 0:
            stopping = True
            break
        readable, _, _ = select.select([0], [], [], min(remaining, 0.1))
        if readable:
            if os.read(0, 1) != b'\n':
                stopping = True
            else:
                lease_until = time.monotonic() + 4.0
    if stopping:
        try:
            if r.get('type') == 'docker-postgres':
                os.kill(worker.pid, signal.SIGTERM)
            else:
                os.killpg(worker.pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
        limit = time.monotonic() + 3.5
        while not exited() and time.monotonic() < limit:
            time.sleep(0.02)
        try:
            os.killpg(worker.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        status = worker.wait()
        if r.get('type') != 'docker-postgres' or status == 75:
            code = 75
    else:
        status = worker.wait()
        if status == 0:
            code = 0
        elif (r.get('type') == 'docker-postgres' and status == 75) or (r.get('type') != 'docker-postgres' and status == 1):
            code = 75
finally:
    group_gone = worker is None
    if worker is not None:
        try:
            os.killpg(worker.pid, 0)
        except ProcessLookupError:
            group_gone = True
        except OSError:
            pass
    if group_gone:
        try:
            shutil.rmtree(root)
        except Exception:
            code = 76
        if os.path.lexists(root):
            code = 76
    else:
        code = 76
sys.exit(code)
`

type composedDatabaseRequest struct {
	Kind         string `json:"kind"`
	Path         string `json:"path,omitempty"`
	Type         string `json:"type,omitempty"`
	Host         string `json:"host,omitempty"`
	Port         string `json:"port,omitempty"`
	User         string `json:"user,omitempty"`
	Password     string `json:"password,omitempty"`
	Container    string `json:"container,omitempty"`
	Database     string `json:"database,omitempty"`
	Probe        bool   `json:"probe,omitempty"`
	VerifyExport bool   `json:"verify_export,omitempty"`
	ProofNonce   string `json:"proof_nonce,omitempty"`
	BudgetMillis int64  `json:"budget_millis,omitempty"`
	RoleQuery    string `json:"role_query,omitempty"`
}

func composedValidDatabase(s string) bool {
	return s != "" && len(s) <= 63 && !strings.ContainsAny(s, "\x00\r\n")
}

func composedDatabaseRequestFor(ctx context.Context, src backupsource.Source, resolve composedResolver) (composedDatabaseRequest, error) {
	req := composedDatabaseRequest{Kind: src.Kind, Path: src.Path, Database: src.Database}
	if src.Kind == "sqlite" {
		return req, nil
	}
	if resolve == nil {
		return req, fmt.Errorf("PostgreSQL credential unavailable")
	}
	cred, err := resolve(ctx, src.CredentialID)
	if err != nil {
		return req, fmt.Errorf("PostgreSQL credential unavailable")
	}
	if cred.Type != "postgres" && cred.Type != "docker-postgres" {
		return req, fmt.Errorf("unsupported PostgreSQL credential")
	}
	var cfg struct {
		Host      string `json:"host"`
		Port      string `json:"port"`
		User      string `json:"user"`
		Password  string `json:"password"`
		Container string `json:"container_name"`
	}
	if json.Unmarshal([]byte(cred.Config), &cfg) != nil {
		return req, fmt.Errorf("invalid PostgreSQL credential")
	}
	if strings.TrimSpace(cfg.User) == "" || strings.ContainsAny(cfg.User+cfg.Host+cfg.Port+cfg.Password+cfg.Container, "\x00\r\n") {
		return req, fmt.Errorf("invalid PostgreSQL credential")
	}
	if cred.Type == "postgres" && strings.TrimSpace(cfg.Host) == "" {
		return req, fmt.Errorf("PostgreSQL host is required")
	}
	if cred.Type == "docker-postgres" && (strings.TrimSpace(cfg.Container) == "" || strings.HasPrefix(cfg.Container, "-")) {
		return req, fmt.Errorf("PostgreSQL container is required")
	}
	if cfg.Port == "" {
		cfg.Port = "5432"
	}
	req.Type, req.Host, req.Port, req.User, req.Password, req.Container = cred.Type, cfg.Host, cfg.Port, cfg.User, cfg.Password, cfg.Container
	if id, _, service, ok := composePGProof(ctx, src.ID); ok {
		if req.Type != "docker-postgres" || service == "" || len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" || !composePGCredentialMatches(ctx, src.ID, req.Container) {
			return composedDatabaseRequest{}, errors.New("PostgreSQL source instance mismatch")
		}
		req.Container = id
	}
	return req, nil
}

func captureComposedDatabase(ctx context.Context, task model.Task, src backupsource.Source, resolve composedResolver, output string, proof *composedRemoteProof, inventory ...*backupsource.InventoryItem) error {
	if src.Kind == backupsource.KindPostgres && !composedValidDatabase(src.Database) {
		return errors.New("invalid PostgreSQL source database")
	}
	req, err := composedDatabaseRequestFor(ctx, src, resolve)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	var out io.Writer = f
	var roles *pgCapturedDump
	if src.Kind == backupsource.KindPostgres && len(inventory) > 0 && inventory[0].StartedAt != nil {
		req.RoleQuery = composedPGMemberships
		roles = &pgCapturedDump{Writer: f, database: src.Database}
		_, roles.project, roles.service, _ = composePGProof(ctx, src.ID)
		out = roles
	}
	runErr := runComposedDatabaseActionWithProof(ctx, task, req, out, proof)
	closeErr := f.Close()
	if runErr != nil {
		return runErr
	}
	if closeErr != nil {
		return closeErr
	}
	if roles != nil {
		if len(roles.payload) == 0 {
			return errors.New("PostgreSQL role evidence missing")
		}
		sealed, err := backupsource.SealConfig(src.Output, roles.payload)
		if err != nil {
			return errors.New("PostgreSQL role evidence sealing failed")
		}
		inventory[0].PGRoleEvidence = string(sealed)
	}
	return nil
}

type pgCapturedDump struct {
	io.Writer
	database         string
	project, service string
	payload          []byte
}

func (p *pgCapturedDump) receive(wire io.Reader) error {
	reader := bufio.NewReaderSize(wire, 256<<10)
	first, err := reader.ReadSlice('\n')
	if err != nil {
		return errors.New("PostgreSQL role evidence unavailable or oversized")
	}
	before := bytes.Clone(first)
	after, err := reader.ReadSlice('\n')
	if err != nil || !bytes.Equal(before, after) {
		return errors.New("PostgreSQL role dependencies changed during capture")
	}
	var scope struct {
		Database string `json:"database"`
	}
	if json.Unmarshal(before, &scope) != nil || scope.Database != p.database {
		return errors.New("PostgreSQL role evidence database mismatch")
	}
	if magic, err := reader.Peek(5); err != nil || string(magic) != "PGDMP" {
		return errors.New("invalid PostgreSQL archive")
	}
	hash := sha256.New()
	if _, err = io.Copy(io.MultiWriter(p.Writer, hash), reader); err != nil {
		return errors.New("incomplete PostgreSQL archive")
	}
	p.payload, err = json.Marshal(struct {
		Digest  string          `json:"digest"`
		Roles   json.RawMessage `json:"roles"`
		Project string          `json:"project_path,omitempty"`
		Service string          `json:"service,omitempty"`
	}{hex.EncodeToString(hash.Sum(nil)), before, p.project, p.service})
	return err
}

// consumeComposedDatabaseFrame verifies the complete helper response, including
// its final EOF, before a captured source can be marked verified.
func consumeComposedDatabaseFrame(input io.Reader, output io.Writer, probe bool) error {
	return consumeComposedDatabaseFrameWithProof(input, output, probe, "", nil)
}

func consumeComposedDatabaseFrameWithProof(input io.Reader, output io.Writer, probe bool, nonce string, proof *composedRemoteProof) error {
	reader := bufio.NewReaderSize(input, 256)
	header, err := reader.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("invalid database source frame header")
	}
	if probe {
		if string(header) != "XIRANG-COMPOSED-PROBE-1\n" {
			return fmt.Errorf("invalid database source frame")
		}
	} else {
		fields := strings.Split(strings.TrimSuffix(string(header), "\n"), " ")
		v2 := len(fields) == 6 && fields[0] == "XIRANG-COMPOSED-2"
		if !v2 && (len(fields) != 3 || fields[0] != "XIRANG-COMPOSED-1") {
			return fmt.Errorf("invalid database source frame format")
		}
		size, parseErr := strconv.ParseInt(fields[1], 10, 64)
		expected, hashErr := hex.DecodeString(fields[2])
		if parseErr != nil || size <= 0 || strconv.FormatInt(size, 10) != fields[1] || hashErr != nil || len(expected) != sha256.Size || hex.EncodeToString(expected) != fields[2] {
			return fmt.Errorf("invalid database source frame length or checksum")
		}
		if v2 {
			proofSize, proofSizeErr := strconv.ParseInt(fields[4], 10, 64)
			proofHash, proofHashErr := hex.DecodeString(fields[5])
			if proofSizeErr != nil || proofSize < 0 || proofSize > composedNamespaceProofLimit || strconv.FormatInt(proofSize, 10) != fields[4] || proofHashErr != nil || len(proofHash) != sha256.Size || hex.EncodeToString(proofHash) != fields[5] {
				return fmt.Errorf("invalid database namespace frame length or checksum")
			}
			evidence := make([]byte, proofSize)
			if _, err := io.ReadFull(reader, evidence); err != nil {
				return fmt.Errorf("incomplete database source frame")
			}
			digest := sha256.Sum256(evidence)
			if !bytes.Equal(digest[:], proofHash) {
				return fmt.Errorf("database source frame checksum mismatch")
			}
			if proof != nil && nonce != "" && fields[3] == nonce {
				*proof = decodeComposedNamespaceProof(evidence)
			}
		}
		hash := sha256.New()
		if pg, ok := output.(*pgCapturedDump); ok {
			limited := &io.LimitedReader{R: reader, N: size}
			if err := pg.receive(io.TeeReader(limited, hash)); err != nil {
				return err
			}
			if limited.N != 0 {
				return errors.New("incomplete PostgreSQL archive")
			}
		} else if _, err := io.CopyN(io.MultiWriter(output, hash), reader, size); err != nil {
			return fmt.Errorf("incomplete database source frame")
		}
		if !bytes.Equal(hash.Sum(nil), expected) {
			return fmt.Errorf("database source frame checksum mismatch")
		}
	}
	if _, err := reader.ReadByte(); err != io.EOF {
		return fmt.Errorf("invalid database source frame ending")
	}
	return nil
}

func runComposedDatabaseAction(ctx context.Context, task model.Task, req composedDatabaseRequest, output io.Writer) error {
	return runComposedDatabaseActionWithProof(ctx, task, req, output, nil)
}

func runComposedDatabaseActionWithProof(ctx context.Context, task model.Task, req composedDatabaseRequest, output io.Writer, proof *composedRemoteProof) error {
	timeout := 30 * time.Minute
	if req.VerifyExport {
		if !req.Probe || req.Type != "docker-postgres" || req.Kind != backupsource.KindPostgres || len(req.Container) != 64 || strings.Trim(req.Container, "0123456789abcdef") != "" || !composedValidDatabase(req.Database) {
			return errors.New("PostgreSQL export verification requires a bound source")
		}
		req.RoleQuery = composedPGMemberships
	} else if req.Probe {
		timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var payload []byte
	var err error
	if proof != nil && req.Kind == "sqlite" && !req.Probe && strings.TrimSpace(task.Node.Host) == "" {
		req.ProofNonce = composedProofNonce()
	}
	if strings.TrimSpace(task.Node.Host) == "" {
		return runLocalComposedDatabaseAction(ctx, cancel, req, output, proof)
	}
	var client *ssh.Client
	if proof != nil && req.Kind == "sqlite" && !req.Probe {
		if pinned := prepareComposedPinnedHosts(); pinned != nil {
			client, _ = pinned.dial(ctx, task.Node)
			pinned.cleanup()
			if client != nil {
				req.ProofNonce = composedProofNonce()
			}
		}
	}
	if client == nil {
		client, err = DialSSHForNodePurpose(ctx, task.Node, sshutil.PurposeTaskBackup)
		if err != nil {
			return fmt.Errorf("database source SSH connection failed")
		}
	}
	// Remote cleanup is established by the supervisor's completion status below.
	defer func() { _ = client.Close() }()
	deadline, ok := ctx.Deadline()
	if !ok {
		return fmt.Errorf("database source action deadline unavailable")
	}
	req.BudgetMillis = time.Until(deadline).Milliseconds()
	if req.BudgetMillis <= 0 {
		return context.DeadlineExceeded
	}
	payload, err = json.Marshal(req)
	if err != nil {
		return fmt.Errorf("invalid database request")
	}
	runner := sshutil.NewSSHCommandRunnerWithGracefulLease(client, 1, 5*time.Second)
	stream, err := runner.OpenRawExecution(ctx, sshutil.RawCommandSpec{
		Command:     "exec python3 -c " + ShellEscape(composedDatabaseSupervisor),
		SecretStdin: &sshutil.SecretStdin{Value: payload, AppendNewline: true, HoldOpen: true, LeaseInterval: time.Second},
	})
	if err != nil {
		if errors.Is(err, sshutil.ErrCommandNotStarted) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("database source SSH action failed")
		}
		if ctx.Err() != nil {
			return markRemoteExecutionUnknown(fmt.Errorf("%w: remote database cleanup unconfirmed", ctx.Err()))
		}
		return markRemoteExecutionUnknown(fmt.Errorf("database source SSH action failed: remote database cleanup unconfirmed"))
	}
	frameErr := consumeComposedDatabaseFrameWithProof(stream, output, req.Probe, req.ProofNonce, proof)
	if frameErr != nil {
		_ = stream.Cancel()
	}
	completion, joinErr := stream.Join()
	confirmed := completion.ExitCodeKnown && (completion.ExitCode == 0 || completion.ExitCode == 75)
	if ctx.Err() != nil {
		if !confirmed {
			return markRemoteExecutionUnknown(fmt.Errorf("%w: remote database cleanup unconfirmed", ctx.Err()))
		}
		return ctx.Err()
	}
	if frameErr != nil {
		if !confirmed {
			return markRemoteExecutionUnknown(fmt.Errorf("%w: remote database cleanup unconfirmed", frameErr))
		}
		return frameErr
	}
	if joinErr != nil || !completion.ExitCodeKnown || completion.ExitCode != 0 {
		if !completion.ExitCodeKnown || completion.ExitCode == 76 {
			return markRemoteExecutionUnknown(fmt.Errorf("database source SSH action failed: remote database cleanup unconfirmed"))
		}
		return fmt.Errorf("database source SSH action failed")
	}
	return nil
}

type composedDatabaseEOFReader struct {
	io.Reader
	eof bool
}

func (r *composedDatabaseEOFReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		r.eof = true
	}
	return n, err
}

func runLocalComposedDatabaseAction(ctx context.Context, cancel context.CancelFunc, req composedDatabaseRequest, output io.Writer, proof *composedRemoteProof) (result error) {
	if deadline, ok := ctx.Deadline(); ok {
		req.BudgetMillis = time.Until(deadline).Milliseconds()
		if req.BudgetMillis <= 0 {
			return context.DeadlineExceeded
		}
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("invalid database request")
	}
	root, err := os.MkdirTemp("", "xirang-composed-owner-")
	if err != nil {
		return fmt.Errorf("database source action failed")
	}
	groupGone := true
	defer func() {
		if !groupGone {
			if result == nil {
				result = markRemoteExecutionUnknown(fmt.Errorf("local database cleanup unconfirmed"))
			} else {
				result = markRemoteExecutionUnknown(fmt.Errorf("%w: local database cleanup unconfirmed", result))
			}
			return
		}
		if err := os.RemoveAll(root); err != nil {
			if result == nil {
				result = markRemoteExecutionUnknown(fmt.Errorf("local database cleanup unconfirmed"))
			} else {
				result = markRemoteExecutionUnknown(fmt.Errorf("%w: local database cleanup unconfirmed", result))
			}
		}
	}()
	cmd := exec.CommandContext(ctx, "python3", "-c", composedDatabaseAction)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = append(os.Environ(), "TMPDIR="+root)
	cmd.Stdin, cmd.Stderr = bytes.NewReader(payload), io.Discard
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("database source action failed")
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("database source action failed")
	}
	groupGone = false
	reader := &composedDatabaseEOFReader{Reader: stdout}
	frameErr := consumeComposedDatabaseFrameWithProof(reader, output, req.Probe, req.ProofNonce, proof)
	contextErr := ctx.Err()
	canceledByParser := false
	if frameErr != nil && !reader.eof {
		canceledByParser = true
		cancel()
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var waitErr error
	if frameErr != nil && reader.eof {
		timer := time.NewTimer(5 * time.Second)
		select {
		case waitErr = <-waited:
			timer.Stop()
		case <-timer.C:
			canceledByParser = true
			cancel()
			waitErr = <-waited
		}
	} else {
		waitErr = <-waited
	}
	groupGone = syscall.Kill(-cmd.Process.Pid, 0) == syscall.ESRCH
	if !canceledByParser && contextErr == nil {
		contextErr = ctx.Err()
	}
	if contextErr != nil {
		if req.Type == "docker-postgres" || !groupGone {
			return markRemoteExecutionUnknown(fmt.Errorf("%w: local database cleanup unconfirmed", contextErr))
		}
		return contextErr
	}
	if frameErr != nil {
		cleanDockerFailure := req.Type == "docker-postgres" && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 75
		if (req.Type == "docker-postgres" && !cleanDockerFailure) || !groupGone {
			return markRemoteExecutionUnknown(fmt.Errorf("%w: local database cleanup unconfirmed", frameErr))
		}
		return frameErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if waitErr != nil {
		return fmt.Errorf("database source action failed")
	}
	return nil
}
