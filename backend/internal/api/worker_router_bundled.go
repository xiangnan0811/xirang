package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"golang.org/x/net/http2"

	"xirang/backend/internal/backupasset/processing"
)

// BundledWorkerSessionHooks observes registration on the inherited connection.
// Registered runs only after a successful, committed handshake and is serialized
// with Closed. Closed runs once even when the connection cannot be served.
// CanPull controls new work independently of registration and existing work.
type BundledWorkerSessionHooks struct {
	Handshake  func(context.Context, processing.WorkerTransportIdentity, processing.HandshakeRequest) (processing.HandshakeResult, error)
	Confirmed  func() error
	CanPull    func() bool
	Registered func(processing.HandshakeRequest, processing.HandshakeResult)
	Closed     func()
}

type bundledWorkerRetirer interface {
	RetireBundledWorker(context.Context, processing.WorkerTransportIdentity, processing.WorkerDrainRequest) error
}

type bundledWorkerSession struct {
	WorkerProtocolAPI
	mu       sync.Mutex
	hooks    BundledWorkerSessionHooks
	identity processing.WorkerTransportIdentity
	request  processing.HandshakeRequest
	result   processing.HandshakeResult
	closed   bool
}

func (session *bundledWorkerSession) Handshake(ctx context.Context, identity processing.WorkerTransportIdentity, request processing.HandshakeRequest) (processing.HandshakeResult, error) {
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.closed {
		return processing.HandshakeResult{}, processing.ErrProtocolUnavailable
	}
	// A connection represents one Worker instance throughout its lifetime.
	if session.result.WorkerID != "" && (session.identity != identity || session.request.InstanceID != request.InstanceID) {
		return processing.HandshakeResult{}, processing.ErrProtocolInvalid
	}
	handshake := session.WorkerProtocolAPI.Handshake
	if session.hooks.Handshake != nil {
		handshake = session.hooks.Handshake
	}
	result, err := handshake(ctx, identity, request)
	// A committed registration can still fail confirmation. Keep its identity
	// for retirement without exposing a successful response or enabling pulls.
	if result.WorkerID != "" {
		session.identity, session.request, session.result = identity, request, result
	}
	if err != nil {
		return processing.HandshakeResult{}, err
	}
	if session.hooks.Registered != nil {
		session.hooks.Registered(request, result)
	}
	if session.hooks.Confirmed != nil {
		if err := session.hooks.Confirmed(); err != nil {
			return processing.HandshakeResult{}, err
		}
	}
	return result, nil
}

func (session *bundledWorkerSession) Pull(ctx context.Context, identity processing.WorkerTransportIdentity, request processing.WorkerPullRequest) (processing.WorkerJobEnvelope, error) {
	if session.hooks.CanPull != nil && !session.hooks.CanPull() {
		return processing.WorkerJobEnvelope{}, processing.ErrProtocolUnavailable
	}
	return session.WorkerProtocolAPI.Pull(ctx, identity, request)
}

func (session *bundledWorkerSession) close() error {
	session.mu.Lock()
	defer session.mu.Unlock()
	session.closed = true
	if session.hooks.Closed != nil {
		session.hooks.Closed()
	}
	if session.result.WorkerID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	retire, ok := session.WorkerProtocolAPI.(bundledWorkerRetirer)
	if !ok {
		return processing.ErrProtocolInvalid
	}
	return retire.RetireBundledWorker(ctx, session.identity, processing.WorkerDrainRequest{
		SchemaVersion: 1, WorkerID: session.result.WorkerID, InstanceID: session.request.InstanceID,
	})
}

// ServeBundledWorker consumes the supervisor's fixed inherited FD and serves
// only that authenticated connection until it closes or ctx is canceled.
func ServeBundledWorker(ctx context.Context, service WorkerProtocolAPI, config WorkerRouterConfig, file *os.File, hooks BundledWorkerSessionHooks) (result error) {
	session := &bundledWorkerSession{WorkerProtocolAPI: service, hooks: hooks}
	defer func() { result = errors.Join(result, session.close()) }()
	conn, err := processing.AcceptBundledWorkerConn(file)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if service == nil {
		return processing.ErrProtocolInvalid
	}
	if _, ok := service.(bundledWorkerRetirer); !ok {
		return processing.ErrProtocolInvalid
	}
	router, err := newWorkerRouter(session, config, true)
	if err != nil {
		return err
	}
	if ctx == nil {
		return processing.ErrWorkerTransportUnsafe
	}
	return serveBundledWorkerConn(ctx, conn, router)
}

func serveBundledWorkerConn(ctx context.Context, conn net.Conn, router http.Handler) error {
	if _, ok := processing.WorkerIdentityFromConn(conn); !ok {
		return processing.ErrWorkerUnauthenticated
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	//nolint:staticcheck // The inherited, authenticated connection cannot use http.Server.Serve without a listener.
	server := &http2.Server{}
	// ServeConn may return before the last handler. Block new calls and drain
	// admitted requests before retiring the identity or handing off a slot.
	var gate sync.RWMutex
	closed := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gate.RLock()
		defer gate.RUnlock()
		if !closed {
			router.ServeHTTP(w, r)
		}
	})
	//nolint:staticcheck // ServeConn preserves the pre-accepted connection and its identity context.
	server.ServeConn(conn, &http2.ServeConnOpts{
		Context: WorkerConnContext(ctx, conn), Handler: handler,
	})
	gate.Lock()
	closed = true
	gate.Unlock()
	return ctx.Err()
}
