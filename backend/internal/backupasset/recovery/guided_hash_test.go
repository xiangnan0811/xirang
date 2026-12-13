//go:build linux

package recovery

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestGuidedLocalHashScript(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "file ' ; $(touch injected)\nname")
	payload := []byte("verified contents")
	if err := os.WriteFile(name, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(env []string, size int) ([]byte, error) {
		t.Helper()
		cmd := exec.Command("sh", "-c", "sh -c "+guidedShellQuote(guidedLocalHashScript)+" sh "+guidedShellQuote(name)+" "+strconv.Itoa(size))
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env...)
		return cmd.Output()
	}
	sum := sha256.Sum256(payload)
	output, err := run(nil, len(payload))
	if err != nil || string(output) != hex.EncodeToString(sum[:])+"  -\n" {
		t.Fatalf("hash output %q: %v", output, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "injected")); !os.IsNotExist(err) {
		t.Fatal("path was interpreted as shell code")
	}
	if _, err := run(nil, len(payload)+1); err == nil {
		t.Fatal("wrong byte count accepted")
	}
	if err := os.Rename(name, name+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(name+"-original", name); err != nil {
		t.Fatal(err)
	}
	if _, err := run(nil, len(payload)); err == nil {
		t.Fatal("symlink accepted")
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(name+"-original", name); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	wrapper := "#!/bin/sh\n/usr/bin/sha256sum\nprintf x >> \"$HASH_TEST_FILE\"\n"
	if err := os.WriteFile(filepath.Join(bin, "sha256sum"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := run([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HASH_TEST_FILE=" + name}, len(payload)); err == nil {
		t.Fatal("modification during checksum accepted")
	}
	if err := os.WriteFile(name, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	wrapper = "#!/bin/sh\n/usr/bin/sha256sum\n/bin/mv \"$HASH_TEST_FILE\" \"$HASH_TEST_FILE.old\"\n/bin/cp -p \"$HASH_TEST_FILE.old\" \"$HASH_TEST_FILE\"\n"
	if err := os.WriteFile(filepath.Join(bin, "sha256sum"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := run([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HASH_TEST_FILE=" + name}, len(payload)); err == nil {
		t.Fatal("replacement with equal bytes and timestamps accepted")
	}
	missingBin := t.TempDir()
	if err := os.Symlink("/bin/sh", filepath.Join(missingBin, "sh")); err != nil {
		t.Fatal(err)
	}
	_, err = run([]string{"PATH=" + missingBin}, len(payload))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 77 {
		t.Fatalf("missing checksum dependency: %v", err)
	}
}

type guidedHashMeasuredConn struct {
	net.Conn
	bytes atomic.Int64
	delay time.Duration
}

func (conn *guidedHashMeasuredConn) Read(p []byte) (int, error) {
	if conn.delay > 0 {
		time.Sleep(conn.delay)
	}
	n, err := conn.Conn.Read(p)
	conn.bytes.Add(int64(n))
	return n, err
}

// The server executes the exact command produced by the production SSH path.
func guidedHashSSHFixture(t testing.TB) *ssh.Client {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, offered ssh.PublicKey) (*ssh.Permissions, error) {
			if !bytes.Equal(offered.Marshal(), signer.PublicKey().Marshal()) {
				return nil, errors.New("unexpected test client")
			}
			return nil, nil
		}}
		config.AddHostKey(signer)
		server, channels, requests, err := ssh.NewServerConn(conn, config)
		if err != nil {
			_ = conn.Close()
			return
		}
		defer func() { _ = server.Close() }()
		go ssh.DiscardRequests(requests)
		for incoming := range channels {
			channel, channelRequests, err := incoming.Accept()
			if err != nil {
				continue
			}
			go func() {
				defer func() { _ = channel.Close() }()
				for req := range channelRequests {
					if req.Type != "exec" {
						_ = req.Reply(false, nil)
						continue
					}
					var command struct{ Value string }
					if ssh.Unmarshal(req.Payload, &command) != nil {
						_ = req.Reply(false, nil)
						return
					}
					_ = req.Reply(true, nil)
					process := exec.Command("sh", "-c", command.Value)
					process.Stdout, process.Stderr = channel, channel.Stderr()
					runErr := process.Run()
					status := uint32(0)
					if runErr != nil {
						status = 1
						var exit *exec.ExitError
						if errors.As(runErr, &exit) {
							status = uint32(exit.ExitCode())
						}
					}
					_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
					return
				}
			}()
		}
	}()
	client, err := ssh.Dial("tcp", listener.Addr().String(), &ssh.ClientConfig{
		User:            "test",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.FixedHostKey(signer.PublicKey()),
	})
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = listener.Close(); <-done })
	return client
}

func guidedHashSFTPFixture(t testing.TB, delay time.Duration, direct *ssh.Client) (*recoverySFTPClient, *guidedHashMeasuredConn) {
	t.Helper()
	left, right := net.Pipe()
	measured := &guidedHashMeasuredConn{Conn: left, delay: delay}
	server, err := sftp.NewServer(right)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = server.Serve(); close(done) }()
	client, err := sftp.NewClientPipe(measured, measured)
	if err != nil {
		_ = server.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = server.Close(); <-done })
	return &recoverySFTPClient{client: client, directMetadata: direct}, measured
}

func TestGuidedLocalHashAvoidsHighLatencyReadback(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 16384)
	name := filepath.Join(t.TempDir(), "payload")
	if err := os.WriteFile(name, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	expectation := PresentExpectation{Bytes: int64(len(payload)), IdentityDigest: hex.EncodeToString(sum[:])}
	sshClient := guidedHashSSHFixture(t)
	client, measured := guidedHashSFTPFixture(t, time.Millisecond, sshClient)
	ctx := context.Background()
	observed := guidedObserveReadClient(ctx, client)
	before := measured.bytes.Load()
	digest, size, _, err := readRecoveryPresentRegularFile(observed, name, expectation)
	wireBytes := measured.bytes.Load() - before
	if err != nil || digest != expectation.IdentityDigest || size != expectation.Bytes {
		t.Fatalf("local verification: size=%d err=%v", size, err)
	}
	if wireBytes >= int64(len(payload))/4 {
		t.Fatalf("checksum downloaded %d bytes for %d-byte file", wireBytes, len(payload))
	}
	client.directMetadata = nil
	before = measured.bytes.Load()
	digest, size, _, err = readRecoveryPresentRegularFile(client, name, expectation)
	if err != nil || digest != expectation.IdentityDigest || size != expectation.Bytes {
		t.Fatalf("SFTP verification: size=%d err=%v", size, err)
	}
	if got := measured.bytes.Load() - before; got < int64(len(payload)) {
		t.Fatalf("fallback read only %d wire bytes", got)
	}
}

func BenchmarkGuidedLocalHash(b *testing.B) {
	payload := bytes.Repeat([]byte("small benchmark "), 4096)
	name := filepath.Join(b.TempDir(), "payload")
	if err := os.WriteFile(name, payload, 0o600); err != nil {
		b.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	expectation := PresentExpectation{Bytes: int64(len(payload)), IdentityDigest: hex.EncodeToString(sum[:])}
	sshClient := guidedHashSSHFixture(b)
	client, measured := guidedHashSFTPFixture(b, 0, sshClient)
	for _, local := range []bool{false, true} {
		b.Run(fmt.Sprintf("local=%t", local), func(b *testing.B) {
			if local {
				client.directMetadata = sshClient
			} else {
				client.directMetadata = nil
			}
			reader := guidedObserveReadClient(context.Background(), client)
			start := measured.bytes.Load()
			b.SetBytes(int64(len(payload)))
			b.ResetTimer()
			for range b.N {
				digest, _, _, err := readRecoveryPresentRegularFile(reader, name, expectation)
				if err != nil || digest != expectation.IdentityDigest {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(measured.bytes.Load()-start)/float64(b.N), "wire-B/op")
		})
	}
}
