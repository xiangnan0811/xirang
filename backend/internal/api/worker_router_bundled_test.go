//go:build linux

package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/sys/unix"

	"xirang/backend/internal/backupasset/processing"
)

func TestBundledWorkerRouterUsesChannelIdentityAndStops(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	serverFile := os.NewFile(uintptr(fds[0]), "server")
	clientFile := os.NewFile(uintptr(fds[1]), "client")
	server, serverErr := net.FileConn(serverFile)
	client, clientErr := net.FileConn(clientFile)
	_ = serverFile.Close()
	_ = clientFile.Close()
	if serverErr != nil || clientErr != nil {
		if server != nil {
			_ = server.Close()
		}
		if client != nil {
			_ = client.Close()
		}
		t.Fatalf("socketpair connections: %v, %v", serverErr, clientErr)
	}
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()
	identity := processing.WorkerTransportIdentity{
		Kind: processing.WorkerTransportLocal, Fingerprint: strings.Repeat("a", 64), PeerUID: 0,
	}
	service := &workerProtocolAPIFake{pullResult: processing.WorkerJobEnvelope{
		SchemaVersion: 1, ProtocolVersion: processing.WorkerProtocolVersion,
		JobID: strings.Repeat("1", 32), AttemptID: strings.Repeat("2", 32),
	}}
	router, err := NewWorkerRouter(service, WorkerRouterConfig{JSONMaxBytes: 512, ArtifactMaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- serveBundledWorkerConn(ctx, workerRouterAuthenticatedConn{Conn: server, identity: identity}, router)
	}()
	//nolint:staticcheck // Exercise HTTP/2 over this already-connected socket without a listener.
	conn, err := (&http2.Transport{AllowHTTP: true}).NewClientConn(client)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	payload := `{"schema_version":1,"worker_id":"` + strings.Repeat("b", 32) + `","instance_id":"` + strings.Repeat("c", 32) + `"}`
	request, err := http.NewRequest(http.MethodPost, "http://asset-worker.local/internal/v1/asset-worker/leases/pull", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Forwarded-For", "127.0.0.1")
	response, err := conn.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || service.pullCalls != 1 || service.identity != identity {
		t.Fatalf("status=%d calls=%d identity=%+v", response.StatusCode, service.pullCalls, service.identity)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("server returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled server did not close its channel")
	}
}

func TestBundledWorkerRouterRejectsUnauthenticatedConnection(t *testing.T) {
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()
	if err := serveBundledWorkerConn(context.Background(), server, http.NotFoundHandler()); !errors.Is(err, processing.ErrWorkerUnauthenticated) {
		t.Fatalf("plain connection: %v", err)
	}
}
