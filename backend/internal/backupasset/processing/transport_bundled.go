package processing

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"

	"golang.org/x/net/http2"
)

// Core receives the first worker socket at 3, definition control at 4, the
// supervisor lifecycle channel at 5 and the unused worker sockets from 6.
const BundledSlotsArgument = "--bundled-worker-slots"
const BundledWorkerSlots = 4

// NewBundledWorkerClient consumes the fixed inherited FD and owns the resulting
// connection until CloseIdleConnections ends the Worker session. It never dials
// or replaces that connection.
func NewBundledWorkerClient(config WorkerClientConfig, file *os.File) (*WorkerClient, error) {
	if strings.TrimSpace(config.LocalSocketPath) != "" || strings.TrimSpace(config.RemoteEndpoint) != "" ||
		config.RemoteClientCertFile != "" || config.RemoteClientKeyFile != "" || config.RemoteServerCAFile != "" {
		if file != nil {
			_ = file.Close()
		}
		return nil, ErrWorkerTransportUnsafe
	}
	config, err := normalizeWorkerClientConfig(config)
	if err != nil {
		if file != nil {
			_ = file.Close()
		}
		return nil, err
	}
	conn, err := AcceptBundledWorkerConn(file)
	if err != nil {
		return nil, err
	}
	return newBundledWorkerClient(config, conn)
}

func newBundledWorkerClient(config WorkerClientConfig, conn net.Conn) (*WorkerClient, error) {
	transport := &http2.Transport{AllowHTTP: true, DisableCompression: true} //nolint:staticcheck // The inherited connection uses cleartext HTTP/2.
	clientConn, err := transport.NewClientConn(conn)                         //nolint:staticcheck // This connection needs cancellable HTTP/2 Ping.
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	client, err := newWorkerClient(&http.Client{
		Transport: &bundledWorkerRoundTripper{ClientConn: clientConn}, Timeout: config.RequestTimeout,
	}, "http://asset-worker.local", config.JSONMaxBytes, config.InputMaxBytes)
	if err != nil {
		_ = clientConn.Close()
		return nil, err
	}
	client.artifactMaxBytes = config.ArtifactMaxBytes
	return client, nil
}

// WaitForBundledWorker waits for Core to begin serving the inherited HTTP/2
// connection. Unlike a request timeout, the lifetime is controlled by ctx.
func (client *WorkerClient) WaitForBundledWorker(ctx context.Context) error {
	if client == nil || client.httpClient == nil || ctx == nil {
		return ErrProtocolInvalid
	}
	transport, ok := client.httpClient.Transport.(*bundledWorkerRoundTripper)
	if !ok {
		return ErrProtocolInvalid
	}
	if err := transport.Ping(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.Join(errWorkerSessionClosed, err)
	}
	return nil
}

func (client *WorkerClient) isBundled() bool {
	if client == nil || client.httpClient == nil {
		return false
	}
	_, ok := client.httpClient.Transport.(*bundledWorkerRoundTripper)
	return ok
}

// CloseIdleConnections is the existing Worker session close hook. A bundled
// channel is never reusable after that hook, so close even active streams.
type bundledWorkerRoundTripper struct {
	*http2.ClientConn
}

func (transport *bundledWorkerRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := transport.ClientConn.RoundTrip(request)
	if err != nil && !transport.CanTakeNewRequest() {
		return response, errors.Join(errWorkerSessionClosed, err)
	}
	return response, err
}

func (transport *bundledWorkerRoundTripper) CloseIdleConnections() {
	_ = transport.Close()
}
