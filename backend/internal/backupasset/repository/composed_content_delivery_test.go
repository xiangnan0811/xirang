package repository

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

func TestImmutableRsyncValidationErrorClassification(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want error
	}{
		{"drift", &provider.CapabilityError{Reason: backupasset.CapabilityReason{Code: backupasset.CapabilityMutableSourceChanged}}, backupasset.ErrConflict},
		{"unavailable", &provider.CapabilityError{Reason: backupasset.CapabilityReason{Code: backupasset.CapabilityProviderUnavailable}}, backupasset.ErrCapabilityUnavailable},
		{"canceled", context.Canceled, context.Canceled},
		{"deadline", context.DeadlineExceeded, context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := immutableRsyncValidationError(context.Background(), test.err); !errors.Is(err, test.want) {
				t.Fatalf("classification=%v want %v", err, test.want)
			}
		})
	}
}

// checkComposedContentDelivery uses the published and indexed point created by
// the history fixture, with real Repository reads, leases, and delivery ledger.
func checkComposedContentDelivery(t *testing.T, ctx context.Context, db *gorm.DB, service *Service, lease *backupasset.LeaseService, point model.RecoveryPoint, generation model.CatalogGeneration, entry model.CatalogEntry, userID uint, want, pointRoot string) {
	t.Helper()
	asset := content.AuthorizedAsset{
		Ref:                 backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: entry.EntryID},
		CatalogGenerationID: generation.ID, RepositoryID: point.RepositoryID,
		Provider: backupasset.ProviderRsync, ProviderCapabilityRevision: int64(point.CapabilityRevision),
		SourceFingerprint: point.SourceFingerprint, EntryFingerprint: entry.Fingerprint,
		FingerprintStrength: entry.FingerprintStrength, Size: entry.Size, ModifiedAt: entry.ModifiedAt,
		MediaType: entry.MimeType, Path: "/files/payload.txt", Name: entry.Name,
	}
	request := content.SourceRequest{
		Ref: asset.Ref, CatalogGenerationID: generation.ID, ExpectedSource: point.SourceFingerprint,
		ExpectedEntry: entry.Fingerprint, Mode: content.SourceModeSequential, MaxBytes: entry.Size,
	}
	t.Run("exact content and range", func(t *testing.T) {
		session, err := service.OpenContentSource(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(session.Reader())
		closeErr := session.Close()
		if readErr != nil || closeErr != nil || string(body) != want {
			t.Fatalf("exact content=%q read=%v close=%v", body, readErr, closeErr)
		}
		ranged := request
		ranged.Mode = content.SourceModeRange
		ranged.MaxBytes = 3
		ranged.Range = &content.ResolvedRange{Offset: 1, Length: 3}
		session, err = service.OpenContentSource(ctx, ranged)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr = io.ReadAll(session.Reader())
		closeErr = session.Close()
		if readErr != nil || closeErr != nil || string(body) != want[1:4] {
			t.Fatalf("range=%q read=%v close=%v", body, readErr, closeErr)
		}
	})
	t.Run("physical drift is conflict", func(t *testing.T) {
		session, err := service.OpenContentSource(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(pointRoot, "tree", "files", "payload.txt")
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.WriteFile(path, body, info.Mode()); err != nil {
				t.Error(err)
			}
			if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Error(err)
			}
		}()
		changed := append([]byte(nil), body...)
		changed[0] ^= 1
		if err := os.WriteFile(path, changed, info.Mode()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		if err := session.Revalidate(ctx); !errors.Is(err, backupasset.ErrConflict) {
			t.Errorf("revalidate drift: %v", err)
		}
		if err := session.Close(); !errors.Is(err, backupasset.ErrConflict) {
			t.Errorf("close drift: %v", err)
		}
	})
	t.Run("filesystem drift during final durable validation", func(t *testing.T) {
		session, err := service.OpenContentSource(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(session.Reader()); err != nil {
			_ = session.Close()
			t.Fatal(err)
		}
		path := filepath.Join(pointRoot, "tree", "files", "sibling.bin")
		original, err := os.ReadFile(path)
		if err != nil {
			_ = session.Close()
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			_ = session.Close()
			t.Fatal(err)
		}
		defer func() {
			if err := os.WriteFile(path, original, info.Mode()); err != nil {
				t.Error(err)
			} else if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Error(err)
			}
		}()
		changed := append([]byte(nil), original...)
		changed[0] ^= 1
		fired := false
		var mutationErr error
		callback := "test:composed-content-final-durable-drift"
		if err := db.Callback().Query().After("gorm:after_query").Register(callback, func(tx *gorm.DB) {
			if fired || tx.Statement == nil || tx.Statement.Table != (model.RecoveryPointManifest{}).TableName() {
				return
			}
			fired = true
			mutationErr = os.WriteFile(path, changed, info.Mode())
			if mutationErr == nil {
				mutationErr = os.Chtimes(path, info.ModTime(), info.ModTime())
			}
		}); err != nil {
			_ = session.Close()
			t.Fatal(err)
		}
		err = session.Close()
		if removeErr := db.Callback().Query().Remove(callback); removeErr != nil {
			t.Error(removeErr)
		}
		if !fired || mutationErr != nil || !errors.Is(err, backupasset.ErrConflict) {
			t.Fatalf("final drift: fired=%v mutation=%v close=%v", fired, mutationErr, err)
		}
	})

	t.Run("cancellation reaches explicit validation and final proof", func(t *testing.T) {
		live, cancel := context.WithCancel(ctx)
		session, err := service.OpenContentSource(live, request)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		caller, cancelCaller := context.WithCancel(context.Background())
		cancelCaller()
		if err := session.Revalidate(caller); !errors.Is(err, context.Canceled) {
			t.Errorf("caller cancellation: %v", err)
		}
		expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancelExpired()
		if err := session.Revalidate(expired); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("caller deadline: %v", err)
		}
		cancel()
		if err := session.Revalidate(context.WithoutCancel(live)); !errors.Is(err, context.Canceled) {
			t.Errorf("detached revalidate after cancellation: %v", err)
		}
		if err := session.Close(); !errors.Is(err, context.Canceled) {
			t.Fatalf("close after cancellation: %v", err)
		}
	})
	budget, err := content.NewBudgetService(content.BudgetDependencies{
		DB: db, Now: time.Now,
		Limits: func(context.Context) (content.BudgetLimits, error) {
			limits := content.BudgetScopeLimits{WindowBytes: 1 << 20, WindowRequests: 100, MaxInFlight: 10}
			return content.BudgetLimits{Window: time.Minute, Global: limits, Provider: limits, User: limits}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	recent := 0
	broker, err := content.NewBroker(content.BrokerDependencies{
		DB: db, Now: time.Now,
		FeatureEnabled: func(context.Context) (bool, error) { return true, nil },
		Authorize:      composedDeliveryAuthorizer{asset: asset}, Session: composedDeliverySessionValidator{},
		Lease: lease, Source: service, Audit: composedDeliveryAudit{}, Budget: budget,
		RecordRecent: func(_ context.Context, actor content.DeliveryActor, ref backupasset.AssetRef) error {
			if actor.UserID != userID || ref != asset.Ref {
				t.Errorf("unexpected recent delivery: actor=%+v ref=%+v", actor, ref)
			}
			recent++
			return nil
		},
		Config: func(context.Context) (content.BrokerConfig, error) {
			return content.BrokerConfig{
				TicketTimeout: 20 * time.Second, PreviewTTL: 2 * time.Minute, MediaTTL: 15 * time.Minute,
				IdleTTL: time.Minute, WriteIdleTimeout: 30 * time.Second, LeaseHeartbeat: time.Minute,
				MaxBytesPerRequest: 1 << 20, MaxCumulativeBytes: 4 << 20, MaxRequests: 100, MaxInFlight: 2,
				Classification: content.ClassificationConfig{ScanBytes: 4 << 10},
				Renderer:       content.RendererConfig{TextBytes: 512, HexBytes: 512, RasterMaxPixels: 1 << 20, PDFMaxBytes: 1 << 20, MediaMaxBytes: 1 << 20},
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := broker.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown content broker: %v", err)
		}
	}()

	for _, test := range []struct {
		name   string
		mutate string
	}{
		{name: "successful"},
		{name: "selected file changed during delivery", mutate: filepath.Join(pointRoot, "tree", "files", "payload.txt")},
		{name: "unrelated sibling changed during delivery", mutate: filepath.Join(pointRoot, "tree", "files", "sibling.bin")},
	} {
		t.Run(test.name, func(t *testing.T) {
			ticket, err := broker.Issue(ctx, content.IssueRequest{
				Actor:   content.DeliveryActor{UserID: userID, Username: "composed-history-owner", Role: "admin"},
				Session: content.DeliverySession{JTI: strings.Repeat("f", 32), UserID: userID, Role: "admin", TokenVersion: 1, ExpiresAt: time.Now().Add(time.Hour)},
				Ref:     asset.Ref, Action: content.DeliveryPreview, PreviewIntent: content.PreviewIntentSafePreviewV1,
			})
			if err != nil {
				t.Fatalf("issue safe preview: %v", err)
			}
			if ticket.Cookie == nil || ticket.Descriptor.Renderer != content.RendererPlainText || ticket.Descriptor.Profile != content.ProfileTextV2 || ticket.Descriptor.ContentLength != int64(len(want)) || ticket.Descriptor.Truncated {
				t.Fatalf("unexpected preview ticket: %+v", ticket.Descriptor)
			}
			deliveryID := filepath.Base(ticket.Cookie.Path)
			var grant model.BackupAssetDeliveryGrant
			if err := db.Where("delivery_id = ?", deliveryID).First(&grant).Error; err != nil {
				t.Fatal(err)
			}
			writer := &composedDeliveryWriter{ResponseRecorder: httptest.NewRecorder()}
			if test.mutate != "" {
				original, err := os.ReadFile(test.mutate)
				if err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(test.mutate)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := os.WriteFile(test.mutate, original, 0600); err != nil {
						t.Error(err)
					} else if err := os.Chtimes(test.mutate, info.ModTime(), info.ModTime()); err != nil {
						t.Error(err)
					}
				}()
				changed := append([]byte(nil), original...)
				changed[0] ^= 1
				writer.afterWrite = func() error {
					if err := os.WriteFile(test.mutate, changed, 0600); err != nil {
						return err
					}
					return os.Chtimes(test.mutate, info.ModTime(), info.ModTime())
				}
			}
			err = broker.Serve(ctx, content.GatewayRequest{
				DeliveryID: deliveryID, Method: http.MethodGet,
				RawCookie: ticket.Cookie.Name + "=" + ticket.Cookie.Value,
			}, writer)
			var request model.BackupAssetDeliveryRequest
			if dbErr := db.Where("grant_id = ?", grant.ID).Take(&request).Error; dbErr != nil {
				t.Fatal(dbErr)
			}
			if test.mutate == "" {
				if err != nil || writer.Code != http.StatusOK || writer.Body.String() != want || request.Method != http.MethodGet || request.State != string(content.RequestSucceeded) || request.HTTPStatus != http.StatusOK || request.ResponseBytes != int64(len(want)) {
					t.Fatalf("successful delivery: err=%v status=%d body=%q request=%+v", err, writer.Code, writer.Body.String(), request)
				}
			} else if !writer.mutated || writer.mutationErr != nil || err == nil || request.State == string(content.RequestSucceeded) {
				t.Fatalf("changed source recorded successful: wrote=%v mutation=%v serve=%v request=%+v", writer.mutated, writer.mutationErr, err, request)
			}
		})
	}
	if recent != 1 {
		t.Errorf("recorded %d recent deliveries, want only the successful GET", recent)
	}
}

type composedDeliveryAuthorizer struct{ asset content.AuthorizedAsset }

func (authorizer composedDeliveryAuthorizer) Authorize(_ context.Context, _ content.DeliveryActor, ref backupasset.AssetRef, _ content.DeliveryAction) (content.AuthorizedAsset, error) {
	if ref != authorizer.asset.Ref {
		return content.AuthorizedAsset{}, backupasset.ErrNotFound
	}
	return authorizer.asset, nil
}

func (composedDeliveryAuthorizer) Reauthorize(context.Context, content.DeliveryActor, content.AuthorizedAsset, content.DeliveryAction) error {
	return nil
}

type composedDeliverySessionValidator struct{}

func (composedDeliverySessionValidator) Validate(context.Context, content.DeliverySession) error {
	return nil
}

type composedDeliveryAudit struct{}

func (composedDeliveryAudit) Write(context.Context, backupasset.AuditEventInput) error { return nil }
func (composedDeliveryAudit) BacklogAvailable(context.Context) error                   { return nil }

type composedDeliveryWriter struct {
	*httptest.ResponseRecorder
	afterWrite  func() error
	mutated     bool
	mutationErr error
}

func (*composedDeliveryWriter) SetWriteDeadline(time.Time) error { return nil }

func (writer *composedDeliveryWriter) Write(p []byte) (int, error) {
	n, err := writer.ResponseRecorder.Write(p)
	if err == nil && writer.afterWrite != nil && !writer.mutated {
		writer.mutated = true
		writer.mutationErr = writer.afterWrite()
		if writer.mutationErr != nil {
			return n, writer.mutationErr
		}
	}
	return n, err
}
