package recovery

import (
	"context"
	"sync"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

type guidedPreflightTransportKey struct{}

type guidedPreflightTransport struct {
	mu     sync.Mutex
	closed bool
	ssh    *ssh.Client
	sftp   *sftp.Client
}

// The owner only retains a read-only preflight channel for this claim. SSH
// acquisition and current credential/host checks still happen for each use.
func withGuidedPreflightTransport(ctx context.Context) (context.Context, func()) {
	owner := &guidedPreflightTransport{}
	return context.WithValue(ctx, guidedPreflightTransportKey{}, owner), func() {
		owner.mu.Lock()
		defer owner.mu.Unlock()
		owner.closed = true
		if owner.sftp != nil {
			_ = owner.sftp.Close()
			owner.sftp = nil
			owner.ssh = nil
		}
	}
}

// A failed observation invalidates the channel; it is never evidence for a
// later observation. The lock makes the channel exclusive until release.
func acquireGuidedPreflightSFTP(ctx context.Context, client *ssh.Client, shared bool) (*sftp.Client, func(bool), error) {
	owner, _ := ctx.Value(guidedPreflightTransportKey{}).(*guidedPreflightTransport)
	if owner == nil || !shared {
		channel, err := sftp.NewClient(client)
		if err != nil {
			return nil, nil, err
		}
		return channel, func(bool) { _ = channel.Close() }, nil
	}
	owner.mu.Lock()
	if owner.closed || ctx.Err() != nil {
		owner.mu.Unlock()
		return nil, nil, recoveryTargetUnavailableForContext(ctx)
	}
	if owner.ssh != client && owner.sftp != nil {
		_ = owner.sftp.Close()
		owner.sftp = nil
		owner.ssh = nil
	}
	if owner.sftp == nil {
		channel, err := sftp.NewClient(client)
		if err != nil {
			owner.mu.Unlock()
			return nil, nil, err
		}
		owner.ssh, owner.sftp = client, channel
	}
	return owner.sftp, func(valid bool) {
		if !valid {
			_ = owner.sftp.Close()
			owner.sftp = nil
			owner.ssh = nil
		}
		owner.mu.Unlock()
	}, nil
}
