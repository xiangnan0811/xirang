//go:build linux

package recovery

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
)

// The in-memory SFTP server lacks fsync@openssh.com, required by production
// workspace marker writes. Use the real OpenSSH subsystem in each offline node.
func acceptanceSSH(t *testing.T, config *ssh.ServerConfig) (net.Addr, ssh.PublicKey) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config.AddHostKey(key)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		server, channels, requests, err := ssh.NewServerConn(conn, config)
		if err != nil {
			return
		}
		defer func() {
			if err := server.Close(); !expectedSplitSSHClose(err) {
				t.Errorf("close SSH server: %v", err)
			}
		}()
		go ssh.DiscardRequests(requests)
		var handlers sync.WaitGroup
		for next := range channels {
			channel, reqs, err := next.Accept()
			if err != nil {
				continue
			}
			handlers.Add(1)
			go func() {
				defer handlers.Done()
				defer func() {
					if err := channel.Close(); !expectedSplitSSHClose(err) {
						t.Errorf("close SSH channel: %v", err)
					}
				}()
				if req, ok := <-reqs; ok {
					var msg struct{ Value string }
					if ssh.Unmarshal(req.Payload, &msg) != nil {
						return
					}
					var cmd *exec.Cmd
					switch {
					case req.Type == "subsystem" && msg.Value == "sftp":
						cmd = exec.Command("/sftp-server", "-e")
					case req.Type == "exec":
						cmd = exec.Command("/bin/sh", "-c", msg.Value)
					default:
						_ = req.Reply(false, nil)
						return
					}
					input, writer, err := os.Pipe()
					if err != nil {
						return
					}
					defer func() {
						if err := input.Close(); err != nil {
							t.Errorf("close command input: %v", err)
						}
					}()
					cmd.Dir = "/workspace"
					cmd.Stdin, cmd.Stdout, cmd.Stderr = input, channel, channel.Stderr()
					go func() { _, _ = io.Copy(writer, channel); _ = writer.Close() }()
					_ = req.Reply(true, nil)
					var status uint32
					if cmd.Run() != nil {
						status = 1
					}
					_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
					return
				}
			}()
		}
		handlers.Wait()
	}()
	t.Cleanup(func() { _ = ln.Close(); <-done })
	return ln.Addr(), key.PublicKey()
}

// Inject the fault after the real helper has published. The caller receives
// no bytes, so only the target filesystem can establish the physical result.
type acceptanceReply struct {
	guidedHelper
	lose  bool
	calls *atomic.Int32
}

func (h acceptanceReply) Run(ctx context.Context, frame recoveryhelpertransport.Frame, request recoverytarget.Request, before func(context.Context) error) ([]byte, error) {
	if request.Operation == "publish" {
		h.calls.Add(1)
	}
	data, err := h.guidedHelper.Run(ctx, frame, request, before)
	if err == nil && request.Operation == "publish" && h.lose {
		return nil, recoveryhelpertransport.ErrUnknown
	}
	return data, err
}

// The migration fixture provides a synthetic source and a preflight. Each
// runner instance has its own SQLite Core, loopback network and target mount.
// No scan, batch admission or real repository is implied by this test.
func TestRecoveryApplicationAcceptanceDispatch(t *testing.T) {
	mode := os.Getenv("XIRANG_ACCEPTANCE_DISPATCH")
	if mode == "" {
		t.Skip("use the isolated recovery application dispatch launcher")
	}
	if mode != "success" && mode != "conflict" && mode != "lost" {
		t.Fatal("unknown dispatch case")
	}
	const root = "/srv/FAKE_RECOVERY_TARGET_ROOT_FOR_TEST_ONLY"
	if os.Geteuid() != 65534 || os.Getenv("HOME") != "/workspace" {
		t.Fatal("isolated worker identity required")
	}
	devices := map[uint64]bool{}
	for _, name := range []string{root, "/workspace", "/tmp"} {
		var stat unix.Stat_t
		var fs unix.Statfs_t
		if unix.Lstat(name, &stat) != nil || stat.Mode != unix.S_IFDIR|0700 || stat.Uid != 65534 || unix.Statfs(name, &fs) != nil || fs.Type != unix.TMPFS_MAGIC || devices[stat.Dev] {
			t.Fatal("distinct private tmpfs required")
		}
		devices[stat.Dev] = true
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	fixture, coordinator, claim, source, _ := newGuidedWorkerFixture(t, false)
	var plan model.BackupAssetRecoveryPlan
	if err := fixture.db.First(&plan, "id = ?", fixture.request.PlanID).Error; err != nil || plan.EncryptedTargetRootLocator != root {
		t.Fatal("unexpected bound target")
	}
	resolver := &recoveryTargetNodeSessionResolverFake{result: recoveryTargetNodeSession{Node: model.Node{ID: plan.TargetNodeID}, NodeRevision: plan.TargetBaseRevision, CredentialRevision: plan.CredentialScopeRevision}}
	sessions := newRecoveryTargetSessionFactory(resolver, nil)
	var sessionsOpened atomic.Int32
	sessions.dialer = &recoveryTargetNodeDialerFake{dial: func(ctx context.Context, node model.Node, _ string, _ sshutil.DialAuditContext) (*ssh.Client, error) {
		if node.ID != plan.TargetNodeID || ctx.Err() != nil {
			return nil, ErrRecoveryTargetUnavailable
		}
		pass := rand.Text()
		addr, key := acceptanceSSH(t, &ssh.ServerConfig{PasswordCallback: func(user ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if user.User() != "fixture" || string(password) != pass {
				return nil, errors.New("bad fixture identity")
			}
			return nil, nil
		}})
		client, err := ssh.Dial("tcp", addr.String(), &ssh.ClientConfig{User: "fixture", HostKeyCallback: ssh.FixedHostKey(key), Auth: []ssh.AuthMethod{ssh.Password(pass)}, Timeout: 5 * time.Second})
		if err == nil {
			sessionsOpened.Add(1)
		}
		return client, err
	}}
	target := newRecoverySFTPTargetForTest(sessions, newRecoveryWorkspaceMarkerCodec(recoveryWorkerWorkspaceKeySource{}, nil))
	target.now = func() time.Time { return fixture.now }
	coordinator.target = target
	port, err := NewProductionGuidedDelivery(target)
	if err != nil {
		t.Fatal(err)
	}
	transport := port.(*guidedTransport)
	open := transport.open
	var publishes atomic.Int32
	var items []recoverytarget.Item
	var destination string
	transport.open = func(ctx context.Context, permit GuidedDeliveryPermit, req GuidedDeliveryRequest, frame recoveryhelpertransport.Frame, operation string) (guidedHelper, error) {
		if req.RootLocator != root || req.Destination != "restores/selected-run" {
			return nil, ErrRecoveryTargetChanged
		}
		destination = filepath.Join(root, req.Destination)
		if operation == "publish" && mode == "conflict" {
			if err := os.WriteFile(destination, []byte("unrelated"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		helper, err := open(ctx, permit, req, frame, operation)
		if err != nil {
			return nil, err
		}
		return acceptanceReply{guidedHelper: helper, lose: mode == "lost", calls: &publishes}, nil
	}
	coordinator.guidedDelivery = &acceptanceDelivery{GuidedDeliveryPort: port, record: func(manifest []recoverytarget.Item) { items = manifest }}
	if err := os.Mkdir(filepath.Join(root, "restores"), 0700); err != nil {
		t.Fatal(err)
	}
	err = coordinator.ExecuteClaim(ctx, claim, source, "")
	var delivery model.BackupAssetRecoveryDelivery
	if readErr := fixture.db.First(&delivery, "job_id = ?", claim.JobID).Error; readErr != nil {
		t.Fatal(readErr)
	}
	t.Logf("case=%s sessions=%d publishes=%d phase=%s code=%s", mode, sessionsOpened.Load(), publishes.Load(), delivery.Phase, delivery.FailureCode)
	if publishes.Load() != 1 || sessionsOpened.Load() < 3 {
		t.Fatalf("missing real SSH dispatch: %v", err)
	}
	switch mode {
	case "conflict":
		data, readErr := os.ReadFile(destination)
		if err == nil || delivery.Phase != "failed" || delivery.FailureCode != "conflict" || delivery.PublishedAt != nil || readErr != nil || string(data) != "unrelated" {
			t.Fatalf("late collision: %v", err)
		}
	case "lost":
		if !errors.Is(err, ErrGuidedDeliveryUnknown) || delivery.Phase != "unknown" || delivery.FailureCode != "dispatch_unknown" || delivery.PublishedAt != nil || delivery.PublicationEvidenceDigest != "" {
			t.Fatalf("ambiguous delivery: %v", err)
		}
	case "success":
		if err != nil || delivery.Phase != "succeeded" || delivery.PublishedAt == nil || !validDigest(delivery.PublicationEvidenceDigest) {
			t.Fatalf("missing confirmed delivery: %v", err)
		}
	}
	if mode != "conflict" {
		files := 0
		for _, item := range items {
			if item.Type != "regular" {
				continue
			}
			files++
			data, readErr := os.ReadFile(filepath.Join(destination, item.Path))
			if readErr != nil || uint64(len(data)) != item.Size || fmt.Sprintf("%x", sha256.Sum256(data)) != item.SHA256 || string(data) != strings.Repeat("s", len(data)) {
				t.Fatal("published bytes differ")
			}
		}
		if files == 0 {
			t.Fatal("no delivered files")
		}
	}
	if err := coordinator.ExecuteClaim(ctx, claim, source, ""); err == nil || publishes.Load() != 1 {
		t.Fatal("terminal delivery replayed")
	}
}

type acceptanceDelivery struct {
	GuidedDeliveryPort
	record func([]recoverytarget.Item)
}

func (p *acceptanceDelivery) Publish(ctx context.Context, permit GuidedDeliveryPermit, req GuidedDeliveryRequest, inspection GuidedDeliveryInspection, payload GuidedPayloadReceipt, items []recoverytarget.Item) (GuidedPublicationReceipt, error) {
	p.record(items)
	return p.GuidedDeliveryPort.Publish(ctx, permit, req, inspection, payload, items)
}
