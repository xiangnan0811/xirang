package content

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"xirang/backend/internal/auth"
	"xirang/backend/internal/model"
)

func TestPNGPreviewEvidenceRequiresExactLiveNativeGrant(t *testing.T) {
	h := newBrokerTestHarness(t)
	h.asset.MediaType = ""
	h.asset.MutableRsync = true
	req := h.issueRequest()
	if _, err := h.broker.PNGSourceDigest(context.Background(), req.Actor, req.Session, *h.asset); err == nil {
		t.Fatal("evidence without grant")
	}
	ticket, err := h.broker.Issue(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.broker.PNGSourceDigest(context.Background(), req.Actor, req.Session, *h.asset); err == nil {
		t.Fatal("digest accepted before complete GET")
	}
	err = h.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: h.material.DeliveryID, Method: http.MethodGet, RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	if err != nil {
		t.Fatal(err)
	}
	if digest, err := h.broker.PNGSourceDigest(context.Background(), req.Actor, req.Session, *h.asset); err != nil || digest != sha256.Sum256(h.source.payload) {
		t.Fatalf("native digest=%x err=%v", digest, err)
	}
	before := h.source.openCalls
	if digest, err := h.broker.PNGReceipt(t.Context(), req.Actor, req.Session, *h.asset); err != nil || digest != sha256.Sum256(h.source.payload) || h.source.openCalls != before {
		t.Fatalf("state lookup reopened source or lost authorization: %v", err)
	}
	otherSession := req.Session
	otherSession.JTI = strings.Repeat("a", 32)
	if _, err := h.broker.PNGSourceDigest(context.Background(), req.Actor, otherSession, *h.asset); err == nil {
		t.Fatal("accepted another session")
	}
	changed := *h.asset
	changed.EntryFingerprint = "changed"
	if _, err := h.broker.PNGSourceDigest(context.Background(), req.Actor, req.Session, changed); err == nil {
		t.Fatal("accepted another fingerprint")
	}
	h.source.payload = bytes.Repeat([]byte("x"), len(h.source.payload))
	if _, err := h.broker.PNGSourceDigest(context.Background(), req.Actor, req.Session, *h.asset); err == nil {
		t.Fatal("accepted changed non-PNG bytes")
	}
}

func pngDerivedHarness(t *testing.T) (*brokerTestHarness, *brokerDerivedResolverFake, IssueRequest) {
	t.Helper()
	h := newBrokerTestHarness(t)
	h.asset.MediaType = ""
	h.asset.MutableRsync = true
	payload := encodeRasterForTest(t, "png", 1, 1)
	derived := &brokerDerivedResolverFake{payload: payload, binding: DerivedRepresentation{
		artifactID: strings.Repeat("1", 32), artifactSetID: strings.Repeat("2", 32), blobID: strings.Repeat("3", 32),
		setCompleteness: "complete", Ref: h.asset.Ref, CatalogGenerationID: h.asset.CatalogGenerationID,
		SourceFingerprint: h.asset.SourceFingerprint, SecurityPolicyRevision: "security-policy-v1",
		Provider: h.asset.Provider, Renderer: RendererSafeRaster, Profile: ProfileRasterV1,
		Role: "thumbnail", MediaType: "image/png", Size: int64(len(payload)),
		EntryFingerprint: strings.Repeat("4", 64), Completeness: "complete",
	}}
	bindBrokerDerivedTestSourceIdentity(&derived.binding, *h.asset)
	derived.binding.intent = derivedIntentImageThumbnail
	contract, _ := derivedContractForIntent(derived.binding.intent)
	derived.binding.capability, derived.binding.capabilitySchema = contract.capability, contract.capabilitySchema
	derived.binding.outputProfile, derived.binding.ordinal = contract.outputProfile, contract.ordinal
	derived.binding.mutablePNG = true
	h.broker.derived = derived
	h.broker.securityPolicyRevision = func(context.Context) (string, error) { return "security-policy-v1", nil }
	req := h.issueRequest()
	req.RequireDerived = true
	return h, derived, req
}

func TestPNGDerivedUsesOneStreamForDigestAndClassification(t *testing.T) {
	h, derived, request := pngDerivedHarness(t)
	original := bytes.Clone(h.source.payload)
	changed := bytes.Clone(original)
	copy(changed[33:], []byte("password = FAKE_SECRET_FOR_TEST"))
	expected := sha256.Sum256(original)
	var got [][32]byte
	h.broker.SetPNGDeliveryCheck(func(_ context.Context, _ AuthorizedAsset, digest [32]byte) (string, error) {
		got = append(got, digest)
		if len(got) == 1 {
			h.source.payload = changed
		}
		if digest != expected {
			return "", ErrContentSourceUnavailable
		}
		return derived.binding.artifactID, nil
	})
	ticket, err := h.broker.Issue(context.Background(), request)
	if err != nil || ticket.Descriptor.Classification != ClassificationNonSecret {
		t.Fatalf("issue classification=%s err=%v", ticket.Descriptor.Classification, err)
	}
	err = h.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: h.material.DeliveryID, Method: http.MethodGet, RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	if !errors.Is(err, ErrContentNotFound) || len(got) != 2 || got[1] != sha256.Sum256(changed) {
		t.Fatalf("changed source error=%v callback digests=%x", err, got)
	}
	var row model.BackupAssetDeliveryRequest
	if err := h.db.Where("grant_id = ? AND method = ?", h.material.GrantID, http.MethodGet).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.State != string(RequestFailed) || row.ProviderBytes != h.asset.Size || row.ResponseBytes != 0 {
		t.Fatalf("changed source state=%s provider=%d response=%d", row.State, row.ProviderBytes, row.ResponseBytes)
	}
}

func TestPNGDerivedReservesBeforeOriginalRead(t *testing.T) {
	h, derived, request := pngDerivedHarness(t)
	h.broker.SetPNGDeliveryCheck(func(_ context.Context, _ AuthorizedAsset, digest [32]byte) (string, error) {
		if digest != sha256.Sum256(h.source.payload) {
			return "", ErrContentSourceUnavailable
		}
		return derived.binding.artifactID, nil
	})
	ticket, err := h.broker.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	gateway := GatewayRequest{DeliveryID: h.material.DeliveryID, Method: http.MethodHead, RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value}
	baseline := h.source.openCalls
	if err := h.broker.Serve(context.Background(), gateway, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}); err != nil || h.source.openCalls != baseline {
		t.Fatalf("HEAD err=%v original opens=%d", err, h.source.openCalls-baseline)
	}
	gateway.Method, gateway.RangeHeaders = http.MethodGet, []string{"bytes=bad"}
	if err := h.broker.Serve(context.Background(), gateway, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}); err != nil || h.source.openCalls != baseline {
		t.Fatalf("invalid range err=%v original opens=%d", err, h.source.openCalls-baseline)
	}
	gateway.RangeHeaders = nil
	if err := h.db.Model(&model.BackupAssetDeliveryGrant{}).Where("id = ?", h.material.GrantID).Update("max_bytes_per_request", h.asset.Size).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.broker.Serve(context.Background(), gateway, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}); !errors.Is(err, ErrContentBudgetExceeded) || h.source.openCalls != baseline {
		t.Fatalf("budget rejection err=%v original opens=%d", err, h.source.openCalls-baseline)
	}
	var deniedCount int64
	if err := h.db.Model(&model.BackupAssetDeliveryRequest{}).Where("grant_id = ? AND method = ? AND state = ?", h.material.GrantID, http.MethodGet, RequestReserved).Count(&deniedCount).Error; err != nil || deniedCount != 0 {
		t.Fatalf("denied reservation count=%d err=%v", deniedCount, err)
	}
	if err := h.db.Model(&model.BackupAssetDeliveryGrant{}).Where("id = ?", h.material.GrantID).Update("max_bytes_per_request", testBrokerConfig().MaxBytesPerRequest).Error; err != nil {
		t.Fatal(err)
	}
	h.source.onOpen = func(SourceRequest) {
		var count int64
		if err := h.db.Model(&model.BackupAssetDeliveryRequest{}).Where("grant_id = ? AND state = ?", h.material.GrantID, RequestReserved).Count(&count).Error; err != nil || count != 1 {
			t.Errorf("reservation at original open count=%d err=%v", count, err)
		}
		h.broker.mu.Lock()
		active := len(h.broker.reads[h.material.GrantID])
		h.broker.mu.Unlock()
		if active != 1 {
			t.Errorf("registered reads at original open=%d", active)
		}
	}
	response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := h.broker.Serve(context.Background(), gateway, response); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), derived.payload) {
		t.Fatalf("GET status=%d response bytes=%d", response.Code, response.Body.Len())
	}
	var row model.BackupAssetDeliveryRequest
	if err := h.db.Where("grant_id = ? AND state = ? AND method = ?", h.material.GrantID, RequestSucceeded, http.MethodGet).Order("created_at DESC").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.ProviderBytes != h.asset.Size || row.ResponseBytes != int64(response.Body.Len()) || row.ReservedBytes < h.asset.Size+1 || row.ReservedBytes <= int64(len(derived.payload)) {
		t.Fatalf("provider=%d response=%d reserved=%d", row.ProviderBytes, row.ResponseBytes, row.ReservedBytes)
	}
}

type pngCloseGateResolver struct {
	SourceResolver
	started  chan struct{}
	release  chan struct{}
	closeErr error
}

func (resolver *pngCloseGateResolver) OpenContentSource(ctx context.Context, request SourceRequest) (SourceSession, error) {
	source, err := resolver.SourceResolver.OpenContentSource(ctx, request)
	if err != nil || request.Mode != SourceModeSequential {
		return source, err
	}
	return &pngCloseGateSession{SourceSession: source, resolver: resolver}, nil
}

type pngCloseGateSession struct {
	SourceSession
	resolver *pngCloseGateResolver
}

func (session *pngCloseGateSession) Close() error {
	close(session.resolver.started)
	<-session.resolver.release
	return errors.Join(session.SourceSession.Close(), session.resolver.closeErr)
}

type pngConcurrentWriter struct {
	mu        sync.Mutex
	header    http.Header
	body      bytes.Buffer
	shortLast bool
}

func (writer *pngConcurrentWriter) Header() http.Header       { return writer.header }
func (*pngConcurrentWriter) WriteHeader(int)                  {}
func (*pngConcurrentWriter) SetWriteDeadline(time.Time) error { return nil }
func (writer *pngConcurrentWriter) Write(p []byte) (int, error) {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	if writer.shortLast && len(p) == 1 {
		return 0, nil
	}
	return writer.body.Write(p)
}
func (writer *pngConcurrentWriter) length() int {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	return writer.body.Len()
}

func TestPNGNativeFinalByteWaitsForSourceClose(t *testing.T) {
	for _, mode := range []string{"success", "canceled", "canceled close", "close failure", "short write"} {
		t.Run(mode, func(t *testing.T) {
			h := newBrokerTestHarness(t)
			h.asset.MediaType = ""
			h.asset.MutableRsync = true
			req := h.issueRequest()
			ticket, err := h.broker.Issue(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			gate := &pngCloseGateResolver{SourceResolver: h.source, started: make(chan struct{}), release: make(chan struct{})}
			switch mode {
			case "close failure":
				gate.closeErr = errors.New("source close failed")
			case "canceled close":
				gate.closeErr = context.Canceled
			}
			h.broker.source = gate
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			writer := &pngConcurrentWriter{header: make(http.Header), shortLast: mode == "short write"}
			result := make(chan error, 1)
			go func() {
				result <- h.broker.Serve(ctx, GatewayRequest{
					DeliveryID: h.material.DeliveryID, Method: http.MethodGet, RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
				}, writer)
			}()
			<-gate.started
			if got, want := writer.length(), len(h.source.payload)-1; got != want {
				t.Errorf("bytes before close=%d want=%d", got, want)
			}
			if mode == "canceled" || mode == "canceled close" {
				cancel()
			}
			close(gate.release)
			err = <-result
			if mode == "success" {
				if err != nil || writer.length() != len(h.source.payload) {
					t.Fatalf("success err=%v bytes=%d", err, writer.length())
				}
			} else if err == nil || writer.length() != len(h.source.payload)-1 {
				t.Fatalf("%s err=%v bytes=%d", mode, err, writer.length())
			}
			if mode == "short write" && !errors.Is(err, io.ErrShortWrite) {
				t.Fatalf("short write error=%v", err)
			}
			h.broker.mu.Lock()
			_, hasDigest := h.broker.pngDigests[h.material.GrantID]
			h.broker.mu.Unlock()
			if hasDigest != (mode == "success") {
				t.Fatalf("digest exists=%v mode=%s", hasDigest, mode)
			}
			var row model.BackupAssetDeliveryRequest
			if err := h.db.Where("grant_id = ? AND method = ?", h.material.GrantID, http.MethodGet).First(&row).Error; err != nil {
				t.Fatal(err)
			}
			if mode == "canceled" || mode == "canceled close" {
				if row.State != string(RequestCanceled) || row.HTTPStatus != 499 {
					t.Fatalf("canceled ledger state=%s status=%d", row.State, row.HTTPStatus)
				}
			}
			if row.ResponseBytes != int64(writer.length()) {
				t.Fatalf("response ledger=%d actual=%d", row.ResponseBytes, writer.length())
			}
		})
	}
}

func TestPNGRequiredDerivedNeverFallsBack(t *testing.T) {
	h := newBrokerTestHarness(t)
	request := h.issueRequest()
	request.RequireDerived = true
	if _, err := h.broker.Issue(context.Background(), request); !errors.Is(err, ErrContentSourceUnavailable) {
		t.Fatalf("missing derived resolver error=%v", err)
	}
	if h.source.openCalls != 0 {
		t.Fatalf("required derived preview opened original source %d times", h.source.openCalls)
	}
	request.Renderer, request.Profile = RendererPlainText, ProfileTextV2
	if _, err := h.broker.Issue(context.Background(), request); !errors.Is(err, ErrInvalidDeliveryProduct) {
		t.Fatalf("invalid required-derived product error=%v", err)
	}
}

func TestPNGRequiredDerivedChecksArtifactAndSourceClassification(t *testing.T) {
	h := newBrokerTestHarness(t)
	h.asset.MediaType = ""
	h.asset.MutableRsync = true
	h.asset.Path = "/.ssh/private.png"
	payload := encodeRasterForTest(t, "png", 1, 1)
	derived := &brokerDerivedResolverFake{payload: payload, binding: DerivedRepresentation{
		artifactID: strings.Repeat("1", 32), artifactSetID: strings.Repeat("2", 32), blobID: strings.Repeat("3", 32),
		setCompleteness: "complete", Ref: h.asset.Ref, CatalogGenerationID: h.asset.CatalogGenerationID,
		SourceFingerprint: h.asset.SourceFingerprint, SecurityPolicyRevision: "security-policy-v1",
		Provider: h.asset.Provider, Renderer: RendererSafeRaster, Profile: ProfileRasterV1,
		Role: "thumbnail", MediaType: "image/png", Size: int64(len(payload)),
		EntryFingerprint: strings.Repeat("4", 64), Completeness: "complete",
	}}
	bindBrokerDerivedTestSourceIdentity(&derived.binding, *h.asset)
	derived.binding.intent = derivedIntentImageThumbnail
	contract, _ := derivedContractForIntent(derived.binding.intent)
	derived.binding.capability, derived.binding.capabilitySchema = contract.capability, contract.capabilitySchema
	derived.binding.outputProfile, derived.binding.ordinal = contract.outputProfile, contract.ordinal
	derived.binding.mutablePNG = true
	h.broker.derived = derived
	h.broker.securityPolicyRevision = func(context.Context) (string, error) { return "security-policy-v1", nil }
	req := h.adminIssueRequest()
	req.RequireDerived = true
	if _, err := h.broker.Issue(context.Background(), req); !errors.Is(err, ErrContentSourceUnavailable) {
		t.Fatalf("missing check error=%v", err)
	}
	id := derived.binding.artifactID
	h.broker.SetPNGDeliveryCheck(func(context.Context, AuthorizedAsset, [32]byte) (string, error) { return id, nil })
	if _, err := h.broker.Issue(context.Background(), req); !errors.Is(err, ErrSecretRevealRequired) {
		t.Fatalf("secret source without proof error=%v", err)
	}
	req.Proof = &StepUpProof{Action: auth.StepUpActionAssetSecretReveal, ID: strings.Repeat("e", 32), ExpiresAt: h.now.Add(10 * time.Minute)}
	ticket, err := h.broker.Issue(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Descriptor.Classification != ClassificationSecret {
		t.Fatalf("derived classification=%q", ticket.Descriptor.Classification)
	}
	response := &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	err = h.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: h.material.DeliveryID, Method: http.MethodGet, RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, response)
	if err != nil || response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), payload) {
		t.Fatalf("thumbnail GET status=%d body=%x error=%v", response.Code, response.Body.Bytes(), err)
	}
	id = strings.Repeat("5", 32)
	err = h.broker.Serve(context.Background(), GatewayRequest{
		DeliveryID: h.material.DeliveryID, Method: http.MethodGet, RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
	}, &brokerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()})
	if !errors.Is(err, ErrContentNotFound) {
		t.Fatalf("changed artifact read error=%v", err)
	}
}
