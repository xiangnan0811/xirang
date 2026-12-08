package auth

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"xirang/backend/internal/model"
)

var (
	ErrGuidedRecoveryProofInvalid        = errors.New("guided recovery proof invalid")
	ErrGuidedRecoveryVerifierUnavailable = errors.New("guided recovery proof verifier unavailable")
)

// IsValidStepUpIntentDigest accepts only the canonical SHA-256 hex form.
func IsValidStepUpIntentDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	for _, char := range digest {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

// VerifyGuidedRecoveryProof validates a guided proof against the trusted current
// session and intent, checking current user and revocation state through db.
// The caller supplies its transaction and owns identity locking, session expiry,
// and atomic one-use proof consumption along with queue creation.
func (m *JWTManager) VerifyGuidedRecoveryProof(db *gorm.DB, proof string, userID uint, role string, tokenVersion uint, sessionID string, intentDigest string) (*Claims, error) {
	if m == nil || db == nil {
		return nil, ErrGuidedRecoveryVerifierUnavailable
	}
	if userID == 0 || role != "admin" || !lowerHexID(sessionID) || !IsValidStepUpIntentDigest(intentDigest) {
		return nil, ErrGuidedRecoveryProofInvalid
	}
	claims, err := m.parseToken(strings.TrimSpace(proof), true)
	if err != nil {
		return nil, ErrGuidedRecoveryProofInvalid
	}
	now := time.Now().UTC()
	if claims.Purpose != PurposeStepUp || claims.StepUpAction != StepUpActionAssetGuidedRecover ||
		claims.StepUpIntentDigest != intentDigest || claims.SessionID != sessionID ||
		claims.UserID != userID || claims.Subject != strconv.FormatUint(uint64(userID), 10) ||
		claims.Role != role || claims.TokenVersion != tokenVersion || !lowerHexID(claims.ID) ||
		claims.IssuedAt == nil || claims.ExpiresAt == nil || claims.IssuedAt.After(now) ||
		!claims.ExpiresAt.After(now) || claims.ExpiresAt.Sub(claims.IssuedAt.Time) != StepUpProofTTLForAction(StepUpActionAssetGuidedRecover) {
		return nil, ErrGuidedRecoveryProofInvalid
	}
	revoked, err := m.IsSessionRevokedWithDB(db.Statement.Context, db, sessionID)
	if err != nil {
		return nil, ErrGuidedRecoveryVerifierUnavailable
	}
	if revoked {
		return nil, ErrGuidedRecoveryProofInvalid
	}
	var user model.User
	if err := db.Select("id", "role", "token_version", "totp_enabled", "totp_reenrollment_required").First(&user, userID).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrGuidedRecoveryProofInvalid
	} else if err != nil {
		return nil, ErrGuidedRecoveryVerifierUnavailable
	}
	if user.Role != role || user.TokenVersion != tokenVersion || !user.TOTPEnabled || user.TOTPReenrollmentRequired {
		return nil, ErrGuidedRecoveryProofInvalid
	}
	return claims, nil
}
