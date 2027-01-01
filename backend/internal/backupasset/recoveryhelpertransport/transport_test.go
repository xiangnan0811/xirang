//go:build linux

package recoveryhelpertransport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"xirang/backend/internal/backupasset/recoveryhelperartifact"
	"xirang/backend/internal/backupasset/recoverytarget"
)

// The SSH endpoint and SFTP server run only in this test process. The server
// executes just the fixed stat/mkdir probes locally; the helper invocation is
// intercepted, so no binary from the test is executed.
type testEndpoint struct {
	home       string
	system     string
	machine    string
	behavior   string
	response   string
	started    chan struct{}
	release    chan struct{}
	once       sync.Once
	mu         sync.Mutex
	serves     int
	lastInput  int64
	commands   []string
	blockStat  string
	observed   chan struct{}
	blockOnce  sync.Once
	statOutput func(string, []byte) []byte
	hashMode   string
}

func newEndpoint(t *testing.T) (*testEndpoint, *ssh.Client) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no local home for isolated SSH fixture")
	}
	// Production intentionally rejects writable shared ancestors. Skip only when
	// the local test runner itself has no suitable private ancestry.
	canonical, err := filepath.EvalSymlinks(home)
	if err != nil || canonical != home {
		t.Skip("test home is not canonical")
	}
	for p := home; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			t.Skip("test home has shared ancestry")
		}
		if p == "/" {
			break
		}
	}
	fixtureHome, err := os.MkdirTemp(home, ".xirang-transport-test-'")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(fixtureHome) })
	endpoint := &testEndpoint{home: fixtureHome, system: "Linux\n", machine: "x86_64\n", response: "{\"schema_version\":1,\"outcome\":\"ready\"}\n", started: make(chan struct{}), release: make(chan struct{})}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		serverConn, err := listener.Accept()
		if err != nil {
			return
		}
		server, channels, requests, err := ssh.NewServerConn(serverConn, config)
		if err != nil {
			_ = serverConn.Close()
			return
		}
		defer func() { _ = server.Close() }()
		go ssh.DiscardRequests(requests)
		for incoming := range channels {
			if incoming.ChannelType() != "session" {
				_ = incoming.Reject(ssh.UnknownChannelType, "unsupported")
				continue
			}
			channel, requests, err := incoming.Accept()
			if err == nil {
				go endpoint.handle(channel, requests)
			}
		}
	}()
	clientConn, err := net.Dial("tcp4", listener.Addr().String())
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	conn, channels, requests, err := ssh.NewClientConn(clientConn, "fixture", &ssh.ClientConfig{User: "fixture", HostKeyCallback: ssh.FixedHostKey(signer.PublicKey())})
	if err != nil {
		_ = clientConn.Close()
		t.Fatal(err)
	}
	client := ssh.NewClient(conn, channels, requests)
	t.Cleanup(func() {
		endpoint.once.Do(func() { close(endpoint.release) })
		_ = client.Close()
		_ = listener.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("fixture SSH server did not stop")
		}
	})
	return endpoint, client
}

func (endpoint *testEndpoint) handle(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer func() { _ = channel.Close() }()
	request, ok := <-requests
	if !ok {
		return
	}
	if request.Type == "subsystem" {
		var subsystem struct{ Name string }
		if ssh.Unmarshal(request.Payload, &subsystem) != nil || subsystem.Name != "sftp" {
			_ = request.Reply(false, nil)
			return
		}
		_ = request.Reply(true, nil)
		go ssh.DiscardRequests(requests)
		server, err := sftp.NewServer(channel)
		if err == nil {
			_ = server.Serve()
			_ = server.Close()
		}
		return
	}
	if request.Type != "exec" {
		_ = request.Reply(false, nil)
		return
	}
	var message struct{ Command string }
	if ssh.Unmarshal(request.Payload, &message) != nil {
		_ = request.Reply(false, nil)
		return
	}
	command := message.Command
	endpoint.mu.Lock()
	endpoint.commands = append(endpoint.commands, command)
	isServe := strings.HasSuffix(command, "' serve")
	if isServe {
		endpoint.serves++
	}
	endpoint.mu.Unlock()
	if isServe && endpoint.behavior == "reject" {
		_ = request.Reply(false, nil)
		return
	}
	_ = request.Reply(true, nil)
	if command == "fast-probe" {
		_, _ = channel.Write([]byte("ok\n"))
		_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		return
	}
	go ssh.DiscardRequests(requests)
	count, _ := io.Copy(io.Discard, channel)
	var output []byte
	status := uint32(0)
	switch {
	case command == systemProbeCommand:
		output = []byte(fmt.Sprintf("%s%s%d\n%s", endpoint.system, endpoint.machine, os.Geteuid(), endpoint.home))
	case strings.HasPrefix(command, "sh -c "+shellQuote(localHashScript)):
		endpoint.mu.Lock()
		hashMode := endpoint.hashMode
		endpoint.mu.Unlock()
		switch hashMode {
		case "missing":
			status = 77
		case "missing-corrupt", "changed-during-hash":
			entries, err := os.ReadDir(endpoint.home)
			if err != nil || len(entries) != 1 {
				status = 1
				break
			}
			binary := filepath.Join(endpoint.home, entries[0].Name(), "recovery-target")
			if err := os.WriteFile(binary, []byte("changed"), 0700); err != nil {
				status = 1
				break
			}
			if hashMode == "missing-corrupt" {
				status = 77
			} else {
				cmd := exec.Command("/bin/sh", "-c", command)
				if output, err = cmd.Output(); err != nil {
					status = 42
				}
			}
		case "bad-output":
			output = []byte("invalid hash\n")
		case "bad-digest":
			output = []byte(strings.Repeat("0", 64) + "  -\n")
		case "missing-output":
			output = []byte("unexpected\n")
			status = 77
		case "failure":
			status = 42
		default:
			cmd := exec.Command("/bin/sh", "-c", command)
			var err error
			output, err = cmd.Output()
			if err != nil {
				status = 1
			}
		}
	case strings.HasPrefix(command, "stat -c ") || strings.HasPrefix(command, "mkdir -m 700 -- "):
		cmd := exec.Command("/bin/sh", "-c", command)
		var err error
		output, err = cmd.Output()
		endpoint.mu.Lock()
		blockStat, observed := endpoint.blockStat, endpoint.observed
		if err == nil && strings.HasPrefix(command, "stat -c ") && endpoint.statOutput != nil {
			output = endpoint.statOutput(command, output)
		}
		endpoint.mu.Unlock()
		if blockStat != "" && strings.Contains(command, shellQuote(blockStat)) {
			endpoint.blockOnce.Do(func() {
				close(observed)
				<-endpoint.release
			})
		}
		if err != nil {
			status = 1
		}
	case isServe:
		endpoint.mu.Lock()
		endpoint.lastInput = count
		endpoint.mu.Unlock()
		select {
		case <-endpoint.started:
		default:
			close(endpoint.started)
		}
		if endpoint.behavior == "hang" {
			<-endpoint.release
			return
		}
		output = []byte(endpoint.response)
		if endpoint.behavior == "nonzero" {
			status = 3
		}
		if endpoint.behavior == "invalid-response" {
			output = []byte(`{"schema_version":1`)
		}
		if endpoint.behavior == "oversized-response" {
			output = bytes.Repeat([]byte("s"), MaxResponseBytes+1)
		}
	default:
		status = 1
	}
	_, _ = channel.Write(output)
	if isServe && endpoint.behavior == "missing-exit" {
		return
	}
	_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
}

// A fast command can close its SSH channel before the client closes stdin.
// Wait for the actual SSH session to close to make this ordering deterministic.
func TestFastCommandCanCloseBeforeEmptyStdin(t *testing.T) {
	_, client := newEndpoint(t)
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	stdin, err := session.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Start("fast-probe"); err != nil {
		t.Fatal(err)
	}
	if err := session.Wait(); err != nil {
		t.Fatalf("fast command did not exit successfully: %v", err)
	}
	if _, err := io.Copy(stdin, bytes.NewReader(nil)); err != nil {
		t.Fatalf("empty stdin copy: %v", err)
	}
	if err := stdin.Close(); !errors.Is(err, io.EOF) {
		t.Fatalf("closing stdin after remote close: got %v, want EOF", err)
	}
}

func TestRunFixedFastCommand(t *testing.T) {
	_, client := newEndpoint(t)
	result := runFixed(testContext(t), client, "fast-probe", nil, 1024, 1024)
	if result.err != nil || !result.attempted || !result.exited || result.status != 0 || string(result.output) != "ok\n" {
		t.Fatalf("unexpected fast command result: %+v", result)
	}
}

type commandInputWriter struct {
	write    func([]byte) (int, error)
	closeErr error
}

func (w commandInputWriter) Write(p []byte) (int, error) { return w.write(p) }
func (w commandInputWriter) Close() error                { return w.closeErr }

func TestWriteCommandInputCloseErrors(t *testing.T) {
	writeFailure := errors.New("write failed")
	closeFailure := errors.New("close failed")
	tests := []struct {
		name     string
		input    string
		write    func([]byte) (int, error)
		closeErr error
		want     []error
	}{
		{"empty input and EOF", "", func(p []byte) (int, error) { return len(p), nil }, io.EOF, nil},
		{"complete input and EOF", "input", func(p []byte) (int, error) { return len(p), nil }, io.EOF, nil},
		{"complete input and close failure", "input", func(p []byte) (int, error) { return len(p), nil }, closeFailure, []error{closeFailure}},
		{"wrapped EOF remains a close failure", "input", func(p []byte) (int, error) { return len(p), nil }, fmt.Errorf("close: %w", io.EOF), []error{io.EOF}},
		{"partial input and EOF", "input", func(p []byte) (int, error) { return 1, writeFailure }, io.EOF, []error{writeFailure, io.EOF}},
		{"short input and EOF", "input", func(p []byte) (int, error) { return 1, nil }, io.EOF, []error{io.ErrShortWrite, io.EOF}},
		{"write and close failures", "input", func(p []byte) (int, error) { return 1, writeFailure }, closeFailure, []error{writeFailure, closeFailure}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := writeCommandInput(commandInputWriter{tt.write, tt.closeErr}, []byte(tt.input))
			if len(tt.want) == 0 && err != nil {
				t.Fatalf("got %v, want nil", err)
			}
			for _, want := range tt.want {
				if !errors.Is(err, want) {
					t.Errorf("got %v, want %v", err, want)
				}
			}
		})
	}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func fixtureFrame(t *testing.T) Frame {
	t.Helper()
	frame, err := Prepare(Request{Version: recoverytarget.SchemaVersion, Operation: "inspect", JobID: strings.Repeat("a", 32), Root: "/target", Name: "result"})
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func artifactForTest(content []byte, size int64, digest [sha256.Size]byte) artifactOpener {
	return func(arch recoveryhelperartifact.Architecture) (*artifact, error) {
		if arch != recoveryhelperartifact.AMD64 {
			return nil, errors.New("unexpected architecture")
		}
		return &artifact{ReadCloser: io.NopCloser(bytes.NewReader(content)), size: size, digest: digest}, nil
	}
}

type stagingReaderFunc func([]byte) (int, error)

func (read stagingReaderFunc) Read(p []byte) (int, error) { return read(p) }

type stagingWriterFunc func([]byte) (int, error)

func (write stagingWriterFunc) Write(p []byte) (int, error) { return write(p) }

func stageFixture(t *testing.T, client *ssh.Client, frame Frame) *Staged {
	t.Helper()
	content := []byte("fixture helper executable")
	st, err := stage(testContext(t), client, frame, artifactForTest(content, int64(len(content)), sha256.Sum256(content)))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRevokedPermitAfterObservationDoesNotDispatch(t *testing.T) {
	endpoint, client := newEndpoint(t)
	frame := fixtureFrame(t)
	st := stageFixture(t, client, frame)
	endpoint.mu.Lock()
	endpoint.blockStat = st.binary.name
	endpoint.observed = make(chan struct{})
	endpoint.mu.Unlock()
	var revoked atomic.Bool
	result := make(chan error, 1)
	ctx := testContext(t)
	go func() {
		_, err := st.Run(ctx, frame, func(context.Context) error {
			if revoked.Load() {
				return errors.New("permit revoked")
			}
			return nil
		})
		result <- err
	}()
	select {
	case <-endpoint.observed:
	case <-ctx.Done():
		t.Fatal("binary observation did not start")
	}
	revoked.Store(true)
	endpoint.once.Do(func() { close(endpoint.release) })
	if err := <-result; !errors.Is(err, ErrNotStarted) {
		t.Fatalf("revoked run = %v", err)
	}
	endpoint.mu.Lock()
	serves := endpoint.serves
	endpoint.mu.Unlock()
	if serves != 0 {
		t.Fatalf("revoked helper dispatched %d times", serves)
	}
	if err := st.Close(testContext(t)); err != nil {
		t.Fatalf("close after revoked dispatch: %v", err)
	}
}

// alterStatSize simulates a size change between SFTP Lstat and the shell stat.
// The fixture calls it under endpoint.mu, so the observed count is synchronized.
func alterStatSize(match func(string) bool, lineIndex, occurrence int, hits *int, altered *bool) func(string, []byte) []byte {
	return func(command string, output []byte) []byte {
		if !match(command) {
			return output
		}
		*hits++
		if *hits != occurrence {
			return output
		}
		lines := bytes.Split(output, []byte("\n"))
		if lineIndex >= len(lines) {
			return output
		}
		parts := bytes.SplitN(lines[lineIndex], []byte(":"), 8)
		if len(parts) != 8 {
			return output
		}
		size, err := strconv.ParseInt(string(parts[6]), 10, 64)
		if err != nil {
			return output
		}
		parts[6] = []byte(strconv.FormatInt(size+1, 10))
		*altered = true
		lines[lineIndex] = bytes.Join(parts, []byte(":"))
		return bytes.Join(lines, []byte("\n"))
	}
}

func TestSharedHomeSizeChangesDoNotBlockHelper(t *testing.T) {
	for _, tc := range []struct {
		name       string
		occurrence int
	}{
		{"initial observation", 1},
		{"observation after staging directory creation", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, client := newEndpoint(t)
			hits := 0
			altered := false
			endpoint.mu.Lock()
			endpoint.statOutput = alterStatSize(func(command string) bool {
				return strings.Contains(command, shellQuote(endpoint.home))
			}, len(strings.Split(strings.TrimPrefix(endpoint.home, "/"), "/")), tc.occurrence, &hits, &altered)
			endpoint.mu.Unlock()
			frame := fixtureFrame(t)
			st := stageFixture(t, client, frame)
			response, err := st.Run(testContext(t), frame, nil)
			if err != nil || string(response) != endpoint.response {
				t.Fatalf("run response %q: %v", response, err)
			}
			if err := st.Close(testContext(t)); err != nil {
				t.Fatalf("close: %v", err)
			}
			if _, err := os.Lstat(st.directory.name); !os.IsNotExist(err) {
				t.Fatalf("private staging directory remains: %v", err)
			}
			endpoint.mu.Lock()
			observations, injected, serves := hits, altered, endpoint.serves
			endpoint.mu.Unlock()
			if observations < tc.occurrence || !injected || serves != 1 {
				t.Fatalf("home observations = %d, size altered = %t, helper runs = %d", observations, injected, serves)
			}
		})
	}
}

func TestPrivateObjectSizeMismatchPreventsStage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		match func(string) bool
	}{
		{"private directory", func(command string) bool {
			return strings.Contains(command, ".xirang-recovery-") && !strings.Contains(command, "/recovery-target")
		}},
		{"regular file", func(command string) bool {
			return strings.Contains(command, ".xirang-recovery-") && strings.HasSuffix(command, "/recovery-target'")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, client := newEndpoint(t)
			hits := 0
			altered := false
			endpoint.mu.Lock()
			endpoint.statOutput = alterStatSize(tc.match, 0, 1, &hits, &altered)
			endpoint.mu.Unlock()
			content := []byte("fixture helper executable")
			_, err := stage(testContext(t), client, fixtureFrame(t), artifactForTest(content, int64(len(content)), sha256.Sum256(content)))
			if !errors.Is(err, ErrNotStarted) || !errors.Is(err, ErrUnavailable) {
				t.Fatalf("size mismatch stage error = %v", err)
			}
			endpoint.mu.Lock()
			observations, injected, serves := hits, altered, endpoint.serves
			endpoint.mu.Unlock()
			if observations == 0 || !injected || serves != 0 {
				t.Fatalf("object observations = %d, size altered = %t, helper runs = %d", observations, injected, serves)
			}
		})
	}
}

func TestHomeIdentityDriftPreventsDispatch(t *testing.T) {
	for _, drift := range []string{"replacement", "permissions", "symlink"} {
		t.Run(drift, func(t *testing.T) {
			endpoint, client := newEndpoint(t)
			frame := fixtureFrame(t)
			st := stageFixture(t, client, frame)
			home := endpoint.home
			if drift == "permissions" {
				if err := os.Chmod(home, 0755); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(home, 0700) })
			} else {
				original := home + ".original"
				if err := os.Rename(home, original); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = os.Remove(home)
					_ = os.Rename(original, home)
				})
				var err error
				if drift == "replacement" {
					err = os.Mkdir(home, 0700)
				} else {
					err = os.Symlink(original, home)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := st.Run(testContext(t), frame, nil); !errors.Is(err, ErrNotStarted) {
				t.Fatalf("run after home %s = %v", drift, err)
			}
			_ = st.Close(testContext(t))
			endpoint.mu.Lock()
			serves := endpoint.serves
			endpoint.mu.Unlock()
			if serves != 0 {
				t.Fatalf("helper ran %d times after home %s", serves, drift)
			}
		})
	}
}

func TestStagedHelperReusedAndCleaned(t *testing.T) {
	endpoint, client := newEndpoint(t)
	frame := fixtureFrame(t)
	st := stageFixture(t, client, frame)
	binary := st.binary.name
	before, err := os.Stat(binary)
	if err != nil {
		t.Fatal(err)
	}
	response, err := st.Run(testContext(t), frame, nil)
	if err != nil || string(response) != endpoint.response {
		t.Fatalf("response %q: %v", response, err)
	}
	if _, err := st.Run(testContext(t), frame, nil); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("replayed frame: %v", err)
	}
	response, err = st.Run(testContext(t), fixtureFrame(t), nil)
	if err != nil || string(response) != endpoint.response {
		t.Fatalf("second response %q: %v", response, err)
	}
	after, err := os.Stat(binary)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("helper was replaced between runs")
	}
	if err := st.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(st.directory.name); !os.IsNotExist(err) {
		t.Fatalf("private staging directory remains: %v", err)
	}
	endpoint.mu.Lock()
	serves := endpoint.serves
	endpoint.mu.Unlock()
	if serves != 2 {
		t.Fatalf("helper ran %d times", serves)
	}
}

func TestStagedHashVerificationAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name, mode  string
		wantSuccess bool
	}{
		{"local hash", "", true},
		{"missing tool falls back to readback", "missing", true},
		{"fallback detects changed file", "missing-corrupt", false},
		{"local hash detects changed file", "changed-during-hash", false},
		{"malformed output", "bad-output", false},
		{"wrong digest", "bad-digest", false},
		{"invalid missing-tool response", "missing-output", false},
		{"failed verification", "failure", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, client := newEndpoint(t)
			endpoint.mu.Lock()
			endpoint.hashMode = tc.mode
			endpoint.mu.Unlock()
			frame := fixtureFrame(t)
			content := []byte("verified transport bytes")
			st, err := stage(testContext(t), client, frame, artifactForTest(content, int64(len(content)), sha256.Sum256(content)))
			if !tc.wantSuccess {
				if !errors.Is(err, ErrNotStarted) {
					t.Fatalf("stage accepted %s: %v", tc.mode, err)
				}
				endpoint.mu.Lock()
				serves := endpoint.serves
				endpoint.mu.Unlock()
				if serves != 0 {
					t.Fatal("unverified helper executed")
				}
				return
			}
			if err != nil {
				t.Fatalf("stage: %v", err)
			}
			if _, err := st.Run(testContext(t), frame, nil); err != nil {
				t.Fatalf("run: %v", err)
			}
			if err := st.Close(testContext(t)); err != nil {
				t.Fatalf("close: %v", err)
			}
		})
	}
}

func TestRunAndCloseBatchStatObservations(t *testing.T) {
	endpoint, client := newEndpoint(t)
	frame := fixtureFrame(t)
	st := stageFixture(t, client, frame)
	endpoint.mu.Lock()
	endpoint.commands = nil
	endpoint.mu.Unlock()
	if _, err := st.Run(testContext(t), frame, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
	endpoint.mu.Lock()
	defer endpoint.mu.Unlock()
	var stats, serves int
	for _, command := range endpoint.commands {
		if strings.HasPrefix(command, "stat -c ") {
			stats++
		} else if strings.HasSuffix(command, "' serve") {
			serves++
		}
	}
	if stats != 3 || serves != 1 {
		t.Fatalf("stat observations = %d, helper runs = %d", stats, serves)
	}
}

func TestStageLargeHelperExactContent(t *testing.T) {
	_, client := newEndpoint(t)
	content := bytes.Repeat([]byte("helper-pipeline-content"), 100000)
	st, err := stage(testContext(t), client, fixtureFrame(t), artifactForTest(content, int64(len(content)), sha256.Sum256(content)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(st.binary.name)
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("staged content differs: %v", err)
	}
	if err := st.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
}

func TestStagedCopyPreservesShortReadsAndFailures(t *testing.T) {
	content := bytes.Repeat([]byte("short-remote-packet"), 5000)
	t.Run("positive short EOF", func(t *testing.T) {
		source := bytes.NewReader(content)
		reader := stagingReaderFunc(func(p []byte) (int, error) {
			if len(p) > 8191 {
				p = p[:8191]
			}
			n, err := source.Read(p)
			if n > 0 {
				return n, io.EOF
			}
			return n, err
		})
		var output bytes.Buffer
		n, err := copyStagedExact(&output, reader, int64(len(content)))
		if err != nil || n != int64(len(content)) || !bytes.Equal(output.Bytes(), content) {
			t.Fatalf("content differs: size=%d error=%v", n, err)
		}
	})
	t.Run("error with final source bytes", func(t *testing.T) {
		failure := errors.New("source failure")
		reader := stagingReaderFunc(func(p []byte) (int, error) { return copy(p, content), failure })
		if _, err := copyStagedExact(io.Discard, reader, int64(len(content))); !errors.Is(err, failure) {
			t.Fatalf("source failure lost: %v", err)
		}
	})
	t.Run("error with final write acknowledgement", func(t *testing.T) {
		failure := errors.New("write failure")
		writer := stagingWriterFunc(func(p []byte) (int, error) { return len(p), failure })
		if _, err := copyStagedExact(writer, bytes.NewReader(content), int64(len(content))); !errors.Is(err, failure) {
			t.Fatalf("write failure lost: %v", err)
		}
	})
}

func TestStageRejectsFinalSourceErrorAndCleansOwnedFile(t *testing.T) {
	endpoint, client := newEndpoint(t)
	content := []byte("complete helper bytes")
	opener := func(recoveryhelperartifact.Architecture) (*artifact, error) {
		reader := stagingReaderFunc(func(p []byte) (int, error) {
			return copy(p, content), errors.New("source failed with final bytes")
		})
		return &artifact{ReadCloser: io.NopCloser(reader), size: int64(len(content)), digest: sha256.Sum256(content)}, nil
	}
	if _, err := stage(testContext(t), client, fixtureFrame(t), opener); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("stage accepted failed source: %v", err)
	}
	entries, err := os.ReadDir(endpoint.home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("known staging files were not cleaned: %v, %v", entries, err)
	}
	endpoint.mu.Lock()
	serves := endpoint.serves
	endpoint.mu.Unlock()
	if serves != 0 {
		t.Fatal("helper ran after source failure")
	}
}

func TestFrameCannotCrossJobBoundary(t *testing.T) {
	endpoint, client := newEndpoint(t)
	frame := fixtureFrame(t)
	st := stageFixture(t, client, frame)
	other, err := Prepare(Request{Version: recoverytarget.SchemaVersion, Operation: "inspect", JobID: strings.Repeat("b", 32), Root: "/target", Name: "result"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Run(testContext(t), other, nil); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("cross-job frame: %v", err)
	}
	endpoint.mu.Lock()
	serves := endpoint.serves
	endpoint.mu.Unlock()
	if serves != 0 {
		t.Fatal("cross-job frame executed")
	}
	if err := st.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedResponseReturnedExactly(t *testing.T) {
	endpoint, client := newEndpoint(t)
	endpoint.response = "{\"schema_version\":1,\"outcome\":\"prepared\",\"payload_identity\":{\"device\":2,\"inode\":3,\"mount_id\":4}}\n"
	request := Request{Version: recoverytarget.SchemaVersion, Operation: "prepare", JobID: strings.Repeat("a", 32), Root: "/target", Name: "result", Expected: &recoverytarget.IdentitySet{Root: recoverytarget.Identity{Inode: 1, MountID: 1}, Parent: recoverytarget.Identity{Inode: 1, MountID: 1}}, ExpectedWorkspaceMarkerSHA256: strings.Repeat("a", 64)}
	frame, err := Prepare(request)
	if err != nil {
		t.Fatal(err)
	}
	st := stageFixture(t, client, frame)
	response, err := st.Run(testContext(t), frame, nil)
	if err != nil || string(response) != endpoint.response {
		t.Fatalf("prepared response %q: %v", response, err)
	}
	if err := st.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchDescribeLargeResponse(t *testing.T) {
	endpoint, client := newEndpoint(t)
	names := make([]string, 128)
	for i := range names {
		names[i] = strings.Repeat("x", 249) + fmt.Sprintf("%06d", i)
	}
	response := recoverytarget.Response{Version: recoverytarget.SchemaVersion, Outcome: recoverytarget.Ready, Launch: &recoverytarget.LaunchResult{Status: "ok", Services: names}}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	endpoint.response = string(encoded) + "\n"
	if len(endpoint.response) <= 16<<10 || len(endpoint.response) > MaxResponseBytes {
		t.Fatalf("unexpected response size: %d", len(endpoint.response))
	}
	id := recoverytarget.Identity{Inode: 1, MountID: 1}
	request := Request{Version: recoverytarget.SchemaVersion, Operation: "launch", JobID: strings.Repeat("a", 32), Root: "/target", Name: "result", Expected: &recoverytarget.IdentitySet{Root: id, Parent: id}, ExpectedPublishedIdentity: &id, Items: []recoverytarget.Item{{Path: "", Type: "directory"}}, Launch: &recoverytarget.LaunchCommand{Action: "describe", ManifestSHA256: strings.Repeat("b", 64)}}
	frame, err := Prepare(request)
	if err != nil {
		t.Fatalf("valid launch request: %v", err)
	}
	var decoded Request
	if json.Unmarshal(frame.payload, &decoded) != nil || !reflect.DeepEqual(decoded.Launch, request.Launch) || decoded.ExpectedPublishedIdentity == nil {
		t.Fatal("launch request fields were lost")
	}
	invalid := request
	invalid.ExpectedPublishedIdentity = nil
	if _, err := Prepare(invalid); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("invalid launch request: %v", err)
	}
	st := stageFixture(t, client, frame)
	got, err := st.Run(testContext(t), frame, nil)
	if err != nil || string(got) != endpoint.response {
		t.Fatalf("describe response: %v", err)
	}
	if err := st.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
}

func TestStageRejectsCorruptOrShortArtifact(t *testing.T) {
	for _, test := range []struct {
		name   string
		size   int64
		digest [sha256.Size]byte
	}{
		{"short", 20, sha256.Sum256([]byte("expected bytes longer"))},
		{"digest", 7, sha256.Sum256([]byte("another"))},
		{"extra", 6, sha256.Sum256([]byte("payloa"))},
	} {
		t.Run(test.name, func(t *testing.T) {
			endpoint, client := newEndpoint(t)
			frame := fixtureFrame(t)
			_, err := stage(testContext(t), client, frame, artifactForTest([]byte("payload"), test.size, test.digest))
			if !errors.Is(err, ErrNotStarted) {
				t.Fatalf("stage error = %v", err)
			}
			endpoint.mu.Lock()
			serves := endpoint.serves
			endpoint.mu.Unlock()
			if serves != 0 {
				t.Fatal("unverified helper was executed")
			}
			entries, err := os.ReadDir(endpoint.home)
			if err != nil || len(entries) != 0 {
				t.Fatalf("known staging files were not cleaned: %v, %v", entries, err)
			}
		})
	}
}

func TestUnknownRunNeverDeletes(t *testing.T) {
	for _, behavior := range []string{"missing-exit", "reject", "hang", "nonzero", "invalid-response", "oversized-response"} {
		t.Run(behavior, func(t *testing.T) {
			endpoint, client := newEndpoint(t)
			endpoint.behavior = behavior
			frame := fixtureFrame(t)
			st := stageFixture(t, client, frame)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var err error
			if behavior == "hang" {
				result := make(chan error, 1)
				go func() { _, runErr := st.Run(ctx, frame, nil); result <- runErr }()
				select {
				case <-endpoint.started:
					cancel()
				case <-ctx.Done():
					t.Fatal("helper never started")
				}
				err = <-result
			} else {
				response, runErr := st.Run(ctx, frame, nil)
				if len(response) != 0 {
					t.Fatal("incomplete response was returned")
				}
				err = runErr
			}
			if !errors.Is(err, ErrUnknown) || strings.Contains(err.Error(), st.binary.name) {
				t.Fatalf("run error = %v", err)
			}
			if !errors.Is(st.Close(testContext(t)), ErrUnknown) {
				t.Fatal("ambiguous run was not retained")
			}
			if _, err := os.Lstat(st.binary.name); err != nil {
				t.Fatalf("ambiguous binary removed: %v", err)
			}
			if _, err := os.Lstat(st.directory.name); err != nil {
				t.Fatalf("ambiguous directory removed: %v", err)
			}
		})
	}
}

func TestUnknownResponsePreservesOwnedArtifact(t *testing.T) {
	endpoint, client := newEndpoint(t)
	endpoint.response = "{\"schema_version\":1,\"outcome\":\"unknown\"}\n"
	frame := fixtureFrame(t)
	st := stageFixture(t, client, frame)
	response, err := st.Run(testContext(t), frame, nil)
	if err != nil || string(response) != endpoint.response {
		t.Fatalf("unknown response %q: %v", response, err)
	}
	if !errors.Is(st.Close(testContext(t)), ErrUnknown) {
		t.Fatal("unknown outcome did not preserve the artifact")
	}
	if _, err := os.Lstat(st.binary.name); err != nil {
		t.Fatalf("unknown outcome removed binary: %v", err)
	}
}

func TestCallerInvalidationPreservesArtifact(t *testing.T) {
	endpoint, client := newEndpoint(t)
	frame := fixtureFrame(t)
	st := stageFixture(t, client, frame)
	response, err := st.Run(testContext(t), frame, nil)
	if err != nil || string(response) != endpoint.response {
		t.Fatalf("response %q: %v", response, err)
	}
	st.Invalidate()
	if _, err := st.Run(testContext(t), fixtureFrame(t), nil); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("invalidated run: %v", err)
	}
	if !errors.Is(st.Close(testContext(t)), ErrUnknown) {
		t.Fatal("invalidated outcome did not preserve the artifact")
	}
	if _, err := os.Lstat(st.binary.name); err != nil {
		t.Fatalf("invalidation removed binary: %v", err)
	}
	if _, err := os.Lstat(st.directory.name); err != nil {
		t.Fatalf("invalidation removed directory: %v", err)
	}
}

func TestOwnershipDriftPreventsExecutionAndCleanup(t *testing.T) {
	endpoint, client := newEndpoint(t)
	frame := fixtureFrame(t)
	st := stageFixture(t, client, frame)
	if err := os.Chmod(st.directory.name, 0755); err != nil {
		t.Fatal(err)
	}
	_, err := st.Run(testContext(t), frame, nil)
	if !errors.Is(err, ErrNotStarted) {
		t.Fatalf("run error = %v", err)
	}
	_ = st.Close(testContext(t))
	if _, err := os.Lstat(st.binary.name); err != nil {
		t.Fatalf("binary removed after ownership drift: %v", err)
	}
	endpoint.mu.Lock()
	serves := endpoint.serves
	endpoint.mu.Unlock()
	if serves != 0 {
		t.Fatal("helper ran after private mode changed")
	}
}

func TestReplacedBinaryNeverExecutesOrCleans(t *testing.T) {
	endpoint, client := newEndpoint(t)
	frame := fixtureFrame(t)
	st := stageFixture(t, client, frame)
	original := st.binary.name + ".original"
	if err := os.Rename(st.binary.name, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original, st.binary.name); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Run(testContext(t), frame, nil); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("run error = %v", err)
	}
	_ = st.Close(testContext(t))
	if _, err := os.Lstat(st.binary.name); err != nil {
		t.Fatalf("replacement removed: %v", err)
	}
	if _, err := os.Lstat(original); err != nil {
		t.Fatalf("original removed: %v", err)
	}
	endpoint.mu.Lock()
	serves := endpoint.serves
	endpoint.mu.Unlock()
	if serves != 0 {
		t.Fatal("replaced helper was executed")
	}
}

func TestPrepareRejectsInvalidAndOversizedFrames(t *testing.T) {
	if _, err := Prepare(Request{Version: recoverytarget.SchemaVersion}); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("invalid request: %v", err)
	}
	largePath := strings.Repeat("x", 4096)
	items := make([]recoverytarget.Item, MaxRequestBytes/4096+1)
	for i := range items {
		items[i] = recoverytarget.Item{Path: largePath, Type: "directory"}
	}
	if _, err := Prepare(Request{Version: recoverytarget.SchemaVersion, Items: items}); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("oversized request: %v", err)
	}
}

func TestARM64ArtifactSelection(t *testing.T) {
	endpoint, client := newEndpoint(t)
	endpoint.machine = "aarch64\n"
	frame := fixtureFrame(t)
	content := []byte("arm64 fixture")
	selected := false
	open := func(arch recoveryhelperartifact.Architecture) (*artifact, error) {
		if arch != recoveryhelperartifact.ARM64 {
			return nil, errors.New("wrong architecture")
		}
		selected = true
		return &artifact{ReadCloser: io.NopCloser(bytes.NewReader(content)), size: int64(len(content)), digest: sha256.Sum256(content)}, nil
	}
	st, err := stage(testContext(t), client, frame, open)
	if err != nil || !selected {
		t.Fatalf("arm64 stage: %v", err)
	}
	if err := st.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
}

func TestUnsupportedSystemAndArchitecture(t *testing.T) {
	for _, test := range []struct{ name, system, machine string }{
		{"system", "Darwin\n", "x86_64\n"},
		{"architecture", "Linux\n", "riscv64\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			endpoint, client := newEndpoint(t)
			endpoint.system, endpoint.machine = test.system, test.machine
			_, err := stage(testContext(t), client, fixtureFrame(t), artifactForTest([]byte("payload"), 7, sha256.Sum256([]byte("payload"))))
			if !errors.Is(err, ErrNotStarted) || !errors.Is(err, ErrUnsupported) {
				t.Fatalf("stage error = %v", err)
			}
			endpoint.mu.Lock()
			serves := endpoint.serves
			endpoint.mu.Unlock()
			if serves != 0 {
				t.Fatal("unsupported target executed helper")
			}
		})
	}
}

func TestLargeInventoryFramePassesOverSSH(t *testing.T) {
	endpoint, client := newEndpoint(t)
	request := Request{Version: recoverytarget.SchemaVersion, Operation: "publish", JobID: strings.Repeat("a", 32), Root: "/target", Name: "result", Expected: &recoverytarget.IdentitySet{Root: recoverytarget.Identity{Inode: 1, MountID: 1}, Parent: recoverytarget.Identity{Inode: 1, MountID: 1}}, ExpectedWorkspaceMarkerSHA256: strings.Repeat("a", 64), ExpectedPayloadIdentity: &recoverytarget.Identity{Inode: 2, MountID: 1}}
	request.Items = append(request.Items, recoverytarget.Item{Path: "", Type: "directory"})
	prefix := strings.Repeat("x", 220)
	for i := range 70000 {
		request.Items = append(request.Items, recoverytarget.Item{Path: fmt.Sprintf("%s%06d", prefix, i), Type: "directory"})
	}
	frame, err := Prepare(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(frame.payload) <= 16<<20 || len(frame.payload) > MaxRequestBytes {
		t.Fatalf("unexpected frame size %d", len(frame.payload))
	}
	st := stageFixture(t, client, frame)
	if _, err := st.Run(testContext(t), frame, nil); err != nil {
		t.Fatal(err)
	}
	endpoint.mu.Lock()
	received := endpoint.lastInput
	endpoint.mu.Unlock()
	if received != int64(len(frame.payload)) {
		t.Fatalf("received %d of %d request bytes", received, len(frame.payload))
	}
	if err := st.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
}
