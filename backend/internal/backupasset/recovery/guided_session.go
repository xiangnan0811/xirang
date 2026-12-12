package recovery

import (
	"context"
	"crypto/sha256"
	"os"
	"strings"
	"sync"
	"time"

	"xirang/backend/internal/util"

	"golang.org/x/crypto/ssh"
)

type guidedTransportContextKey struct{}

type guidedTransportKey struct {
	planID, nodeRevision, credentialRevision, rootRevision, rootLocatorDigest string
	purpose                                                                   TargetPurpose
	nodeID                                                                    uint
	parentDevice, parentInode, parentMountID                                  uint64
	knownHosts                                                                [32]byte
}

type guidedTransportConnection struct {
	client   *ssh.Client
	identity string
	done     chan struct{}
}

type guidedTransportRetryKey struct{}

type guidedTransportCache struct {
	mu          sync.Mutex
	closed      bool
	connections map[guidedTransportKey]guidedTransportConnection
}

// withGuidedTransport bounds authenticated direct SSH reuse to one worker
// attempt. Every acquisition still captures and checks current credentials;
// effects retain their own SFTP channel, parent validation and live permits.
func withGuidedTransport(ctx context.Context) (context.Context, func()) {
	cache := &guidedTransportCache{connections: make(map[guidedTransportKey]guidedTransportConnection)}
	return context.WithValue(ctx, guidedTransportContextKey{}, cache), func() {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cache.closed {
			return
		}
		cache.closed = true
		for _, connection := range cache.connections {
			_ = connection.client.Close()
			<-connection.done
		}
		cache.connections = nil
	}
}

// Helper staging takes ownership of and closes its transport, so it must not
// acquire a connection from the attempt cache.
func withoutGuidedTransport(ctx context.Context) context.Context {
	return context.WithValue(ctx, guidedTransportContextKey{}, (*guidedTransportCache)(nil))
}

func guidedKnownHostsDigest() ([32]byte, error) {
	var zero [32]byte
	name, err := util.ExpandHomePath(strings.TrimSpace(util.GetEnvOrDefault("SSH_KNOWN_HOSTS_PATH", "~/.ssh/known_hosts")))
	if err != nil || strings.TrimSpace(name) == "" {
		return zero, ErrRecoveryTargetUnavailable
	}
	info, err := os.Stat(name)
	if err != nil || info == nil || !info.Mode().IsRegular() {
		return zero, ErrRecoveryTargetUnavailable
	}
	contents, err := os.ReadFile(name)
	if err != nil {
		return zero, ErrRecoveryTargetUnavailable
	}
	return sha256.Sum256(contents), nil
}

// acquireGuidedSSH never caches unbound plan-creation probes. A changed
// known-hosts file requires a new strict handshake, including revocations.
func acquireGuidedSSH(ctx context.Context, candidate guidedCredentialCandidate) (*ssh.Client, string, bool, error) {
	cache, _ := ctx.Value(guidedTransportContextKey{}).(*guidedTransportCache)
	if cache == nil || candidate.planID == "" {
		client, identity, err := dialGuidedDirectSSHWithIdentity(ctx, candidate)
		return client, identity, false, err
	}
	knownHosts, err := guidedKnownHostsDigest()
	if err != nil {
		return nil, "", false, err
	}
	key := guidedTransportKey{planID: candidate.planID, nodeID: candidate.node.ID,
		nodeRevision: candidate.revisions.NodeRevision, credentialRevision: candidate.revisions.CredentialRevision,
		rootRevision: candidate.rootRevision, rootLocatorDigest: candidate.rootLocatorDigest, purpose: candidate.purpose,
		parentDevice: candidate.parentIdentity.Device, parentInode: candidate.parentIdentity.Inode,
		parentMountID: candidate.parentIdentity.MountID, knownHosts: knownHosts}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.closed || ctx.Err() != nil {
		return nil, "", false, recoveryTargetUnavailableForContext(ctx)
	}
	if connection, ok := cache.connections[key]; ok {
		select {
		case <-connection.done:
			delete(cache.connections, key)
			_ = connection.client.Close()
		default:
			return connection.client, connection.identity, true, nil
		}
	}
	client, identity, err := dialGuidedDirectSSHWithIdentity(ctx, candidate)
	if err != nil {
		return nil, "", false, err
	}
	// Do not retain a session authenticated while the host authority changed.
	confirmed, err := guidedKnownHostsDigest()
	if err != nil || confirmed != knownHosts || ctx.Err() != nil {
		_ = client.Close()
		return nil, "", false, recoveryTargetUnavailableForContext(ctx)
	}
	connection := guidedTransportConnection{client: client, identity: identity, done: make(chan struct{})}
	cache.connections[key] = connection
	go func() {
		_ = client.Wait()
		close(connection.done)
	}()
	return client, identity, true, nil
}

// A failed pre-effect channel setup may race the transport's Wait goroutine.
// Only an already confirmed closed connection can be evicted and retried.
func evictClosedGuidedSSH(ctx context.Context, client *ssh.Client) bool {
	cache, _ := ctx.Value(guidedTransportContextKey{}).(*guidedTransportCache)
	if cache == nil || client == nil || ctx.Err() != nil || ctx.Value(guidedTransportRetryKey{}) != nil {
		return false
	}
	cache.mu.Lock()
	var done <-chan struct{}
	for _, connection := range cache.connections {
		if connection.client == client {
			done = connection.done
			break
		}
	}
	cache.mu.Unlock()
	if done == nil {
		return false
	}
	// Channel setup can return just before the SSH wait goroutine observes the
	// same disconnect. Never retry unless that transport actually terminates.
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
		return false
	case <-timer.C:
		return false
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for key, connection := range cache.connections {
		if connection.client == client {
			delete(cache.connections, key)
			_ = client.Close()
			return true
		}
	}
	return false
}
