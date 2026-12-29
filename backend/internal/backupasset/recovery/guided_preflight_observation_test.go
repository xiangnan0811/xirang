//go:build linux

package recovery

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

// This fixture executes the production shell command and serves real SFTP
// requests over SSH, including the observation's stdin barrier.
func guidedPreflightSSHFixture(t *testing.T) (*ssh.Client, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	addr, hostKey, sessions, subsystems := guidedObservationSSHServer(t, &ssh.ServerConfig{NoClientAuth: true})
	client, err := ssh.Dial("tcp", addr.String(), &ssh.ClientConfig{User: "test", HostKeyCallback: ssh.FixedHostKey(hostKey)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client, sessions, subsystems
}

func guidedObservationSSHServer(t *testing.T, config *ssh.ServerConfig) (*net.TCPAddr, ssh.PublicKey, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var sessions, subsystems atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		config.AddHostKey(signer)
		server, channels, requests, err := ssh.NewServerConn(conn, config)
		if err != nil {
			_ = conn.Close()
			return
		}
		defer func() { _ = server.Close() }()
		go ssh.DiscardRequests(requests)
		for incoming := range channels {
			channel, requests, err := incoming.Accept()
			if err != nil {
				continue
			}
			sessions.Add(1)
			go func() {
				defer func() { _ = channel.Close() }()
				for req := range requests {
					var payload struct{ Value string }
					if ssh.Unmarshal(req.Payload, &payload) != nil {
						_ = req.Reply(false, nil)
						return
					}
					switch req.Type {
					case "exec":
						_ = req.Reply(true, nil)
						cmd := exec.Command("sh", "-c", payload.Value)
						input, writer, err := os.Pipe()
						if err != nil {
							return
						}
						go func() { _, _ = io.Copy(writer, channel); _ = writer.Close() }()
						cmd.Stdin, cmd.Stdout, cmd.Stderr = input, channel, channel.Stderr()
						err = cmd.Run()
						_ = input.Close()
						status := uint32(0)
						if err != nil {
							status = 1
							var exit *exec.ExitError
							if errors.As(err, &exit) {
								status = uint32(exit.ExitCode())
							}
						}
						_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
						return
					case "subsystem":
						if payload.Value != "sftp" {
							_ = req.Reply(false, nil)
							return
						}
						subsystems.Add(1)
						_ = req.Reply(true, nil)
						server, err := sftp.NewServer(channel)
						if err == nil {
							_ = server.Serve()
							_ = server.Close()
						}
						return
					default:
						_ = req.Reply(false, nil)
					}
				}
			}()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done })
	return listener.Addr().(*net.TCPAddr), signer.PublicKey(), &sessions, &subsystems
}

func TestGuidedPreflightPhysicalObservationBoundaries(t *testing.T) {
	client, sessions, _ := guidedPreflightSSHFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	root := t.TempDir()
	parent := filepath.Join(root, "target")
	protected := filepath.Join(root, "protected ' ; $(ignored)")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(protected, 0700); err != nil {
		t.Fatal(err)
	}
	statCalls := 0
	stat := func(value string) (*sftp.StatVFS, error) {
		statCalls++
		if value != parent {
			t.Fatalf("StatVFS path %q", value)
		}
		return &sftp.StatVFS{Fsid: 17}, nil
	}
	before := sessions.Load()
	identity, leaf, fsid, _, _, err := observeGuidedDirectPhysical(ctx, client, stat, parent, "new", true, []string{protected, filepath.Join(root, "missing", "child")})
	if err != nil || identity.Inode == 0 || leaf.Inode != 0 || fsid != 17 || statCalls != 1 || sessions.Load()-before != 1 {
		t.Fatalf("observation failed: identity=%+v leaf=%+v fsid=%d calls=%d sessions=%d err=%v", identity, leaf, fsid, statCalls, sessions.Load()-before, err)
	}
	var actual unix.Stat_t
	var actualMount unix.Statx_t
	if err := unix.Stat(parent, &actual); err != nil {
		t.Fatal(err)
	}
	if err := unix.Statx(unix.AT_FDCWD, parent, 0, unix.STATX_MNT_ID, &actualMount); err != nil {
		t.Fatal(err)
	}
	if identity.Device != uint64(actual.Dev) || identity.Inode != actual.Ino || identity.MountID != actualMount.Mnt_id {
		t.Fatalf("incorrect physical parent identity: %+v", identity)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(protected, alias); err != nil {
		t.Fatal(err)
	}
	statCalls = 0
	if _, _, _, _, _, err := observeGuidedDirectPhysical(ctx, client, stat, parent, "new", true, []string{filepath.Join(alias, "missing")}); err == nil || statCalls != 0 {
		t.Fatalf("protected symlink accepted or StatVFS reached: calls=%d err=%v", statCalls, err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, err := observeGuidedDirectPhysical(ctx, client, stat, parent, "new", true, []string{filepath.Join(root, "file", "child")}); err == nil {
		t.Fatal("protected regular file accepted")
	}
	bin := t.TempDir()
	wrapper := "#!/bin/sh\nif [ \"$4\" = \"$PROTECTED_DENIED\" ]; then printf '%s\\n' 'stat: Permission denied' >&2; exit 1; fi\nexec /usr/bin/stat \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "stat"), []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("PROTECTED_DENIED", filepath.Join(root, "denied"))
	statCalls = 0
	if _, _, _, _, _, err := observeGuidedDirectPhysical(ctx, client, stat, parent, "new", true, []string{filepath.Join(root, "denied", "child")}); err == nil || statCalls != 0 {
		t.Fatalf("protected permission error accepted: calls=%d err=%v", statCalls, err)
	}
	if _, _, _, _, _, err := observeGuidedDirectPhysical(ctx, client, func(string) (*sftp.StatVFS, error) {
		if err := os.Rename(protected, protected+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(protected+"-old", protected); err != nil {
			t.Fatal(err)
		}
		return &sftp.StatVFS{Fsid: 17}, nil
	}, parent, "new", true, []string{protected}); err == nil {
		t.Fatal("protected path replaced by a symlink accepted")
	}
	if _, _, _, _, _, err := observeGuidedDirectPhysical(ctx, client, func(string) (*sftp.StatVFS, error) {
		if err := os.Rename(parent, parent+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(parent, 0700); err != nil {
			t.Fatal(err)
		}
		return &sftp.StatVFS{Fsid: 17}, nil
	}, parent, "new", true, nil); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("parent replacement accepted: %v", err)
	}
	if _, _, _, _, _, err := observeGuidedDirectPhysical(ctx, client, func(string) (*sftp.StatVFS, error) {
		if err := os.Mkdir(filepath.Join(parent, "new"), 0700); err != nil {
			t.Fatal(err)
		}
		return &sftp.StatVFS{Fsid: 17}, nil
	}, parent, "new", true, nil); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("leaf creation accepted: %v", err)
	}
	_, leaf, _, _, _, err = observeGuidedDirectPhysical(ctx, client, stat, parent, "new", false, nil)
	if err != nil || leaf.Inode == 0 {
		t.Fatalf("published leaf unavailable: leaf=%+v err=%v", leaf, err)
	}
	if _, _, _, _, _, err := observeGuidedDirectPhysical(ctx, client, func(string) (*sftp.StatVFS, error) {
		if err := os.Rename(filepath.Join(parent, "new"), filepath.Join(parent, "new-old")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(parent, "new"), 0700); err != nil {
			t.Fatal(err)
		}
		return &sftp.StatVFS{Fsid: 17}, nil
	}, parent, "new", false, nil); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("published leaf replacement accepted: %v", err)
	}
}

func TestGuidedPreflightChannelOwnership(t *testing.T) {
	client, _, subsystems := guidedPreflightSSHFixture(t)
	ctx, closeOwner := withGuidedPreflightTransport(context.Background())
	defer closeOwner()
	first, release, err := acquireGuidedPreflightSFTP(ctx, client, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.RealPath("."); err != nil {
		t.Fatal(err)
	}
	release(true)
	second, release, err := acquireGuidedPreflightSFTP(ctx, client, true)
	if err != nil || second != first || subsystems.Load() != 1 {
		t.Fatalf("reuse: subsystems=%d err=%v", subsystems.Load(), err)
	}
	release(false)
	third, release, err := acquireGuidedPreflightSFTP(ctx, client, true)
	if err != nil || third == first || subsystems.Load() != 2 {
		t.Fatalf("invalidated reuse: subsystems=%d err=%v", subsystems.Load(), err)
	}
	release(true)
	closeOwner()
	if _, _, err := acquireGuidedPreflightSFTP(ctx, client, true); err == nil {
		t.Fatal("closed owner accepted a channel")
	}
	independent, release, err := acquireGuidedPreflightSFTP(context.Background(), client, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := independent.RealPath("."); err != nil {
		t.Fatal(err)
	}
	release(true)
}
