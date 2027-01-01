package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"

	_ "github.com/mattn/go-sqlite3"
)

func TestComposedCaptureIncludesSQLiteWALAndExcludesSidecars(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync unavailable")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	source := filepath.Join(t.TempDir(), `source[*]?\data`)
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "document.txt"), []byte("ordinary file"), 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(source, "app.db")
	db, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: dbPath}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	}()
	if _, err = db.Exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE item (value TEXT); INSERT INTO item VALUES ('committed in WAL')"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(dbPath + "-wal"); err != nil {
		t.Fatalf("WAL fixture: %v", err)
	}
	secondPath := filepath.Join(source, "ledger[active].sqlite")
	second, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: secondPath}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := second.Close(); err != nil {
			t.Errorf("close second database: %v", err)
		}
	}()
	if _, err = second.Exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE item (value TEXT); INSERT INTO item VALUES ('second WAL database')"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(secondPath + "-wal"); err != nil {
		t.Fatalf("second WAL fixture: %v", err)
	}
	if err := runComposedDatabaseAction(context.Background(), model.Task{}, composedDatabaseRequest{Kind: "sqlite", Path: dbPath, Probe: true}, io.Discard); err != nil {
		t.Fatalf("SQLite probe: %v", err)
	}
	cfg := backupsource.Config{Version: 1, Sources: []backupsource.Source{
		{ID: "database", Kind: "sqlite", Path: dbPath, Output: "app/app.db"},
		{ID: "ledger", Kind: "sqlite", Path: secondPath, Output: "app/ledger[active].sqlite"},
		{ID: "files", Kind: "files", Path: source, Output: "app"},
	}}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	capture, err := PrepareComposedBackup(context.Background(), model.Task{BackupSourcesJSON: string(encoded)}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tree := capture.Path()
	defer func() {
		if err := capture.Close(); err != nil {
			t.Errorf("close capture: %v", err)
		}
	}()
	if got, err := os.ReadFile(filepath.Join(tree, "app", "document.txt")); err != nil || string(got) != "ordinary file" {
		t.Fatalf("file: %q, %v", got, err)
	}
	for name, want := range map[string]string{"app.db": "committed in WAL", "ledger[active].sqlite": "second WAL database"} {
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, err := os.Lstat(filepath.Join(tree, "app", name+suffix)); !os.IsNotExist(err) {
				t.Fatalf("sidecar %s%s exists or stat failed: %v", name, suffix, err)
			}
		}
		snapshot, err := sql.Open("sqlite3", "file:"+filepath.Join(tree, "app", name)+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		var value string
		err = snapshot.QueryRow("SELECT value FROM item").Scan(&value)
		closeErr := snapshot.Close()
		if err != nil || value != want {
			t.Fatalf("snapshot %s value %q: %v", name, value, err)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	inventoryBytes, err := os.ReadFile(filepath.Join(tree, backupsource.InventoryPath))
	if err != nil {
		t.Fatal(err)
	}
	var inventory backupsource.Inventory
	if err = json.Unmarshal(inventoryBytes, &inventory); err != nil || inventory.Version != 1 || len(inventory.Sources) != 3 {
		t.Fatalf("inventory: %s %v", inventoryBytes, err)
	}
	if strings.Contains(string(inventoryBytes), source) {
		t.Fatalf("inventory leaks source path: %s", inventoryBytes)
	}
	if err = capture.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(tree); !os.IsNotExist(err) {
		t.Fatalf("capture was not removed: %v", err)
	}
}

func TestComposedCaptureFailureRemovesPrivateTree(t *testing.T) {
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	cfg := backupsource.Config{Version: 1, Sources: []backupsource.Source{{ID: "missing", Kind: "sqlite", Path: filepath.Join(t.TempDir(), "missing.db"), Output: "db"}}}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	capture, err := PrepareComposedBackup(context.Background(), model.Task{BackupSourcesJSON: string(encoded)}, nil, nil, nil)
	if err == nil || capture != nil {
		t.Fatalf("expected failed atomic capture: %v %v", capture, err)
	}
}

func TestComposedDatabaseNameValidation(t *testing.T) {
	for _, value := range []string{"", "database\nname"} {
		if composedValidDatabase(value) {
			t.Fatalf("accepted invalid database name %q", value)
		}
	}
	for _, value := range []string{"postgresql://other/db", "name='quoted'"} {
		if !composedValidDatabase(value) {
			t.Fatalf("rejected literal database name %q", value)
		}
	}
}

func TestComposedDatabaseFrameValidation(t *testing.T) {
	payload := []byte("database capture")
	digest := sha256.Sum256(payload)
	header := fmt.Sprintf("XIRANG-COMPOSED-1 %d %x\n", len(payload), digest)
	valid := header + string(payload)
	for _, tc := range []struct {
		name, data string
		probe, ok  bool
	}{
		{"valid capture", valid, false, true},
		{"empty", "", false, false},
		{"zero length", fmt.Sprintf("XIRANG-COMPOSED-1 0 %x\n", sha256.Sum256(nil)), false, false},
		{"truncated header", header[:len(header)-1], false, false},
		{"truncated body", valid[:len(valid)-1], false, false},
		{"appended", valid + "x", false, false},
		{"chatter", "welcome\n" + valid, false, false},
		{"wrong hash", header + "Database capture", false, false},
		{"invalid length", strings.Replace(valid, " 16 ", " 016 ", 1), false, false},
		{"valid probe", "XIRANG-COMPOSED-PROBE-1\n", true, true},
		{"probe missing ack", "", true, false},
		{"probe chatter", "welcome\nXIRANG-COMPOSED-PROBE-1\n", true, false},
		{"probe appended", "XIRANG-COMPOSED-PROBE-1\nx", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			err := consumeComposedDatabaseFrame(strings.NewReader(tc.data), &output, tc.probe)
			if (err == nil) != tc.ok {
				t.Fatalf("frame error = %v, want success %v", err, tc.ok)
			}
			if tc.ok && !tc.probe && !bytes.Equal(output.Bytes(), payload) {
				t.Fatalf("output = %q", output.Bytes())
			}
		})
	}
}

func TestComposedDatabaseActionRequiresFrameAndSuccessfulExit(t *testing.T) {
	dir := t.TempDir()
	program := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$COMPOSED_TEST_ARGS\"\ncat >/dev/null\nprintf '%s' \"$COMPOSED_TEST_OUTPUT\"\nexit \"$COMPOSED_TEST_EXIT\"\n"
	if err := os.WriteFile(filepath.Join(dir, "python3"), []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	argsLog := filepath.Join(dir, "args")
	t.Setenv("COMPOSED_TEST_ARGS", argsLog)
	body := "database bytes"
	digest := sha256.Sum256([]byte(body))
	frame := fmt.Sprintf("XIRANG-COMPOSED-1 %d %x\n%s", len(body), digest, body)
	const secret = "credential-secret-sentinel"
	request := composedDatabaseRequest{Kind: "postgres", Type: "postgres", User: "credential-user-sentinel", Password: secret, Host: "credential-host-sentinel", Database: "db"}
	for _, tc := range []struct {
		name, output, exit string
		ok                 bool
	}{
		{"valid", frame, "0", true},
		{"nonzero exit", frame, "1", false},
		{"no acknowledgement", "", "0", false},
		{"login chatter", "welcome\n" + frame, "0", false},
		{"truncated", frame[:len(frame)-1], "0", false},
		{"appended", frame + "x", "0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("COMPOSED_TEST_OUTPUT", tc.output)
			t.Setenv("COMPOSED_TEST_EXIT", tc.exit)
			var output bytes.Buffer
			err := runComposedDatabaseAction(context.Background(), model.Task{}, request, &output)
			if (err == nil) != tc.ok {
				t.Fatalf("action error = %v, want success %v", err, tc.ok)
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Fatalf("error exposes credential: %v", err)
			}
			args, readErr := os.ReadFile(argsLog)
			if readErr != nil {
				t.Fatal(readErr)
			}
			for _, credential := range []string{request.User, request.Password, request.Host} {
				if bytes.Contains(args, []byte(credential)) {
					t.Fatalf("command arguments expose credential")
				}
			}
		})
	}
}

func TestComposedRemoteRsyncLiteralOperands(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync unavailable")
	}
	root := t.TempDir()
	ssh := filepath.Join(root, "ssh")
	helper := filepath.Join(root, "helper")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nif [ \"$1\" = -l ]; then shift 2; fi\nshift\nexec /bin/sh -c \"$*\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nfor arg do last=$arg; done\nprintf '%s' \"$last\" > \"$COMPOSED_OPERAND_LOG\"\nexec rsync \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "operand")
	t.Setenv("COMPOSED_OPERAND_LOG", log)
	t.Setenv("RSYNC_PROTECT_ARGS", "1")
	t.Setenv("RSYNC_OLD_ARGS", "1")
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	for _, tc := range []struct {
		name               string
		directory, missing bool
	}{
		{`literal [a]*? '$;\file`, false, false},
		{`literal [a]*? '$;\dir`, true, false},
		{`literal backslash\*`, false, false},
		{`missing[*]`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := filepath.Join(root, tc.name)
			if tc.missing {
				if err := os.WriteFile(filepath.Join(root, "missing*"), []byte("wrong"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if tc.directory {
				if err := os.Mkdir(source, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(source, "data"), []byte("exact"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(source, []byte("exact"), 0600); err != nil {
				t.Fatal(err)
			}
			out := t.TempDir()
			operand := composedRsyncOperand("user@[::1]:"+source, source, true)
			var result bytes.Buffer
			args := []string{"-a", "-e", ssh, "--rsync-path", helper, "--", operand, out + "/"}
			err := runComposedRsyncCommand(context.Background(), model.Task{}, args, "", out, nil, &result, &result)
			if (err != nil) != tc.missing {
				t.Fatalf("rsync error = %v: %s", err, result.String())
			}
			gotArg, err := os.ReadFile(log)
			if err != nil || string(gotArg) != source {
				t.Fatalf("helper operand = %q, error %v; want %q", gotArg, err, source)
			}
			if tc.missing {
				if entries, err := os.ReadDir(out); err != nil || len(entries) != 0 {
					t.Fatalf("missing operand captured files: %v, %v", entries, err)
				}
				return
			}
			captured := filepath.Join(out, tc.name)
			if tc.directory {
				captured = filepath.Join(captured, "data")
			}
			got, err := os.ReadFile(captured)
			if err != nil || string(got) != "exact" {
				t.Fatalf("captured %q, error %v", got, err)
			}
		})
	}
}

func TestComposedSQLiteReaderNamespaceProof(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	path := filepath.Join(t.TempDir(), "database.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE data (value TEXT); INSERT INTO data VALUES ('proof')"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	}()
	nonce := strings.Repeat("a", 64)
	request, err := json.Marshal(composedDatabaseRequest{Kind: "sqlite", Path: path, ProofNonce: nonce})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "-c", composedDatabaseAction)
	cmd.Stdin = bytes.NewReader(request)
	frame, err := cmd.Output()
	if err != nil {
		t.Fatalf("SQLite helper failed: %v", err)
	}
	for _, tc := range []struct {
		name, expectedNonce string
		proof               bool
	}{
		{"bound", nonce, true},
		{"wrong nonce", strings.Repeat("b", 64), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			var proof composedRemoteProof
			if err := consumeComposedDatabaseFrameWithProof(bytes.NewReader(frame), &output, false, tc.expectedNonce, &proof); err != nil {
				t.Fatal(err)
			}
			if proof.valid != tc.proof {
				t.Fatalf("proof valid=%v, want %v", proof.valid, tc.proof)
			}
			if tc.proof && (len(proof.operands) != 4 || proof.operands[0].Path != path || len(proof.operands[0].FilesystemIDs) != 1) {
				t.Fatalf("unexpected SQLite namespace evidence: %+v", proof.operands)
			}
			if !bytes.HasPrefix(output.Bytes(), []byte("SQLite format 3\x00")) {
				t.Fatal("invalid SQLite snapshot")
			}
		})
	}
	var output bytes.Buffer
	if err := consumeComposedDatabaseFrameWithProof(bytes.NewReader(frame[:len(frame)-1]), &output, false, nonce, nil); err == nil {
		t.Fatal("accepted truncated framed snapshot")
	}
	tampered := bytes.Clone(frame)
	proofStart := bytes.IndexByte(tampered, '\n') + 1
	if proofStart <= 0 || proofStart >= len(tampered) {
		t.Fatal("missing proof frame")
	}
	tampered[proofStart] ^= 1
	if err := consumeComposedDatabaseFrameWithProof(bytes.NewReader(tampered), io.Discard, false, nonce, nil); err == nil {
		t.Fatal("accepted corrupted namespace proof")
	}
	if err := consumeComposedDatabaseFrameWithProof(bytes.NewReader(append(bytes.Clone(frame), 'x')), io.Discard, false, nonce, nil); err == nil {
		t.Fatal("accepted appended framed snapshot")
	}
}

func TestComposedRsyncReaderNamespaceProof(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync unavailable")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	root := t.TempDir()
	ssh := filepath.Join(root, "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nshift\nexec /bin/sh -c \"$*\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, `files [*]? '$`)
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "item"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	nonce := strings.Repeat("c", 64)
	out := t.TempDir()
	var diagnostics, stdout bytes.Buffer
	proofWriter := &composedRsyncProofWriter{diagnostic: &diagnostics, nonce: nonce}
	args := []string{"-a", "-e", ssh, "--rsync-path", composedRsyncProofCommand(model.Task{}, source, nonce, nil), "--", composedRsyncOperand("fake:"+source, source, true), out + "/"}
	if err := runComposedRsyncCommand(context.Background(), model.Task{}, args, "", out, nil, &stdout, proofWriter); err != nil {
		t.Fatalf("rsync: %v: %s", err, diagnostics.String())
	}
	if len(proofWriter.line) > 0 {
		if err := proofWriter.flush(); err != nil {
			t.Fatal(err)
		}
	}
	if !proofWriter.proof.valid || len(proofWriter.proof.operands) != 1 || proofWriter.proof.operands[0].Path != source {
		t.Fatalf("missing reader namespace proof: %+v", proofWriter.proof)
	}
	if strings.Contains(diagnostics.String(), source) || strings.Contains(diagnostics.String(), "XIRANG-NAMESPACE") {
		t.Fatalf("namespace proof leaked into diagnostics: %q", diagnostics.String())
	}
	if got, err := os.ReadFile(filepath.Join(out, filepath.Base(source), "item")); err != nil || string(got) != "data" {
		t.Fatalf("captured data %q: %v", got, err)
	}
}

func TestComposedRsyncProofRejectsDuplicateOrWrongNonce(t *testing.T) {
	body := []byte(`[{"kind":"files","path":"/private/path","filesystem_ids":[42]}]`)
	nonce := strings.Repeat("d", 64)
	marker := "XIRANG-NAMESPACE-1 " + nonce + " " + base64.StdEncoding.EncodeToString(body) + "\n"
	for _, tc := range []struct{ name, data string }{
		{"wrong nonce", strings.Replace(marker, nonce, strings.Repeat("e", 64), 1)},
		{"duplicate", marker + marker},
		{"duplicate JSON field", "XIRANG-NAMESPACE-1 " + nonce + " " + base64.StdEncoding.EncodeToString([]byte(`[{"kind":"files","path":"/private/path","path":"/other","filesystem_ids":[42]}]`)) + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var diagnostics bytes.Buffer
			writer := &composedRsyncProofWriter{diagnostic: &diagnostics, nonce: nonce}
			if _, err := writer.Write([]byte(tc.data)); err != nil {
				t.Fatal(err)
			}
			if writer.proof.valid || diagnostics.Len() != 0 {
				t.Fatalf("accepted or leaked invalid proof: %+v %q", writer.proof, diagnostics.String())
			}
		})
	}
}

func TestComposedRsyncProofFallsBackWithoutPython(t *testing.T) {
	rsync, err := exec.LookPath("rsync")
	if err != nil {
		t.Skip("rsync unavailable")
	}
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"rsync": rsync, "sh": "/bin/sh"} {
		if err := os.Symlink(target, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "python3"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	ssh := filepath.Join(root, "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nshift\nexec /bin/sh -c \"$*\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source")
	if err := os.WriteFile(source, []byte("capture succeeds"), 0600); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	nonce := strings.Repeat("f", 64)
	var diagnostics, stdout bytes.Buffer
	writer := &composedRsyncProofWriter{diagnostic: &diagnostics, nonce: nonce}
	args := []string{"-a", "-e", ssh, "--rsync-path", composedRsyncProofCommand(model.Task{}, source, nonce, nil), "--", "fake:" + source, out + "/"}
	if err := runComposedRsyncCommand(context.Background(), model.Task{}, args, "", out, nil, &stdout, writer); err != nil {
		t.Fatalf("fallback capture: %v: %s", err, diagnostics.String())
	}
	if writer.proof.valid {
		t.Fatal("fallback without Python produced namespace proof")
	}
	if got, err := os.ReadFile(filepath.Join(out, "source")); err != nil || string(got) != "capture succeeds" {
		t.Fatalf("fallback payload %q: %v", got, err)
	}
}

// The fixture is an isolated SSH server with a writable, shared source root.
func TestComposedRemoteReaderNamespaceProof(t *testing.T) {
	keyPath := os.Getenv("XIRANG_COMPOSED_SSH_PROOF_KEY")
	if keyPath == "" {
		t.Skip("isolated SSH proof fixture not configured")
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(os.Getenv("XIRANG_COMPOSED_SSH_PROOF_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(os.Getenv("XIRANG_COMPOSED_SSH_PROOF_ROOT"), "capture-proof-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	source := filepath.Join(root, `files [*]? '$`)
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "ordinary"), []byte("file payload"), 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(source, "data.sqlite")
	db, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: dbPath}).String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE fixture (value TEXT); INSERT INTO fixture VALUES ('remote SQLite')"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	}()
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	t.Setenv("SSH_KNOWN_HOSTS_PATH", os.Getenv("XIRANG_COMPOSED_SSH_PROOF_KNOWN_HOSTS"))
	task := model.Task{Node: model.Node{Host: os.Getenv("XIRANG_COMPOSED_SSH_PROOF_HOST"), Port: port, Username: os.Getenv("XIRANG_COMPOSED_SSH_PROOF_USER"), AuthType: "key", PrivateKey: string(key)}}
	config := backupsource.Config{Version: 1, Sources: []backupsource.Source{
		{ID: "files", Kind: "files", Path: source, Output: "app"},
		{ID: "db", Kind: "sqlite", Path: dbPath, Output: "app/data.sqlite"},
	}}
	fileOnly := backupsource.Config{Version: 1, Sources: config.Sources[:1]}
	fileEncoded, err := json.Marshal(fileOnly)
	if err != nil {
		t.Fatal(err)
	}
	task.BackupSourcesJSON = string(fileEncoded)
	fileCapture, err := PrepareComposedBackup(context.Background(), task, nil, nil, nil)
	if err != nil {
		t.Fatalf("remote file capture: %v", err)
	}
	fileEvidence, ok := fileCapture.NamespaceEvidence()
	if !ok || len(fileEvidence.Operands) != 1 || fileEvidence.Operands[0].Path != source {
		t.Fatalf("missing same-reader file evidence: valid=%v evidence=%+v", ok, fileEvidence)
	}
	if err := fileCapture.Close(); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	task.BackupSourcesJSON = string(encoded)
	capture, err := PrepareComposedBackup(context.Background(), task, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := capture.Close(); err != nil {
			t.Errorf("close capture: %v", err)
		}
	}()
	evidence, ok := capture.NamespaceEvidence()
	if !ok || len(evidence.Operands) != 5 || evidence.Operands[0].Path != source || evidence.Operands[1].Path != dbPath {
		t.Fatalf("missing same-reader SSH evidence: valid=%v evidence=%+v", ok, evidence)
	}
	if contents, err := os.ReadFile(filepath.Join(capture.Path(), "app", "ordinary")); err != nil || string(contents) != "file payload" {
		t.Fatalf("remote capture = %q: %v", contents, err)
	}
	// An insecure route may still back up SQLite, but it cannot authorize recovery.
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	config.Sources = config.Sources[1:]
	encoded, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	task.BackupSourcesJSON = string(encoded)
	untrusted, err := PrepareComposedBackup(context.Background(), task, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := untrusted.Close(); err != nil {
			t.Errorf("close untrusted capture: %v", err)
		}
	}()
	if _, ok := untrusted.NamespaceEvidence(); ok {
		t.Fatal("insecure SSH route produced recovery evidence")
	}
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "true")
	autoAccepted, err := PrepareComposedBackup(context.Background(), task, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := autoAccepted.Close(); err != nil {
			t.Errorf("close auto-accepted capture: %v", err)
		}
	}()
	if _, ok := autoAccepted.NamespaceEvidence(); ok {
		t.Fatal("auto-accept SSH route produced recovery evidence")
	}
}
