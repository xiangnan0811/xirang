package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"xirang/backend/internal/model"
)

func TestGuidedRecoveryProofBindsIntentSessionAndCurrentIdentity(t *testing.T) {
	db := openIdentitySQLiteTestDB(t)
	manager := NewJWTManager("FAKE_JWT_SECRET_FOR_TEST_ONLY", time.Hour)
	user := model.User{Username: "guided-admin", Role: "admin", TokenVersion: 7, TOTPEnabled: true}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	proof, expiry, err := manager.GenerateBoundStepUpToken(user, testStepUpSessionID, digest)
	if err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer func() { _ = tx.Rollback().Error }()
	claims, err := manager.VerifyGuidedRecoveryProof(tx, proof, user.ID, user.Role, user.TokenVersion, testStepUpSessionID, digest)
	if err != nil || claims == nil || claims.StepUpAction != StepUpActionAssetGuidedRecover || claims.StepUpIntentDigest != digest ||
		claims.SessionID != testStepUpSessionID || claims.ID == "" || claims.ExpiresAt == nil || !claims.ExpiresAt.Equal(expiry) {
		t.Fatalf("exact bound proof rejected: claims=%+v err=%v", claims, err)
	}
	if _, err := manager.ParseToken(proof); err == nil {
		t.Fatal("generic token parser accepted guided proof without intent verification")
	}
	if _, _, err := manager.GenerateStepUpToken(user, StepUpActionAssetGuidedRecover, testStepUpSessionID); err == nil {
		t.Fatal("generic step-up signer accepted guided action without intent")
	}
	legacy, _, err := manager.GenerateStepUpToken(user, StepUpActionAssetRecover, testStepUpSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ParseToken(legacy); err != nil {
		t.Fatalf("legacy recovery proof no longer parses: %v", err)
	}

	cases := []struct {
		name    string
		proof   string
		userID  uint
		role    string
		version uint
		session string
		digest  string
	}{
		{"legacy action", legacy, user.ID, "admin", user.TokenVersion, testStepUpSessionID, digest},
		{"other user", proof, user.ID + 1, "admin", user.TokenVersion, testStepUpSessionID, digest},
		{"operator", proof, user.ID, "operator", user.TokenVersion, testStepUpSessionID, digest},
		{"version", proof, user.ID, "admin", user.TokenVersion + 1, testStepUpSessionID, digest},
		{"other session", proof, user.ID, "admin", user.TokenVersion, strings.Repeat("b", 32), digest},
		{"missing session", proof, user.ID, "admin", user.TokenVersion, "", digest},
		{"different intent", proof, user.ID, "admin", user.TokenVersion, testStepUpSessionID, strings.Repeat("b", 64)},
		{"missing intent", proof, user.ID, "admin", user.TokenVersion, testStepUpSessionID, ""},
		{"uppercase intent", proof, user.ID, "admin", user.TokenVersion, testStepUpSessionID, strings.Repeat("A", 64)},
		{"short intent", proof, user.ID, "admin", user.TokenVersion, testStepUpSessionID, strings.Repeat("a", 63)},
		{"invalid intent", proof, user.ID, "admin", user.TokenVersion, testStepUpSessionID, strings.Repeat("a", 63) + "g"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims, err := manager.VerifyGuidedRecoveryProof(tx, tc.proof, tc.userID, tc.role, tc.version, tc.session, tc.digest)
			if claims != nil || !errors.Is(err, ErrGuidedRecoveryProofInvalid) {
				t.Fatalf("mismatched binding accepted: claims=%+v err=%v", claims, err)
			}
		})
	}

	base, err := manager.parseToken(proof, true)
	if err != nil {
		t.Fatal(err)
	}
	invalidClaims := []struct {
		name   string
		mutate func(*Claims)
	}{
		{"missing intent", func(c *Claims) { c.StepUpIntentDigest = "" }},
		{"different intent", func(c *Claims) { c.StepUpIntentDigest = strings.Repeat("b", 64) }},
		{"wrong action", func(c *Claims) { c.StepUpAction = StepUpActionAssetRecover }},
		{"wrong purpose", func(c *Claims) { c.Purpose = Purpose2FAPending }},
		{"noncanonical intent", func(c *Claims) { c.StepUpIntentDigest = strings.Repeat("A", 64) }},
		{"session", func(c *Claims) { c.SessionID = strings.Repeat("b", 32) }},
		{"user", func(c *Claims) { c.UserID++ }},
		{"role", func(c *Claims) { c.Role = "operator" }},
		{"token version", func(c *Claims) { c.TokenVersion++ }},
		{"subject", func(c *Claims) { c.Subject = "999" }},
		{"jti", func(c *Claims) { c.ID = "bad" }},
		{"missing issued at", func(c *Claims) { c.IssuedAt = nil }},
		{"missing expiry", func(c *Claims) { c.ExpiresAt = nil }},
		{"future issued at", func(c *Claims) {
			c.IssuedAt = jwt.NewNumericDate(time.Now().Add(time.Minute))
			c.ExpiresAt = jwt.NewNumericDate(c.IssuedAt.Add(StepUpProofTTL))
		}},
		{"expired", func(c *Claims) {
			c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Second))
			c.IssuedAt = jwt.NewNumericDate(c.ExpiresAt.Add(-StepUpProofTTL))
		}},
		{"wrong ttl", func(c *Claims) { c.ExpiresAt = jwt.NewNumericDate(c.ExpiresAt.Add(time.Minute)) }},
	}
	for _, tc := range invalidClaims {
		t.Run(tc.name, func(t *testing.T) {
			changed := *base
			tc.mutate(&changed)
			invalid, err := jwt.NewWithClaims(jwt.SigningMethodHS256, changed).SignedString(manager.secret)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := manager.VerifyGuidedRecoveryProof(tx, invalid, user.ID, "admin", user.TokenVersion, testStepUpSessionID, digest); got != nil || !errors.Is(err, ErrGuidedRecoveryProofInvalid) {
				t.Fatalf("invalid signed claim accepted: claims=%+v err=%v", got, err)
			}
		})
	}

	for _, change := range []map[string]any{
		{"role": "operator"},
		{"token_version": user.TokenVersion + 1},
		{"totp_enabled": false},
		{"totp_reenrollment_required": true},
	} {
		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Updates(change).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := manager.VerifyGuidedRecoveryProof(tx, proof, user.ID, "admin", user.TokenVersion, testStepUpSessionID, digest); !errors.Is(err, ErrGuidedRecoveryProofInvalid) {
			t.Fatalf("stale current identity accepted after %v: %v", change, err)
		}
		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Updates(map[string]any{"role": "admin", "token_version": user.TokenVersion, "totp_enabled": true, "totp_reenrollment_required": false}).Error; err != nil {
			t.Fatal(err)
		}
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := manager.VerifyGuidedRecoveryProof(tx.WithContext(cancelled), proof, user.ID, "admin", user.TokenVersion, testStepUpSessionID, digest); !errors.Is(err, ErrGuidedRecoveryVerifierUnavailable) {
		t.Fatalf("cancelled database lookup should fail closed: %v", err)
	}
	if err := tx.Create(&model.TokenRevocation{TokenHash: "jti:" + testStepUpSessionID, UserID: user.ID, ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := manager.VerifyGuidedRecoveryProof(tx, proof, user.ID, "admin", user.TokenVersion, testStepUpSessionID, digest); !errors.Is(err, ErrGuidedRecoveryProofInvalid) {
		t.Fatalf("uncommitted session revocation was not observed: %v", err)
	}
	if _, err := manager.VerifyGuidedRecoveryProof(nil, proof, user.ID, "admin", user.TokenVersion, testStepUpSessionID, digest); !errors.Is(err, ErrGuidedRecoveryVerifierUnavailable) {
		t.Fatalf("missing DB must fail closed: %v", err)
	}
}

func TestStepUpIntentClaimCannotAppearOnOtherPurposes(t *testing.T) {
	manager := NewJWTManager("FAKE_JWT_SECRET_FOR_TEST_ONLY", time.Hour)
	now := time.Now().UTC()
	for _, purpose := range []string{"", Purpose2FAPending, PurposeRecoveryEnrollment, PurposeStepUp} {
		for _, value := range []any{nil, "", strings.Repeat("a", 64)} {
			name := fmt.Sprintf("purpose=%s/value=%v", purpose, value)
			t.Run(name, func(t *testing.T) {
				claims := jwt.MapClaims{"uid": 7, "sub": "7", "role": "admin", "purpose": purpose, "step_up_action": string(StepUpActionAssetRecover), "step_up_intent_digest": value, "exp": now.Add(time.Minute).Unix()}
				token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(manager.secret)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := manager.ParseToken(token); err == nil {
					t.Fatal("intent claim accepted outside guided step-up")
				}
			})
		}
	}
}

func TestGenerateBoundStepUpTokenRejectsInvalidBindings(t *testing.T) {
	manager := NewJWTManager("FAKE_JWT_SECRET_FOR_TEST_ONLY", time.Hour)
	user := model.User{ID: 1, Username: "admin", Role: "admin", TokenVersion: 1, TOTPEnabled: true}
	digest := strings.Repeat("a", 64)
	for _, tc := range []struct {
		user            model.User
		session, digest string
	}{
		{user, "", digest},
		{user, strings.Repeat("A", 32), digest},
		{user, testStepUpSessionID, ""},
		{user, testStepUpSessionID, strings.Repeat("A", 64)},
		{model.User{ID: 1, Role: "operator", TOTPEnabled: true}, testStepUpSessionID, digest},
		{model.User{ID: 1, Role: "admin"}, testStepUpSessionID, digest},
		{model.User{ID: 1, Role: "admin", TOTPEnabled: true, TOTPReenrollmentRequired: true}, testStepUpSessionID, digest},
	} {
		if _, _, err := manager.GenerateBoundStepUpToken(tc.user, tc.session, tc.digest); err == nil {
			t.Fatal("invalid bound token input accepted")
		}
	}
}
