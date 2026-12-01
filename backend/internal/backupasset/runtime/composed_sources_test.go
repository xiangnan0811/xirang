package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/model"
)

func TestComposedSourceReadRevalidatesLiveSessionAfterProvider(t *testing.T) {
	for _, scenario := range []string{"unchanged", "revoked", "revocation unavailable", "expired", "downgraded", "version changed", "user deleted", "provider error after revocation"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Date(2026, 8, 16, 6, 0, 0, 0, time.UTC)
			db := openRuntimeTestDB(t)
			if err := db.AutoMigrate(&model.User{}); err != nil {
				t.Fatal(err)
			}
			user := model.User{ID: 7, Username: "composed-source-admin", PasswordHash: "FAKE_PASSWORD_HASH_FOR_TEST_ONLY", Role: "admin", TokenVersion: 4}
			if err := db.Create(&user).Error; err != nil {
				t.Fatal(err)
			}
			revocations := &runtimeSessionRevocationsFake{}
			validator, err := newRuntimeContentSessionValidator(db, revocations, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			session := content.DeliverySession{JTI: strings.Repeat("a", 32), UserID: user.ID, Role: user.Role, TokenVersion: user.TokenVersion, ExpiresAt: now.Add(time.Minute)}
			checks := 0
			check := func(ctx context.Context) error {
				checks++
				return validator.Validate(ctx, session)
			}
			providerErr := errors.New("provider failure")
			views, err := readComposedSourcesWithChecks(context.Background(), check, func(ctx context.Context, revalidate func(context.Context) error) ([]repository.ComposedSourceView, error) {
				if err := revalidate(ctx); err != nil {
					t.Fatalf("admission revalidation: %v", err)
				}
				switch scenario {
				case "revoked", "provider error after revocation":
					revocations.revoked = true
				case "revocation unavailable":
					revocations.err = errors.New("revocation unavailable")
				case "expired":
					now = session.ExpiresAt
				case "downgraded":
					if err := db.Model(&user).Update("role", "operator").Error; err != nil {
						t.Fatal(err)
					}
				case "version changed":
					if err := db.Model(&user).Update("token_version", user.TokenVersion+1).Error; err != nil {
						t.Fatal(err)
					}
				case "user deleted":
					if err := db.Unscoped().Delete(&user).Error; err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "provider error after revocation" {
					return nil, providerErr
				}
				return []repository.ComposedSourceView{{ID: "files"}}, nil
			})
			if checks != 3 {
				t.Fatalf("checks=%d, want initial, admission and post-provider", checks)
			}
			if scenario == "unchanged" {
				if err != nil || len(views) != 1 || views[0].ID != "files" {
					t.Fatalf("valid session: views=%v err=%v", views, err)
				}
			} else if !errors.Is(err, backupasset.ErrForbidden) || views != nil {
				t.Fatalf("invalid session exposed data: views=%v err=%v", views, err)
			}
		})
	}
}

func TestComposedSourcesRejectsMissingOrMismatchedSession(t *testing.T) {
	point, generation := strings.Repeat("a", 32), strings.Repeat("b", 32)
	actor := content.DeliveryActor{UserID: 7, Role: "admin"}
	session := content.DeliverySession{UserID: 7, Role: "admin"}
	runtime := &Runtime{catalogService: &catalog.Service{}, repository: &repository.Service{}}
	if _, err := runtime.ComposedSources(context.Background(), actor, session, point, generation); !errors.Is(err, backupasset.ErrInvalidState) {
		t.Fatalf("missing validator: %v", err)
	}
	runtime.contentSession = &runtimeContentSessionValidator{}
	for _, candidate := range []content.DeliverySession{{}, {UserID: 8, Role: "admin"}, {UserID: 7, Role: "operator"}} {
		if _, err := runtime.ComposedSources(context.Background(), actor, candidate, point, generation); !errors.Is(err, backupasset.ErrForbidden) {
			t.Fatalf("mismatched session %+v: %v", candidate, err)
		}
	}
}

func TestComposedSourcesRejectsRevokedSessionBeforeCatalog(t *testing.T) {
	now := time.Date(2026, 8, 16, 6, 0, 0, 0, time.UTC)
	db := openRuntimeTestDB(t)
	validator, err := newRuntimeContentSessionValidator(db, &runtimeSessionRevocationsFake{revoked: true}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{catalogService: &catalog.Service{}, repository: &repository.Service{}, contentSession: validator}
	actor := content.DeliveryActor{UserID: 7, Role: "admin"}
	session := content.DeliverySession{JTI: strings.Repeat("c", 32), UserID: actor.UserID, Role: actor.Role, ExpiresAt: now.Add(time.Minute)}
	result, err := runtime.ComposedSources(context.Background(), actor, session, strings.Repeat("a", 32), strings.Repeat("b", 32))
	if !errors.Is(err, backupasset.ErrForbidden) || len(result.Sources) != 0 {
		t.Fatalf("revoked session: result=%+v err=%v", result, err)
	}
}
