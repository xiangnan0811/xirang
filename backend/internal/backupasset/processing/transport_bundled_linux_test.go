//go:build linux

package processing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/sys/unix"
)

func bundledTestPair(t *testing.T, kind int) (*os.File, *os.File) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, kind|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	return os.NewFile(uintptr(fds[0]), "core"), os.NewFile(uintptr(fds[1]), "worker")
}

func TestBundledWorkerMultiplexesAndClosesSession(t *testing.T) {
	coreFile, workerFile := bundledTestPair(t, unix.SOCK_STREAM)
	core, err := acceptBundledWorkerConn(coreFile, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = core.Close() }()
	worker, err := acceptBundledWorkerConn(workerFile, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	identity, ok := WorkerIdentityFromConn(core)
	if !ok || identity.Kind != WorkerTransportLocal || identity.PeerUID != uint32(os.Geteuid()) || identity.Fingerprint == "" {
		t.Fatalf("unexpected identity: %+v, authenticated=%t", identity, ok)
	}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		(&http2.Server{}).ServeConn(core, &http2.ServeConnOpts{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { //nolint:staticcheck // Serve the already accepted test socket directly.
			entered <- struct{}{}
			<-release
			_, _ = io.WriteString(w, "ok")
		})})
	}()
	config, err := normalizeWorkerClientConfig(WorkerClientConfig{RequestTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	client, err := newBundledWorkerClient(config, worker)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	var group sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			response, err := client.httpClient.Get(client.baseURL + "/")
			if err == nil {
				_, err = io.ReadAll(response.Body)
				_ = response.Body.Close()
			}
			errs <- err
		}()
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("requests did not run concurrently over the channel")
		}
	}
	close(release)
	group.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	client.CloseIdleConnections()
	select {
	case <-serverDone:
	case <-time.After(time.Second):
		t.Fatal("closing the Worker session did not close the channel")
	}
	if response, err := client.httpClient.Get(client.baseURL + "/"); err == nil {
		_ = response.Body.Close()
		t.Fatal("closed channel was reused or reconnected")
	}
}

func TestBundledWorkerRejectsInvalidDescriptors(t *testing.T) {
	if _, err := AcceptBundledWorkerConn(nil); !errors.Is(err, ErrWorkerTransportUnsafe) {
		t.Fatalf("nil descriptor: %v", err)
	}
	regular, err := os.CreateTemp(t.TempDir(), "regular")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcceptBundledWorkerConn(regular); !errors.Is(err, ErrWorkerTransportUnsafe) {
		t.Fatalf("regular file: %v", err)
	}
	if _, err := regular.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("rejected descriptor was not consumed: %v", err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	if _, err := AcceptBundledWorkerConn(reader); !errors.Is(err, ErrWorkerTransportUnsafe) {
		t.Fatalf("pipe: %v", err)
	}
	dgram, other := bundledTestPair(t, unix.SOCK_DGRAM)
	defer func() { _ = other.Close() }()
	if _, err := acceptBundledWorkerConn(dgram, uint32(os.Geteuid())); !errors.Is(err, ErrWorkerTransportUnsafe) {
		t.Fatalf("datagram: %v", err)
	}
	closed, peer := bundledTestPair(t, unix.SOCK_STREAM)
	defer func() { _ = peer.Close() }()
	_ = closed.Close()
	if _, err := AcceptBundledWorkerConn(closed); !errors.Is(err, ErrWorkerTransportUnsafe) {
		t.Fatalf("closed descriptor: %v", err)
	}
	if os.Geteuid() != 0 {
		untrusted, peer := bundledTestPair(t, unix.SOCK_STREAM)
		defer func() { _ = peer.Close() }()
		if _, err := AcceptBundledWorkerConn(untrusted); !errors.Is(err, ErrWorkerUnauthenticated) {
			t.Fatalf("non-root creator: %v", err)
		}
	}
}

func TestBundledWorkerRejectsNamedEndpoints(t *testing.T) {
	tests := []struct {
		name    string
		address string
	}{
		{name: "empty abstract", address: "@"},
		{name: "named abstract", address: fmt.Sprintf("@xirang-bundled-%d", os.Getpid())},
		{name: "pathname", address: filepath.Join(t.TempDir(), "worker.sock")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			listener, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = unix.Close(listener) }()
			address := &unix.SockaddrUnix{Name: tt.address}
			if err := unix.Bind(listener, address); err != nil {
				t.Fatal(err)
			}
			if err := unix.Listen(listener, 1); err != nil {
				t.Fatal(err)
			}
			client, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			clientFile := os.NewFile(uintptr(client), "client")
			defer func() { _ = clientFile.Close() }()
			if err := unix.Connect(client, address); err != nil {
				t.Fatal(err)
			}
			server, _, err := unix.Accept4(listener, unix.SOCK_CLOEXEC)
			if err != nil {
				t.Fatal(err)
			}
			serverFile := os.NewFile(uintptr(server), "server")
			defer func() { _ = serverFile.Close() }()
			for _, file := range []*os.File{clientFile, serverFile} {
				conn, err := acceptBundledWorkerConn(file, uint32(os.Geteuid()))
				if err == nil {
					_ = conn.Close()
					t.Fatalf("accepted named endpoint %s", file.Name())
				}
				if !errors.Is(err, ErrWorkerTransportUnsafe) {
					t.Fatalf("named endpoint %s: %v", file.Name(), err)
				}
			}
		})
	}
}

func TestBundledWorkerRejectsDisconnectedAndBadConfig(t *testing.T) {
	core, worker := bundledTestPair(t, unix.SOCK_STREAM)
	conn, err := acceptBundledWorkerConn(worker, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	_ = core.Close()
	config, _ := normalizeWorkerClientConfig(WorkerClientConfig{RequestTimeout: time.Second})
	client, err := newBundledWorkerClient(config, conn)
	if err == nil {
		defer client.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, client.baseURL, nil)
		if response, requestErr := client.httpClient.Do(req); requestErr == nil {
			_ = response.Body.Close()
			t.Fatal("disconnected channel returned a response")
		}
	}
	file, peer := bundledTestPair(t, unix.SOCK_STREAM)
	defer func() { _ = peer.Close() }()
	if _, err := NewBundledWorkerClient(WorkerClientConfig{RemoteEndpoint: "https://127.0.0.1"}, file); !errors.Is(err, ErrWorkerTransportUnsafe) {
		t.Fatalf("conflicting endpoint: %v", err)
	}
	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("invalid configuration did not consume file: %v", err)
	}
}
