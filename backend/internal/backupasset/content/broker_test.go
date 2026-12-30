package content

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset"
	applogger "xirang/backend/internal/logger"
	"xirang/backend/internal/model"

	"github.com/rs/zerolog"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestBrokerIssueClosedWhenFeatureLiveFalse(t *testing.T) {
	harness := newBrokerTestHarness(t)
	budget, err := NewBudgetService(BudgetDependencies{
		DB: harness.db, Now: func() time.Time { return harness.now },
		Limits: func(context.Context) (BudgetLimits, error) { return testBudgetLimits(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	closed, err := NewBroker(BrokerDependencies{
		DB: harness.db, Now: func() time.Time { return harness.now },
		FeatureEnabled: func(context.Context) (bool, error) { return false, nil },
		Authorize:      harness.authorizer, Session: brokerSessionValidatorFake{}, Lease: harness.lease, Source: harness.source,
		Audit: harness.audit, Budget: budget, Metrics: harness.metrics,
		RecordRecent: func(context.Context, DeliveryActor, backupasset.AssetRef) error {
			t.Fatal("disabled broker recorded Recent")
			return nil
		},
		TicketMaterial: func() (TicketMaterial, error) { return harness.material, nil },
		Config:         func(context.Context) (BrokerConfig, error) { return testBrokerConfig(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, issueErr := closed.Issue(context.Background(), harness.issueRequest()); !errors.Is(issueErr, ErrContentFeatureDisabled) {
		t.Fatalf("FeatureLive=false issue err=%v", issueErr)
	}
	if serveErr := closed.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: "ignored=ignored",
	}, httptest.NewRecorder()); !errors.Is(serveErr, ErrContentNotFound) {
		t.Fatalf("FeatureLive=false Serve err=%v", serveErr)
	}
	if len(harness.authorizer.reauthorized) != 0 {
		t.Fatalf("disabled issue reached authorizer: %+v", harness.authorizer.reauthorized)
	}
}

func TestBrokerRecentRequiresRecorder(t *testing.T) {
	harness := newBrokerTestHarness(t)
	_, err := NewBroker(BrokerDependencies{
		DB: harness.db, Now: func() time.Time { return harness.now },
		FeatureEnabled: func(context.Context) (bool, error) { return true, nil },
		Authorize:      harness.authorizer, Session: brokerSessionValidatorFake{}, Lease: harness.lease, Source: harness.source,
		Audit: harness.audit, Budget: harness.broker.budget,
		Config: func(context.Context) (BrokerConfig, error) { return testBrokerConfig(), nil },
	})
	if !errors.Is(err, ErrInvalidBrokerRequest) {
		t.Fatalf("missing Recent recorder error=%v", err)
	}
}

func TestBrokerRecentHeadRangesAndRepeatedGET(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	rawCookie := ticket.Cookie.Name + "=" + ticket.Cookie.Value
	head := serveBrokerRecentRequest(t, harness, rawCookie, http.MethodHead, nil)
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("HEAD status=%d body=%x", head.Code, head.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness, 0)
	assertBrokerRecentLedger(t, harness, harness.material.GrantID,
		brokerRecentLedgerRow{method: http.MethodHead, state: RequestSucceeded, status: http.StatusOK})

	blocked := serveBrokerRecentRequest(t, harness, rawCookie, http.MethodGet, []string{"bytes=0-1,3-4"})
	if blocked.Code != http.StatusRequestedRangeNotSatisfiable || blocked.Body.Len() != 0 {
		t.Fatalf("blocked range status=%d body=%x", blocked.Code, blocked.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness, 0)

	first := serveBrokerRecentRequest(t, harness, rawCookie, http.MethodGet, []string{"bytes=1-3"})
	if first.Code != http.StatusPartialContent || !bytes.Equal(first.Body.Bytes(), harness.source.payload[1:4]) {
		t.Fatalf("first range status=%d body=%x", first.Code, first.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness, 1)

	second := serveBrokerRecentRequest(t, harness, rawCookie, http.MethodGet, []string{"bytes=2-4"})
	if second.Code != http.StatusPartialContent || !bytes.Equal(second.Body.Bytes(), harness.source.payload[2:5]) {
		t.Fatalf("second range status=%d body=%x", second.Code, second.Body.Bytes())
	}
	full := serveBrokerRecentRequest(t, harness, rawCookie, http.MethodGet, nil)
	if full.Code != http.StatusOK || !bytes.Equal(full.Body.Bytes(), harness.source.payload) {
		t.Fatalf("repeated GET status=%d body=%x", full.Code, full.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness, 1)
	assertBrokerRecentLedger(t, harness, harness.material.GrantID,
		brokerRecentLedgerRow{method: http.MethodHead, state: RequestSucceeded, status: http.StatusOK},
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestBlocked, status: http.StatusRequestedRangeNotSatisfiable},
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusPartialContent, bytes: 3},
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusPartialContent, bytes: 3},
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusOK, bytes: int64(len(harness.source.payload))},
	)
}

func TestBrokerRecentConcurrentRanges(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	barrier := &brokerRecentBarrierSource{SourceResolver: harness.source, opened: make(chan chan struct{}, 2)}
	harness.broker.source = barrier
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
	}()
	rawCookie := ticket.Cookie.Name + "=" + ticket.Cookie.Value
	type outcome struct {
		response *brokerDeadlineRecorder
		err      error
	}
	start := func(value string) <-chan outcome {
		done := make(chan outcome, 1)
		workers.Add(1)
		go func() {
			defer workers.Done()
			response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			err := harness.broker.Serve(ctx, GatewayRequest{
				DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: rawCookie,
				RangeHeaders: []string{value},
			}, response)
			done <- outcome{response: response, err: err}
		}()
		return done
	}
	firstDone := start("bytes=1-3")
	var firstGate chan struct{}
	select {
	case firstGate = <-barrier.opened:
	case result := <-firstDone:
		t.Fatalf("first range ended before source barrier: %v", result.err)
	case <-ctx.Done():
		t.Fatalf("first range did not reach source barrier: %v", ctx.Err())
	}
	secondDone := start("bytes=2-4")
	var secondGate chan struct{}
	select {
	case secondGate = <-barrier.opened:
	case result := <-secondDone:
		t.Fatalf("second range ended before source barrier: %v", result.err)
	case <-ctx.Done():
		t.Fatalf("second range did not reach source barrier: %v", ctx.Err())
	}
	close(firstGate)
	var first outcome
	select {
	case first = <-firstDone:
	case <-ctx.Done():
		t.Fatalf("first range did not finish: %v", ctx.Err())
	}
	close(secondGate)
	var second outcome
	select {
	case second = <-secondDone:
	case <-ctx.Done():
		t.Fatalf("second range did not finish: %v", ctx.Err())
	}
	if first.err != nil || first.response.Code != http.StatusPartialContent || !bytes.Equal(first.response.Body.Bytes(), harness.source.payload[1:4]) ||
		second.err != nil || second.response.Code != http.StatusPartialContent || !bytes.Equal(second.response.Body.Bytes(), harness.source.payload[2:5]) {
		t.Fatalf("concurrent range results first=%v/%d/%x second=%v/%d/%x", first.err, first.response.Code, first.response.Body.Bytes(), second.err, second.response.Code, second.response.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness, 1)
	assertBrokerRecentLedger(t, harness, harness.material.GrantID,
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusPartialContent, bytes: 3},
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusPartialContent, bytes: 3},
	)
}

func TestBrokerRecentEmptyAndLimitedPreview(t *testing.T) {
	for _, test := range []struct {
		name      string
		payload   []byte
		limit     int64
		want      string
		truncated bool
	}{
		{name: "empty", payload: []byte{}, limit: 8, want: ""},
		{name: "limited", payload: []byte("abcdefghijkl"), limit: 8, want: "abcdefgh", truncated: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness := newBrokerTestHarness(t)
			harness.source.payload = test.payload
			harness.asset.Size = int64(len(test.payload))
			harness.asset.MediaType = "application/octet-stream"
			harness.asset.Path = "/configs/service.conf"
			harness.asset.Name = "service.conf"
			harness.asset.RangeProven = false
			config := testBrokerConfig()
			config.Renderer.TextBytes = test.limit
			harness.broker.config = func(context.Context) (BrokerConfig, error) { return config, nil }
			ticket, err := harness.broker.Issue(context.Background(), harness.safePreviewRequest())
			if err != nil {
				t.Fatal(err)
			}
			if ticket.Descriptor.Truncated != test.truncated || ticket.Descriptor.ContentLength != int64(len(test.want)) {
				t.Fatalf("preview descriptor=%+v", ticket.Descriptor)
			}
			response := serveBrokerRecentRequest(t, harness, ticket.Cookie.Name+"="+ticket.Cookie.Value, http.MethodGet, nil)
			if response.Code != http.StatusOK || response.Body.String() != test.want {
				t.Fatalf("preview status=%d body=%q", response.Code, response.Body.String())
			}
			assertBrokerRecentCalls(t, harness, 1)
			assertBrokerRecentLedger(t, harness, harness.material.GrantID,
				brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusOK, bytes: int64(len(test.want))})
		})
	}
}

func TestBrokerRecentStreamFailures(t *testing.T) {
	for _, test := range []struct {
		name       string
		mutate     func(*brokerTestHarness)
		wantStatus int
		wantBytes  bool
	}{
		{name: "open", mutate: func(h *brokerTestHarness) { h.source.openErr = errors.New("FAKE_SOURCE_OPEN_FAILURE_FOR_TEST_ONLY") }, wantStatus: http.StatusBadGateway},
		{name: "read", mutate: func(h *brokerTestHarness) { h.source.readErr = errors.New("FAKE_SOURCE_READ_FAILURE_FOR_TEST_ONLY") }, wantStatus: http.StatusInternalServerError},
		{name: "close", mutate: func(h *brokerTestHarness) { h.source.closeErr = errors.New("FAKE_SOURCE_CLOSE_FAILURE_FOR_TEST_ONLY") }, wantStatus: http.StatusBadGateway, wantBytes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness := newBrokerTestHarness(t)
			ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
			if err != nil {
				t.Fatal(err)
			}
			test.mutate(harness)
			response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			err = harness.broker.Serve(context.Background(), GatewayRequest{
				DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
				RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
			}, response)
			if err == nil {
				t.Fatal("source failure unexpectedly succeeded")
			}
			wantBytes := int64(0)
			if test.wantBytes {
				wantBytes = int64(len(harness.source.payload))
				if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), harness.source.payload) {
					t.Fatalf("close failure response status=%d body=%x", response.Code, response.Body.Bytes())
				}
			} else if response.Body.Len() != 0 {
				t.Fatalf("failed source returned bytes=%x", response.Body.Bytes())
			}
			assertBrokerRecentCalls(t, harness, 0)
			assertBrokerRecentLedger(t, harness, harness.material.GrantID,
				brokerRecentLedgerRow{method: http.MethodGet, state: RequestFailed, status: test.wantStatus, bytes: wantBytes})
		})
	}
}

func TestBrokerRecentCanceledRead(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	harness.source.blockReads = true
	harness.source.readStarted = make(chan struct{})
	harness.source.readCanceled = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	var worker sync.WaitGroup
	worker.Add(1)
	defer func() {
		cancel()
		worker.Wait()
	}()
	response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	done := make(chan error, 1)
	go func() {
		defer worker.Done()
		done <- harness.broker.Serve(ctx, GatewayRequest{
			DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
			RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
		}, response)
	}()
	select {
	case <-harness.source.readStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("source read did not begin")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled read error=%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled read did not finish")
	}
	if response.Code != http.StatusOK || response.Body.Len() != 0 {
		t.Fatalf("canceled response status=%d body=%x", response.Code, response.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness, 0)
	assertBrokerRecentLedger(t, harness, harness.material.GrantID,
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestCanceled, status: 499})
}

func TestBrokerRecentHeartbeatFailure(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	harness.broker.session = &brokerRecentFailingSession{}
	response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	err = harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, response)
	if !errors.Is(err, ErrContentNotFound) || response.Body.Len() != 0 {
		t.Fatalf("heartbeat failure err=%v body=%x", err, response.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness, 0)
	assertBrokerRecentLedger(t, harness, harness.material.GrantID,
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestFailed, status: http.StatusNotFound})
}

func TestBrokerRecentFinalizationFailure(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.db.Exec(`CREATE TRIGGER test_broker_recent_finalize_failure
		BEFORE UPDATE OF state ON backup_asset_delivery_requests
		WHEN NEW.state = 'succeeded' BEGIN SELECT RAISE(ABORT, 'injected finalization failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = harness.db.Exec("DROP TRIGGER IF EXISTS test_broker_recent_finalize_failure").Error })
	response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	err = harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, response)
	if !errors.Is(err, ErrContentUnavailable) || response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), harness.source.payload) {
		t.Fatalf("finalization failure err=%v status=%d body=%x", err, response.Code, response.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness, 0)
	assertBrokerRecentLedger(t, harness, harness.material.GrantID,
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestReserved})
}

func TestBrokerRecentCleanupUsesFinalizationDeadline(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	budgetCapture := &brokerBudgetContextCapture{BrokerBudget: harness.broker.budget}
	harness.broker.budget = budgetCapture
	response := serveBrokerRecentRequest(t, harness, ticket.Cookie.Name+"="+ticket.Cookie.Value, http.MethodGet, nil)
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), harness.source.payload) {
		t.Fatalf("response status=%d body=%x", response.Code, response.Body.Bytes())
	}
	calls := assertBrokerRecentCalls(t, harness, 1)
	finalizeCtx, recentCtx := budgetCapture.snapshot(), calls[0].context
	if !finalizeCtx.hasDeadline || !recentCtx.hasDeadline || finalizeCtx.err != nil || recentCtx.err != nil ||
		!finalizeCtx.deadline.Equal(recentCtx.deadline) || !recentCtx.deadline.After(time.Now()) ||
		recentCtx.deadline.After(time.Now().Add(gatewayCleanupTimeout)) {
		t.Fatalf("cleanup contexts finalize=%+v recent=%+v", finalizeCtx, recentCtx)
	}
	assertBrokerRecentLedger(t, harness, harness.material.GrantID,
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusOK, bytes: int64(len(harness.source.payload))})
}

func TestBrokerRecentExpiredCleanupDoesNotFailDelivery(t *testing.T) {
	var logOutput bytes.Buffer
	previousLog := applogger.Log
	applogger.Log = zerolog.New(&logOutput)
	t.Cleanup(func() { applogger.Log = previousLog })
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	budget := harness.broker.budget
	harness.broker.budget = brokerRecentWaitForExpiryBudget{BrokerBudget: budget}
	harness.recent.setError(context.DeadlineExceeded)
	rawCookie := ticket.Cookie.Name + "=" + ticket.Cookie.Value
	response := serveBrokerRecentRequest(t, harness, rawCookie, http.MethodGet, nil)
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), harness.source.payload) {
		t.Fatalf("expired cleanup response status=%d body=%x", response.Code, response.Body.Bytes())
	}
	calls := assertBrokerRecentCalls(t, harness, 1)
	if !calls[0].context.hasDeadline || !errors.Is(calls[0].context.err, context.DeadlineExceeded) {
		t.Fatalf("Recent did not receive expired cleanup context: %+v", calls[0].context)
	}
	if !strings.Contains(logOutput.String(), `"action":"recent_record"`) ||
		!strings.Contains(logOutput.String(), "备份资产最近访问记录失败") {
		t.Fatalf("missing expired cleanup warning: %s", logOutput.String())
	}
	harness.broker.budget = budget
	response = serveBrokerRecentRequest(t, harness, rawCookie, http.MethodGet, nil)
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), harness.source.payload) {
		t.Fatalf("replayed grant response status=%d body=%x", response.Code, response.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness, 1)
	assertBrokerRecentLedger(t, harness, harness.material.GrantID,
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusOK, bytes: int64(len(harness.source.payload))},
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusOK, bytes: int64(len(harness.source.payload))},
	)
}

func TestBrokerRecentRecorderFailureDoesNotFailDelivery(t *testing.T) {
	var logOutput bytes.Buffer
	previousLog := applogger.Log
	applogger.Log = zerolog.New(&logOutput)
	t.Cleanup(func() { applogger.Log = previousLog })
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	firstGrant := harness.material.GrantID
	privateFailure := errors.New("FAKE_RECENT_PRIVATE_DATABASE_FAILURE_FOR_TEST_ONLY")
	harness.recent.setError(privateFailure)
	rawCookie := ticket.Cookie.Name + "=" + ticket.Cookie.Value
	for range 2 {
		response := serveBrokerRecentRequest(t, harness, rawCookie, http.MethodGet, nil)
		if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), harness.source.payload) {
			t.Fatalf("Recent failure response status=%d body=%x", response.Code, response.Body.Bytes())
		}
	}
	assertBrokerRecentCalls(t, harness, 1)
	assertBrokerRecentLedger(t, harness, firstGrant,
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusOK, bytes: int64(len(harness.source.payload))},
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusOK, bytes: int64(len(harness.source.payload))},
	)
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", firstGrant).Error; err != nil {
		t.Fatal(err)
	}
	if grant.AuditRequestCount != 2 || grant.AuditSuccessCount != 2 || grant.InFlight != 0 {
		t.Fatalf("Recent failure changed required audit or budget: %+v", grant)
	}

	var warning map[string]any
	if err := json.Unmarshal(logOutput.Bytes(), &warning); err != nil {
		t.Fatalf("decode Recent failure warning: %v", err)
	}
	if len(warning) != 4 || warning["level"] != "warn" || warning["module"] != "backup_asset_content" ||
		warning["action"] != "recent_record" || warning["message"] != "备份资产最近访问记录失败" {
		t.Fatalf("unsafe Recent failure warning=%v", warning)
	}
	for _, private := range []string{privateFailure.Error(), harness.asset.Ref.RecoveryPointID, harness.asset.Ref.EntryID,
		firstGrant, harness.material.DeliveryID, ticket.Cookie.Value, harness.asset.Path} {
		if strings.Contains(logOutput.String(), private) {
			t.Fatalf("Recent failure warning leaked private evidence")
		}
	}

	harness.recent.setError(nil)
	secondMaterial := newBrokerTestTicketMaterial(t, 0x44)
	harness.material = secondMaterial
	harness.broker.ticketMaterial = func() (TicketMaterial, error) { return secondMaterial, nil }
	secondTicket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	response := serveBrokerRecentRequest(t, harness, secondTicket.Cookie.Name+"="+secondTicket.Cookie.Value, http.MethodGet, nil)
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), harness.source.payload) {
		t.Fatalf("new grant response status=%d body=%x", response.Code, response.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness, 2)
	assertBrokerRecentLedger(t, harness, secondMaterial.GrantID,
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusOK, bytes: int64(len(harness.source.payload))})
}

func TestBrokerRecentDerivedPreview(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.MediaType = "text/plain"
	harness.asset.Path = "/documents/source.txt"
	harness.asset.Name = "source.txt"
	payload := []byte("<derived> searchable text\n")
	modified := harness.now.Add(-time.Minute)
	derived := &brokerDerivedResolverFake{
		payload: payload,
		binding: DerivedRepresentation{
			artifactID: strings.Repeat("1", 32), artifactSetID: strings.Repeat("2", 32), blobID: strings.Repeat("3", 32),
			setCompleteness: "complete", Ref: harness.asset.Ref, CatalogGenerationID: harness.asset.CatalogGenerationID,
			SourceFingerprint: harness.asset.SourceFingerprint, SecurityPolicyRevision: "security-policy-v1",
			Provider: harness.asset.Provider, Renderer: RendererEscapedText, Profile: ProfileTextV1,
			Role: "content", MediaType: "text/plain", Size: int64(len(payload)),
			EntryFingerprint: strings.Repeat("4", 64), Completeness: "complete", ModifiedAt: &modified,
		},
	}
	bindBrokerDerivedTestSourceIdentity(&derived.binding, *harness.asset)
	harness.broker.derived = derived
	harness.broker.securityPolicyRevision = func(context.Context) (string, error) { return "security-policy-v1", nil }
	request := harness.issueRequest()
	request.Renderer, request.Profile = RendererEscapedText, ProfileTextV1
	ticket, err := harness.broker.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	response := serveBrokerRecentRequest(t, harness, ticket.Cookie.Name+"="+ticket.Cookie.Value, http.MethodGet, nil)
	if response.Code != http.StatusOK || response.Body.String() != "&lt;derived&gt; searchable text\n" || harness.source.openCalls != 0 {
		t.Fatalf("derived response status=%d body=%q source opens=%d", response.Code, response.Body.String(), harness.source.openCalls)
	}
	assertBrokerRecentCalls(t, harness, 1)
	assertBrokerRecentLedger(t, harness, harness.material.GrantID,
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusOK, bytes: int64(response.Body.Len())})
}

func TestBrokerRecentRecoveryResultDoesNotRecord(t *testing.T) {
	harness := newRecoveryBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest())
	if err != nil {
		t.Fatal(err)
	}
	response := serveBrokerRecentRequest(t, harness.brokerTestHarness, ticket.Cookie.Name+"="+ticket.Cookie.Value, http.MethodGet, nil)
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), harness.recoverySource.payload) {
		t.Fatalf("recovery response status=%d body=%q", response.Code, response.Body.Bytes())
	}
	assertBrokerRecentCalls(t, harness.brokerTestHarness, 0)
	assertBrokerRecentLedger(t, harness.brokerTestHarness, harness.material.GrantID,
		brokerRecentLedgerRow{method: http.MethodGet, state: RequestSucceeded, status: http.StatusOK, bytes: int64(len(harness.recoverySource.payload))})
}

type brokerRecentLedgerRow struct {
	method string
	state  RequestState
	status int
	bytes  int64
}

func assertBrokerRecentLedger(t *testing.T, harness *brokerTestHarness, grantID string, want ...brokerRecentLedgerRow) {
	t.Helper()
	var requests []model.BackupAssetDeliveryRequest
	if err := harness.db.Where("grant_id = ?", grantID).Find(&requests).Error; err != nil {
		t.Fatal(err)
	}
	gotCounts := make(map[brokerRecentLedgerRow]int, len(requests))
	for _, request := range requests {
		if (request.FinishedAt == nil) != (RequestState(request.State) == RequestReserved) {
			t.Fatalf("persisted request has inconsistent terminal time: %+v", request)
		}
		gotCounts[brokerRecentLedgerRow{
			method: request.Method, state: RequestState(request.State), status: request.HTTPStatus, bytes: request.ResponseBytes,
		}]++
	}
	wantCounts := make(map[brokerRecentLedgerRow]int, len(want))
	for _, row := range want {
		wantCounts[row]++
	}
	if !maps.Equal(gotCounts, wantCounts) {
		t.Fatalf("persisted request ledger got=%v want=%v", gotCounts, wantCounts)
	}
}

func assertBrokerRecentCalls(t *testing.T, harness *brokerTestHarness, want int) []brokerRecentCall {
	t.Helper()
	calls := harness.recent.snapshot()
	if len(calls) != want {
		t.Fatalf("Recent calls=%d want=%d", len(calls), want)
	}
	for _, call := range calls {
		if call.actor != (DeliveryActor{UserID: harness.session.UserID, Role: harness.session.Role}) || call.ref != harness.asset.Ref {
			t.Fatalf("Recent actor/ref=%+v/%+v", call.actor, call.ref)
		}
	}
	return calls
}

func serveBrokerRecentRequest(t *testing.T, harness *brokerTestHarness, cookie, method string, ranges []string) *brokerDeadlineRecorder {
	t.Helper()
	response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: method, RawCookie: cookie, RangeHeaders: ranges,
	}, response); err != nil {
		t.Fatalf("Serve %s failed: %v", method, err)
	}
	return response
}

type brokerRecentBarrierSource struct {
	SourceResolver
	opened chan chan struct{}
}

func (source *brokerRecentBarrierSource) OpenContentSource(ctx context.Context, request SourceRequest) (SourceSession, error) {
	session, err := source.SourceResolver.OpenContentSource(ctx, request)
	if err != nil || request.Mode != SourceModeRange {
		return session, err
	}
	gate := make(chan struct{})
	select {
	case source.opened <- gate:
	case <-ctx.Done():
		_ = session.Close()
		return nil, ctx.Err()
	}
	select {
	case <-gate:
		return session, nil
	case <-ctx.Done():
		_ = session.Close()
		return nil, ctx.Err()
	}
}

type brokerRecentFailingSession struct {
	mu    sync.Mutex
	calls int
}

func (session *brokerRecentFailingSession) Validate(context.Context, DeliverySession) error {
	session.mu.Lock()
	defer session.mu.Unlock()
	session.calls++
	if session.calls >= 2 {
		return errors.New("FAKE_SESSION_REVALIDATION_FAILURE_FOR_TEST_ONLY")
	}
	return nil
}

type brokerRecentWaitForExpiryBudget struct{ BrokerBudget }

func (budget brokerRecentWaitForExpiryBudget) Finalize(ctx context.Context, intent FinalizeIntent) (Finalization, error) {
	result, err := budget.BrokerBudget.Finalize(ctx, intent)
	if err != nil {
		return result, err
	}
	<-ctx.Done()
	return result, nil
}

func TestBrokerIssueOrdersAuthorizationLeaseSourceAuditBeforeCookieActivation(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{"authorize", "lease", "source", "audit"}
	if strings.Join(*harness.order, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("issuance order=%v", *harness.order)
	}
	if ticket.Cookie == nil || ticket.Cookie.Value == "" || ticket.Cookie.Path != ticket.Descriptor.ContentURL ||
		!ticket.Cookie.HttpOnly || ticket.Cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("ticket cookie=%+v descriptor=%+v", ticket.Cookie, ticket.Descriptor)
	}
	if ticket.Descriptor.ContentURL != "/api/v1/asset-content/"+harness.material.DeliveryID ||
		ticket.Descriptor.Renderer != RendererSafeRaster || ticket.Descriptor.Profile != ProfileRasterV1 ||
		ticket.Descriptor.Classification != ClassificationNonSecret || ticket.Descriptor.ContentLength <= 0 ||
		ticket.Descriptor.Range != RangeSingle {
		t.Fatalf("descriptor=%+v", ticket.Descriptor)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if grant.State != string(DeliveryActive) || grant.DeliveryID != harness.material.DeliveryID ||
		grant.CookieSecretHash != harness.material.CookieSecretHash || grant.SessionJTI != harness.session.JTI ||
		grant.StepUpAction != nil || grant.RepresentationSize != ticket.Descriptor.ContentLength {
		t.Fatalf("active grant=%+v", grant)
	}
	if len(harness.audit.inputs) != 1 {
		t.Fatalf("audit inputs=%d", len(harness.audit.inputs))
	}
	audit := harness.audit.inputs[0]
	if audit.GrantID != harness.material.GrantID || audit.Action != backupasset.AuditActionPreviewTicket ||
		audit.RecoveryPointID != harness.asset.Ref.RecoveryPointID || audit.EntryID != harness.asset.Ref.EntryID {
		t.Fatalf("ticket audit=%+v", audit)
	}
	for _, forbidden := range []string{harness.material.DeliveryID, harness.material.CookieSecret, harness.asset.Path, harness.asset.Name} {
		if strings.Contains(stringifyAuditInput(audit), forbidden) {
			t.Fatalf("audit contains forbidden fact %q: %+v", forbidden, audit)
		}
	}
}

func TestBrokerIssueRejectsAuditBoundaryGrantChanges(t *testing.T) {
	for _, resource := range []string{"asset", "recovery_result"} {
		for _, change := range []string{"revoked", "expired", "closed", "version"} {
			t.Run(resource+"/"+change, func(t *testing.T) {
				var harness *brokerTestHarness
				var request IssueRequest
				if resource == "asset" {
					harness = newBrokerTestHarness(t)
					request = harness.issueRequest()
				} else {
					recovery := newRecoveryBrokerTestHarness(t)
					harness = recovery.brokerTestHarness
					request = recovery.recoveryIssueRequest()
				}
				changedAt := harness.now.Add(-time.Minute)
				var competing model.BackupAssetDeliveryGrant
				harness.broker.audit = brokerAuditBoundary{
					BrokerAudit: harness.audit,
					change: func(ctx context.Context) error {
						updates := map[string]any{"version": 7, "updated_at": changedAt}
						if change != "version" {
							updates["state"] = change
							if change != "closed" {
								updates["revocation_reason"] = "logout"
								updates["revoked_at"] = changedAt
							}
						}
						result := harness.db.WithContext(ctx).Model(&model.BackupAssetDeliveryGrant{}).
							Where("id = ? AND state = ?", harness.material.GrantID, DeliveryIssued).Updates(updates)
						if result.Error != nil {
							return result.Error
						}
						if result.RowsAffected != 1 {
							return fmt.Errorf("expected issued grant at audit boundary, got %d", result.RowsAffected)
						}
						return harness.db.WithContext(ctx).First(&competing, "id = ?", harness.material.GrantID).Error
					},
				}
				ticket, err := harness.broker.Issue(context.Background(), request)
				if !errors.Is(err, ErrInvalidBrokerRequest) || ticket.Cookie != nil || ticket.Descriptor.ContentURL != "" {
					t.Fatalf("ticket=%+v err=%v", ticket, err)
				}
				var got model.BackupAssetDeliveryGrant
				if err := harness.db.First(&got, "id = ?", harness.material.GrantID).Error; err != nil {
					t.Fatal(err)
				}
				if change == "version" {
					if got.State != string(DeliveryRevoked) || got.RevocationReason != "request_failed" || got.Version != 8 || got.RevokedAt == nil {
						t.Fatalf("version-conflicted grant=%+v", got)
					}
				} else if got.State != competing.State || got.RevocationReason != competing.RevocationReason || got.Version != competing.Version ||
					!got.CreatedAt.Equal(competing.CreatedAt) || !got.UpdatedAt.Equal(competing.UpdatedAt) ||
					(got.RevokedAt == nil) != (competing.RevokedAt == nil) || (got.RevokedAt != nil && !got.RevokedAt.Equal(*competing.RevokedAt)) {
					t.Fatalf("terminal grant changed: before=%+v after=%+v", competing, got)
				}
			})
		}
	}
}

type brokerAuditBoundary struct {
	BrokerAudit
	change func(context.Context) error
}

func (boundary brokerAuditBoundary) Write(ctx context.Context, input backupasset.AuditEventInput) error {
	if err := boundary.BrokerAudit.Write(ctx, input); err != nil {
		return err
	}
	return boundary.change(ctx)
}

func TestBrokerSafePreviewResolvesExactPlainTextBeforePersistenceAndServe(t *testing.T) {
	harness := newBrokerTestHarness(t)
	payload := []byte("name = \"值\"\r\nline\t<safe & readable>\n")
	harness.source.payload = payload
	harness.asset.Size = int64(len(payload))
	harness.asset.MediaType = "application/octet-stream"
	harness.asset.Path = "/configs/service.conf"
	harness.asset.Name = "service.conf"
	harness.asset.RangeProven = false

	ticket, err := harness.broker.Issue(context.Background(), harness.safePreviewRequest())
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.Renderer != RendererPlainText || ticket.Descriptor.Profile != ProfileTextV2 ||
		ticket.Descriptor.ContentType != "text/plain; charset=utf-8" || ticket.Descriptor.Range != RangeNone ||
		ticket.Descriptor.Truncated || ticket.Descriptor.ContentLength != int64(len(payload)) {
		t.Fatalf("safe text descriptor=%+v", ticket.Descriptor)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if grant.Renderer != string(RendererPlainText) || grant.Profile != string(ProfileTextV2) ||
		strings.Contains(grant.Renderer, string(PreviewIntentSafePreviewV1)) ||
		strings.Contains(grant.Profile, string(PreviewIntentSafePreviewV1)) || grant.RepresentationTruncated {
		t.Fatalf("safe text grant=%+v", grant)
	}
	if len(harness.audit.inputs) != 1 {
		t.Fatalf("ticket audit count=%d", len(harness.audit.inputs))
	}
	audit := harness.audit.inputs[0]
	if audit.Fields[backupasset.AuditFieldRenderer] != string(RendererPlainText) ||
		audit.Fields[backupasset.AuditFieldProfile] != string(ProfileTextV2) ||
		audit.Fields[backupasset.AuditFieldMode] != nil {
		t.Fatalf("safe text success audit=%+v", audit)
	}
	if harness.source.openCalls != 1 {
		t.Fatalf("ticket prefix reads=%d want=1", harness.source.openCalls)
	}

	response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, response); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), payload) ||
		strings.Contains(response.Body.String(), "&lt;") || strings.Contains(response.Body.String(), "00000000") {
		t.Fatalf("safe text response status=%d body=%q", response.Code, response.Body.Bytes())
	}
}

func TestBrokerSafePreviewPlainTextTruncationMatchesDescriptorGrantAndServe(t *testing.T) {
	harness := newBrokerTestHarness(t)
	payload := []byte("abcdefghijkl")
	harness.source.payload = payload
	harness.asset.Size = int64(len(payload))
	harness.asset.MediaType = "application/octet-stream"
	harness.asset.Path = "/configs/service.conf"
	harness.asset.Name = "service.conf"
	harness.asset.RangeProven = false
	config := testBrokerConfig()
	config.Renderer.TextBytes = 8
	harness.broker.config = func(context.Context) (BrokerConfig, error) { return config, nil }

	ticket, err := harness.broker.Issue(context.Background(), harness.safePreviewRequest())
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.Renderer != RendererPlainText || ticket.Descriptor.Profile != ProfileTextV2 ||
		!ticket.Descriptor.Truncated || ticket.Descriptor.ContentLength != 8 || ticket.Descriptor.Range != RangeNone {
		t.Fatalf("truncated text descriptor=%+v", ticket.Descriptor)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if !grant.RepresentationTruncated || grant.RepresentationSourceBytes != 8 || grant.RepresentationSize != 8 {
		t.Fatalf("truncated text grant=%+v", grant)
	}

	response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, response); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || response.Body.String() != "abcdefgh" {
		t.Fatalf("truncated text response status=%d body=%q", response.Code, response.Body.String())
	}
}

func TestBrokerSafePreviewResolvesBinaryToHexAndPublishesTruncation(t *testing.T) {
	harness := newBrokerTestHarness(t)
	payload := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	harness.source.payload = payload
	harness.asset.Size = int64(len(payload))
	harness.asset.MediaType = "text/plain"
	harness.asset.Path = "/configs/deceptive.yaml"
	harness.asset.Name = "deceptive.yaml"
	harness.asset.RangeProven = false
	config := testBrokerConfig()
	config.Renderer.HexBytes = 8
	harness.broker.config = func(context.Context) (BrokerConfig, error) { return config, nil }
	request := harness.adminSafePreviewRequest()
	request.Proof = &StepUpProof{
		Action: auth.StepUpActionAssetSecretReveal, ID: strings.Repeat("e", 32), ExpiresAt: harness.now.Add(time.Minute),
	}

	ticket, err := harness.broker.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.Renderer != RendererMetadataHex || ticket.Descriptor.Profile != ProfileHexV1 ||
		!ticket.Descriptor.Truncated || ticket.Descriptor.Range != RangeNone {
		t.Fatalf("safe hex descriptor=%+v", ticket.Descriptor)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if grant.Renderer != string(RendererMetadataHex) || grant.Profile != string(ProfileHexV1) || !grant.RepresentationTruncated {
		t.Fatalf("safe hex grant=%+v", grant)
	}
}

func TestBrokerSafePreviewNativeRequiresRangeAndNeverFallsBackToHex(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.RangeProven = false
	harness.asset.Provider = backupasset.ProviderRestic
	harness.asset.MediaType = "application/octet-stream"
	request := harness.safePreviewRequest()
	ticket, err := harness.broker.Issue(context.Background(), request)
	if !errors.Is(err, backupasset.ErrCapabilityUnavailable) || ticket.Cookie != nil {
		t.Fatalf("native missing Range ticket=%+v err=%v", ticket, err)
	}
	reason, ok := CapabilityFromError(err)
	if !ok || reason.Code != backupasset.CapabilityRangeUnavailable || reason.Params != nil {
		t.Fatalf("native missing Range reason=%+v ok=%t", reason, ok)
	}
	assertBrokerGrantCount(t, harness.db, 0)
	if len(harness.audit.inputs) != 1 {
		t.Fatalf("failure audit count=%d", len(harness.audit.inputs))
	}
	audit := harness.audit.inputs[0]
	if audit.Fields[backupasset.AuditFieldMode] != string(PreviewIntentSafePreviewV1) ||
		audit.Fields[backupasset.AuditFieldRenderer] != nil || audit.Fields[backupasset.AuditFieldProfile] != nil ||
		audit.FailureCode != "request_failed" {
		t.Fatalf("native Range failure audit=%+v", audit)
	}
}

func TestBrokerSafePreviewMIMEConfusionAuditsIntentWithoutFakeProductOrPrivateEvidence(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.MediaType = "application/pdf"
	request := harness.adminSafePreviewRequest()
	request.Proof = &StepUpProof{
		Action: auth.StepUpActionAssetSecretReveal, ID: strings.Repeat("e", 32), ExpiresAt: harness.now.Add(time.Minute),
	}
	ticket, err := harness.broker.Issue(context.Background(), request)
	if !errors.Is(err, ErrMIMEConfusion) || ticket.Cookie != nil {
		t.Fatalf("MIME confusion ticket=%+v err=%v", ticket, err)
	}
	assertBrokerGrantCount(t, harness.db, 0)
	if len(harness.audit.inputs) != 1 {
		t.Fatalf("failure audit count=%d", len(harness.audit.inputs))
	}
	audit := harness.audit.inputs[0]
	if audit.Outcome != backupasset.AuditOutcomeBlocked || audit.FailureCode != "request_blocked" ||
		audit.Fields[backupasset.AuditFieldMode] != string(PreviewIntentSafePreviewV1) ||
		audit.Fields[backupasset.AuditFieldRenderer] != nil || audit.Fields[backupasset.AuditFieldProfile] != nil {
		t.Fatalf("MIME confusion audit=%+v", audit)
	}
	serialized := fmt.Sprintf("%+v", audit)
	for _, forbidden := range []string{harness.asset.Path, harness.asset.Name, string(harness.source.payload), harness.material.CookieSecret} {
		if strings.Contains(serialized, forbidden) {
			t.Fatalf("failure audit contains forbidden evidence %q: %s", forbidden, serialized)
		}
	}
	sanitized, err := backupasset.NewAuditEvent(audit)
	if err != nil || len(sanitized.Fields) != 1 ||
		sanitized.Fields[backupasset.AuditFieldMode] != string(PreviewIntentSafePreviewV1) {
		t.Fatalf("sanitized safe-preview failure audit=%+v err=%v", sanitized, err)
	}
}

func TestBrokerSafePreviewRequiresStepUpBeforeResolvedProductErrors(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		mutate func(*brokerTestHarness)
	}{
		{
			name: "secret native without Range",
			mutate: func(harness *brokerTestHarness) {
				harness.asset.RangeProven = false
				harness.asset.Provider = backupasset.ProviderRestic
				harness.asset.MediaType = "application/octet-stream"
			},
		},
		{
			name: "secret native MIME confusion",
			mutate: func(harness *brokerTestHarness) {
				harness.asset.MediaType = "application/pdf"
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			harness := newBrokerTestHarness(t)
			harness.asset.Path = "/home/app/.ssh/id_rsa"
			harness.asset.Name = "id_rsa"
			testCase.mutate(harness)

			ticket, err := harness.broker.Issue(context.Background(), harness.adminSafePreviewRequest())
			if !errors.Is(err, ErrSecretRevealRequired) || ticket.Cookie != nil {
				t.Fatalf("secret safe-preview ticket=%+v err=%v", ticket, err)
			}
			assertBrokerGrantCount(t, harness.db, 0)
			if len(harness.audit.inputs) != 1 {
				t.Fatalf("failure audit count=%d", len(harness.audit.inputs))
			}
			audit := harness.audit.inputs[0]
			if audit.Fields[backupasset.AuditFieldMode] != string(PreviewIntentSafePreviewV1) ||
				audit.Fields[backupasset.AuditFieldRenderer] != nil || audit.Fields[backupasset.AuditFieldProfile] != nil {
				t.Fatalf("step-up failure audit leaked a resolved product: %+v", audit)
			}
		})
	}
}

func TestBrokerSafePreviewKeepsClassificationAndStepUpIndependentFromResolvedText(t *testing.T) {
	active := []byte("<!doctype html><script>visible</script>")
	operator := newBrokerTestHarness(t)
	operator.source.payload = active
	operator.asset.Size = int64(len(active))
	operator.asset.MediaType = "text/html"
	operator.asset.Path = "/public/page.html"
	operator.asset.Name = "page.html"
	if _, err := operator.broker.Issue(context.Background(), operator.safePreviewRequest()); !errors.Is(err, ErrSecretRevealRequired) {
		t.Fatalf("Operator active text error=%v", err)
	}
	assertBrokerGrantCount(t, operator.db, 0)

	admin := newBrokerTestHarness(t)
	admin.source.payload = active
	admin.asset.Size = int64(len(active))
	admin.asset.MediaType = "text/html"
	admin.asset.Path = "/public/page.html"
	admin.asset.Name = "page.html"
	request := admin.adminSafePreviewRequest()
	if _, err := admin.broker.Issue(context.Background(), request); !errors.Is(err, ErrSecretRevealRequired) {
		t.Fatalf("Admin active text without proof error=%v", err)
	}
	request.Proof = &StepUpProof{
		Action: auth.StepUpActionAssetSecretReveal, ID: strings.Repeat("e", 32), ExpiresAt: admin.now.Add(time.Minute),
	}
	ticket, err := admin.broker.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.Renderer != RendererPlainText || ticket.Descriptor.Profile != ProfileTextV2 ||
		ticket.Descriptor.Classification != ClassificationUnknown {
		t.Fatalf("Admin resolved active text ticket=%+v", ticket.Descriptor)
	}
}

func TestBrokerSafePreviewNeverStartsDerivedResolution(t *testing.T) {
	harness := newBrokerTestHarness(t)
	payload := []byte("plain source text\n")
	harness.source.payload = payload
	harness.asset.Size = int64(len(payload))
	harness.asset.MediaType = "text/plain"
	harness.asset.Path = "/documents/source.txt"
	harness.asset.Name = "source.txt"
	derived := &brokerDerivedResolverFake{}
	harness.broker.derived = derived
	harness.broker.securityPolicyRevision = func(context.Context) (string, error) {
		t.Fatal("safe preview requested a derived security policy")
		return "", nil
	}
	ticket, err := harness.broker.Issue(context.Background(), harness.safePreviewRequest())
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.Renderer != RendererPlainText || derived.resolveCalls != 0 || derived.openCalls != 0 {
		t.Fatalf("ticket=%+v derived resolve/open=%d/%d", ticket.Descriptor, derived.resolveCalls, derived.openCalls)
	}
}

func TestBrokerSafePreviewStrictIntentUnionPreservesExactCompatibility(t *testing.T) {
	harness := newBrokerTestHarness(t)
	if !validIssueRequest(harness.safePreviewRequest(), harness.now) {
		t.Fatal("safe preview intent rejected")
	}
	if !validIssueRequest(harness.issueRequest(), harness.now) {
		t.Fatal("existing exact preview rejected")
	}
	for _, mutate := range []func(*IssueRequest){
		func(request *IssueRequest) { request.Renderer, request.Profile = RendererSafeRaster, ProfileRasterV1 },
		func(request *IssueRequest) { request.PreviewIntent = PreviewIntent("future_preview_v2") },
		func(request *IssueRequest) { request.Action = DeliveryDownload },
		func(request *IssueRequest) { request.PreviewIntent, request.Renderer = "", RendererPlainText },
	} {
		request := harness.safePreviewRequest()
		mutate(&request)
		if validIssueRequest(request, harness.now) {
			t.Fatalf("invalid issue union accepted: %+v", request)
		}
	}
	adminDownload := harness.adminIssueRequest()
	adminDownload.Action, adminDownload.Renderer, adminDownload.Profile = DeliveryDownload, RendererAttachment, ProfileOriginalV1
	adminDownload.Proof = &StepUpProof{
		Action: auth.StepUpActionAssetDownload, ID: strings.Repeat("e", 32), ExpiresAt: harness.now.Add(time.Minute),
	}
	if !validIssueRequest(adminDownload, harness.now) {
		t.Fatal("existing exact download rejected")
	}
}

func TestBrokerSafePreviewServesUTF16AsFaithfulUTF8Text(t *testing.T) {
	harness := newBrokerTestHarness(t)
	payload := []byte{0xff, 0xfe}
	for _, value := range []uint16{'名', '=', '值', '\t', '<', '&', '>', '\r', '\n'} {
		var encoded [2]byte
		binary.LittleEndian.PutUint16(encoded[:], value)
		payload = append(payload, encoded[:]...)
	}
	harness.source.payload = payload
	harness.asset.Size = int64(len(payload))
	harness.asset.MediaType = "application/octet-stream"
	harness.asset.Path = "/configs/service.ini"
	harness.asset.Name = "service.ini"
	request := harness.adminSafePreviewRequest()
	request.Proof = &StepUpProof{
		Action: auth.StepUpActionAssetSecretReveal, ID: strings.Repeat("e", 32), ExpiresAt: harness.now.Add(time.Minute),
	}
	ticket, err := harness.broker.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, response); err != nil {
		t.Fatal(err)
	}
	if got, want := response.Body.String(), "名=值\t<&>\r\n"; got != want {
		t.Fatalf("UTF-16 preview body=%q want=%q", got, want)
	}
}

func TestBrokerSafePreviewResolvesSignatureProvenNativeWithRange(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.safePreviewRequest())
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.Renderer != RendererSafeRaster || ticket.Descriptor.Profile != ProfileRasterV1 ||
		ticket.Descriptor.Range != RangeSingle || ticket.Descriptor.Truncated {
		t.Fatalf("safe native descriptor=%+v", ticket.Descriptor)
	}
}

func TestBrokerSafePreviewCancellationStopsPrefixReadWithoutGrant(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.source.blockReads = true
	harness.source.readStarted = make(chan struct{})
	harness.source.readCanceled = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := harness.broker.Issue(ctx, harness.safePreviewRequest())
		done <- err
	}()
	select {
	case <-harness.source.readStarted:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("safe preview prefix read did not start")
	}
	cancel()
	select {
	case <-harness.source.readCanceled:
	case <-time.After(time.Second):
		t.Fatal("safe preview prefix read did not observe cancellation")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("safe preview cancellation error=%v", err)
	}
	assertBrokerGrantCount(t, harness.db, 0)
	if len(harness.audit.inputs) != 1 ||
		harness.audit.inputs[0].Fields[backupasset.AuditFieldMode] != string(PreviewIntentSafePreviewV1) {
		t.Fatalf("safe preview cancellation audit=%+v", harness.audit.inputs)
	}
}

func TestBrokerSafePreviewClassifiesClosedSourceFailureStages(t *testing.T) {
	privateFailure := errors.New("FAKE_PRIVATE_PROVIDER_FAILURE_FOR_TEST_ONLY")
	for _, testCase := range []struct {
		name   string
		stage  SourceFailureStage
		mutate func(*brokerTestHarness)
	}{
		{name: "open", stage: SourceFailureOpen, mutate: func(harness *brokerTestHarness) {
			harness.source.openErr = privateFailure
		}},
		{name: "read", stage: SourceFailureRead, mutate: func(harness *brokerTestHarness) {
			harness.source.readErr = privateFailure
		}},
		{name: "changed", stage: SourceFailureChanged, mutate: func(harness *brokerTestHarness) {
			harness.source.statSourceFingerprint = "changed-source"
		}},
		{name: "timeout", stage: SourceFailureTimeout, mutate: func(harness *brokerTestHarness) {
			harness.source.openErr = context.DeadlineExceeded
		}},
		{name: "cancellation", stage: SourceFailureCancellation, mutate: func(harness *brokerTestHarness) {
			harness.source.openErr = context.Canceled
		}},
		{name: "capability", stage: SourceFailureCapability, mutate: func(harness *brokerTestHarness) {
			harness.source.sequentialUnavailable = true
		}},
		{name: "close is read lifecycle", stage: SourceFailureRead, mutate: func(harness *brokerTestHarness) {
			harness.source.closeErr = privateFailure
		}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			harness := newBrokerTestHarness(t)
			harness.source.payload = []byte("generic text fixture\r\n")
			harness.asset.Size = int64(len(harness.source.payload))
			harness.asset.MediaType = "application/octet-stream"
			harness.asset.Path = "/synthetic/config"
			harness.asset.Name = "config"
			testCase.mutate(harness)

			_, err := harness.broker.Issue(context.Background(), harness.safePreviewRequest())
			if stage, ok := SourceFailureStageFromError(err); !ok || stage != testCase.stage {
				t.Fatalf("Issue error=%v stage=%q ok=%t want=%q", err, stage, ok, testCase.stage)
			}
			if strings.Contains(fmt.Sprint(err), "FAKE_PRIVATE") {
				t.Fatalf("source failure leaked private cause: %v", err)
			}
			assertBrokerGrantCount(t, harness.db, 0)
		})
	}
}

func TestBrokerSafePreviewPreservesReadAndOrdinaryCloseFailuresWithoutLeakingThem(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.source.payload = []byte("generic text fixture\r\n")
	harness.asset.Size = int64(len(harness.source.payload))
	harness.asset.MediaType = "application/octet-stream"
	harness.asset.Path = "/synthetic/config"
	harness.asset.Name = "config"
	readErr := errors.New("FAKE_PRIVATE_READ_FAILURE_FOR_TEST_ONLY")
	closeErr := errors.New("FAKE_PRIVATE_ORDINARY_CLOSE_FAILURE_FOR_TEST_ONLY")
	harness.source.readErr = readErr
	harness.source.closeErr = closeErr

	_, err := harness.broker.Issue(context.Background(), harness.safePreviewRequest())
	if stage, ok := SourceFailureStageFromError(err); !ok || stage != SourceFailureRead {
		t.Fatalf("Issue error=%v stage=%q ok=%t, want read", err, stage, ok)
	}
	if !errors.Is(err, readErr) || !errors.Is(err, closeErr) {
		t.Fatalf("Issue error lost read or ordinary-close evidence: %v", err)
	}
	if strings.Contains(fmt.Sprint(err), "FAKE_PRIVATE") {
		t.Fatalf("source failure leaked private cause: %v", err)
	}
	assertBrokerGrantCount(t, harness.db, 0)
}

func TestBrokerServeRejectsUnresolvedPreviewIntentAsGrantProduct(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.safePreviewRequest())
	if err != nil {
		t.Fatal(err)
	}
	initialSourceCalls := harness.source.openCalls
	if err := harness.db.Model(&model.BackupAssetDeliveryGrant{}).Where("id = ?", harness.material.GrantID).
		Update("renderer", string(PreviewIntentSafePreviewV1)).Error; err != nil {
		t.Fatal(err)
	}
	err = harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	if !errors.Is(err, ErrContentNotFound) || harness.source.openCalls != initialSourceCalls {
		t.Fatalf("unresolved intent Serve error=%v source calls=%d want=%d", err, harness.source.openCalls, initialSourceCalls)
	}
}

func TestBrokerIssueRecoveryResultUsesClosedResourceAndPlaintextDeadline(t *testing.T) {
	harness := newRecoveryBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest())
	if err != nil {
		t.Fatalf("issue recovery result ticket: %v", err)
	}
	if got, want := strings.Join(*harness.order, ","), "recovery_authorize,lease,audit"; got != want {
		t.Fatalf("recovery issuance order=%q want=%q", got, want)
	}
	if harness.recoverySource.openCalls != 0 || harness.source.openCalls != 0 {
		t.Fatalf("recovery ticket issue opened source recovery=%d asset=%d",
			harness.recoverySource.openCalls, harness.source.openCalls)
	}
	if ticket.Cookie == nil || ticket.Descriptor.Action != DeliveryDownload ||
		ticket.Descriptor.Renderer != RendererAttachment || ticket.Descriptor.Profile != ProfileOriginalV1 ||
		ticket.Descriptor.Range != RangeSingle || ticket.Descriptor.Classification != ClassificationUnknown ||
		ticket.Descriptor.ContentLength != harness.recoveryResult.Size ||
		!ticket.Descriptor.ExpiresAt.Equal(harness.recoveryResult.PlaintextDeadline) {
		t.Fatalf("recovery ticket=%+v", ticket)
	}

	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatalf("load recovery delivery grant: %v", err)
	}
	if grant.ResourceKind != string(DeliveryResourceRecoveryResult) ||
		grant.RecoveryPointID != nil || grant.CatalogGenerationID != nil || grant.EntryID != nil ||
		grant.RecoveryJobID == nil || *grant.RecoveryJobID != harness.recoveryResult.Ref.RecoveryJobID ||
		grant.RecoveryResultID == nil || *grant.RecoveryResultID != harness.recoveryResult.Ref.ResultID ||
		grant.OwnerUserID != harness.recoveryResult.OwnerUserID || grant.SessionRole != "admin" ||
		grant.StepUpAction == nil || *grant.StepUpAction != string(auth.StepUpActionRecoveryResultDownload) ||
		grant.SourceFingerprint != harness.recoveryResult.PublicationFingerprint ||
		grant.EntryFingerprint != harness.recoveryResult.ContentDigest ||
		grant.Classification != string(harness.recoveryResult.Classification) ||
		grant.ClassificationRevision != int(harness.recoveryResult.ClassificationRevision) ||
		grant.ClassificationSourceRevision != harness.recoveryResult.ClassificationSourceRevision ||
		!grant.AbsoluteExpiresAt.Equal(harness.recoveryResult.PlaintextDeadline) {
		t.Fatalf("recovery grant=%+v", grant)
	}
	if len(harness.audit.inputs) != 1 {
		t.Fatalf("recovery ticket audit count=%d", len(harness.audit.inputs))
	}
	audit := harness.audit.inputs[0]
	if audit.Action != backupasset.AuditActionRecoveryResultDownloadTicket ||
		audit.RecoveryJobID != harness.recoveryResult.Ref.RecoveryJobID ||
		audit.GrantID != "" || audit.StepUpProofID != "" || audit.StepUpAction != "" || audit.ItemCount != 1 ||
		audit.ByteCount != harness.recoveryResult.Size {
		t.Fatalf("recovery ticket audit=%+v", audit)
	}
}

func TestBrokerIssueRecoveryResultHoldsAuthorizationThroughGrantRegistration(t *testing.T) {
	harness := newRecoveryBrokerTestHarness(t)
	harness.recoveryAuthorizer.onIssueRelease = func() bool {
		var grant model.BackupAssetDeliveryGrant
		return harness.db.First(&grant, "id = ?", harness.material.GrantID).Error == nil &&
			grant.State == string(DeliveryActive)
	}
	if _, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest()); err != nil {
		t.Fatalf("issue recovery result ticket: %v", err)
	}
	scopes, releases, releasedAfterRegistration := harness.recoveryAuthorizer.issueScopeSnapshot()
	if scopes != 1 || releases != 1 || !releasedAfterRegistration {
		t.Fatalf("Recovery issue scopes=%d releases=%d released_after_registration=%t, want 1/1/true",
			scopes, releases, releasedAfterRegistration)
	}
}

func TestBrokerShutdownStillWaitsForRecoveryResultIssue(t *testing.T) {
	harness := newRecoveryBrokerTestHarness(t)
	started := make(chan struct{})
	release := make(chan struct{})
	harness.lease.acquire = func(ctx context.Context, _ backupasset.AcquireLeaseRequest) (backupasset.Lease, error) {
		close(started)
		select {
		case <-release:
			return backupasset.Lease{}, backupasset.ErrConflict
		case <-ctx.Done():
			return backupasset.Lease{}, ctx.Err()
		}
	}

	issueDone := make(chan error, 1)
	go func() {
		_, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest())
		issueDone <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("RecoveryResult Issue did not reach lease acquisition")
	}

	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- harness.broker.Shutdown(context.Background()) }()
	select {
	case err := <-shutdownDone:
		close(release)
		t.Fatalf("Shutdown returned before the RecoveryResult Issue exited: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-issueDone; !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("RecoveryResult Issue error=%v, want ErrConflict", err)
	}
	if err := <-shutdownDone; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestBrokerServeRecoveryResultReauthorizesBeforeSourceOpen(t *testing.T) {
	harness := newRecoveryBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest())
	if err != nil {
		t.Fatalf("issue recovery result ticket: %v", err)
	}
	harness.recoveryAuthorizer.setStale(true)
	err = harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	if !errors.Is(err, ErrContentNotFound) {
		t.Fatalf("stale recovery result read error=%v", err)
	}
	if harness.recoveryAuthorizer.reauthorized != 1 {
		t.Fatalf("recovery reauthorization calls=%d want=1", harness.recoveryAuthorizer.reauthorized)
	}
	if harness.recoverySource.openCalls != 0 || harness.source.openCalls != 0 {
		t.Fatalf("stale recovery result opened source recovery=%d asset=%d",
			harness.recoverySource.openCalls, harness.source.openCalls)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatalf("load revoked recovery grant: %v", err)
	}
	if grant.State != string(DeliveryRevoked) || grant.RevocationReason != "permission_changed" {
		t.Fatalf("stale recovery grant state=%s reason=%s", grant.State, grant.RevocationReason)
	}
}

func TestBrokerServeRecoveryResultUsesDedicatedRevalidatedSource(t *testing.T) {
	harness := newRecoveryBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest())
	if err != nil {
		t.Fatalf("issue recovery result ticket: %v", err)
	}
	recorder := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	err = harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, recorder)
	if err != nil {
		t.Fatalf("serve recovery result: %v", err)
	}
	if recorder.Code != http.StatusOK || !bytes.Equal(recorder.Body.Bytes(), harness.recoverySource.payload) {
		t.Fatalf("recovery response status=%d body=%q", recorder.Code, recorder.Body.Bytes())
	}
	if harness.recoverySource.openCalls != 1 || harness.source.openCalls != 0 {
		t.Fatalf("recovery source opens recovery=%d asset=%d",
			harness.recoverySource.openCalls, harness.source.openCalls)
	}
	if len(harness.recoverySource.requests) != 1 {
		t.Fatalf("recovery source requests=%+v", harness.recoverySource.requests)
	}
	sourceRequest := harness.recoverySource.requests[0]
	if ValidateRecoveryResultSourceRequest(sourceRequest) != nil ||
		sourceRequest.OwnerUserID != harness.recoveryResult.OwnerUserID ||
		sourceRequest.Mode != SourceModeSequential || sourceRequest.MaxBytes != harness.recoveryResult.Size ||
		sourceRequest.Range != nil {
		t.Fatalf("recovery source request=%+v", sourceRequest)
	}
	order := strings.Join(*harness.order, ",")
	if !strings.Contains(order, "recovery_reauthorize,recovery_source") {
		t.Fatalf("recovery read order=%q", order)
	}
}

func TestBrokerServeRecoveryResultReusesRangeBudgetWithoutContentCache(t *testing.T) {
	harness := newRecoveryBrokerTestHarness(t)
	cacheConfig := testCacheConfig("")
	cacheConfig.DiskEnabled = false
	cacheConfig.MemoryObjectBytes = 1 << 20
	cache, err := NewAuthenticatedCache(context.Background(), CacheDependencies{
		Config: cacheConfig, Now: func() time.Time { return harness.broker.now().UTC() }, Random: rand.Reader,
	})
	if err != nil {
		t.Fatalf("construct Content cache: %v", err)
	}
	t.Cleanup(func() { _ = cache.Shutdown(context.Background()) })
	if err := harness.broker.SetCache(cache); err != nil {
		t.Fatalf("set Content cache: %v", err)
	}
	ticket, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest())
	if err != nil {
		t.Fatalf("issue recovery result ticket: %v", err)
	}
	recorder := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	err = harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie:    ticket.Cookie.Name + "=" + ticket.Cookie.Value,
		RangeHeaders: []string{"bytes=2-5"},
	}, recorder)
	if err != nil {
		t.Fatalf("serve recovery range: %v", err)
	}
	if recorder.Code != http.StatusPartialContent ||
		!bytes.Equal(recorder.Body.Bytes(), harness.recoverySource.payload[2:6]) ||
		recorder.Header().Get("Content-Range") != "bytes 2-5/12" {
		t.Fatalf("recovery range status=%d headers=%v body=%q", recorder.Code, recorder.Header(), recorder.Body.Bytes())
	}
	if len(harness.recoverySource.requests) != 1 ||
		harness.recoverySource.requests[0].Mode != SourceModeRange ||
		harness.recoverySource.requests[0].Range == nil ||
		harness.recoverySource.requests[0].Range.Offset != 2 || harness.recoverySource.requests[0].Range.Length != 4 {
		t.Fatalf("recovery range source requests=%+v", harness.recoverySource.requests)
	}
	var requestRow model.BackupAssetDeliveryRequest
	if err := harness.db.Order("created_at DESC").First(&requestRow).Error; err != nil {
		t.Fatalf("load recovery range ledger: %v", err)
	}
	if requestRow.ProviderBytes != 4 || requestRow.ResponseBytes != 4 || requestRow.HTTPStatus != http.StatusPartialContent {
		t.Fatalf("recovery range ledger=%+v", requestRow)
	}
	if cacheActivity := harness.metrics.snapshot().cache; len(cacheActivity) != 0 {
		t.Fatalf("recovery result touched Content cache metrics=%v", cacheActivity)
	}
}

func TestBrokerRecoveryResultHeartbeatStopsStreamAfterPublicationDrift(t *testing.T) {
	harness := newRecoveryBrokerTestHarness(t)
	config := testBrokerConfig()
	config.LeaseHeartbeat = 10 * time.Millisecond
	harness.broker.config = func(context.Context) (BrokerConfig, error) { return config, nil }
	harness.recoverySource.blockReads = true
	harness.recoverySource.readStarted = make(chan struct{})
	harness.recoverySource.readCanceled = make(chan struct{})
	ticket, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest())
	if err != nil {
		t.Fatalf("issue recovery result ticket: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- harness.broker.Serve(context.Background(), GatewayRequest{
			DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
			RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
		}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	}()
	select {
	case <-harness.recoverySource.readStarted:
	case <-time.After(time.Second):
		t.Fatal("recovery result reader did not start")
	}
	harness.recoveryAuthorizer.setStale(true)
	select {
	case <-harness.recoverySource.readCanceled:
	case <-time.After(time.Second):
		t.Fatal("publication drift did not cancel recovery result reader")
	}
	select {
	case serveErr := <-done:
		if !errors.Is(serveErr, ErrContentNotFound) {
			t.Fatalf("publication drift serve error=%v", serveErr)
		}
	case <-time.After(time.Second):
		t.Fatal("recovery result Serve did not stop after publication drift")
	}
}

func TestBrokerRecoveryResultLogoutRevokesBindingAndLease(t *testing.T) {
	harness := newRecoveryBrokerTestHarness(t)
	if _, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest()); err != nil {
		t.Fatalf("issue recovery result ticket: %v", err)
	}
	if err := harness.broker.RevokeSession(context.Background(), harness.session.JTI, "logout"); err != nil {
		t.Fatalf("revoke recovery result session: %v", err)
	}
	harness.broker.mu.Lock()
	_, resultFound := harness.broker.recoveryResults[harness.material.GrantID]
	_, leaseFound := harness.broker.leases[harness.material.GrantID]
	harness.broker.mu.Unlock()
	if resultFound || leaseFound {
		t.Fatalf("recovery logout retained binding result=%t lease=%t", resultFound, leaseFound)
	}
	harness.lease.mu.Lock()
	releaseCount := len(harness.lease.releaseFences)
	harness.lease.mu.Unlock()
	if releaseCount != 1 {
		t.Fatalf("recovery logout lease releases=%d want=1", releaseCount)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatalf("load recovery logout grant: %v", err)
	}
	if grant.State != string(DeliveryRevoked) || grant.RevocationReason != "logout" {
		t.Fatalf("recovery logout grant state=%s reason=%s", grant.State, grant.RevocationReason)
	}
}

func TestBrokerRecoveryResultCleanupRevokesDrainsOnlySelectedJob(t *testing.T) {
	for _, scenario := range []struct {
		name       string
		reason     string
		wantReason string
	}{
		{name: "cleanup", reason: RecoveryResultCleanupReason, wantReason: "source_changed"},
		{name: "shutdown", reason: RecoveryResultShutdownReason, wantReason: "shutdown"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			testBrokerRecoveryResultRevokesDrainsOnlySelectedJob(t, scenario.reason, scenario.wantReason)
		})
	}
}

func testBrokerRecoveryResultRevokesDrainsOnlySelectedJob(t *testing.T, reason, wantReason string) {
	t.Helper()
	harness := newRecoveryBrokerTestHarness(t)
	installProductionContentRevocationReasonConstraint(t, harness.db)
	selectedTicket, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest())
	if err != nil {
		t.Fatalf("issue selected recovery result ticket: %v", err)
	}
	selectedJobID := harness.recoveryResult.Ref.RecoveryJobID
	selectedGrantID := harness.material.GrantID

	otherResult := harness.recoveryResult
	otherResult.Ref = RecoveryResultRef{
		RecoveryJobID: strings.Repeat("9", 32), ResultID: strings.Repeat("a", 32),
	}
	otherResult.PublicationFingerprint = strings.Repeat("b", 64)
	otherResult.ContentDigest = strings.Repeat("c", 64)
	otherMaterial := newBrokerTestTicketMaterial(t, 0x44)
	harness.recoveryAuthorizer.setResult(otherResult)
	harness.broker.ticketMaterial = func() (TicketMaterial, error) { return otherMaterial, nil }
	otherRequest := harness.recoveryIssueRequest()
	otherRef := otherResult.Ref
	otherRequest.Resource.RecoveryResult = &otherRef
	otherTicket, err := harness.broker.Issue(context.Background(), otherRequest)
	if err != nil {
		t.Fatalf("issue unrelated recovery result ticket: %v", err)
	}
	harness.recoveryAuthorizer.setResult(harness.recoveryResult)

	assetMaterial := newBrokerTestTicketMaterial(t, 0x77)
	harness.broker.ticketMaterial = func() (TicketMaterial, error) { return assetMaterial, nil }
	assetRequest := harness.issueRequest()
	assetRequest.Actor = DeliveryActor{UserID: harness.session.UserID, Username: "admin", Role: "admin"}
	assetRequest.Session = harness.session
	assetTicket, err := harness.broker.Issue(context.Background(), assetRequest)
	if err != nil {
		t.Fatalf("issue unrelated backup-asset ticket: %v", err)
	}

	harness.recoverySource.blockReads = true
	harness.recoverySource.readStarted = make(chan struct{})
	harness.recoverySource.readCanceled = make(chan struct{})
	serveCtx, cancelServe := context.WithCancel(context.Background())
	var serveWorker sync.WaitGroup
	serveWorker.Add(1)
	defer func() {
		cancelServe()
		serveWorker.Wait()
	}()
	serveDone := make(chan error, 1)
	go func() {
		defer serveWorker.Done()
		serveDone <- harness.broker.Serve(serveCtx, GatewayRequest{
			DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
			RawCookie: selectedTicket.Cookie.Name + "=" + selectedTicket.Cookie.Value,
		}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	}()
	select {
	case <-harness.recoverySource.readStarted:
	case <-time.After(time.Second):
		t.Fatal("selected recovery result reader did not start")
	}

	tx := harness.db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin recovery cleanup revoke: %v", tx.Error)
	}
	defer tx.Rollback()
	if err := harness.broker.RevokeRecoveryResultGrantsTx(
		context.Background(), tx, selectedJobID, reason, harness.now,
	); err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("revoke selected recovery result grants: %v", err)
	}
	assertBrokerGrantState(t, tx, selectedGrantID, DeliveryRevoked, wantReason, 1)
	assertBrokerGrantState(t, tx, otherMaterial.GrantID, DeliveryActive, "", 0)
	assertBrokerGrantState(t, tx, assetMaterial.GrantID, DeliveryActive, "", 0)
	select {
	case <-harness.recoverySource.readCanceled:
		_ = tx.Rollback().Error
		t.Fatal("transactional revoke canceled the reader before commit")
	default:
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit recovery cleanup revoke: %v", err)
	}

	if err := harness.broker.CancelRecoveryResultReads(selectedJobID); err != nil {
		t.Fatalf("cancel selected recovery result reads: %v", err)
	}
	lateCtx, lateCancel := context.WithCancel(context.Background())
	lateDone, registered := harness.broker.registerRead(
		selectedGrantID, strings.Repeat("d", 32), harness.session.JTI,
		backupasset.ProviderRsync, lateCancel,
	)
	if registered {
		harness.broker.unregisterRead(selectedGrantID, strings.Repeat("d", 32), lateDone)
		t.Fatal("late selected recovery read registered after cleanup revocation")
	}
	lateCancel()
	if !errors.Is(lateCtx.Err(), context.Canceled) {
		t.Fatalf("late read cleanup context error=%v", lateCtx.Err())
	}
	select {
	case <-harness.recoverySource.readCanceled:
	case <-time.After(time.Second):
		t.Fatal("selected recovery result reader was not canceled")
	}

	drainCtx, cancelDrain := context.WithTimeout(context.Background(), time.Second)
	defer cancelDrain()
	if err := harness.broker.DrainRecoveryResult(drainCtx, selectedJobID); err != nil {
		t.Fatalf("drain selected recovery result: %v", err)
	}
	select {
	case serveErr := <-serveDone:
		if serveErr == nil {
			t.Fatal("cleanup-canceled recovery result read unexpectedly succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("cleanup drain returned before selected read exited")
	}

	assertBrokerGrantState(t, harness.db, selectedGrantID, DeliveryRevoked, wantReason, 0)
	assertBrokerGrantState(t, harness.db, otherMaterial.GrantID, DeliveryActive, "", 0)
	assertBrokerGrantState(t, harness.db, assetMaterial.GrantID, DeliveryActive, "", 0)
	harness.broker.mu.Lock()
	_, selectedLeaseFound := harness.broker.leases[selectedGrantID]
	_, selectedResultFound := harness.broker.recoveryResults[selectedGrantID]
	_, otherLeaseFound := harness.broker.leases[otherMaterial.GrantID]
	_, otherResultFound := harness.broker.recoveryResults[otherMaterial.GrantID]
	_, assetLeaseFound := harness.broker.leases[assetMaterial.GrantID]
	_, assetFound := harness.broker.assets[assetMaterial.GrantID]
	harness.broker.mu.Unlock()
	if selectedLeaseFound || selectedResultFound || !otherLeaseFound || !otherResultFound || !assetLeaseFound || !assetFound {
		t.Fatalf("cleanup bindings selected=(%t,%t) other=(%t,%t) asset=(%t,%t)",
			selectedLeaseFound, selectedResultFound, otherLeaseFound, otherResultFound, assetLeaseFound, assetFound)
	}
	harness.lease.mu.Lock()
	releases := append([]backupasset.LeaseFence(nil), harness.lease.releaseFences...)
	harness.lease.mu.Unlock()
	if len(releases) != 1 || releases[0].OwnerID != selectedGrantID {
		t.Fatalf("cleanup lease releases=%+v want only owner=%s", releases, selectedGrantID)
	}

	revokedResponse := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: selectedTicket.Cookie.Name + "=" + selectedTicket.Cookie.Value,
	}, revokedResponse); !errors.Is(err, ErrContentNotFound) || revokedResponse.Body.Len() != 0 {
		t.Fatalf("revoked recovery result serve error=%v body=%q", err, revokedResponse.Body.Bytes())
	}

	harness.recoveryAuthorizer.setResult(otherResult)
	harness.recoverySource.result = otherResult
	harness.recoverySource.blockReads = false
	otherResponse := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: otherMaterial.DeliveryID, Method: http.MethodGet,
		RawCookie: otherTicket.Cookie.Name + "=" + otherTicket.Cookie.Value,
	}, otherResponse); err != nil {
		t.Fatalf("serve unrelated recovery result after revocation: %v", err)
	}
	if otherResponse.Code != http.StatusOK || !bytes.Equal(otherResponse.Body.Bytes(), []byte("hello result")) {
		t.Fatalf("unrelated recovery result status=%d body=%q", otherResponse.Code, otherResponse.Body.Bytes())
	}

	assetResponse := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: assetMaterial.DeliveryID, Method: http.MethodGet,
		RawCookie: assetTicket.Cookie.Name + "=" + assetTicket.Cookie.Value,
	}, assetResponse); err != nil {
		t.Fatalf("serve unrelated backup asset after revocation: %v", err)
	}
	if assetResponse.Code != http.StatusOK || assetResponse.Body.Len() == 0 {
		t.Fatalf("unrelated backup asset status=%d body length=%d", assetResponse.Code, assetResponse.Body.Len())
	}
}

func TestBrokerRecoveryResultCleanupRevokeIsCallerTransactionalAndRejectsInvalidInput(t *testing.T) {
	for _, scenario := range []struct {
		name       string
		reason     string
		wantReason string
	}{
		{name: "cleanup", reason: RecoveryResultCleanupReason, wantReason: "source_changed"},
		{name: "shutdown", reason: RecoveryResultShutdownReason, wantReason: "shutdown"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			testBrokerRecoveryResultRevokeRollbackAndInvalidInput(t, scenario.reason, scenario.wantReason)
		})
	}
}

func testBrokerRecoveryResultRevokeRollbackAndInvalidInput(t *testing.T, reason, wantReason string) {
	t.Helper()
	harness := newRecoveryBrokerTestHarness(t)
	installProductionContentRevocationReasonConstraint(t, harness.db)
	ticket, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest())
	if err != nil {
		t.Fatalf("issue recovery result ticket: %v", err)
	}
	var originalGrant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&originalGrant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatalf("load original recovery grant: %v", err)
	}

	tx := harness.db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin rollback revoke: %v", tx.Error)
	}
	defer tx.Rollback()
	if err := harness.broker.RevokeRecoveryResultGrantsTx(
		context.Background(), tx, harness.recoveryResult.Ref.RecoveryJobID, reason, harness.now,
	); err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("transactional revoke: %v", err)
	}
	assertBrokerGrantState(t, tx, harness.material.GrantID, DeliveryRevoked, wantReason, 0)
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rollback recovery cleanup revoke: %v", err)
	}
	assertBrokerGrantState(t, harness.db, harness.material.GrantID, DeliveryActive, "", 0)
	var restoredGrant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&restoredGrant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatalf("load recovery grant after rollback: %v", err)
	}
	if restoredGrant.Version != originalGrant.Version || restoredGrant.RevokedAt != nil ||
		!restoredGrant.UpdatedAt.Equal(originalGrant.UpdatedAt) {
		t.Fatalf("rollback changed grant version=%d revoked_at=%v updated_at=%v", restoredGrant.Version,
			restoredGrant.RevokedAt, restoredGrant.UpdatedAt)
	}
	if err := harness.broker.RevokeRecoveryResultGrantsTx(
		context.Background(), tx, harness.recoveryResult.Ref.RecoveryJobID, reason, harness.now,
	); err == nil || errors.Is(err, ErrInvalidBrokerRequest) {
		t.Fatalf("revoke on rolled-back transaction error=%v, want database error", err)
	}

	invalidJobID := "invalid"
	if err := harness.broker.RevokeRecoveryResultGrantsTx(
		context.Background(), nil, harness.recoveryResult.Ref.RecoveryJobID, reason, harness.now,
	); !errors.Is(err, ErrInvalidBrokerRequest) {
		t.Fatalf("nil revoke transaction error=%v", err)
	}
	if err := harness.broker.RevokeRecoveryResultGrantsTx(
		context.Background(), harness.db, invalidJobID, reason, harness.now,
	); !errors.Is(err, ErrInvalidBrokerRequest) {
		t.Fatalf("invalid revoke job error=%v", err)
	}
	for _, invalidReason := range []string{
		"", "recovery_cleanup", "logout", "expired", "process_restarted",
		" source_changed", "source_changed ", "SHUTDOWN", "shutdown\x00",
	} {
		if err := harness.broker.RevokeRecoveryResultGrantsTx(
			context.Background(), harness.db, harness.recoveryResult.Ref.RecoveryJobID, invalidReason, harness.now,
		); !errors.Is(err, ErrInvalidBrokerRequest) {
			t.Fatalf("invalid recovery result revocation reason %q error=%v", invalidReason, err)
		}
	}
	assertBrokerGrantState(t, harness.db, harness.material.GrantID, DeliveryActive, "", 0)
	if err := harness.broker.RevokeRecoveryResultGrantsTx(
		context.Background(), harness.db, harness.recoveryResult.Ref.RecoveryJobID, reason, time.Time{},
	); !errors.Is(err, ErrInvalidBrokerRequest) {
		t.Fatalf("invalid revoke timestamp error=%v", err)
	}
	if err := harness.broker.CancelRecoveryResultReads(invalidJobID); !errors.Is(err, ErrInvalidBrokerRequest) {
		t.Fatalf("invalid cancel job error=%v", err)
	}
	if err := harness.broker.DrainRecoveryResult(context.Background(), invalidJobID); !errors.Is(err, ErrInvalidBrokerRequest) {
		t.Fatalf("invalid drain job error=%v", err)
	}
	var nilBroker *Broker
	if err := nilBroker.RevokeRecoveryResultGrantsTx(
		context.Background(), harness.db, harness.recoveryResult.Ref.RecoveryJobID, reason, harness.now,
	); !errors.Is(err, ErrInvalidBrokerRequest) {
		t.Fatalf("nil broker revoke error=%v", err)
	}

	recorder := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, recorder); err != nil {
		t.Fatalf("serve recovery result after rollback and rejected reasons: %v", err)
	}
	if recorder.Code != http.StatusOK || !bytes.Equal(recorder.Body.Bytes(), []byte("hello result")) {
		t.Fatalf("recovery result after rollback status=%d body=%q", recorder.Code, recorder.Body.Bytes())
	}
}

func TestBrokerRecoveryResultCleanupCanceledDrainKeepsLeaseForRetry(t *testing.T) {
	harness := newRecoveryBrokerTestHarness(t)
	installProductionContentRevocationReasonConstraint(t, harness.db)
	if _, err := harness.broker.Issue(context.Background(), harness.recoveryIssueRequest()); err != nil {
		t.Fatalf("issue recovery result ticket: %v", err)
	}
	jobID := harness.recoveryResult.Ref.RecoveryJobID
	grantID := harness.material.GrantID
	readCtx, cancelRead := context.WithCancel(context.Background())
	readDone, registered := harness.broker.registerRead(
		grantID, strings.Repeat("d", 32), harness.session.JTI, backupasset.ProviderRsync, cancelRead,
	)
	if !registered {
		t.Fatal("register cleanup timeout read")
	}

	tx := harness.db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin cleanup timeout revoke: %v", tx.Error)
	}
	if err := harness.broker.RevokeRecoveryResultGrantsTx(
		context.Background(), tx, jobID, RecoveryResultCleanupReason, harness.now,
	); err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("revoke cleanup timeout grant: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit cleanup timeout revoke: %v", err)
	}

	drainCtx, cancelDrain := context.WithCancel(context.Background())
	cancelDrain()
	if err := harness.broker.DrainRecoveryResult(drainCtx, jobID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled recovery result drain error=%v", err)
	}
	if !errors.Is(readCtx.Err(), context.Canceled) {
		t.Fatalf("drain did not cancel selected read: %v", readCtx.Err())
	}
	harness.broker.mu.Lock()
	_, leaseFound := harness.broker.leases[grantID]
	_, resultFound := harness.broker.recoveryResults[grantID]
	harness.broker.mu.Unlock()
	harness.lease.mu.Lock()
	releaseCount := len(harness.lease.releaseFences)
	harness.lease.mu.Unlock()
	if !leaseFound || !resultFound || releaseCount != 0 {
		t.Fatalf("canceled drain retained lease=%t result=%t releases=%d", leaseFound, resultFound, releaseCount)
	}

	harness.broker.unregisterRead(grantID, strings.Repeat("d", 32), readDone)
	if err := harness.broker.DrainRecoveryResult(context.Background(), jobID); err != nil {
		t.Fatalf("retry recovery result drain: %v", err)
	}
}

func TestBrokerIssueFailureBoundsDetachedLeaseRelease(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.source.asset = nil

	if _, err := harness.broker.Issue(context.Background(), harness.issueRequest()); err == nil {
		t.Fatal("issuance with unavailable source succeeded")
	}
	snapshot := harness.lease.releaseContext()
	if snapshot.err != nil || !snapshot.hasDeadline || !snapshot.deadline.After(time.Now()) ||
		snapshot.deadline.After(time.Now().Add(6*time.Second)) {
		t.Fatalf("lease release cleanup context=%+v", snapshot)
	}
}

func TestBrokerViewerAndWrongDownloadProofFailBeforeProviderOrGrant(t *testing.T) {
	t.Run("viewer", func(t *testing.T) {
		harness := newBrokerTestHarness(t)
		request := harness.issueRequest()
		request.Actor.Role = "viewer"
		request.Session.Role = "viewer"
		if _, err := harness.broker.Issue(context.Background(), request); !errors.Is(err, backupasset.ErrForbidden) {
			t.Fatalf("viewer error=%v", err)
		}
		if len(*harness.order) != 0 || harness.source.openCalls != 0 {
			t.Fatalf("viewer touched dependencies order=%v source=%d", *harness.order, harness.source.openCalls)
		}
		assertBrokerGrantCount(t, harness.db, 0)
	})

	t.Run("operator download permission", func(t *testing.T) {
		harness := newBrokerTestHarness(t)
		request := harness.issueRequest()
		request.Action = DeliveryDownload
		request.Renderer = RendererAttachment
		request.Profile = ProfileOriginalV1
		request.Proof = &StepUpProof{
			Action: auth.StepUpActionAssetDownload, ID: strings.Repeat("e", 32),
			ExpiresAt: harness.now.Add(time.Minute),
		}
		if _, err := harness.broker.Issue(context.Background(), request); !errors.Is(err, backupasset.ErrForbidden) {
			t.Fatalf("operator download error=%v", err)
		}
		if harness.source.openCalls != 0 || len(*harness.order) != 0 {
			t.Fatalf("operator download touched dependencies order=%v source=%d", *harness.order, harness.source.openCalls)
		}
		assertBrokerGrantCount(t, harness.db, 0)
	})

	t.Run("operator secret reveal proof", func(t *testing.T) {
		harness := newBrokerTestHarness(t)
		harness.asset.Path = "/home/app/.ssh/id_rsa"
		request := harness.issueRequest()
		request.Proof = &StepUpProof{
			Action: auth.StepUpActionAssetSecretReveal, ID: strings.Repeat("e", 32),
			ExpiresAt: harness.now.Add(time.Minute),
		}
		if _, err := harness.broker.Issue(context.Background(), request); !errors.Is(err, backupasset.ErrForbidden) {
			t.Fatalf("operator secret reveal error=%v", err)
		}
		if harness.source.openCalls != 0 || len(*harness.order) != 0 {
			t.Fatalf("operator secret reveal touched dependencies order=%v source=%d", *harness.order, harness.source.openCalls)
		}
		assertBrokerGrantCount(t, harness.db, 0)
	})

	t.Run("download wrong proof", func(t *testing.T) {
		harness := newBrokerTestHarness(t)
		request := harness.issueRequest()
		request.Action = DeliveryDownload
		request.Renderer = RendererAttachment
		request.Profile = ProfileOriginalV1
		request.Actor.Role = "admin"
		request.Session.Role = "admin"
		request.Proof = &StepUpProof{
			Action: auth.StepUpActionAssetSecretReveal, ID: strings.Repeat("e", 32),
			ExpiresAt: harness.now.Add(time.Minute),
		}
		if _, err := harness.broker.Issue(context.Background(), request); !errors.Is(err, ErrInvalidDeliveryProduct) {
			t.Fatalf("wrong proof error=%v", err)
		}
		if harness.source.openCalls != 0 || len(*harness.order) != 0 {
			t.Fatalf("wrong proof touched provider order=%v source=%d", *harness.order, harness.source.openCalls)
		}
		assertBrokerGrantCount(t, harness.db, 0)
	})
}

func TestBrokerSecretPreviewRequiresExactProofAndBindsProofExpiry(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.Path = "/home/app/.ssh/id_rsa"
	request := harness.issueRequest()
	if _, err := harness.broker.Issue(context.Background(), request); !errors.Is(err, ErrSecretRevealRequired) {
		t.Fatalf("secret without proof error=%v", err)
	}
	assertBrokerGrantCount(t, harness.db, 0)
	if len(harness.lease.releaseFences) != 1 {
		t.Fatalf("failed secret lease releases=%d", len(harness.lease.releaseFences))
	}

	harness = newBrokerTestHarness(t)
	harness.asset.Path = "/home/app/.ssh/id_rsa"
	request = harness.adminIssueRequest()
	proofExpiry := harness.now.Add(45 * time.Second)
	request.Proof = &StepUpProof{Action: auth.StepUpActionAssetSecretReveal, ID: strings.Repeat("e", 32), ExpiresAt: proofExpiry}
	ticket, err := harness.broker.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if grant.Classification != string(ClassificationSecret) || grant.StepUpAction == nil ||
		*grant.StepUpAction != string(auth.StepUpActionAssetSecretReveal) || grant.StepUpExpiresAt == nil ||
		!grant.AbsoluteExpiresAt.Equal(proofExpiry) || !ticket.Descriptor.ExpiresAt.Equal(proofExpiry) {
		t.Fatalf("secret grant=%+v ticket=%+v", grant, ticket)
	}
}

func TestBrokerIssueBindsSearchClassificationRevisionIntoGrantAndETag(t *testing.T) {
	etags := make(map[int64]string, 2)
	for _, revision := range []int64{7, 8} {
		t.Run(strconv.FormatInt(revision, 10), func(t *testing.T) {
			harness := newBrokerTestHarness(t)
			harness.asset.SearchClassification = ClassificationNonSecret
			harness.asset.SearchClassificationRevision = revision
			ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
			if err != nil {
				t.Fatal(err)
			}
			var grant model.BackupAssetDeliveryGrant
			if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
				t.Fatal(err)
			}
			if grant.ClassificationSourceRevision != revision {
				t.Fatalf("classification source revision=%d want=%d", grant.ClassificationSourceRevision, revision)
			}
			etags[revision] = ticket.Descriptor.ETag
		})
	}
	if etags[7] == etags[8] {
		t.Fatalf("classification revision did not change ETag: %s", etags[7])
	}
}

func TestRepresentationETagBindsStableModifiedTime(t *testing.T) {
	asset := AuthorizedAsset{
		Ref: backupasset.AssetRef{
			RecoveryPointID: strings.Repeat("a", 32), EntryID: strings.Repeat("b", 64),
		},
		CatalogGenerationID: strings.Repeat("c", 32), SourceFingerprint: "source-v1",
		EntryFingerprint: "entry-v1", FingerprintStrength: "strong", Size: 4,
	}
	product := DeliveryProduct{
		Renderer: RendererSafeRaster, Profile: ProfileRasterV1, Classification: ClassificationNonSecret,
	}
	plan := RenderPlan{MediaType: "image/png", SourceBytes: 4, Size: 4}
	classification := ClassificationResult{Classification: ClassificationNonSecret, PolicyRevision: 1, SourceRevision: 1}
	withoutModified := representationETag(asset, product, plan, classification)
	modified := time.Date(2026, 7, 19, 3, 4, 5, 123456789, time.UTC)
	asset.ModifiedAt = &modified
	withModified := representationETag(asset, product, plan, classification)
	if withoutModified == withModified {
		t.Fatalf("stable modification time did not change ETag: %s", withoutModified)
	}
}

func TestBrokerIssueSearchSecretEvidenceElevatesPreview(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.SearchClassification = ClassificationSecret
	harness.asset.SearchClassificationRevision = 9
	request := harness.adminIssueRequest()
	request.Proof = &StepUpProof{
		Action: auth.StepUpActionAssetSecretReveal, ID: strings.Repeat("e", 32),
		ExpiresAt: harness.now.Add(time.Minute),
	}
	ticket, err := harness.broker.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.Classification != ClassificationSecret || grant.Classification != string(ClassificationSecret) ||
		grant.ClassificationSourceRevision != 9 {
		t.Fatalf("Search-classified ticket=%+v grant=%+v", ticket.Descriptor, grant)
	}
}

func TestBrokerIssueLargeAssetLeavesBoundedPrefixProbeHeadroom(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.source.payload = append(append([]byte(nil), harness.source.payload...), bytes.Repeat([]byte{0}, 8<<10)...)
	harness.asset.Size = int64(len(harness.source.payload))

	classifier, renderer, err := newBrokerPolicies(testBrokerConfig())
	if err != nil {
		t.Fatal(err)
	}
	prefix, _, _, err := harness.broker.readTicketPrefix(context.Background(), *harness.asset, nil, classifier, renderer)
	if err != nil {
		t.Fatalf("read large asset prefix: %v", err)
	}
	if len(harness.source.requests) != 1 {
		t.Fatalf("source requests=%d want=1", len(harness.source.requests))
	}
	request := harness.source.requests[0]
	wantPrefixBytes := int64(4<<10) + 1
	if int64(len(prefix)) != wantPrefixBytes || request.Mode != SourceModeSequential || request.MaxBytes != wantPrefixBytes+1 {
		t.Fatalf("prefix source request=%+v want max_bytes=%d", request, wantPrefixBytes+1)
	}
}

func TestBrokerIssueUsesCurrentAtomicClassificationAndRendererPolicy(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.source.payload = []byte("abcdefghij")
	harness.asset.Size = int64(len(harness.source.payload))
	harness.asset.MediaType = "text/plain"
	harness.asset.Path = "/logs/current.log"
	harness.asset.Name = "current.log"
	harness.asset.RangeProven = false
	config := testBrokerConfig()
	config.Classification = ClassificationConfig{ScanBytes: 16}
	config.Renderer = RendererConfig{
		TextBytes: 4, HexBytes: 4, RasterMaxPixels: 1 << 20,
		PDFMaxBytes: 1 << 20, MediaMaxBytes: 1 << 20,
	}
	harness.broker.config = func(context.Context) (BrokerConfig, error) { return config, nil }
	request := harness.issueRequest()
	request.Renderer = RendererEscapedText
	request.Profile = ProfileTextV1
	ticket, err := harness.broker.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.ContentLength != 4 {
		t.Fatalf("dynamic text representation length=%d want=4", ticket.Descriptor.ContentLength)
	}
}

func TestBrokerTicketAuditFailureRevokesGrantReleasesLeaseAndReturnsNoCookie(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.audit.err = errors.New("audit unavailable")
	if ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest()); !errors.Is(err, ErrContentAuditUnavailable) || ticket.Cookie != nil {
		t.Fatalf("ticket=%+v error=%v", ticket, err)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if grant.State != string(DeliveryRevoked) || grant.RevocationReason != "audit_failed" || grant.RevokedAt == nil {
		t.Fatalf("audit-failed grant=%+v", grant)
	}
	if len(harness.lease.releaseFences) != 1 {
		t.Fatalf("lease releases=%d", len(harness.lease.releaseFences))
	}
}

func TestBrokerIssueAuditsBlockedAndFailureOutcomesWithoutTicket(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		mutate      func(*brokerTestHarness)
		wantErr     error
		wantOutcome backupasset.AuditOutcome
		wantFailure string
		wantMetric  MetricOutcome
	}{
		{
			name: "secret preview without proof is blocked",
			mutate: func(harness *brokerTestHarness) {
				harness.asset.Path = "/home/app/.ssh/id_rsa"
			},
			wantErr: ErrSecretRevealRequired, wantOutcome: backupasset.AuditOutcomeBlocked,
			wantFailure: "request_blocked", wantMetric: MetricOutcomeBlocked,
		},
		{
			name: "source binding failure",
			mutate: func(harness *brokerTestHarness) {
				harness.source.payload = harness.source.payload[:len(harness.source.payload)-1]
			},
			wantErr: ErrContentSourceUnavailable, wantOutcome: backupasset.AuditOutcomeFailure,
			wantFailure: "request_failed", wantMetric: MetricOutcomeFailure,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			harness := newBrokerTestHarness(t)
			testCase.mutate(harness)
			ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
			if !errors.Is(err, testCase.wantErr) || ticket.Cookie != nil {
				t.Fatalf("ticket=%+v error=%v want=%v", ticket, err, testCase.wantErr)
			}
			assertBrokerGrantCount(t, harness.db, 0)
			if len(harness.audit.inputs) != 1 {
				t.Fatalf("ticket audit inputs=%d", len(harness.audit.inputs))
			}
			audit := harness.audit.inputs[0]
			if audit.Action != backupasset.AuditActionPreviewTicket || audit.Outcome != testCase.wantOutcome ||
				audit.FailureCode != testCase.wantFailure || audit.GrantID != harness.material.GrantID {
				t.Fatalf("ticket audit=%+v", audit)
			}
			if harness.metrics.ticketCount(DeliveryPreview, testCase.wantMetric) != 1 {
				t.Fatalf("ticket metrics=%+v", harness.metrics.snapshot())
			}
			for _, forbidden := range []string{
				harness.material.DeliveryID, harness.material.CookieSecret, harness.asset.Path, harness.asset.Name,
			} {
				if strings.Contains(stringifyAuditInput(audit), forbidden) {
					t.Fatalf("audit contains forbidden fact %q: %+v", forbidden, audit)
				}
			}
		})
	}
}

func TestBrokerServeAuthenticatesCookieReservesBeforeSourceAndFreezesGetHead(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	rawCookie := ticket.Cookie.Name + "=" + ticket.Cookie.Value

	get := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: rawCookie,
	}, get); err != nil {
		t.Fatal(err)
	}
	if get.Code != http.StatusOK || !bytes.Equal(get.Body.Bytes(), harness.source.payload) {
		t.Fatalf("GET status=%d body=%x", get.Code, get.Body.Bytes())
	}
	if get.Header().Get("Content-Type") != "image/png" || get.Header().Get("Content-Length") == "" ||
		get.Header().Get("ETag") != ticket.Descriptor.ETag || get.Header().Get("Accept-Ranges") != "bytes" ||
		len(get.deadlines) == 0 {
		t.Fatalf("GET headers=%v deadlines=%v", get.Header(), get.deadlines)
	}

	head := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodHead, RawCookie: rawCookie,
	}, head); err != nil {
		t.Fatal(err)
	}
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") != get.Header().Get("Content-Length") {
		t.Fatalf("HEAD status=%d headers=%v body=%x", head.Code, head.Header(), head.Body.Bytes())
	}
	if harness.source.openCalls != 3 {
		t.Fatalf("source opens=%d want issuance+GET+HEAD", harness.source.openCalls)
	}
	var requests int64
	if err := harness.db.Model(&model.BackupAssetDeliveryRequest{}).Count(&requests).Error; err != nil || requests != 2 {
		t.Fatalf("delivery requests=%d err=%v", requests, err)
	}
}

func TestBrokerDerivedPreviewUsesBrokerBytesAndReauthorizesOriginalAsset(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.MediaType = "text/plain"
	harness.asset.Path = "/documents/source.txt"
	harness.asset.Name = "source.txt"
	payload := []byte("<derived> searchable text\n")
	modified := harness.now.Add(-time.Minute)
	derived := &brokerDerivedResolverFake{
		payload: payload,
		binding: DerivedRepresentation{
			artifactID: strings.Repeat("1", 32), artifactSetID: strings.Repeat("2", 32), blobID: strings.Repeat("3", 32),
			setCompleteness: "complete",
			Ref:             harness.asset.Ref, CatalogGenerationID: harness.asset.CatalogGenerationID,
			SourceFingerprint: harness.asset.SourceFingerprint, SecurityPolicyRevision: "security-policy-v1",
			Provider: harness.asset.Provider, Renderer: RendererEscapedText, Profile: ProfileTextV1,
			Role: "content", MediaType: "text/plain", Size: int64(len(payload)),
			EntryFingerprint: strings.Repeat("4", 64), Completeness: "complete", ModifiedAt: &modified,
		},
	}
	bindBrokerDerivedTestSourceIdentity(&derived.binding, *harness.asset)
	harness.broker.derived = derived
	harness.broker.securityPolicyRevision = func(context.Context) (string, error) { return "security-policy-v1", nil }
	request := harness.issueRequest()
	request.Renderer = RendererEscapedText
	request.Profile = ProfileTextV1

	ticket, err := harness.broker.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if harness.source.openCalls != 0 || derived.resolveCalls != 1 || derived.openCalls != 1 {
		t.Fatalf("issue source opens provider=%d derived resolve=%d open=%d", harness.source.openCalls, derived.resolveCalls, derived.openCalls)
	}
	recorder := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, recorder); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusOK || recorder.Body.String() != "&lt;derived&gt; searchable text\n" || harness.source.openCalls != 0 {
		t.Fatalf("derived response status=%d body=%q provider opens=%d", recorder.Code, recorder.Body.String(), harness.source.openCalls)
	}
	var deliveryRequest model.BackupAssetDeliveryRequest
	if err := harness.db.Order("created_at DESC").First(&deliveryRequest).Error; err != nil {
		t.Fatal(err)
	}
	if deliveryRequest.ProviderBytes != 0 || deliveryRequest.ResponseBytes != int64(recorder.Body.Len()) {
		t.Fatalf("derived byte accounting provider=%d response=%d", deliveryRequest.ProviderBytes, deliveryRequest.ResponseBytes)
	}
	if len(harness.authorizer.reauthorized) == 0 || harness.authorizer.reauthorized[0] != *harness.asset {
		t.Fatalf("reauthorized asset=%+v want original=%+v", harness.authorizer.reauthorized, *harness.asset)
	}

	derived.stale = true
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}); !errors.Is(err, ErrContentUnavailable) {
		t.Fatalf("stale Derived read error=%v", err)
	}
	if harness.source.openCalls != 0 {
		t.Fatalf("stale Derived read fell back to Provider opens=%d", harness.source.openCalls)
	}
}

func TestBrokerDerivedDocumentAndArchivePreviewsUseAuthorizedOriginalIntent(t *testing.T) {
	pngPayload := encodeRasterForTest(t, "png", 2, 2)
	archivePayload := []byte(`{"schema_version":1,"complete":true,"expanded_bytes":0,"entries":[]}`)
	tests := []struct {
		name             string
		sourceMediaType  string
		sourceName       string
		renderer         Renderer
		profile          RendererProfile
		payload          []byte
		role             string
		derivedMediaType string
		wantContentType  string
		wantBody         []byte
		wantRange        RangePolicy
	}{
		{
			name: "document page", sourceMediaType: "application/pdf", sourceName: "evidence.pdf",
			renderer: RendererSafeRaster, profile: ProfileRasterV1, payload: pngPayload,
			role: "thumbnail", derivedMediaType: "image/png", wantContentType: "image/png",
			wantBody: pngPayload, wantRange: RangeNone,
		},
		{
			name: "archive index", sourceMediaType: "application/zip", sourceName: "evidence.zip",
			renderer: RendererEscapedText, profile: ProfileTextV1, payload: archivePayload,
			role: "metadata", derivedMediaType: "application/json", wantContentType: "text/plain; charset=utf-8",
			wantBody: []byte(escapeRenderedText(string(archivePayload))), wantRange: RangeNone,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			harness := newBrokerTestHarness(t)
			harness.asset.MediaType = test.sourceMediaType
			harness.asset.Name = test.sourceName
			harness.asset.Path = "/evidence/" + test.sourceName
			harness.asset.Size = 4096
			modified := harness.now.Add(-time.Minute)
			derived := &brokerDerivedResolverFake{
				payload: test.payload,
				binding: DerivedRepresentation{
					artifactID: strings.Repeat("1", 32), artifactSetID: strings.Repeat("2", 32), blobID: strings.Repeat("3", 32),
					setCompleteness: "complete",
					Ref:             harness.asset.Ref, CatalogGenerationID: harness.asset.CatalogGenerationID,
					SourceFingerprint: harness.asset.SourceFingerprint, SecurityPolicyRevision: "security-policy-v1",
					Provider: harness.asset.Provider, Renderer: test.renderer, Profile: test.profile,
					Role: test.role, MediaType: test.derivedMediaType, Size: int64(len(test.payload)),
					EntryFingerprint: strings.Repeat("4", 64), Completeness: "complete", ModifiedAt: &modified,
				},
			}
			bindBrokerDerivedTestSourceIdentity(&derived.binding, *harness.asset)
			harness.broker.derived = derived
			harness.broker.securityPolicyRevision = func(context.Context) (string, error) {
				return "security-policy-v1", nil
			}
			request := harness.issueRequest()
			request.Renderer = test.renderer
			request.Profile = test.profile

			ticket, err := harness.broker.Issue(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if ticket.Descriptor.Renderer != test.renderer || ticket.Descriptor.Profile != test.profile ||
				ticket.Descriptor.ContentType != test.wantContentType || ticket.Descriptor.Range != test.wantRange {
				t.Fatalf("descriptor=%+v", ticket.Descriptor)
			}
			if harness.source.openCalls != 0 || derived.resolveCalls != 1 || derived.openCalls != 1 {
				t.Fatalf("issue source opens provider=%d derived resolve=%d open=%d", harness.source.openCalls, derived.resolveCalls, derived.openCalls)
			}

			recorder := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			if err := harness.broker.Serve(context.Background(), GatewayRequest{
				DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
				RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
			}, recorder); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != http.StatusOK || !bytes.Equal(recorder.Body.Bytes(), test.wantBody) {
				t.Fatalf("derived response status=%d body=%q want=%q", recorder.Code, recorder.Body.Bytes(), test.wantBody)
			}
			if harness.source.openCalls != 0 {
				t.Fatalf("derived response opened Provider %d times", harness.source.openCalls)
			}
			var deliveryRequest model.BackupAssetDeliveryRequest
			if err := harness.db.Order("created_at DESC").First(&deliveryRequest).Error; err != nil {
				t.Fatal(err)
			}
			if deliveryRequest.ProviderBytes != 0 || deliveryRequest.ResponseBytes != int64(len(test.wantBody)) {
				t.Fatalf("derived byte accounting provider=%d response=%d", deliveryRequest.ProviderBytes, deliveryRequest.ResponseBytes)
			}
		})
	}
}

func TestBrokerDerivedPreviewRevokesTicketWhenSecurityPolicyChangesBeforeRead(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.MediaType = "text/plain"
	harness.asset.Path = "/documents/source.txt"
	harness.asset.Name = "source.txt"
	payload := []byte("derived preview")
	modified := harness.now.Add(-time.Minute)
	derived := &brokerDerivedResolverFake{
		payload: payload,
		binding: DerivedRepresentation{
			artifactID: strings.Repeat("1", 32), artifactSetID: strings.Repeat("2", 32), blobID: strings.Repeat("3", 32),
			setCompleteness: "complete",
			Ref:             harness.asset.Ref, CatalogGenerationID: harness.asset.CatalogGenerationID,
			SourceFingerprint: harness.asset.SourceFingerprint, SecurityPolicyRevision: "security-policy-v1",
			Provider: harness.asset.Provider, Renderer: RendererEscapedText, Profile: ProfileTextV1,
			Role: "content", MediaType: "text/plain", Size: int64(len(payload)),
			EntryFingerprint: strings.Repeat("4", 64), Completeness: "complete", ModifiedAt: &modified,
		},
	}
	bindBrokerDerivedTestSourceIdentity(&derived.binding, *harness.asset)
	harness.broker.derived = derived
	harness.broker.securityPolicyRevision = func(context.Context) (string, error) { return "security-policy-v1", nil }
	request := harness.issueRequest()
	request.Renderer = RendererEscapedText
	request.Profile = ProfileTextV1
	ticket, err := harness.broker.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	openedAtIssue := derived.openCalls
	harness.broker.securityPolicyRevision = func(context.Context) (string, error) { return "security-policy-v2", nil }
	err = harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	if !errors.Is(err, ErrContentNotFound) {
		t.Fatalf("policy-drift read error=%v, want content not found", err)
	}
	if derived.openCalls != openedAtIssue || harness.source.openCalls != 0 {
		t.Fatalf("policy-drift read opened bytes: derived=%d provider=%d", derived.openCalls, harness.source.openCalls)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if grant.State != string(DeliveryRevoked) || grant.RevocationReason != "policy_changed" {
		t.Fatalf("policy-drift grant state=%q reason=%q", grant.State, grant.RevocationReason)
	}
}

func TestBrokerLongReadRenewsLeaseWithoutWriterProgress(t *testing.T) {
	harness := newBrokerTestHarness(t)
	config := testBrokerConfig()
	config.LeaseHeartbeat = 25 * time.Millisecond
	harness.broker.config = func(context.Context) (BrokerConfig, error) { return config, nil }
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}

	realStart := time.Now()
	harness.broker.now = func() time.Time { return harness.now.Add(time.Since(realStart)) }
	harness.lease.now = harness.now
	harness.lease.nowFn = harness.broker.now
	harness.lease.renewed = make(chan struct{}, 16)
	harness.source.blockReads = true
	harness.source.readStarted = make(chan struct{})
	harness.source.readCanceled = make(chan struct{})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- harness.broker.Serve(ctx, GatewayRequest{
			DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
			RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
		}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	}()
	select {
	case <-harness.source.readStarted:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("source read did not start")
	}
	baseline := harness.lease.renewCount()
	deadline := time.After(500 * time.Millisecond)
	for harness.lease.renewCount() == baseline {
		select {
		case <-harness.lease.renewed:
		case <-deadline:
			cancel()
			<-done
			t.Fatalf("lease renewals stayed at %d while source read was blocked", baseline)
		}
	}
	cancel()
	if serveErr := <-done; !errors.Is(serveErr, context.Canceled) {
		t.Fatalf("serve cancellation error=%v", serveErr)
	}
}

func TestBrokerCanceledReadBoundsDetachedFinalizationWithAudit(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	budgetCapture := &brokerBudgetContextCapture{BrokerBudget: harness.broker.budget}
	harness.broker.budget = budgetCapture
	harness.source.blockReads = true
	harness.source.readStarted = make(chan struct{})
	harness.source.readCanceled = make(chan struct{})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- harness.broker.Serve(ctx, GatewayRequest{
			DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
			RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
		}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	}()
	select {
	case <-harness.source.readStarted:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("source read did not start")
	}
	cancel()
	if serveErr := <-done; !errors.Is(serveErr, context.Canceled) {
		t.Fatalf("serve cancellation error=%v", serveErr)
	}
	snapshot := budgetCapture.snapshot()
	if snapshot.err != nil || !snapshot.hasDeadline || !snapshot.deadline.After(time.Now()) ||
		snapshot.deadline.After(time.Now().Add(6*time.Second)) {
		t.Fatalf("finalization and audit cleanup context=%+v", snapshot)
	}
}

func TestBrokerFinalizationPersistsReadAuditExactlyOnce(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
		RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}); err != nil {
		t.Fatal(err)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if grant.AuditRequestCount != 1 || grant.AuditSuccessCount != 1 {
		t.Fatalf("read audit was not persisted exactly once: %+v", grant)
	}
}

func TestGatewayHeartbeatUsesPersistedIdleExpiry(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	secret, err := ParseDeliveryCookie(ticket.Cookie.Name + "=" + ticket.Cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	grant, actor, session, asset, lease, err := harness.broker.authorizeGatewayRequest(
		context.Background(), harness.material.DeliveryID, secret,
	)
	if err != nil {
		t.Fatal(err)
	}

	refreshedIdleExpiry := harness.now.Add(90 * time.Second)
	if err := harness.db.Model(&model.BackupAssetDeliveryGrant{}).
		Where("id = ?", grant.ID).Update("idle_expires_at", refreshedIdleExpiry).Error; err != nil {
		t.Fatal(err)
	}
	current := harness.now.Add(61 * time.Second)
	harness.broker.now = func() time.Time { return current }
	harness.lease.nowFn = harness.broker.now
	if err := harness.broker.gatewayHeartbeat(
		context.Background(), grant, actor, session, asset, lease, time.Minute,
	); err != nil {
		t.Fatalf("heartbeat rejected refreshed persisted idle expiry: %v", err)
	}

	current = refreshedIdleExpiry.Add(time.Second)
	if err := harness.broker.gatewayHeartbeat(
		context.Background(), grant, actor, session, asset, lease, time.Minute,
	); !errors.Is(err, ErrContentNotFound) {
		t.Fatalf("heartbeat after persisted idle expiry error=%v", err)
	}
}

func TestGatewayReadStateSamplesProviderBytesAfterSourceCloseProbe(t *testing.T) {
	probeErr := errors.New("FAKE_CLOSE_PROBE_LIMIT_FOR_TEST_ONLY")
	reader := &brokerCloseProbeReader{providerBytes: 5, closeProbeBytes: 1, closeErr: probeErr}
	state := &gatewayReadState{
		source:       &brokerCloseProbeSourceSession{reader: reader},
		sourceReader: reader,
	}

	providerBytes, err := state.close()
	if providerBytes != 6 || !errors.Is(err, probeErr) {
		t.Fatalf("close provider bytes=%d err=%v, want 6 and probe error", providerBytes, err)
	}
}

func TestBrokerServeSingleRangeAndMalformedRangeAccounting(t *testing.T) {
	harness := newBrokerTestHarness(t)
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	rawCookie := ticket.Cookie.Name + "=" + ticket.Cookie.Value
	harness.source.onOpen = func(request SourceRequest) {
		if request.Mode != SourceModeRange {
			return
		}
		var count int64
		if err := harness.db.Model(&model.BackupAssetDeliveryRequest{}).
			Where("state = ?", RequestReserved).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("source opened before reservation count=%d err=%v", count, err)
		}
	}

	ranged := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: rawCookie,
		RangeHeaders: []string{"bytes=1-3"},
	}, ranged); err != nil {
		t.Fatal(err)
	}
	if ranged.Code != http.StatusPartialContent || !bytes.Equal(ranged.Body.Bytes(), harness.source.payload[1:4]) ||
		ranged.Header().Get("Content-Range") != "bytes 1-3/"+strconv.Itoa(len(harness.source.payload)) ||
		ranged.Header().Get("Content-Length") != "3" {
		t.Fatalf("range status=%d headers=%v body=%x", ranged.Code, ranged.Header(), ranged.Body.Bytes())
	}
	lastRequest := harness.source.requests[len(harness.source.requests)-1]
	if lastRequest.Mode != SourceModeRange || lastRequest.Range == nil || lastRequest.Range.Offset != 1 || lastRequest.Range.Length != 3 {
		t.Fatalf("source range request=%+v", lastRequest)
	}

	openCalls := harness.source.openCalls
	malformed := httptest.NewRecorder()
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: rawCookie,
		RangeHeaders: []string{"bytes=0-1,3-4"},
	}, malformed); err != nil {
		t.Fatal(err)
	}
	if malformed.Code != http.StatusRequestedRangeNotSatisfiable ||
		malformed.Header().Get("Content-Range") != "bytes */"+strconv.Itoa(len(harness.source.payload)) ||
		harness.source.openCalls != openCalls {
		t.Fatalf("malformed range status=%d headers=%v source opens=%d", malformed.Code, malformed.Header(), harness.source.openCalls)
	}

	duplicateCookie := rawCookie + "; " + rawCookie
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: duplicateCookie,
	}, httptest.NewRecorder()); !errors.Is(err, ErrContentNotFound) {
		t.Fatalf("duplicate cookie error=%v", err)
	}
	if harness.source.openCalls != openCalls {
		t.Fatalf("duplicate cookie opened source: %d -> %d", openCalls, harness.source.openCalls)
	}
}

func TestResticUnprovenRangeIssuesRangeNone(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.RangeProven = false
	harness.asset.Provider = backupasset.ProviderRestic
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.Range != RangeNone {
		t.Fatalf("restic without proven Range leaked policy %q", ticket.Descriptor.Range)
	}
}

func TestBrokerNoRangeProviderMaterializesAuthenticatedCacheBeforeRangeUpgrade(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.RangeProven = false
	cacheConfig := testCacheConfig("")
	cacheConfig.DiskEnabled = false
	cacheConfig.MemoryObjectBytes = 1 << 20
	cache, err := NewAuthenticatedCache(context.Background(), CacheDependencies{
		Config: cacheConfig, Now: func() time.Time { return harness.broker.now().UTC() }, Random: rand.Reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Shutdown(context.Background()) })
	if err := harness.broker.SetCache(cache); err != nil {
		t.Fatal(err)
	}

	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.Range != RangeNone {
		t.Fatalf("initial range=%q want none", ticket.Descriptor.Range)
	}
	rawCookie := ticket.Cookie.Name + "=" + ticket.Cookie.Value
	full := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: rawCookie,
	}, full); err != nil {
		t.Fatal(err)
	}
	if full.Code != http.StatusOK || !bytes.Equal(full.Body.Bytes(), harness.source.payload) {
		t.Fatalf("full status=%d body=%x", full.Code, full.Body.Bytes())
	}

	ranged := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: rawCookie,
		RangeHeaders: []string{"bytes=1-3"},
	}, ranged); err != nil {
		t.Fatal(err)
	}
	if ranged.Code != http.StatusPartialContent || !bytes.Equal(ranged.Body.Bytes(), harness.source.payload[1:4]) ||
		ranged.Header().Get("Accept-Ranges") != "bytes" || harness.source.openCalls != 4 {
		t.Fatalf("range status=%d headers=%v body=%x source_opens=%d", ranged.Code, ranged.Header(), ranged.Body.Bytes(), harness.source.openCalls)
	}
	wantModes := []SourceMode{SourceModeSequential, SourceModeSequential, SourceModeStat, SourceModeStat}
	for index, want := range wantModes {
		if harness.source.requests[index].Mode != want {
			t.Fatalf("source request[%d]=%+v want mode=%s", index, harness.source.requests[index], want)
		}
	}
	if len(harness.source.closedModes) != len(wantModes) {
		t.Fatalf("closed source sessions=%v want=%v", harness.source.closedModes, wantModes)
	}
	for index, want := range wantModes {
		if harness.source.closedModes[index] != want {
			t.Fatalf("closed source session[%d]=%s want=%s", index, harness.source.closedModes[index], want)
		}
	}
	if !harness.authorizer.onlyReauthorizedProviderRange(false) {
		t.Fatalf("cache capability escaped as Provider Range: %+v", harness.authorizer.reauthorized)
	}
	var requests []model.BackupAssetDeliveryRequest
	if err := harness.db.Order("started_at ASC").Find(&requests).Error; err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || requests[0].ProviderBytes != int64(len(harness.source.payload)) ||
		requests[0].ResponseBytes != int64(len(harness.source.payload)) || requests[1].ProviderBytes != 0 || requests[1].ResponseBytes != 3 {
		t.Fatalf("cache request byte evidence=%+v", requests)
	}
}

func TestBrokerCacheIntegrityFailureRevokesCacheBackedGrant(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.RangeProven = false
	cacheConfig := testCacheConfig(filepath.Join(t.TempDir(), "cache"))
	cacheConfig.MemoryObjectBytes = 1
	cache := newDiskCacheForTest(t, cacheConfig)
	t.Cleanup(func() { _ = cache.Shutdown(context.Background()) })
	if err := harness.broker.SetCache(cache); err != nil {
		t.Fatal(err)
	}
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	rawCookie := ticket.Cookie.Name + "=" + ticket.Cookie.Value
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: rawCookie,
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}); err != nil {
		t.Fatal(err)
	}
	object := cacheObjectForAsset(42, *harness.asset, RendererSafeRaster, ProfileRasterV1)
	entry := cacheEntryForTest(t, cache, object)
	chunkPath := filepath.Join(cache.rootPath, entry.chunks[0].name)
	sealed, err := os.ReadFile(chunkPath)
	if err != nil {
		t.Fatal(err)
	}
	sealed[len(sealed)-1] ^= 0x40
	if err := os.WriteFile(chunkPath, sealed, 0o600); err != nil {
		t.Fatal(err)
	}

	serveErr := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: rawCookie,
		RangeHeaders: []string{"bytes=0-1"},
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	if !errors.Is(serveErr, ErrCacheIntegrity) {
		t.Fatalf("tampered cache serve error=%v", serveErr)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if grant.State != string(DeliveryRevoked) || grant.RevocationReason != "cache_invalid" {
		t.Fatalf("tampered cache grant state=%s reason=%s", grant.State, grant.RevocationReason)
	}
}

func TestBrokerCacheBackedRangeMissRevokesGrantWithoutProviderSeek(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.RangeProven = false
	cacheConfig := testCacheConfig("")
	cacheConfig.DiskEnabled = false
	cacheConfig.MemoryObjectBytes = 1 << 20
	cache, err := NewAuthenticatedCache(context.Background(), CacheDependencies{
		Config: cacheConfig, Now: func() time.Time { return harness.broker.now().UTC() }, Random: rand.Reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Shutdown(context.Background()) })
	if err := harness.broker.SetCache(cache); err != nil {
		t.Fatal(err)
	}
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	rawCookie := ticket.Cookie.Name + "=" + ticket.Cookie.Value
	if err := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: rawCookie,
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}); err != nil {
		t.Fatal(err)
	}
	object := cacheObjectForAsset(42, *harness.asset, RendererSafeRaster, ProfileRasterV1)
	if evicted, remaining, err := cache.EvictRecoveryPoint(context.Background(), object.Ref.RecoveryPointID, 1); err != nil || evicted != 1 || remaining {
		t.Fatalf("cache eviction evicted=%d remaining=%v err=%v", evicted, remaining, err)
	}
	if evicted, remaining, err := cache.EvictRecoveryPoint(context.Background(), object.Ref.RecoveryPointID, 1); err != nil || evicted != 0 || remaining {
		t.Fatalf("cache eviction completion evicted=%d remaining=%v err=%v", evicted, remaining, err)
	}
	openCalls := harness.source.openCalls
	serveErr := harness.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: harness.material.DeliveryID, Method: http.MethodGet, RawCookie: rawCookie,
		RangeHeaders: []string{"bytes=0-1"},
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	if !errors.Is(serveErr, ErrContentNotFound) || harness.source.openCalls != openCalls {
		t.Fatalf("cache miss error=%v source opens=%d want=%d", serveErr, harness.source.openCalls, openCalls)
	}
	var grant model.BackupAssetDeliveryGrant
	if err := harness.db.First(&grant, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if grant.State != string(DeliveryRevoked) || grant.RevocationReason != "cache_invalid" {
		t.Fatalf("cache-miss grant state=%s reason=%s", grant.State, grant.RevocationReason)
	}
}

func TestBrokerDrainRevokesAndReleasesButResumeAllowsNewTickets(t *testing.T) {
	harness := newBrokerTestHarness(t)
	if _, err := harness.broker.Issue(context.Background(), harness.issueRequest()); err != nil {
		t.Fatal(err)
	}
	if err := harness.broker.Drain(context.Background(), "feature_disabled"); err != nil {
		t.Fatal(err)
	}
	var first model.BackupAssetDeliveryGrant
	if err := harness.db.First(&first, "id = ?", harness.material.GrantID).Error; err != nil {
		t.Fatal(err)
	}
	if first.State != string(DeliveryRevoked) || first.RevocationReason != "feature_disabled" {
		t.Fatalf("drained grant state=%s reason=%s", first.State, first.RevocationReason)
	}
	if _, err := harness.broker.Issue(context.Background(), harness.issueRequest()); err == nil {
		t.Fatal("paused Broker issued a ticket")
	}
	if err := harness.broker.Resume(); err != nil {
		t.Fatal(err)
	}
	materialBytes := append(bytes.Repeat([]byte{0x44}, 16), bytes.Repeat([]byte{0x55}, 16)...)
	materialBytes = append(materialBytes, bytes.Repeat([]byte{0x66}, 32)...)
	second, err := newTicketMaterialFrom(bytes.NewReader(materialBytes))
	if err != nil {
		t.Fatal(err)
	}
	harness.broker.ticketMaterial = func() (TicketMaterial, error) { return second, nil }
	if _, err := harness.broker.Issue(context.Background(), harness.issueRequest()); err != nil {
		t.Fatalf("issue after Resume: %v", err)
	}
	harness.lease.mu.Lock()
	releases := len(harness.lease.releaseFences)
	harness.lease.mu.Unlock()
	if releases != 1 {
		t.Fatalf("drain lease releases=%d want=1", releases)
	}
}

func TestBrokerMetricsCoverTicketReadCacheAndInFlightLifecycle(t *testing.T) {
	harness := newBrokerTestHarness(t)
	harness.asset.RangeProven = false
	cacheConfig := testCacheConfig("")
	cacheConfig.DiskEnabled = false
	cacheConfig.MemoryObjectBytes = 1 << 20
	cache, err := NewAuthenticatedCache(context.Background(), CacheDependencies{
		Config: cacheConfig, Now: func() time.Time { return harness.broker.now().UTC() }, Random: rand.Reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Shutdown(context.Background()) })
	if err := harness.broker.SetCache(cache); err != nil {
		t.Fatal(err)
	}
	ticket, err := harness.broker.Issue(context.Background(), harness.issueRequest())
	if err != nil {
		t.Fatal(err)
	}
	rawCookie := ticket.Cookie.Name + "=" + ticket.Cookie.Value
	for _, rangeHeaders := range [][]string{nil, {"bytes=0-1"}} {
		if err := harness.broker.Serve(context.Background(), GatewayRequest{
			DeliveryID: harness.material.DeliveryID, Method: http.MethodGet,
			RawCookie: rawCookie, RangeHeaders: rangeHeaders,
		}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}); err != nil {
			t.Fatal(err)
		}
	}
	if harness.metrics.ticketCount(DeliveryPreview, MetricOutcomeSuccess) != 1 ||
		harness.metrics.readCount(DeliveryPreview, MetricOutcomeSuccess) != 2 ||
		harness.metrics.cacheCount(MetricCacheMiss) == 0 || harness.metrics.cacheCount(MetricCacheHit) == 0 ||
		harness.metrics.peakInFlight(backupasset.ProviderRsync) < 1 || harness.metrics.currentInFlight(backupasset.ProviderRsync) != 0 {
		t.Fatalf("metrics=%+v", harness.metrics.snapshot())
	}
}

type brokerDeadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (recorder *brokerDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	recorder.deadlines = append(recorder.deadlines, deadline)
	return nil
}

type brokerTestHarness struct {
	db         *gorm.DB
	broker     *Broker
	now        time.Time
	asset      *AuthorizedAsset
	session    DeliverySession
	material   TicketMaterial
	order      *[]string
	lease      *brokerLeaseControllerFake
	source     *brokerSourceResolverFake
	audit      *brokerAuditFake
	authorizer *brokerAssetAuthorizerFake
	recent     *brokerRecentRecorder
	metrics    *brokerMetricsFake
}

type recoveryBrokerTestHarness struct {
	*brokerTestHarness
	recoveryResult     AuthorizedRecoveryResult
	recoveryAuthorizer *brokerRecoveryResultAuthorizerFake
	recoverySource     *brokerRecoveryResultSourceFake
}

func newRecoveryBrokerTestHarness(t *testing.T) *recoveryBrokerTestHarness {
	t.Helper()
	base := newBrokerTestHarness(t)
	result := AuthorizedRecoveryResult{
		Ref: RecoveryResultRef{
			RecoveryJobID: strings.Repeat("1", 32), ResultID: strings.Repeat("2", 32),
		},
		OwnerUserID: 42, RepositoryID: strings.Repeat("3", 32),
		RecoveryPointID: strings.Repeat("4", 32), Provider: backupasset.ProviderRsync,
		PublicationRevision: 9, CleanupFence: 0,
		MarkerBindingDigest:    strings.Repeat("5", 64),
		PublicationFingerprint: strings.Repeat("6", 64), ContentDigest: strings.Repeat("7", 64),
		Size: 12, MediaType: "application/octet-stream", RangeProven: true,
		Classification: ClassificationUnknown, ClassificationRevision: 1, ClassificationSourceRevision: 1,
		PlaintextDeadline: base.now.Add(10 * time.Minute), HardDeadline: base.now.Add(24 * time.Hour),
	}
	recoveryAuthorizer := &brokerRecoveryResultAuthorizerFake{result: result, order: base.order}
	recoverySource := &brokerRecoveryResultSourceFake{result: result, payload: []byte("hello result"), order: base.order}
	budget, err := NewBudgetService(BudgetDependencies{
		DB: base.db, Now: func() time.Time { return base.now },
		Limits: func(context.Context) (BudgetLimits, error) { return testBudgetLimits(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	broker, err := NewBroker(BrokerDependencies{
		DB: base.db, Now: func() time.Time { return base.now },
		FeatureEnabled: func(context.Context) (bool, error) { return true, nil },
		Authorize:      base.authorizer, RecoveryAuthorize: recoveryAuthorizer,
		Session: brokerSessionValidatorFake{}, Lease: base.lease,
		Source: base.source, RecoverySource: recoverySource,
		Audit: base.audit, Budget: budget, Metrics: base.metrics,
		RecordRecent:   base.recent.record,
		TicketMaterial: func() (TicketMaterial, error) { return base.material, nil },
		Config:         func(context.Context) (BrokerConfig, error) { return testBrokerConfig(), nil },
	})
	if err != nil {
		t.Fatalf("construct recovery content broker: %v", err)
	}
	base.broker = broker
	base.session = DeliverySession{
		JTI: strings.Repeat("f", 32), UserID: result.OwnerUserID, Role: "admin",
		TokenVersion: 1, ExpiresAt: base.now.Add(time.Hour),
	}
	return &recoveryBrokerTestHarness{
		brokerTestHarness: base, recoveryResult: result,
		recoveryAuthorizer: recoveryAuthorizer, recoverySource: recoverySource,
	}
}

func newBrokerTestTicketMaterial(t *testing.T, seed byte) TicketMaterial {
	t.Helper()
	materialBytes := append(bytes.Repeat([]byte{seed}, 16), bytes.Repeat([]byte{seed + 1}, 16)...)
	materialBytes = append(materialBytes, bytes.Repeat([]byte{seed + 2}, 32)...)
	material, err := newTicketMaterialFrom(bytes.NewReader(materialBytes))
	if err != nil {
		t.Fatalf("generate broker test ticket material: %v", err)
	}
	return material
}

func assertBrokerGrantState(
	t *testing.T,
	db *gorm.DB,
	grantID string,
	wantState DeliveryState,
	wantReason string,
	wantInFlight int64,
) {
	t.Helper()
	var grant model.BackupAssetDeliveryGrant
	if err := db.First(&grant, "id = ?", grantID).Error; err != nil {
		t.Fatalf("load delivery grant %s: %v", grantID, err)
	}
	if grant.State != string(wantState) || grant.RevocationReason != wantReason || grant.InFlight != wantInFlight {
		t.Fatalf("delivery grant %s state=%s reason=%s in_flight=%d want state=%s reason=%s in_flight=%d",
			grantID, grant.State, grant.RevocationReason, grant.InFlight, wantState, wantReason, wantInFlight)
	}
}

func (harness *recoveryBrokerTestHarness) recoveryIssueRequest() IssueRequest {
	ref := harness.recoveryResult.Ref
	return IssueRequest{
		Actor:    DeliveryActor{UserID: harness.recoveryResult.OwnerUserID, Username: "admin", Role: "admin"},
		Session:  harness.session,
		Resource: DeliveryResource{Kind: DeliveryResourceRecoveryResult, RecoveryResult: &ref},
		Action:   DeliveryDownload, Renderer: RendererAttachment, Profile: ProfileOriginalV1,
		Proof: &StepUpProof{
			Action: auth.StepUpActionRecoveryResultDownload, ID: strings.Repeat("e", 32),
			ExpiresAt: harness.now.Add(30 * time.Minute),
		},
		SecureCookie: true,
	}
}

func newBrokerTestHarness(t *testing.T) *brokerTestHarness {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_busy_timeout=5000&_txlock=immediate&_loc=UTC",
		contentTestDBName(t))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&model.BackupAssetDeliveryGrant{}, &model.BackupAssetDeliveryRequest{}, &model.BackupAssetDeliveryUsage{},
		&model.RecoveryPoint{}, &model.RecoveryPointLifecycleAttempt{},
	); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	pngPayload := encodeRasterForTest(t, "png", 2, 2)
	asset := AuthorizedAsset{
		Ref:                 backupasset.AssetRef{RecoveryPointID: strings.Repeat("a", 32), EntryID: strings.Repeat("b", 64)},
		CatalogGenerationID: strings.Repeat("c", 32), RepositoryID: strings.Repeat("d", 32),
		Provider: backupasset.ProviderRsync, ProviderCapabilityRevision: 1,
		SourceFingerprint: "source-v1", EntryFingerprint: "entry-v1",
		FingerprintStrength: "strong", Size: int64(len(pngPayload)), MediaType: "image/png", RangeProven: true,
		Path: "/images/safe.png", Name: "safe.png",
	}
	observedAt := now.Add(-time.Hour)
	if err := db.Create(&model.RecoveryPoint{
		ID: asset.Ref.RecoveryPointID, RepositoryID: asset.RepositoryID,
		Semantics: string(backupasset.PointNativeSnapshot), State: string(backupasset.RecoveryPointCommitted),
		ObservedAt: &observedAt, PhysicalAvailability: string(backupasset.PhysicalOnline),
	}).Error; err != nil {
		t.Fatal(err)
	}
	materialBytes := append(bytes.Repeat([]byte{0x11}, 16), bytes.Repeat([]byte{0x22}, 16)...)
	materialBytes = append(materialBytes, bytes.Repeat([]byte{0x33}, 32)...)
	material, err := newTicketMaterialFrom(bytes.NewReader(materialBytes))
	if err != nil {
		t.Fatal(err)
	}
	order := []string{}
	authorizer := &brokerAssetAuthorizerFake{asset: &asset, order: &order}
	lease := &brokerLeaseControllerFake{now: now, order: &order}
	source := &brokerSourceResolverFake{payload: pngPayload, asset: &asset, order: &order}
	audit := &brokerAuditFake{order: &order}
	metrics := newBrokerMetricsFake()
	recent := &brokerRecentRecorder{}
	budget, err := NewBudgetService(BudgetDependencies{
		DB: db, Now: func() time.Time { return now },
		Limits: func(context.Context) (BudgetLimits, error) { return testBudgetLimits(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	broker, err := NewBroker(BrokerDependencies{
		DB: db, Now: func() time.Time { return now }, FeatureEnabled: func(context.Context) (bool, error) { return true, nil },
		Authorize: authorizer, Session: brokerSessionValidatorFake{}, Lease: lease, Source: source,
		Audit: audit, Budget: budget, Metrics: metrics,
		RecordRecent:   recent.record,
		TicketMaterial: func() (TicketMaterial, error) { return material, nil },
		Config:         func(context.Context) (BrokerConfig, error) { return testBrokerConfig(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return &brokerTestHarness{
		db: db, broker: broker, now: now, asset: &asset, authorizer: authorizer,
		session:  DeliverySession{JTI: strings.Repeat("f", 32), UserID: 42, Role: "operator", TokenVersion: 1, ExpiresAt: now.Add(time.Hour)},
		material: material, order: &order, lease: lease, source: source, audit: audit, metrics: metrics, recent: recent,
	}
}

func (harness *brokerTestHarness) issueRequest() IssueRequest {
	return IssueRequest{
		Actor: DeliveryActor{UserID: 42, Username: "operator", Role: "operator"}, Session: harness.session,
		Ref: harness.asset.Ref, Action: DeliveryPreview, Renderer: RendererSafeRaster, Profile: ProfileRasterV1,
		SecureCookie: true,
	}
}

func (harness *brokerTestHarness) safePreviewRequest() IssueRequest {
	request := harness.issueRequest()
	request.Renderer = ""
	request.Profile = ""
	request.PreviewIntent = PreviewIntentSafePreviewV1
	return request
}

func (harness *brokerTestHarness) adminIssueRequest() IssueRequest {
	request := harness.issueRequest()
	request.Actor.Username = "admin"
	request.Actor.Role = "admin"
	request.Session.Role = "admin"
	return request
}

func (harness *brokerTestHarness) adminSafePreviewRequest() IssueRequest {
	request := harness.safePreviewRequest()
	request.Actor.Username = "admin"
	request.Actor.Role = "admin"
	request.Session.Role = "admin"
	return request
}

type brokerAssetAuthorizerFake struct {
	mu           sync.Mutex
	asset        *AuthorizedAsset
	authorize    func(backupasset.AssetRef) (AuthorizedAsset, error)
	order        *[]string
	reauthorized []AuthorizedAsset
}

type brokerRecoveryResultAuthorizerFake struct {
	mu                        sync.Mutex
	result                    AuthorizedRecoveryResult
	order                     *[]string
	stale                     bool
	reauthorized              int
	issueScopes               int
	issueReleases             int
	releasedAfterRegistration bool
	onIssueRelease            func() bool
}

func (fake *brokerRecoveryResultAuthorizerFake) AuthorizeRecoveryResult(
	_ context.Context,
	actor DeliveryActor,
	ref RecoveryResultRef,
	action DeliveryAction,
) (AuthorizedRecoveryResult, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	*fake.order = append(*fake.order, "recovery_authorize")
	if fake.stale || actor.UserID != fake.result.OwnerUserID || actor.Role != "admin" ||
		ref != fake.result.Ref || action != DeliveryDownload {
		return AuthorizedRecoveryResult{}, backupasset.ErrNotFound
	}
	return fake.result, nil
}

func (fake *brokerRecoveryResultAuthorizerFake) AuthorizeRecoveryResultIssue(
	ctx context.Context,
	actor DeliveryActor,
	ref RecoveryResultRef,
	action DeliveryAction,
) (AuthorizedRecoveryResult, func(), error) {
	result, err := fake.AuthorizeRecoveryResult(ctx, actor, ref, action)
	if err != nil {
		return AuthorizedRecoveryResult{}, func() {}, err
	}
	fake.mu.Lock()
	fake.issueScopes++
	fake.mu.Unlock()
	var once sync.Once
	return result, func() {
		once.Do(func() {
			fake.mu.Lock()
			fake.issueReleases++
			check := fake.onIssueRelease
			fake.mu.Unlock()
			releasedAfterRegistration := check == nil || check()
			fake.mu.Lock()
			fake.releasedAfterRegistration = releasedAfterRegistration
			fake.mu.Unlock()
		})
	}, nil
}

func (fake *brokerRecoveryResultAuthorizerFake) issueScopeSnapshot() (int, int, bool) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.issueScopes, fake.issueReleases, fake.releasedAfterRegistration
}

func (fake *brokerRecoveryResultAuthorizerFake) setStale(stale bool) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.stale = stale
}

func (fake *brokerRecoveryResultAuthorizerFake) setResult(result AuthorizedRecoveryResult) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.result = result
}

func (fake *brokerRecoveryResultAuthorizerFake) ReauthorizeRecoveryResult(
	_ context.Context,
	actor DeliveryActor,
	result AuthorizedRecoveryResult,
	action DeliveryAction,
) error {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.reauthorized++
	*fake.order = append(*fake.order, "recovery_reauthorize")
	if fake.stale || actor.UserID != fake.result.OwnerUserID || result != fake.result || action != DeliveryDownload {
		return backupasset.ErrNotFound
	}
	return nil
}

type brokerRecoveryResultSourceFake struct {
	result       AuthorizedRecoveryResult
	payload      []byte
	order        *[]string
	openCalls    int
	requests     []RecoveryResultSourceRequest
	blockReads   bool
	readStarted  chan struct{}
	readCanceled chan struct{}
}

func (fake *brokerRecoveryResultSourceFake) OpenRecoveryResultSource(
	ctx context.Context,
	request RecoveryResultSourceRequest,
) (SourceSession, error) {
	fake.openCalls++
	fake.requests = append(fake.requests, request)
	*fake.order = append(*fake.order, "recovery_source")
	if request.OwnerUserID != fake.result.OwnerUserID || request.Ref != fake.result.Ref ||
		request.ExpectedPublication != fake.result.PublicationFingerprint ||
		request.ExpectedContent != fake.result.ContentDigest || ValidateRecoveryResultSourceRequest(request) != nil {
		return nil, ErrInvalidSourceRequest
	}
	payload := fake.payload
	if request.Mode == SourceModeRange {
		end := request.Range.Offset + request.Range.Length
		if request.Range.Offset < 0 || end > int64(len(payload)) {
			return nil, ErrInvalidSourceRequest
		}
		payload = payload[request.Range.Offset:end]
	}
	session := &brokerSourceSessionFake{
		payload: append([]byte(nil), payload...),
		stat: SourceStat{
			Size: fake.result.Size, ModifiedAt: fake.result.ModifiedAt, MediaType: fake.result.MediaType,
			SourceFingerprint: fake.result.PublicationFingerprint, EntryFingerprint: fake.result.ContentDigest,
			FingerprintStrong: true,
		},
		capabilities: SourceCapabilities{Provider: fake.result.Provider, Sequential: true, Range: fake.result.RangeProven},
	}
	if fake.blockReads && request.Mode != SourceModeStat {
		session.reader = &blockingBrokerSourceReader{
			ctx: ctx, started: fake.readStarted, canceled: fake.readCanceled,
		}
	}
	return session, nil
}

func (fake *brokerAssetAuthorizerFake) Authorize(_ context.Context, _ DeliveryActor, ref backupasset.AssetRef, _ DeliveryAction) (AuthorizedAsset, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	*fake.order = append(*fake.order, "authorize")
	if fake.authorize != nil {
		return fake.authorize(ref)
	}
	if fake.asset == nil || fake.asset.Ref != ref {
		return AuthorizedAsset{}, backupasset.ErrNotFound
	}
	return *fake.asset, nil
}

func (fake *brokerAssetAuthorizerFake) Reauthorize(_ context.Context, _ DeliveryActor, asset AuthorizedAsset, _ DeliveryAction) error {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.reauthorized = append(fake.reauthorized, asset)
	return nil
}

func (fake *brokerAssetAuthorizerFake) onlyReauthorizedProviderRange(want bool) bool {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.reauthorized) == 0 {
		return false
	}
	for _, asset := range fake.reauthorized {
		if asset.RangeProven != want {
			return false
		}
	}
	return true
}

type brokerSessionValidatorFake struct{}

func (brokerSessionValidatorFake) Validate(context.Context, DeliverySession) error { return nil }

type brokerLeaseControllerFake struct {
	mu            sync.Mutex
	now           time.Time
	nowFn         func() time.Time
	acquire       func(context.Context, backupasset.AcquireLeaseRequest) (backupasset.Lease, error)
	order         *[]string
	renewFences   []backupasset.LeaseFence
	releaseFences []backupasset.LeaseFence
	releaseCtx    brokerCleanupContextSnapshot
	renewed       chan struct{}
}

func (fake *brokerLeaseControllerFake) Acquire(ctx context.Context, request backupasset.AcquireLeaseRequest) (backupasset.Lease, error) {
	fake.mu.Lock()
	*fake.order = append(*fake.order, "lease")
	acquire := fake.acquire
	now := fake.now
	fake.mu.Unlock()
	if acquire != nil {
		return acquire(ctx, request)
	}
	fence := backupasset.LeaseFence{
		LeaseID: request.OwnerID, RecoveryPointID: request.RecoveryPointID,
		HolderType: request.HolderType, OwnerID: request.OwnerID,
		AttemptID: strings.Repeat("7", 32), FenceToken: strings.Repeat("8", 64),
	}
	return backupasset.Lease{
		ID: fence.LeaseID, RecoveryPointID: request.RecoveryPointID, HolderType: request.HolderType,
		OwnerID: request.OwnerID, Status: backupasset.LeaseActive, LeaseExpiresAt: now.Add(5 * time.Minute),
		AbsoluteDeadline: now.Add(time.Hour), LastHeartbeatAt: now, Fence: fence,
	}, nil
}

func (fake *brokerLeaseControllerFake) Renew(_ context.Context, fence backupasset.LeaseFence) (backupasset.Lease, error) {
	fake.mu.Lock()
	now := fake.now
	if fake.nowFn != nil {
		now = fake.nowFn().UTC()
	}
	fake.renewFences = append(fake.renewFences, fence)
	renewed := fake.renewed
	fake.mu.Unlock()
	if renewed != nil {
		select {
		case renewed <- struct{}{}:
		default:
		}
	}
	return backupasset.Lease{
		ID: fence.LeaseID, RecoveryPointID: fence.RecoveryPointID, HolderType: fence.HolderType,
		OwnerID: fence.OwnerID, Status: backupasset.LeaseActive, LeaseExpiresAt: now.Add(5 * time.Minute),
		AbsoluteDeadline: fake.now.Add(time.Hour), LastHeartbeatAt: now, Fence: fence,
	}, nil
}

func (*brokerLeaseControllerFake) ValidateFence(context.Context, backupasset.LeaseFence) error {
	return nil
}

func (fake *brokerLeaseControllerFake) Release(ctx context.Context, fence backupasset.LeaseFence) error {
	deadline, hasDeadline := ctx.Deadline()
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.releaseFences = append(fake.releaseFences, fence)
	fake.releaseCtx = brokerCleanupContextSnapshot{hasDeadline: hasDeadline, deadline: deadline, err: ctx.Err()}
	return nil
}

func (fake *brokerLeaseControllerFake) releaseContext() brokerCleanupContextSnapshot {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.releaseCtx
}

func (fake *brokerLeaseControllerFake) renewCount() int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return len(fake.renewFences)
}

func (*brokerLeaseControllerFake) Takeover(context.Context, backupasset.TakeoverLeaseRequest) (backupasset.Lease, error) {
	return backupasset.Lease{}, nil
}

type brokerSourceResolverFake struct {
	mu                    sync.Mutex
	payload               []byte
	asset                 *AuthorizedAsset
	order                 *[]string
	openCalls             int
	requests              []SourceRequest
	closedModes           []SourceMode
	onOpen                func(SourceRequest)
	blockReads            bool
	readStarted           chan struct{}
	readCanceled          chan struct{}
	openErr               error
	readErr               error
	closeErr              error
	statSourceFingerprint string
	sequentialUnavailable bool
}

type brokerDerivedResolverFake struct {
	binding      DerivedRepresentation
	payload      []byte
	resolveCalls int
	openCalls    int
	stale        bool
}

func (fake *brokerDerivedResolverFake) Resolve(
	_ context.Context,
	request DerivedRepresentationRequest,
) (DerivedRepresentation, error) {
	fake.resolveCalls++
	if fake.stale || request.Ref != fake.binding.Ref || request.CatalogGenerationID != fake.binding.CatalogGenerationID ||
		request.SourceFingerprint != fake.binding.SourceFingerprint ||
		request.SourceEntryFingerprint != fake.binding.sourceEntryFingerprint ||
		request.FingerprintStrength != fake.binding.fingerprintStrength ||
		request.ProviderCapabilityRevision != fake.binding.providerCapabilityRevision ||
		request.SourceSize != fake.binding.sourceSize || request.SourceMediaType != fake.binding.sourceMediaType ||
		request.SecurityPolicyRevision != fake.binding.SecurityPolicyRevision || request.Provider != fake.binding.Provider ||
		request.Renderer != fake.binding.Renderer || request.Profile != fake.binding.Profile || request.intent != fake.binding.intent ||
		request.mutablePNG != fake.binding.mutablePNG || request.mutablePNG && request.expectedArtifactID != fake.binding.artifactID {
		return DerivedRepresentation{}, ErrDerivedRepresentationUnavailable
	}
	return fake.binding, nil
}

func bindBrokerDerivedTestSourceIdentity(binding *DerivedRepresentation, asset AuthorizedAsset) {
	binding.intent, _ = inferDerivedDeliveryIntent(asset.MediaType, binding.Renderer, binding.Profile)
	contract, _ := derivedContractForIntent(binding.intent)
	binding.capability = contract.capability
	binding.capabilitySchema = contract.capabilitySchema
	binding.pipelineFingerprint = "broker-derived-pipeline-v1"
	binding.outputProfile = contract.outputProfile
	binding.sourceEntryFingerprint = asset.EntryFingerprint
	binding.fingerprintStrength = asset.FingerprintStrength
	binding.providerCapabilityRevision = asset.ProviderCapabilityRevision
	binding.sourceSize = asset.Size
	binding.sourceMediaType = asset.MediaType
	binding.ordinal = contract.ordinal
}

func (fake *brokerDerivedResolverFake) Open(
	_ context.Context,
	binding DerivedRepresentation,
	request SourceRequest,
) (SourceSession, error) {
	fake.openCalls++
	if fake.stale || binding != fake.binding || request.Ref != binding.Ref ||
		request.CatalogGenerationID != binding.CatalogGenerationID || request.ExpectedSource != binding.SourceFingerprint ||
		request.ExpectedEntry != binding.EntryFingerprint || request.Mode == SourceModeRange {
		return nil, ErrDerivedRepresentationUnavailable
	}
	return &brokerSourceSessionFake{
		payload: append([]byte(nil), fake.payload...),
		stat: SourceStat{
			Size: binding.Size, ModifiedAt: binding.ModifiedAt, MediaType: binding.MediaType,
			SourceFingerprint: binding.SourceFingerprint, EntryFingerprint: binding.EntryFingerprint,
			FingerprintStrong: true,
		},
		capabilities: SourceCapabilities{Provider: binding.Provider, Sequential: true, Range: false},
		reader:       &brokerDerivedSourceReader{Reader: bytes.NewReader(fake.payload)},
	}, nil
}

func (fake *brokerDerivedResolverFake) Revalidate(context.Context, DerivedRepresentation) error {
	if fake.stale {
		return ErrDerivedRepresentationUnavailable
	}
	return nil
}

type brokerDerivedSourceReader struct {
	*bytes.Reader
}

func (*brokerDerivedSourceReader) Close() error         { return nil }
func (*brokerDerivedSourceReader) ProviderBytes() int64 { return 0 }

func (fake *brokerSourceResolverFake) OpenContentSource(ctx context.Context, request SourceRequest) (SourceSession, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.openCalls++
	fake.requests = append(fake.requests, request)
	*fake.order = append(*fake.order, "source")
	if fake.openErr != nil {
		return nil, fake.openErr
	}
	if fake.asset == nil || request.Ref != fake.asset.Ref || request.CatalogGenerationID != fake.asset.CatalogGenerationID ||
		request.ExpectedSource != fake.asset.SourceFingerprint || request.ExpectedEntry != fake.asset.EntryFingerprint {
		return nil, ErrInvalidSourceRequest
	}
	if fake.onOpen != nil {
		fake.onOpen(request)
	}
	payload := fake.payload
	if request.Mode == SourceModeRange {
		end := request.Range.Offset + request.Range.Length
		if request.Range.Offset < 0 || end > int64(len(payload)) {
			return nil, ErrInvalidSourceRequest
		}
		payload = payload[request.Range.Offset:end]
	}
	sourceFingerprint := fake.asset.SourceFingerprint
	if fake.statSourceFingerprint != "" {
		sourceFingerprint = fake.statSourceFingerprint
	}
	session := &brokerSourceSessionFake{
		payload: append([]byte(nil), payload...),
		stat: SourceStat{
			Size: int64(len(fake.payload)), ModifiedAt: fake.asset.ModifiedAt, MediaType: fake.asset.MediaType,
			SourceFingerprint: sourceFingerprint, EntryFingerprint: fake.asset.EntryFingerprint,
			FingerprintStrong: fake.asset.FingerprintStrength == "strong",
		},
		capabilities: SourceCapabilities{
			Provider: fake.asset.Provider, Sequential: !fake.sequentialUnavailable, Range: fake.asset.RangeProven,
		},
		closeErr: fake.closeErr,
		onClose: func() {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			fake.closedModes = append(fake.closedModes, request.Mode)
		},
	}
	if fake.readErr != nil && request.Mode != SourceModeStat {
		session.reader = &failingBrokerSourceReader{err: fake.readErr}
	}
	if fake.blockReads && request.Mode != SourceModeStat {
		session.reader = &blockingBrokerSourceReader{
			ctx: ctx, started: fake.readStarted, canceled: fake.readCanceled,
		}
	}
	return session, nil
}

type failingBrokerSourceReader struct{ err error }

func (reader *failingBrokerSourceReader) Read([]byte) (int, error) { return 0, reader.err }
func (*failingBrokerSourceReader) Close() error                    { return nil }
func (*failingBrokerSourceReader) ProviderBytes() int64            { return 0 }

func (*brokerSourceResolverFake) ValidateContentCacheRoot(context.Context, string) error { return nil }

type brokerSourceSessionFake struct {
	payload      []byte
	stat         SourceStat
	capabilities SourceCapabilities
	reader       SourceReader
	closeErr     error
	onClose      func()
}

func (fake *brokerSourceSessionFake) Stat() SourceStat { return fake.stat }

func (fake *brokerSourceSessionFake) Capabilities() SourceCapabilities { return fake.capabilities }

func (fake *brokerSourceSessionFake) Reader() SourceReader {
	if fake.reader == nil {
		fake.reader = &brokerSourceReaderFake{Reader: bytes.NewReader(fake.payload)}
	}
	return fake.reader
}

func (*brokerSourceSessionFake) Revalidate(context.Context) error { return nil }

func (fake *brokerSourceSessionFake) Close() error {
	if fake.reader != nil {
		_ = fake.reader.Close()
	}
	if fake.onClose != nil {
		fake.onClose()
	}
	return fake.closeErr
}

type brokerSourceReaderFake struct {
	*bytes.Reader
	providerBytes int64
}

func (reader *brokerSourceReaderFake) Read(payload []byte) (int, error) {
	count, err := reader.Reader.Read(payload)
	reader.providerBytes += int64(count)
	return count, err
}

func (*brokerSourceReaderFake) Close() error { return nil }

func (reader *brokerSourceReaderFake) ProviderBytes() int64 { return reader.providerBytes }

type brokerCloseProbeSourceSession struct {
	reader *brokerCloseProbeReader
}

func (*brokerCloseProbeSourceSession) Stat() SourceStat { return SourceStat{} }

func (*brokerCloseProbeSourceSession) Capabilities() SourceCapabilities {
	return SourceCapabilities{}
}

func (session *brokerCloseProbeSourceSession) Reader() SourceReader { return session.reader }

func (*brokerCloseProbeSourceSession) Revalidate(context.Context) error { return nil }

func (session *brokerCloseProbeSourceSession) Close() error { return session.reader.Close() }

type brokerCloseProbeReader struct {
	providerBytes   int64
	closeProbeBytes int64
	closeErr        error
}

func (*brokerCloseProbeReader) Read([]byte) (int, error) { return 0, io.EOF }

func (reader *brokerCloseProbeReader) Close() error {
	reader.providerBytes += reader.closeProbeBytes
	return reader.closeErr
}

func (reader *brokerCloseProbeReader) ProviderBytes() int64 { return reader.providerBytes }

type blockingBrokerSourceReader struct {
	ctx       context.Context
	started   chan struct{}
	canceled  chan struct{}
	didStart  bool
	didCancel bool
}

func (reader *blockingBrokerSourceReader) Read([]byte) (int, error) {
	if !reader.didStart {
		reader.didStart = true
		close(reader.started)
	}
	<-reader.ctx.Done()
	if !reader.didCancel {
		reader.didCancel = true
		close(reader.canceled)
	}
	return 0, reader.ctx.Err()
}

func (*blockingBrokerSourceReader) Close() error { return nil }

func (*blockingBrokerSourceReader) ProviderBytes() int64 { return 0 }

type brokerAuditFake struct {
	mu     sync.Mutex
	inputs []backupasset.AuditEventInput
	err    error
	order  *[]string
}

type brokerRecentCall struct {
	actor   DeliveryActor
	ref     backupasset.AssetRef
	context brokerCleanupContextSnapshot
}

type brokerRecentRecorder struct {
	mu    sync.Mutex
	calls []brokerRecentCall
	err   error
}

func (recorder *brokerRecentRecorder) record(ctx context.Context, actor DeliveryActor, ref backupasset.AssetRef) error {
	deadline, hasDeadline := ctx.Deadline()
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	recorder.calls = append(recorder.calls, brokerRecentCall{
		actor: actor, ref: ref,
		context: brokerCleanupContextSnapshot{hasDeadline: hasDeadline, deadline: deadline, err: ctx.Err()},
	})
	return recorder.err
}

func (recorder *brokerRecentRecorder) snapshot() []brokerRecentCall {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	return append([]brokerRecentCall(nil), recorder.calls...)
}

func (recorder *brokerRecentRecorder) setError(err error) {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	recorder.err = err
}

type brokerCleanupContextSnapshot struct {
	hasDeadline bool
	deadline    time.Time
	err         error
}

type brokerBudgetContextCapture struct {
	BrokerBudget
	mu      sync.Mutex
	context brokerCleanupContextSnapshot
}

func (capture *brokerBudgetContextCapture) Finalize(ctx context.Context, intent FinalizeIntent) (Finalization, error) {
	deadline, hasDeadline := ctx.Deadline()
	capture.mu.Lock()
	capture.context = brokerCleanupContextSnapshot{hasDeadline: hasDeadline, deadline: deadline, err: ctx.Err()}
	capture.mu.Unlock()
	return capture.BrokerBudget.Finalize(ctx, intent)
}

func (capture *brokerBudgetContextCapture) snapshot() brokerCleanupContextSnapshot {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	return capture.context
}

type brokerMetricsSnapshot struct {
	tickets     map[[2]string]int
	reads       map[[2]string]int
	cache       map[string]int
	inFlight    map[string]int
	maxInFlight map[string]int
}

type brokerMetricsFake struct {
	mu           sync.Mutex
	tickets      map[[2]string]int
	reads        map[[2]string]int
	cache        map[string]int
	inFlight     map[string]int
	maxInFlight  map[string]int
	auditBacklog int
	auditRetries int
	reconcileAge time.Duration
}

func newBrokerMetricsFake() *brokerMetricsFake {
	return &brokerMetricsFake{
		tickets: make(map[[2]string]int), reads: make(map[[2]string]int), cache: make(map[string]int),
		inFlight: make(map[string]int), maxInFlight: make(map[string]int),
	}
}

func (fake *brokerMetricsFake) ObserveTicket(action DeliveryAction, outcome MetricOutcome) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.tickets[[2]string{string(action), string(outcome)}]++
}

func (fake *brokerMetricsFake) ObserveRead(action DeliveryAction, outcome MetricOutcome) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.reads[[2]string{string(action), string(outcome)}]++
}

func (fake *brokerMetricsFake) SetInFlight(provider backupasset.ProviderKind, count int) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	key := string(provider)
	fake.inFlight[key] = count
	if count > fake.maxInFlight[key] {
		fake.maxInFlight[key] = count
	}
}

func (*brokerMetricsFake) AddBytes(MetricByteKind, int64) {}
func (*brokerMetricsFake) ObserveReason(MetricReason)     {}

func (fake *brokerMetricsFake) ObserveCache(outcome MetricCacheOutcome) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.cache[string(outcome)]++
}

func (fake *brokerMetricsFake) SetAuditBacklog(count int) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.auditBacklog = count
}

func (fake *brokerMetricsFake) ObserveAuditRetry() {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.auditRetries++
}

func (fake *brokerMetricsFake) SetReconciliationAge(age time.Duration) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.reconcileAge = age
}

func (fake *brokerMetricsFake) auditState() (int, int) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.auditBacklog, fake.auditRetries
}

func (fake *brokerMetricsFake) reconciliationAge() time.Duration {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.reconcileAge
}

func (fake *brokerMetricsFake) ticketCount(action DeliveryAction, outcome MetricOutcome) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.tickets[[2]string{string(action), string(outcome)}]
}

func (fake *brokerMetricsFake) readCount(action DeliveryAction, outcome MetricOutcome) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.reads[[2]string{string(action), string(outcome)}]
}

func (fake *brokerMetricsFake) cacheCount(outcome MetricCacheOutcome) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.cache[string(outcome)]
}

func (fake *brokerMetricsFake) currentInFlight(provider backupasset.ProviderKind) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.inFlight[string(provider)]
}

func (fake *brokerMetricsFake) peakInFlight(provider backupasset.ProviderKind) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.maxInFlight[string(provider)]
}

func (fake *brokerMetricsFake) snapshot() brokerMetricsSnapshot {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return brokerMetricsSnapshot{
		tickets: maps.Clone(fake.tickets), reads: maps.Clone(fake.reads), cache: maps.Clone(fake.cache),
		inFlight: maps.Clone(fake.inFlight), maxInFlight: maps.Clone(fake.maxInFlight),
	}
}

func (fake *brokerAuditFake) Write(_ context.Context, input backupasset.AuditEventInput) error {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	*fake.order = append(*fake.order, "audit")
	fake.inputs = append(fake.inputs, input)
	return fake.err
}

func (*brokerAuditFake) BacklogAvailable(context.Context) error { return nil }

func testBrokerConfig() BrokerConfig {
	return BrokerConfig{
		TicketTimeout: 5 * time.Second, PreviewTTL: 2 * time.Minute, MediaTTL: 15 * time.Minute,
		IdleTTL: time.Minute, WriteIdleTimeout: 30 * time.Second, LeaseHeartbeat: time.Minute,
		MaxBytesPerRequest: 1 << 20, MaxCumulativeBytes: 4 << 20,
		MaxRequests: 100, MaxInFlight: 2,
		Classification: ClassificationConfig{ScanBytes: 4 << 10},
		Renderer: RendererConfig{
			TextBytes: 1 << 10, HexBytes: 1 << 10, RasterMaxPixels: 1 << 20,
			PDFMaxBytes: 1 << 20, MediaMaxBytes: 1 << 20,
		},
	}
}

func assertBrokerGrantCount(t *testing.T, db *gorm.DB, want int64) {
	t.Helper()
	var count int64
	if err := db.Model(&model.BackupAssetDeliveryGrant{}).Count(&count).Error; err != nil || count != want {
		t.Fatalf("grant count=%d want=%d err=%v", count, want, err)
	}
}

func stringifyAuditInput(input backupasset.AuditEventInput) string {
	return strings.Join([]string{
		input.Actor.Username, input.Actor.Role, string(input.Action), string(input.Outcome),
		input.RepositoryID, input.RecoveryPointID, input.EntryID, input.GrantID,
	}, "|")
}
