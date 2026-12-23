//go:build linux

package recovery

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/sys/unix"
	"gorm.io/gorm"
)

func TestGuidedDirectProbeScriptPinsParentWithoutWriting(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "parent ' ; quoted")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(leaf string) ([]string, error) {
		command := "sh -c " + guidedShellQuote(guidedDirectProbeScript) + " sh " + guidedShellQuote(parent) + " " + guidedShellQuote(leaf) + " 1"
		output, err := exec.Command("sh", "-c", command).Output()
		return strings.Fields(string(output)), err
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(parent, 0o500); err != nil {
			t.Fatal(err)
		}
		_, err := run("denied")
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 43 {
			t.Fatalf("unwritable parent: %v", err)
		}
		if err := os.Chmod(parent, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fields, err := run("fresh ' ; touch injected")
	if err != nil || len(fields) != 10 || fields[7] != "0" || fields[8] != "0" || fields[9] != "0" {
		t.Fatalf("probe failed: %v, %v", fields, err)
	}
	var stat unix.Stat_t
	if err := unix.Stat(parent, &stat); err != nil {
		t.Fatal(err)
	}
	var statx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, parent, 0, unix.STATX_MNT_ID, &statx); err != nil {
		t.Fatal(err)
	}
	if fields[0] != strconv.FormatUint(uint64(stat.Dev), 10) || fields[1] != strconv.FormatUint(stat.Ino, 10) || fields[2] != strconv.FormatUint(statx.Mnt_id, 10) {
		t.Fatalf("wrong parent identity: %v", fields)
	}
	_, _, inodes, err := parseGuidedDirectProbeOutput(strings.Join(fields, " "), true, nil)
	if err != nil {
		t.Fatalf("parse probe: %v", err)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(parent, &fs); err != nil {
		t.Fatal(err)
	}
	if fields[4] != strconv.FormatUint(uint64(fs.Type), 16) {
		t.Fatalf("wrong parent filesystem type: %v", fields)
	}
	// Free inodes can change between the SSH probe and this statfs call.
	wantInodes, err := strconv.ParseUint(fields[6], 10, 64)
	if err != nil {
		t.Fatalf("invalid inode count in probe: %v", err)
	}
	if uint64(fs.Type) == 0x9123683e && fields[5] == "0" && wantInodes == 0 {
		wantInodes = math.MaxInt64
	}
	if inodes != wantInodes {
		t.Fatalf("free inodes = %d, want %d", inodes, wantInodes)
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 0 {
		t.Fatalf("probe wrote to parent: %v, %v", entries, err)
	}
	if err := os.Symlink("missing", filepath.Join(parent, "taken")); err != nil {
		t.Fatal(err)
	}
	if _, err := run("taken"); err == nil {
		t.Fatal("dangling leaf accepted")
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 42 {
		t.Fatalf("dangling leaf status: %v", err)
	}
	optionalSymlink := "sh -c " + guidedShellQuote(guidedDirectProbeScript) + " sh " + guidedShellQuote(parent) + " " + guidedShellQuote("taken") + " 0"
	if err := exec.Command("sh", "-c", optionalSymlink).Run(); err == nil {
		t.Fatal("publishing symlink accepted")
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 42 {
		t.Fatalf("publishing symlink status: %v", err)
	}
	if err := os.Remove(filepath.Join(parent, "taken")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "taken"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run("taken"); err == nil {
		t.Fatal("occupied leaf accepted")
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 42 {
		t.Fatalf("occupied leaf status: %v", err)
	}
	if err := os.Remove(filepath.Join(parent, "taken")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, "taken"), 0o700); err != nil {
		t.Fatal(err)
	}
	publishedCommand := "sh -c " + guidedShellQuote(guidedDirectProbeScript) + " sh " + guidedShellQuote(parent) + " " + guidedShellQuote("taken") + " 0"
	output, err := exec.Command("sh", "-c", publishedCommand).Output()
	published := strings.Fields(string(output))
	if err != nil || len(published) != 10 {
		t.Fatalf("published target observation failed: %v", err)
	}
	if err := unix.Stat(filepath.Join(parent, "taken"), &stat); err != nil {
		t.Fatal(err)
	}
	if err := unix.Statx(unix.AT_FDCWD, filepath.Join(parent, "taken"), 0, unix.STATX_MNT_ID, &statx); err != nil {
		t.Fatal(err)
	}
	if published[7] != strconv.FormatUint(uint64(stat.Dev), 10) || published[8] != strconv.FormatUint(stat.Ino, 10) || published[9] != strconv.FormatUint(statx.Mnt_id, 10) {
		t.Fatalf("wrong published identity: %v", published)
	}
	optionalMissing := "sh -c " + guidedShellQuote(guidedDirectProbeScript) + " sh " + guidedShellQuote(parent) + " " + guidedShellQuote("missing") + " 0"
	output, err = exec.Command("sh", "-c", optionalMissing).Output()
	missing := strings.Fields(string(output))
	if err != nil || len(missing) != 10 || missing[7] != "0" || missing[8] != "0" || missing[9] != "0" {
		t.Fatalf("missing publishing leaf: %v", err)
	}
	if err := os.Rename(parent, parent+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(parent+"-old", parent); err != nil {
		t.Fatal(err)
	}
	if _, err := run("fresh"); err == nil {
		t.Fatal("symlink parent accepted")
	}
}

func TestGuidedDirectProbeCapacityEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, fs string
		inodes   uint64
	}{
		{"btrfs unbounded", "9123683e 0 0", math.MaxInt64},
		{"btrfs finite exhausted", "9123683e 100 0", 0},
		{"btrfs finite available", "9123683e 100 42", 42},
		{"other zero", "ef53 0 0", 0},
		{"other exhausted", "ef53 100 0", 0},
		{"other available", "ef53 100 42", 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, bytes, inodes, err := parseGuidedDirectProbeOutput("1 2 3 123 "+tc.fs+" 0 0 0", true, nil)
			if err != nil || bytes != 123*1024 || inodes != tc.inodes {
				t.Fatalf("bytes=%d inodes=%d err=%v", bytes, inodes, err)
			}
		})
	}
	if _, _, _, err := parseGuidedDirectProbeOutput("1 2 3 123 9123683e 0 0 1 2 3", true, nil); err == nil {
		t.Fatal("occupied leaf accepted")
	}
}

func TestGuidedDirectDirectoryScriptOrderedChecks(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	trace := filepath.Join(t.TempDir(), "stat.log")
	wrapper := "#!/bin/sh\nprintf '%s\\n' \"$4\" >> \"$TRACE\"\nexec /usr/bin/stat \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "stat"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	first := "quoted ' ; $(ignored)\nname"
	second := "child"
	parent := filepath.Join(root, first)
	child := filepath.Join(parent, second)
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(relative, checks string) ([]byte, error) {
		t.Helper()
		if err := os.WriteFile(trace, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		command := "sh -c " + guidedShellQuote(guidedDirectDirectoryScript) + " sh " +
			guidedShellQuote(root) + " " + guidedShellQuote(relative) + " " + guidedShellQuote(checks)
		cmd := exec.Command("sh", "-c", command)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "TRACE="+trace)
		return cmd.Output()
	}
	output, err := run(first+"/"+second, "-,p700,e700")
	if err != nil || string(output) != "ok\n" {
		t.Fatalf("valid quoted path: output=%q err=%v", output, err)
	}
	rootChecks := strings.Repeat("any,", strings.Count(root, "/")+1) + "private,any"
	rootCommand := "sh -c " + guidedShellQuote(guidedDirectDirectoryScript) + " sh / " +
		guidedShellQuote(strings.TrimPrefix(root, "/")+"/"+first+"/"+second) + " " + guidedShellQuote(rootChecks)
	rootProbe := exec.Command("sh", "-c", rootCommand)
	rootProbe.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "TRACE="+trace)
	if output, err := rootProbe.Output(); err != nil || string(output) != "ok\n" {
		t.Fatalf("root prefix traversal: output=%q err=%v", output, err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := run(first+"/"+second, "-,private,any"); err == nil {
		t.Fatal("non-private ancestor accepted")
	}
	observed, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(observed), child) {
		t.Fatalf("examined descendant after invalid ancestor: %q", observed)
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := run(first+"/"+second, "-,p700,e755"); err == nil {
		t.Fatal("snapshot mode change accepted")
	}
	if err := os.Chmod(parent, os.ModeSticky|0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := run(first+"/"+second, "-,p1700,e700"); err != nil {
		t.Fatalf("special-bit snapshot rejected: %v", err)
	}
	if _, err := run(first+"/"+second, "-,p700,any"); err == nil {
		t.Fatal("special-bit snapshot change accepted")
	}
	if _, err := run("missing/child", "-,any,any"); err == nil {
		t.Fatal("missing ancestor accepted")
	}
	observed, err = os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(observed), filepath.Join(root, "missing", "child")) {
		t.Fatalf("examined descendant after missing parent: %q", observed)
	}
	if err := os.Rename(parent, parent+"-real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(parent+"-real", parent); err != nil {
		t.Fatal(err)
	}
	if _, err := run(first+"/"+second, "-,any,any"); err == nil {
		t.Fatal("symlink ancestor accepted")
	}
	observed, err = os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(observed), child) {
		t.Fatalf("examined descendant after symlink: %q", observed)
	}
}

func TestGuidedDirectPersistedHostRejectedBeforeAuthentication(t *testing.T) {
	db := guidedCredentialDB(t)
	if err := db.AutoMigrate(&model.BackupAssetRecoveryPlan{}, &model.BackupAssetGuidedTarget{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	newSigner := func() ssh.Signer {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(private)
		if err != nil {
			t.Fatal(err)
		}
		return signer
	}
	original, replacement, untrusted := newSigner(), newSigner(), newSigner()
	endpoint := listener.Addr().String()
	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	contents := knownhosts.Line([]string{endpoint}, original.PublicKey()) + "\n" + knownhosts.Line([]string{endpoint}, replacement.PublicKey()) + "\n"
	if err := os.WriteFile(knownHosts, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_KNOWN_HOSTS_PATH", knownHosts)
	address := listener.Addr().(*net.TCPAddr)
	node := model.Node{ID: 17, Name: "guided", Host: "127.0.0.1", Port: address.Port, Username: "user", AuthType: "password", Password: "fixture-password"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	fresh, err := guidedCapture(t, db, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := newRecoverySourceStrictKnownHostVerifier(knownHosts)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifier.Verify(endpoint, listener.Addr(), original.PublicKey()); err != nil {
		t.Fatal(err)
	}
	hostIdentity, ok := recoverySourceAuthenticatedNodeIdentity(verifier.Proof(), node.ID, endpoint)
	if !ok {
		t.Fatal("trusted host identity unavailable")
	}
	planID := strings.Repeat("a", 32)
	rootID := "guided-" + strings.Repeat("b", 25)
	rootDigest, err := settings.RecoveryTargetRootLocatorDigest(node.ID, rootID, "/srv")
	if err != nil {
		t.Fatal(err)
	}
	parent := recoverytarget.Identity{Device: 1, Inode: 2, MountID: 3}
	plan := model.BackupAssetRecoveryPlan{
		ID: planID, Endpoint: GuidedPlanEndpoint, TargetMode: string(TargetModeIsolated),
		ConflictPolicy: string(ConflictFailOnConflict), TargetNodeID: node.ID, TargetRootID: rootID,
		EncryptedTargetRootLocator: "/srv", RootLocatorDigest: rootDigest,
		RootRevision:       guidedDirectRootRevision(rootDigest, parent, hostIdentity),
		TargetBaseRevision: fresh.revisions.NodeRevision, CredentialScopeRevision: fresh.revisions.CredentialRevision,
		PreflightExpiresAt: time.Now().Add(time.Hour),
	}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	target := model.BackupAssetGuidedTarget{PlanID: planID, TargetNodeID: node.ID, TargetRootID: rootID, EncryptedLeaf: "restored", ParentDevice: parent.Device, ParentInode: parent.Inode, ParentMountID: parent.MountID, CreatedAt: time.Now().UTC()}
	if err := db.Create(&target).Error; err != nil {
		t.Fatal(err)
	}
	type serverResult struct {
		authentications int
		err             error
	}
	check := func(t *testing.T, candidate guidedCredentialCandidate, signer ssh.Signer, accepted bool) {
		t.Helper()
		if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		defer close(release)
		result := make(chan serverResult, 1)
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				result <- serverResult{err: err}
				return
			}
			count := 0
			config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
				count++
				if string(password) != "fixture-password" {
					return nil, ErrRecoveryTargetUnavailable
				}
				return nil, nil
			}}
			config.AddHostKey(signer)
			server, _, _, err := ssh.NewServerConn(conn, config)
			if server == nil {
				_ = conn.Close()
				result <- serverResult{authentications: count, err: err}
				return
			}
			result <- serverResult{authentications: count, err: err}
			<-release
			_ = server.Close()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client, _, err := dialGuidedDirectSSHWithIdentity(ctx, candidate)
		if client != nil {
			_ = client.Close()
		}
		server := <-result
		if accepted {
			if err != nil || server.err != nil || server.authentications != 1 {
				t.Fatalf("accepted host: client=%v server=%v authentications=%d", err, server.err, server.authentications)
			}
		} else if err == nil || server.err == nil || server.authentications != 0 {
			t.Fatalf("rejected host: client=%v server=%v authentications=%d", err, server.err, server.authentications)
		}
	}
	t.Run("refused dial retains network diagnosis", func(t *testing.T) {
		unused, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := unused.Addr().(*net.TCPAddr).Port
		if err := unused.Close(); err != nil {
			t.Fatal(err)
		}
		candidate := fresh
		candidate.node.Port = port
		tracker := &guidedProgressTracker{}
		ctx := context.WithValue(context.Background(), guidedProgressContextKey{}, tracker)
		if client, _, err := dialGuidedDirectSSHWithIdentity(ctx, candidate); err == nil || client != nil {
			t.Fatal("refused endpoint accepted")
		}
		progress := tracker.snapshot()
		if progress.NetworkIssue != "disconnected" || progress.SSHConnectMS == nil {
			t.Fatalf("refused endpoint progress=%+v", progress)
		}
	})
	t.Run("fresh accepts trusted replacement", func(t *testing.T) { check(t, fresh, replacement, true) })
	t.Run("fresh rejects untrusted", func(t *testing.T) { check(t, fresh, untrusted, false) })
	for _, purpose := range []TargetPurpose{TargetPurposePreflight, TargetPurposeWrite, TargetPurposeVerify, TargetPurposeCleanup} {
		t.Run(string(purpose), func(t *testing.T) {
			var candidate guidedCredentialCandidate
			err := db.Transaction(func(tx *gorm.DB) error {
				var err error
				candidate, err = capturePersistedGuidedCredentialTx(context.Background(), tx, planID, node.ID, purpose, time.Now().UTC())
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			check(t, candidate, original, true)
			check(t, candidate, replacement, false)
		})
	}
	t.Run("attempt reconnects after idle transport closes", func(t *testing.T) {
		var candidate guidedCredentialCandidate
		if err := db.Transaction(func(tx *gorm.DB) error {
			var captureErr error
			candidate, captureErr = capturePersistedGuidedCredentialTx(context.Background(), tx, planID, node.ID, TargetPurposeWrite, time.Now().UTC())
			return captureErr
		}); err != nil {
			t.Fatal(err)
		}
		if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		servers := make(chan *ssh.ServerConn, 2)
		serverErrors := make(chan error, 2)
		serverDone := make(chan struct{})
		go func() {
			defer close(serverDone)
			var handlers sync.WaitGroup
			defer handlers.Wait()
			for range 2 {
				conn, err := listener.Accept()
				if err != nil {
					serverErrors <- err
					return
				}
				handlers.Add(1)
				go func() {
					defer handlers.Done()
					config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
						if string(password) != "fixture-password" {
							return nil, ErrRecoveryTargetUnavailable
						}
						return nil, nil
					}}
					config.AddHostKey(original)
					server, channels, requests, err := ssh.NewServerConn(conn, config)
					if err != nil {
						_ = conn.Close()
						serverErrors <- err
						return
					}
					go ssh.DiscardRequests(requests)
					go func() {
						for channel := range channels {
							_ = channel.Reject(ssh.Prohibited, "unavailable")
						}
					}()
					servers <- server
					_ = server.Wait()
					_ = server.Close()
				}()
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ctx, cleanup := withGuidedTransport(ctx)
		defer cleanup()
		first, identity, shared, err := acquireGuidedSSH(ctx, candidate)
		if err != nil || first == nil || identity == "" || !shared {
			t.Fatalf("first acquisition: shared=%v err=%v", shared, err)
		}
		var server *ssh.ServerConn
		select {
		case server = <-servers:
		case err := <-serverErrors:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		cache := ctx.Value(guidedTransportContextKey{}).(*guidedTransportCache)
		cache.mu.Lock()
		var done <-chan struct{}
		for _, connection := range cache.connections {
			if connection.client == first {
				done = connection.done
			}
		}
		cache.mu.Unlock()
		if done == nil {
			t.Fatal("first connection not cached")
		}
		_ = server.Close()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		next, nextIdentity, shared, err := acquireGuidedSSH(ctx, candidate)
		if err != nil || !shared || next == nil || next == first || nextIdentity != identity {
			t.Fatalf("reconnect: shared=%v err=%v", shared, err)
		}
		select {
		case <-servers:
		case err := <-serverErrors:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		cleanup()
		<-serverDone
	})
	t.Run("authority probe reconnects when cached SSH closes during SFTP setup", func(t *testing.T) {
		var candidate guidedCredentialCandidate
		if err := db.Transaction(func(tx *gorm.DB) error {
			var captureErr error
			candidate, captureErr = capturePersistedGuidedCredentialTx(context.Background(), tx, planID, node.ID, TargetPurposePreflight, time.Now().UTC())
			return captureErr
		}); err != nil {
			t.Fatal(err)
		}
		if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		handshakes := make(chan int, 2)
		serverErrors := make(chan error, 2)
		serverDone := make(chan struct{})
		go func() {
			defer close(serverDone)
			var handlers sync.WaitGroup
			defer handlers.Wait()
			for index := range 2 {
				conn, err := listener.Accept()
				if err != nil {
					serverErrors <- err
					return
				}
				handlers.Add(1)
				go func(index int) {
					defer handlers.Done()
					config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
						if string(password) != "fixture-password" {
							return nil, ErrRecoveryTargetUnavailable
						}
						return nil, nil
					}}
					config.AddHostKey(original)
					server, channels, requests, err := ssh.NewServerConn(conn, config)
					if err != nil {
						_ = conn.Close()
						serverErrors <- err
						return
					}
					defer func() { _ = server.Close() }()
					go ssh.DiscardRequests(requests)
					handshakes <- index
					channel, ok := <-channels
					if !ok {
						return
					}
					if index == 0 {
						// Close precisely after reuse, while the SFTP channel opens.
						return
					}
					_ = channel.Reject(ssh.Prohibited, "test stops after fresh authentication")
					_ = server.Wait()
				}(index)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ctx, cleanup := withGuidedTransport(ctx)
		defer cleanup()
		if client, _, shared, err := acquireGuidedSSH(ctx, candidate); err != nil || client == nil || !shared {
			t.Fatalf("seed cached SSH: shared=%v err=%v", shared, err)
		}
		select {
		case first := <-handshakes:
			if first != 0 {
				t.Fatalf("first handshake=%d", first)
			}
		case err := <-serverErrors:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if _, err := observeGuidedDirectTarget(ctx, candidate, "/srv", "restored"); err == nil {
			t.Fatal("second server must reject SFTP setup")
		}
		select {
		case second := <-handshakes:
			if second != 1 {
				t.Fatalf("second handshake=%d", second)
			}
		case err := <-serverErrors:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal("probe did not reauthenticate after setup disconnect")
		}
		cleanup()
		<-serverDone
	})
	t.Run("attempt reuse respects host revocation", func(t *testing.T) {
		var candidate guidedCredentialCandidate
		if err := db.Transaction(func(tx *gorm.DB) error {
			var captureErr error
			candidate, captureErr = capturePersistedGuidedCredentialTx(context.Background(), tx, planID, node.ID, TargetPurposeWrite, time.Now().UTC())
			return captureErr
		}); err != nil {
			t.Fatal(err)
		}
		if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		serverResults := make(chan error, 2)
		serverDone := make(chan struct{})
		go func() {
			defer close(serverDone)
			var handlers sync.WaitGroup
			defer handlers.Wait()
			for range 2 {
				conn, err := listener.Accept()
				if err != nil {
					serverResults <- err
					return
				}
				handlers.Add(1)
				go func() {
					defer handlers.Done()
					config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
						if string(password) != "fixture-password" {
							return nil, ErrRecoveryTargetUnavailable
						}
						return nil, nil
					}}
					config.AddHostKey(original)
					server, channels, requests, handshakeErr := ssh.NewServerConn(conn, config)
					serverResults <- handshakeErr
					if server == nil {
						_ = conn.Close()
						return
					}
					go ssh.DiscardRequests(requests)
					go func() {
						for channel := range channels {
							_ = channel.Reject(ssh.Prohibited, "unavailable")
						}
					}()
					_ = server.Wait()
					_ = server.Close()
				}()
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ctx, cleanup := withGuidedTransport(ctx)
		defer cleanup()
		first, identity, shared, err := acquireGuidedSSH(ctx, candidate)
		if err != nil || first == nil || identity == "" || !shared {
			t.Fatalf("first acquisition: shared=%v err=%v", shared, err)
		}
		if err := <-serverResults; err != nil {
			t.Fatal(err)
		}
		again, againIdentity, shared, err := acquireGuidedSSH(ctx, candidate)
		if err != nil || !shared || again != first || againIdentity != identity {
			t.Fatalf("reuse: shared=%v err=%v", shared, err)
		}
		if err := os.WriteFile(knownHosts, []byte(knownhosts.Line([]string{endpoint}, replacement.PublicKey())+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if client, _, _, err := acquireGuidedSSH(ctx, candidate); err == nil || client != nil {
			t.Fatal("revoked host reused or accepted")
		}
		if err := <-serverResults; err == nil {
			t.Fatal("revoked host handshake succeeded")
		}
		cleanup()
		<-serverDone
		if client, _, _, err := acquireGuidedSSH(ctx, candidate); err == nil || client != nil {
			t.Fatal("closed attempt accepted a connection")
		}
	})
}
