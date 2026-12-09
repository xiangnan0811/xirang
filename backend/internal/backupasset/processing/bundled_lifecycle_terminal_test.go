//go:build linux

package processing

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/sys/unix"
)

func TestBundledHandshakeTerminalResponsesDoNotRetry(t *testing.T) {
	for _, test := range []struct {
		name, body string
		status     int
		want       error
	}{
		{"auth", `{"schema_version":1,"code":"unauthenticated"}`, http.StatusUnauthorized, ErrWorkerUnauthenticated},
		{"forbidden", `{"schema_version":1,"code":"forbidden"}`, http.StatusForbidden, ErrWorkerQuarantined},
		{"invalid", `{"schema_version":1,"code":"invalid_request"}`, http.StatusBadRequest, ErrProtocolInvalid},
		{"incompatible", `{"schema_version":1,"code":"ok","data":{"worker_id":"11111111111111111111111111111111","trust_state":"active","health_state":"incompatible","capability_count":0}}`, http.StatusOK, ErrProtocolInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			coreFile, workerFile := bundledTestPair(t, unix.SOCK_STREAM)
			core, err := acceptBundledWorkerConn(coreFile, uint32(unix.Geteuid()))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = core.Close() }()
			worker, err := acceptBundledWorkerConn(workerFile, uint32(unix.Geteuid()))
			if err != nil {
				t.Fatal(err)
			}
			config, _ := normalizeWorkerClientConfig(WorkerClientConfig{})
			client, err := newBundledWorkerClient(config, worker)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			serverDone := make(chan struct{})
			go func() {
				defer close(serverDone)
				//nolint:staticcheck // The fixture must serve the inherited socket directly, as Core does.
				(&http2.Server{}).ServeConn(core, &http2.ServeConnOpts{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					w.WriteHeader(test.status)
					_, _ = io.WriteString(w, test.body)
				})})
			}()
			runner, err := NewWorkerRunner(client, NewProductionWorkerCapabilitySet(), WorkerRunnerConfig{InstanceID: strings.Repeat("2", 32), IdentityRevision: 1, InteractiveSlots: 1, HeartbeatInterval: time.Second, PullBackoff: time.Millisecond, GracePeriod: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := runner.Run(ctx); !errors.Is(err, test.want) {
				t.Fatalf("Run = %v, want %v", err, test.want)
			}
			if calls.Load() != 1 {
				t.Fatalf("handshake requests = %d", calls.Load())
			}
			<-serverDone
		})
	}
}
