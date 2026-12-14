//go:build linux

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/model"
)

func TestBundledSessionRootRegistrationAndClose(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root is required to create the supervisor channel")
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "worker.sqlite")+"?_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	if err := db.AutoMigrate(&model.BackupAssetWorkerIdentity{}, &model.BackupAssetWorkerCapability{}); err != nil {
		t.Fatal(err)
	}
	clock := time.Now
	leases, err := backupasset.NewLeaseService(db, clock, backupasset.LeaseConfig{Duration: 30 * time.Second, Heartbeat: 10 * time.Second, AbsoluteDeadline: 2 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	coordinator, err := processing.NewCoordinator(db, leases, clock, processing.CoordinatorConfig{QueueMax: 100, InteractiveReservedSlots: 2, BackgroundSlots: 2, PullLease: 30 * time.Second, AttemptTimeout: 2 * time.Hour, RetryMax: 5, BackfillPolicySource: workerInputTestBackfillPolicy})
	if err != nil {
		t.Fatal(err)
	}
	grants, err := processing.NewGrantService(db, leases, clock, processing.GrantConfig{
		TTL: 30 * time.Second, InputLimits: processing.GrantLimits{MaxRequests: 4, MaxBytesPerRequest: 1024, MaxCumulativeBytes: 4096, MaxInFlight: 1},
		SinkLimits: processing.GrantLimits{MaxRequests: 4, MaxBytesPerRequest: 1024, MaxCumulativeBytes: 4096, MaxInFlight: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	broker, err := content.NewAttemptBroker(&workerInputHTTPSource{}, grants, clock)
	if err != nil {
		t.Fatal(err)
	}
	protocol, err := processing.NewProtocolService(db, processing.NewProductionCapabilityRegistry(), clock)
	if err != nil {
		t.Fatal(err)
	}
	service, err := processing.NewWorkerProtocolService(protocol, coordinator, grants, broker, workerInputUnusedSink{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = service.Shutdown(context.Background()) }()
	core, worker, err := processing.NewBundledWorkerSocketpair()
	if err != nil {
		t.Fatal(err)
	}
	var ready atomic.Bool
	registered := make(chan processing.HandshakeResult, 1)
	closed := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- ServeBundledWorker(context.Background(), service, WorkerRouterConfig{JSONMaxBytes: 64 << 10, ArtifactMaxBytes: 1024}, core, BundledWorkerSessionHooks{
			CanPull:    ready.Load,
			Registered: func(_ processing.HandshakeRequest, result processing.HandshakeResult) { registered <- result },
			Closed:     func() { closed <- struct{}{} },
		})
	}()
	client, err := processing.NewBundledWorkerClient(processing.WorkerClientConfig{RequestTimeout: time.Second}, worker)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	request := processing.HandshakeRequest{SchemaVersion: 1, ProtocolVersion: processing.WorkerProtocolVersion, InstanceID: strings.Repeat("c", 32), IdentityRevision: 1, BackgroundSlots: 1, Capabilities: processing.NewProductionWorkerCapabilitySet().Advertisements()}
	result, err := client.Handshake(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if got := <-registered; got != result {
		t.Fatalf("callback=%+v result=%+v", got, result)
	}
	var row model.BackupAssetWorkerIdentity
	if err := db.First(&row, "id = ?", result.WorkerID).Error; err != nil {
		t.Fatal(err)
	}
	if row.TransportKind != "local" || row.HealthState != "ready" || row.InstanceID != request.InstanceID {
		t.Fatalf("row=%+v", row)
	}
	_, err = client.Pull(context.Background(), processing.WorkerPullRequest{SchemaVersion: 1, WorkerID: result.WorkerID, InstanceID: request.InstanceID})
	if !errors.Is(err, processing.ErrWorkerTemporarilyUnavailable) {
		t.Fatalf("closed gate: %v", err)
	}
	client.CloseIdleConnections()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("session did not close")
	}
	select {
	case <-closed:
	default:
		t.Fatal("missing close callback")
	}
	if err := db.First(&row, "id = ?", result.WorkerID).Error; err != nil {
		t.Fatal(err)
	}
	if row.HealthState != "draining" {
		t.Fatalf("closed worker health=%s", row.HealthState)
	}
}

func TestBundledSessionEarlyClose(t *testing.T) {
	fake := &workerProtocolAPIFake{}
	calls := 0
	err := ServeBundledWorker(context.Background(), fake, WorkerRouterConfig{}, nil, BundledWorkerSessionHooks{Closed: func() { calls++ }})
	if err == nil || calls != 1 {
		t.Fatalf("early close callback calls=%d err=%v", calls, err)
	}
}

type blockedBundledHandshake struct {
	WorkerProtocolAPI
	started chan struct{}
	release chan struct{}
}

func (service *blockedBundledHandshake) Handshake(ctx context.Context, identity processing.WorkerTransportIdentity, request processing.HandshakeRequest) (processing.HandshakeResult, error) {
	close(service.started)
	<-service.release
	return service.WorkerProtocolAPI.Handshake(ctx, identity, request)
}

func (service *blockedBundledHandshake) RetireBundledWorker(ctx context.Context, identity processing.WorkerTransportIdentity, request processing.WorkerDrainRequest) error {
	return service.WorkerProtocolAPI.(*workerProtocolAPIFake).RetireBundledWorker(ctx, identity, request)
}

func TestBundledSessionCloseWaitsForCommittedHandshake(t *testing.T) {
	identity := processing.WorkerTransportIdentity{Kind: processing.WorkerTransportLocal, Fingerprint: strings.Repeat("a", 64)}
	request := processing.HandshakeRequest{InstanceID: strings.Repeat("b", 32)}
	fake := &workerProtocolAPIFake{handshakeResult: processing.HandshakeResult{WorkerID: strings.Repeat("c", 32)}}
	service := &blockedBundledHandshake{WorkerProtocolAPI: fake, started: make(chan struct{}), release: make(chan struct{})}
	events := make(chan string, 2)
	session := &bundledWorkerSession{WorkerProtocolAPI: service, hooks: BundledWorkerSessionHooks{
		Registered: func(processing.HandshakeRequest, processing.HandshakeResult) { events <- "registered" },
		Closed:     func() { events <- "closed" },
	}}
	handshakeDone := make(chan error, 1)
	go func() { _, err := session.Handshake(context.Background(), identity, request); handshakeDone <- err }()
	<-service.started
	closeDone := make(chan error, 1)
	go func() { closeDone <- session.close() }()
	close(service.release)
	if err := <-handshakeDone; err != nil {
		t.Fatal(err)
	}
	if err := <-closeDone; err != nil {
		t.Fatal(err)
	}
	if first, second := <-events, <-events; first != "registered" || second != "closed" || fake.drainCalls != 1 {
		t.Fatalf("events=%s,%s drain=%d", first, second, fake.drainCalls)
	}
}

func TestBundledHandshakeClassifiesIncompatibilityWithoutChangingLegacy(t *testing.T) {
	identity := processing.WorkerTransportIdentity{Kind: processing.WorkerTransportLocal, Fingerprint: strings.Repeat("a", 64)}
	body := `{"schema_version":1,"protocol_version":1,"instance_id":"` + strings.Repeat("b", 32) + `","identity_revision":1,"interactive_slots":0,"background_slots":1,"capabilities":[]}`
	for _, tc := range []struct {
		err                         error
		bundledStatus, legacyStatus int
	}{
		{processing.ErrProtocolIncompatible, 400, 503},
		{processing.ErrProtocolCapabilityUnsupported, 400, 503},
		{processing.ErrWorkerUnauthenticated, 401, 401},
		{processing.ErrWorkerQuarantined, 403, 403},
		{processing.ErrProtocolUnavailable, 503, 503},
	} {
		for _, bundled := range []bool{false, true} {
			service := &workerProtocolAPIFake{handshakeErr: tc.err}
			router, err := newWorkerRouter(service, WorkerRouterConfig{JSONMaxBytes: 4096, ArtifactMaxBytes: 1024}, bundled)
			if err != nil {
				t.Fatal(err)
			}
			response := performWorkerRequest(router, identity, "POST", "/internal/v1/asset-worker/handshake", body)
			want := tc.legacyStatus
			if bundled {
				want = tc.bundledStatus
			}
			if response.Code != want {
				t.Fatalf("error=%v bundled=%t status=%d body=%s", tc.err, bundled, response.Code, response.Body.String())
			}
		}
	}
}

func TestBundledSessionWaitsForConfirmedRegistration(t *testing.T) {
	identity := processing.WorkerTransportIdentity{Kind: processing.WorkerTransportLocal, Fingerprint: strings.Repeat("d", 64)}
	request := processing.HandshakeRequest{InstanceID: strings.Repeat("e", 32)}
	fake := &workerProtocolAPIFake{handshakeResult: processing.HandshakeResult{WorkerID: strings.Repeat("f", 32)}}
	registered, confirmed := 0, false
	session := &bundledWorkerSession{WorkerProtocolAPI: fake, hooks: BundledWorkerSessionHooks{
		Registered: func(processing.HandshakeRequest, processing.HandshakeResult) { registered++ },
		Confirmed: func() error {
			if registered == 0 || !confirmed {
				return processing.ErrProtocolUnavailable
			}
			return nil
		},
	}}
	if _, err := session.Handshake(context.Background(), identity, request); !errors.Is(err, processing.ErrProtocolUnavailable) || registered != 1 {
		t.Fatalf("unconfirmed registration error=%v callbacks=%d", err, registered)
	}
	confirmed = true
	if _, err := session.Handshake(context.Background(), identity, request); err != nil || registered != 2 {
		t.Fatalf("confirmed retry error=%v callbacks=%d", err, registered)
	}
	if err := session.close(); err != nil {
		t.Fatal(err)
	}
}

func TestBundledSessionRetriesHandshakeWithoutFalseRegistration(t *testing.T) {
	identity := processing.WorkerTransportIdentity{Kind: processing.WorkerTransportLocal, Fingerprint: strings.Repeat("d", 64)}
	request := processing.HandshakeRequest{InstanceID: strings.Repeat("e", 32)}
	fake := &workerProtocolAPIFake{handshakeErr: processing.ErrProtocolUnavailable, handshakeResult: processing.HandshakeResult{WorkerID: strings.Repeat("f", 32)}}
	registrations := 0
	session := &bundledWorkerSession{WorkerProtocolAPI: fake, hooks: BundledWorkerSessionHooks{
		Registered: func(processing.HandshakeRequest, processing.HandshakeResult) { registrations++ },
	}}
	if _, err := session.Handshake(context.Background(), identity, request); !errors.Is(err, processing.ErrProtocolUnavailable) || registrations != 0 {
		t.Fatalf("transient error=%v callbacks=%d", err, registrations)
	}
	fake.handshakeErr = nil
	if _, err := session.Handshake(context.Background(), identity, request); err != nil || registrations != 1 {
		t.Fatalf("retry error=%v callbacks=%d", err, registrations)
	}
	if err := session.close(); err != nil {
		t.Fatal(err)
	}
}
