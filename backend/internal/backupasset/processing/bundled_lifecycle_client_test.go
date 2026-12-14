//go:build linux

package processing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/sys/unix"
)

func TestBundledWorkerWaitsForServingAndRetriesHandshake(t *testing.T) {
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
	config, err := normalizeWorkerClientConfig(WorkerClientConfig{RequestTimeout: 30 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	client, err := newBundledWorkerClient(config, worker)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ready := make(chan error, 1)
	go func() { ready <- client.WaitForBundledWorker(ctx) }()
	select {
	case err := <-ready:
		t.Fatalf("ready before server started: %v", err)
	case <-time.After(2 * config.RequestTimeout):
	}
	var handshakes atomic.Int32
	pulled := make(chan struct{}, 1)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		//nolint:staticcheck // The fixture must serve the inherited socket directly, as Core does.
		(&http2.Server{}).ServeConn(core, &http2.ServeConnOpts{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/internal/v1/asset-worker/handshake":
				if handshakes.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"schema_version":1,"code":"temporarily_unavailable"}`)
					return
				}
				var request HandshakeRequest
				_ = json.NewDecoder(r.Body).Decode(&request)
				_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": 1, "code": "ok", "data": HandshakeResult{
					WorkerID: strings.Repeat("1", 32), TrustState: "active", HealthState: "ready", CapabilityCount: len(request.Capabilities),
				}})
			case "/internal/v1/asset-worker/leases/pull":
				select {
				case pulled <- struct{}{}:
				default:
				}
				w.WriteHeader(http.StatusNoContent)
			case "/internal/v1/asset-worker/drain":
				_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": 1, "code": "ok", "data": map[string]any{}})
			default:
				http.NotFound(w, r)
			}
		})})
	}()
	if err := <-ready; err != nil {
		t.Fatalf("wait for server: %v", err)
	}
	runner, err := NewWorkerRunner(client, NewProductionWorkerCapabilitySet(), WorkerRunnerConfig{
		InstanceID: strings.Repeat("2", 32), IdentityRevision: 1, InteractiveSlots: 1,
		HeartbeatInterval: time.Second, PullBackoff: time.Millisecond, GracePeriod: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()
	select {
	case <-pulled:
	case <-ctx.Done():
		t.Fatal("worker did not pull after handshake retry")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if handshakes.Load() != 2 {
		t.Fatalf("handshakes = %d", handshakes.Load())
	}
	<-serverDone
}

func TestBundledHandshakeRetriesLatestGenerationAfterUnavailable(t *testing.T) {
	first, err := NewWorkerCapabilitySet([]WorkerCapability{&generationTestCapability{pipeline: "generation-a"}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewWorkerCapabilitySet([]WorkerCapability{&generationTestCapability{pipeline: "generation-b"}})
	if err != nil {
		t.Fatal(err)
	}
	var desired atomic.Pointer[WorkerCapabilitySet]
	desired.Store(first)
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
	config, err := normalizeWorkerClientConfig(WorkerClientConfig{RequestTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	client, err := newBundledWorkerClient(config, worker)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	requests := make(chan HandshakeRequest, 2)
	pulled := make(chan struct{}, 1)
	var registered atomic.Bool
	var prematurePull atomic.Bool
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		var count int
		//nolint:staticcheck // The fixture serves the inherited socket directly.
		(&http2.Server{}).ServeConn(core, &http2.ServeConnOpts{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/internal/v1/asset-worker/handshake":
				var request HandshakeRequest
				if json.NewDecoder(r.Body).Decode(&request) != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				requests <- request
				count++
				if count == 1 {
					desired.Store(second)
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"schema_version":1,"code":"temporarily_unavailable"}`)
					return
				}
				registered.Store(true)
				_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": 1, "code": "ok", "data": HandshakeResult{
					WorkerID: strings.Repeat("1", 32), TrustState: "active", HealthState: "ready", CapabilityCount: len(request.Capabilities),
				}})
			case "/internal/v1/asset-worker/leases/pull":
				if !registered.Load() {
					prematurePull.Store(true)
				}
				select {
				case pulled <- struct{}{}:
				default:
				}
				w.WriteHeader(http.StatusNoContent)
			case "/internal/v1/asset-worker/drain":
				_ = json.NewEncoder(w).Encode(map[string]any{"schema_version": 1, "code": "ok", "data": map[string]any{}})
			default:
				http.NotFound(w, r)
			}
		})})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.WaitForBundledWorker(ctx); err != nil {
		t.Fatal(err)
	}
	runner, err := NewWorkerRunner(client, first, WorkerRunnerConfig{
		InstanceID: strings.Repeat("2", 32), IdentityRevision: 1, InteractiveSlots: 1,
		HeartbeatInterval: time.Second, PullBackoff: time.Millisecond, GracePeriod: time.Second,
		RefreshCapabilities: func(context.Context) (*WorkerCapabilitySet, error) { return desired.Load(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()
	var handshakes [2]HandshakeRequest
	for index := range handshakes {
		select {
		case handshakes[index] = <-requests:
		case err := <-done:
			t.Fatalf("runner exited before retry: %v", err)
		case <-ctx.Done():
			t.Fatal("handshake retry timed out")
		}
	}
	if handshakes[0].InstanceID != handshakes[1].InstanceID || len(handshakes[0].Capabilities) != 1 ||
		len(handshakes[1].Capabilities) != 1 || handshakes[0].Capabilities[0].PipelineFingerprint != "generation-a" ||
		handshakes[1].Capabilities[0].PipelineFingerprint != "generation-b" {
		t.Fatalf("handshake generations did not converge: %+v", handshakes)
	}
	select {
	case <-pulled:
	case err := <-done:
		t.Fatalf("runner exited before pull: %v", err)
	case <-ctx.Done():
		t.Fatal("worker did not pull after new handshake")
	}
	if prematurePull.Load() {
		t.Fatal("worker pulled before the new handshake succeeded")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = core.Close()
	<-serverDone
}

func TestBundledWorkerReadinessCancellationAndPeerClose(t *testing.T) {
	for _, closePeer := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "closed"}[closePeer], func(t *testing.T) {
			core, workerFile := bundledTestPair(t, unix.SOCK_STREAM)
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
			defer client.CloseIdleConnections()
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			if closePeer {
				_ = core.Close()
			}
			err = client.WaitForBundledWorker(ctx)
			if closePeer && !errors.Is(err, errWorkerSessionClosed) {
				t.Fatalf("closed peer: %v", err)
			}
			if !closePeer && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("canceled wait: %v", err)
			}
		})
	}
}

type lifecycleFenceClient struct {
	*workerRunnerClientFake
	pulls      atomic.Int32
	heartbeats atomic.Int32
}

func (client *lifecycleFenceClient) Pull(ctx context.Context, request WorkerPullRequest) (WorkerJobEnvelope, error) {
	envelope, err := client.workerRunnerClientFake.Pull(ctx, request)
	if client.pulls.Add(1) == 2 {
		envelope.AttemptID = strings.Repeat("5", 32)
	}
	return envelope, err
}

func (client *lifecycleFenceClient) Heartbeat(ctx context.Context, job string, request WorkerHeartbeatRequest) (WorkerHeartbeatResult, error) {
	if request.AttemptID == strings.Repeat("4", 32) && client.heartbeats.Add(1) > 1 {
		return WorkerHeartbeatResult{}, ErrAttemptLost
	}
	return client.workerRunnerClientFake.Heartbeat(ctx, job, request)
}

type lifecycleFenceCapability struct {
	calls  atomic.Int32
	joined atomic.Bool
}

func (capability *lifecycleFenceCapability) Advertisement() CapabilityAdvertisement {
	return (&workerNoopCapabilityFake{}).Advertisement()
}
func (capability *lifecycleFenceCapability) Execute(ctx context.Context, job WorkerCapabilityJob) ([]WorkerCapabilityArtifact, error) {
	if capability.calls.Add(1) == 1 {
		<-ctx.Done()
		capability.joined.Store(true)
		return nil, ctx.Err()
	}
	return (&workerNoopCapabilityFake{}).Execute(ctx, job)
}

func TestWorkerRunnerFenceLossJoinsAttemptAndRunsSuccessor(t *testing.T) {
	client := &lifecycleFenceClient{workerRunnerClientFake: newWorkerRunnerClientFake()}
	capability := &lifecycleFenceCapability{}
	capabilities, err := NewWorkerCapabilitySet([]WorkerCapability{capability})
	if err != nil {
		t.Fatal(err)
	}
	runner, err := NewWorkerRunner(client, capabilities, WorkerRunnerConfig{
		InstanceID: strings.Repeat("2", 32), IdentityRevision: 1, InteractiveSlots: 1,
		HeartbeatInterval: time.Millisecond, PullBackoff: time.Millisecond, GracePeriod: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := runner.handshake(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runner.runOnce(ctx); err != nil {
		t.Fatalf("lost attempt: %v", err)
	}
	if !capability.joined.Load() {
		t.Fatal("old attempt was not joined")
	}
	if err := runner.runOnce(ctx); err != nil {
		t.Fatalf("successor: %v", err)
	}
	if client.manifest.AttemptID != strings.Repeat("5", 32) {
		t.Fatalf("successor not committed: %+v", client.manifest)
	}
	for _, call := range client.callSnapshot() {
		if call == "transition:failed" {
			t.Fatal("old fenced attempt received a failed transition")
		}
	}
}

type lifecycleLimitClient struct {
	*workerRunnerClientFake
	sink   WorkerSinkActivation
	failed bool
}

func (client *lifecycleLimitClient) ActivateSink(context.Context, WorkerSinkActivateRequest) (WorkerSinkActivation, error) {
	return client.sink, nil
}
func (client *lifecycleLimitClient) Transition(ctx context.Context, request WorkerTransitionRequest) (WorkerTransitionResult, error) {
	if request.To == ProcessingFailed {
		client.failed = true
	}
	return client.workerRunnerClientFake.Transition(ctx, request)
}

type lifecycleArtifacts struct{ artifacts []WorkerCapabilityArtifact }

func (capability *lifecycleArtifacts) Advertisement() CapabilityAdvertisement {
	return (&workerNoopCapabilityFake{}).Advertisement()
}
func (capability *lifecycleArtifacts) Execute(context.Context, WorkerCapabilityJob) ([]WorkerCapabilityArtifact, error) {
	return capability.artifacts, nil
}

func TestWorkerRunnerRejectsSinkLimitsBeforeUploading(t *testing.T) {
	for _, test := range []struct {
		name       string
		sizes      []int64
		count      int
		per, total int64
	}{
		{"count", []int64{1, 1}, 1, 10, 10},
		{"per artifact", []int64{5}, 2, 4, 10},
		{"aggregate", []int64{3, 3}, 2, 4, 5},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &lifecycleLimitClient{workerRunnerClientFake: newWorkerRunnerClientFake(), sink: WorkerSinkActivation{MaxArtifacts: test.count, MaxArtifactBytes: test.per, MaxTotalBytes: test.total}}
			capability := &lifecycleArtifacts{}
			for _, size := range test.sizes {
				capability.artifacts = append(capability.artifacts, WorkerCapabilityArtifact{Declaration: ArtifactDeclaration{PlaintextSize: size}, Content: bytes.NewReader(make([]byte, size))})
			}
			capabilities, err := NewWorkerCapabilitySet([]WorkerCapability{capability})
			if err != nil {
				t.Fatal(err)
			}
			runner, err := NewWorkerRunner(client, capabilities, WorkerRunnerConfig{InstanceID: strings.Repeat("2", 32), IdentityRevision: 1, InteractiveSlots: 1, HeartbeatInterval: time.Second, PullBackoff: time.Second, GracePeriod: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if err := runner.handshake(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := runner.runOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !client.failed {
				t.Fatal("attempt was not failed")
			}
			for _, call := range client.callSnapshot() {
				if call == "upload_artifact" {
					t.Fatal("uploaded before validating all limits")
				}
			}
		})
	}
}

func TestWorkerRunnerAppliesClientCeilingAndContinues(t *testing.T) {
	var pulls, uploads, failures atomic.Int32
	fake := newWorkerRunnerClientFake()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/handshake"):
			var request HandshakeRequest
			_ = json.NewDecoder(r.Body).Decode(&request)
			result, _ := fake.Handshake(r.Context(), request)
			writeWorkerClientTestResponse(t, w, result)
		case strings.HasSuffix(r.URL.Path, "/leases/pull"):
			pull := pulls.Add(1)
			if pull == 1 {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"schema_version":1,"code":"fence_lost"}`)
				return
			}
			envelope, _ := fake.Pull(r.Context(), WorkerPullRequest{})
			if pull == 3 {
				envelope.AttemptID = strings.Repeat("5", 32)
			}
			writeWorkerClientTestResponse(t, w, envelope)
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			writeWorkerClientTestResponse(t, w, WorkerHeartbeatResult{SchemaVersion: 1, TransitionRevision: 1})
		case strings.HasSuffix(r.URL.Path, "/input/activate"):
			result, _ := fake.ActivateInput(r.Context(), WorkerInputActivateRequest{})
			writeWorkerClientTestResponse(t, w, result)
		case strings.HasSuffix(r.URL.Path, "/transitions"):
			var request WorkerTransitionRequest
			_ = json.NewDecoder(r.Body).Decode(&request)
			if request.To == ProcessingFailed {
				failures.Add(1)
			}
			result, _ := fake.Transition(r.Context(), request)
			writeWorkerClientTestResponse(t, w, result)
		case strings.HasSuffix(r.URL.Path, "/sink/activate"):
			result, _ := fake.ActivateSink(r.Context(), WorkerSinkActivateRequest{})
			writeWorkerClientTestResponse(t, w, result)
		case strings.HasSuffix(r.URL.Path, "/artifacts"):
			uploads.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			writeWorkerClientTestResponse(t, w, UploadedArtifact{UploadID: strings.Repeat("7", 32), BlobID: strings.Repeat("8", 32)})
		case strings.HasSuffix(r.URL.Path, "/manifest"):
			writeWorkerClientTestResponse(t, w, WorkerCommitManifestResult{SchemaVersion: 1, ArtifactSetID: strings.Repeat("9", 32), ManifestDigest: strings.Repeat("c", 64)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := newWorkerClient(server.Client(), server.URL, 64<<10, 4)
	if err != nil {
		t.Fatal(err)
	}
	capability := &lifecycleArtifacts{artifacts: []WorkerCapabilityArtifact{{Declaration: ArtifactDeclaration{PlaintextSize: 5}, Content: bytes.NewReader([]byte("12345"))}}}
	capabilities, err := NewWorkerCapabilitySet([]WorkerCapability{capability})
	if err != nil {
		t.Fatal(err)
	}
	runner, err := NewWorkerRunner(client, capabilities, WorkerRunnerConfig{InstanceID: strings.Repeat("2", 32), IdentityRevision: 1, InteractiveSlots: 1, HeartbeatInterval: time.Second, PullBackoff: time.Second, GracePeriod: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := runner.handshake(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runner.runOnce(ctx); err != nil {
		t.Fatalf("lost pull: %v", err)
	}
	if pulls.Load() != 1 || uploads.Load() != 0 || failures.Load() != 0 {
		t.Fatal("lost pull produced attempt work")
	}
	if err := runner.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if failures.Load() != 1 || uploads.Load() != 0 {
		t.Fatalf("oversize failures=%d uploads=%d", failures.Load(), uploads.Load())
	}
	capability.artifacts = []WorkerCapabilityArtifact{{Declaration: ArtifactDeclaration{PlaintextSize: 4}, Content: bytes.NewReader([]byte("1234"))}}
	if err := runner.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if pulls.Load() != 3 || uploads.Load() != 1 {
		t.Fatalf("successor pulls=%d uploads=%d", pulls.Load(), uploads.Load())
	}
}
