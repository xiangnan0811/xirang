package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

const (
	Purpose2FAPending         = "2fa_pending"
	PurposeStepUp             = "step_up"
	StepUpProofTTL            = 5 * time.Minute
	PurposeRecoveryEnrollment = "recovery_enrollment"
)

type Claims struct {
	UserID             uint         `json:"uid"`
	Username           string       `json:"username"`
	Role               string       `json:"role"`
	Purpose            string       `json:"purpose,omitempty"`
	StepUpAction       StepUpAction `json:"step_up_action,omitempty"`
	StepUpIntentDigest string       `json:"step_up_intent_digest,omitempty"`
	SessionID          string       `json:"sid,omitempty"`
	TOTPBinding        string       `json:"totp_binding,omitempty"`
	TokenVersion       uint         `json:"ver"`
	EnrollmentID       string       `json:"enrollment_id,omitempty"`
	jwt.RegisteredClaims
}

// UnmarshalJSON enforces the intent claim's scope for every JWT parser,
// including the separate recovery-enrollment parser. Presence matters: even
// an empty or null intent claim is forbidden on any other purpose/action.
func (c *Claims) UnmarshalJSON(data []byte) error {
	type claimsAlias Claims
	decoded := struct {
		*claimsAlias
		Intent json.RawMessage `json:"step_up_intent_digest"`
	}{claimsAlias: (*claimsAlias)(c)}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.Intent == nil {
		if c.Purpose == PurposeStepUp && c.StepUpAction == StepUpActionAssetGuidedRecover {
			return fmt.Errorf("guided step-up intent missing")
		}
		return nil
	}
	if c.Purpose != PurposeStepUp || c.StepUpAction != StepUpActionAssetGuidedRecover ||
		string(decoded.Intent) == "null" {
		return fmt.Errorf("step-up intent claim invalid")
	}
	if err := json.Unmarshal(decoded.Intent, &c.StepUpIntentDigest); err != nil || !IsValidStepUpIntentDigest(c.StepUpIntentDigest) {
		return fmt.Errorf("step-up intent claim invalid")
	}
	return nil
}

type JWTManager struct {
	secret      []byte
	ttl         time.Duration
	mu          sync.Mutex
	revoked     map[string]time.Time
	lastPruneAt time.Time
	db          *gorm.DB
	// signTokenFunc is only used by package tests to exercise signing
	// failures before an activation transaction commits.
	signTokenFunc func(*jwt.Token) (string, error)
}

func (m *JWTManager) signToken(token *jwt.Token) (string, error) {
	if m == nil || token == nil {
		return "", fmt.Errorf("JWT 管理器未初始化")
	}
	if m.signTokenFunc != nil {
		return m.signTokenFunc(token)
	}
	return token.SignedString(m.secret)
}

func NewJWTManager(secret string, ttl time.Duration) *JWTManager {
	return &JWTManager{
		secret:  []byte(secret),
		ttl:     ttl,
		revoked: make(map[string]time.Time),
	}
}

// SetDB 设置数据库连接，启用撤销持久化
func (m *JWTManager) SetDB(db *gorm.DB) {
	m.db = db
	m.loadRevokedFromDB()
}

// loadRevokedFromDB 从数据库加载未过期的撤销记录到内存
func (m *JWTManager) loadRevokedFromDB() {
	if m.db == nil {
		return
	}
	var revocations []model.TokenRevocation
	if err := m.db.Where("expires_at > ?", time.Now().UTC()).Find(&revocations).Error; err != nil {
		logger.Module("auth").Warn().Err(err).Msg("加载 JWT 撤销记录失败")
		return
	}
	m.mu.Lock()
	for _, r := range revocations {
		m.revoked[r.TokenHash] = r.ExpiresAt
	}
	m.mu.Unlock()
}

// Generate2FAPendingToken 生成用于 2FA 验证步骤的短期令牌（5 分钟有效）。
// When a database is configured, the JTI is durably registered before the
// token is returned. Completion must consume that row in the same transaction
// as any recovery-code mutation.
func (m *JWTManager) Generate2FAPendingToken(user model.User) (string, error) {
	if user.TOTPReenrollmentRequired {
		return "", ErrRecoveryEnrollmentInvalid
	}
	bindingSecret, err := secure.DecryptIfNeeded(user.TOTPSecret)
	if err != nil {
		return "", fmt.Errorf("解密 2FA 绑定密钥失败: %w", err)
	}
	now := time.Now().UTC()
	tokenID, err := generateTokenID()
	if err != nil {
		return "", err
	}
	expiresAt := now.Add(5 * time.Minute)
	claims := Claims{
		UserID:       user.ID,
		Username:     user.Username,
		Role:         user.Role,
		Purpose:      Purpose2FAPending,
		TOTPBinding:  TOTPBindingDigest(bindingSecret),
		TokenVersion: user.TokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        tokenID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			Subject:   fmt.Sprintf("%d", user.ID),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := m.signToken(token)
	if err != nil {
		return "", err
	}
	if m.db != nil {
		if err := m.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.PendingAuthToken{
			JTI:          tokenID,
			UserID:       user.ID,
			TokenVersion: user.TokenVersion,
			TOTPBinding:  claims.TOTPBinding,
			ExpiresAt:    expiresAt,
			CreatedAt:    now,
		}).Error; err != nil {
			return "", fmt.Errorf("持久化 2FA 登录令牌失败: %w", err)
		}
	}
	return signed, nil
}

// TOTPBindingDigest returns a non-reversible binding for the active/pending
// TOTP secret. It is embedded in pending claims and stored with the JTI so a
// secret replacement cannot reuse an older challenge.
func TOTPBindingDigest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// StepUpActionRequiresSession identifies proofs bound to the issuing login session.
func StepUpActionRequiresSession(action StepUpAction) bool {
	return action == StepUpActionAssetSecretReveal || action == StepUpActionSSHKeyReplace ||
		action == StepUpActionAssetExportCreate || action == StepUpActionAssetExportDownload ||
		action == StepUpActionAssetGuidedRecover
}

func (m *JWTManager) GenerateStepUpToken(user model.User, action StepUpAction, sessionIDs ...string) (string, time.Time, error) {
	if !IsValidStepUpAction(action) || action == StepUpActionAssetGuidedRecover {
		return "", time.Time{}, fmt.Errorf("step-up action 无效")
	}
	if len(sessionIDs) > 1 {
		return "", time.Time{}, fmt.Errorf("step-up session binding 无效")
	}
	sessionID := ""
	if len(sessionIDs) == 1 {
		sessionID = sessionIDs[0]
	}
	requiresSession := StepUpActionRequiresSession(action)
	if (requiresSession || sessionID != "") && !lowerHexID(sessionID) {
		return "", time.Time{}, fmt.Errorf("step-up session binding 无效")
	}
	return m.generateStepUpToken(user, action, sessionID, "")
}

// GenerateBoundStepUpToken signs a guided recovery intent for the issuing
// administrator session. The handler must first verify the current TOTP.
func (m *JWTManager) GenerateBoundStepUpToken(user model.User, sessionID string, intentDigest string) (string, time.Time, error) {
	if user.ID == 0 || user.Role != "admin" || !user.TOTPEnabled || user.TOTPReenrollmentRequired ||
		!lowerHexID(sessionID) || !IsValidStepUpIntentDigest(intentDigest) {
		return "", time.Time{}, fmt.Errorf("guided step-up binding 无效")
	}
	return m.generateStepUpToken(user, StepUpActionAssetGuidedRecover, sessionID, intentDigest)
}

func (m *JWTManager) generateStepUpToken(user model.User, action StepUpAction, sessionID string, intentDigest string) (string, time.Time, error) {
	// NumericDate is serialized at whole-second precision. Return the same exact
	// expiry carried by the signed claim so API/storage facts cannot outlive it.
	now := time.Now().UTC().Truncate(time.Second)
	expiresAt := now.Add(StepUpProofTTLForAction(action))
	tokenID, err := generateTokenID()
	if err != nil {
		return "", time.Time{}, err
	}
	claims := Claims{
		UserID:             user.ID,
		Username:           user.Username,
		Role:               user.Role,
		Purpose:            PurposeStepUp,
		StepUpAction:       action,
		StepUpIntentDigest: intentDigest,
		SessionID:          sessionID,
		TokenVersion:       user.TokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        tokenID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			Subject:   fmt.Sprintf("%d", user.ID),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := m.signToken(token)
	if err != nil {
		return "", time.Time{}, err
	}
	return signed, expiresAt, nil
}

func (m *JWTManager) GenerateToken(user model.User) (string, error) {
	if user.TOTPReenrollmentRequired {
		return "", ErrRecoveryEnrollmentInvalid
	}
	now := time.Now()
	tokenID, err := generateTokenID()
	if err != nil {
		return "", err
	}
	claims := Claims{
		UserID:       user.ID,
		Username:     user.Username,
		Role:         user.Role,
		TokenVersion: user.TokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        tokenID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(m.ttl)),
			Subject:   fmt.Sprintf("%d", user.ID),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return m.signToken(token)
}

// generateActivationToken signs the replacement primary token while the
// activation transaction is still open. The caller must supply the incremented
// user token version; the session JTI and expiry are deliberately preserved so
// logout and the original session lifetime continue to apply.
func (m *JWTManager) generateActivationToken(user model.User, session TOTPActivationSession) (string, error) {
	if user.TOTPReenrollmentRequired {
		return "", ErrRecoveryEnrollmentInvalid
	}
	if m == nil {
		return "", fmt.Errorf("JWT 管理器未初始化")
	}
	if user.ID == 0 || session.UserID != user.ID || session.Role == "" || session.Role != user.Role ||
		!lowerHexID(session.JTI) || session.ExpiresAt.IsZero() {
		return "", fmt.Errorf("激活会话绑定无效")
	}
	now := time.Now().UTC()
	expiresAt := session.ExpiresAt.UTC()
	if !expiresAt.After(now) {
		return "", fmt.Errorf("激活会话已过期")
	}
	claims := Claims{
		UserID:       user.ID,
		Username:     user.Username,
		Role:         user.Role,
		TokenVersion: user.TokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        session.JTI,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			Subject:   fmt.Sprintf("%d", user.ID),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return m.signToken(token)
}

func (m *JWTManager) ParseToken(tokenString string) (*Claims, error) {
	claims, err := m.parseToken(tokenString, true)
	if err != nil {
		return nil, err
	}
	// Guided proofs can only be admitted through the intent-checking verifier.
	if claims.StepUpAction == StepUpActionAssetGuidedRecover {
		return nil, fmt.Errorf("guided step-up requires intent verification")
	}
	return claims, nil
}

// ParseLogoutToken validates the signed primary-session claims required by the
// logout admission path. It deliberately skips current user version/role and
// revocation checks so a token made stale by an activation can still revoke
// its own session JTI. It never accepts a purpose-bound token or a caller
// supplied identity.
func (m *JWTManager) ParseLogoutToken(tokenString string) (*Claims, error) {
	if m == nil {
		return nil, fmt.Errorf("JWT 管理器未初始化")
	}
	claims, err := m.parseToken(tokenString, false)
	if err != nil {
		return nil, err
	}
	if claims.Purpose != "" ||
		claims.UserID == 0 ||
		!lowerHexID(claims.ID) ||
		claims.ExpiresAt == nil ||
		!claims.ExpiresAt.After(time.Now().UTC()) {
		return nil, fmt.Errorf("logout token binding 无效")
	}
	return claims, nil
}

func (m *JWTManager) RevokeToken(tokenString string) error {
	claims, err := m.parseToken(tokenString, false)
	if err != nil {
		return err
	}

	key := revocationKey(claims, tokenString)
	expireAt := time.Now().Add(m.ttl)
	if claims.ExpiresAt != nil {
		expireAt = claims.ExpiresAt.Time
	}
	if claims.ID != "" {
		return m.RevokeSession(claims.ID, claims.UserID, expireAt)
	}
	return m.revokeKey(key, claims.UserID, expireAt)
}

// RevokeSession revokes a login session using its session JTI. Callers do
// not need to retain or replay the raw JWT after a session-admission
// middleware has validated it. The in-memory revocation is applied before
// persistence so a storage failure cannot make the session usable again in
// this process.
func (m *JWTManager) RevokeSession(jti string, userID uint, expiresAt time.Time) error {
	if !lowerHexID(jti) || expiresAt.IsZero() || !expiresAt.UTC().After(time.Now().UTC()) {
		return fmt.Errorf("invalid session revocation")
	}
	return m.revokeKey("jti:"+jti, userID, expiresAt.UTC())
}

func (m *JWTManager) revokeKey(key string, userID uint, expireAt time.Time) error {
	now := time.Now().UTC()
	expireAt = expireAt.UTC()

	m.mu.Lock()
	m.revoked[key] = expireAt
	m.pruneRevokedLocked(now)
	m.mu.Unlock()

	// 持久化到数据库
	if m.db != nil {
		if err := m.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.TokenRevocation{
			TokenHash: key,
			UserID:    userID,
			ExpiresAt: expireAt,
		}).Error; err != nil {
			return fmt.Errorf("持久化 token 撤销记录失败: %w", err)
		}
		if err := m.db.Where("expires_at <= ?", now).Delete(&model.TokenRevocation{}).Error; err != nil {
			logger.Module("auth").Warn().Err(err).Msg("清理过期 JWT 撤销记录失败")
		}
	}
	return nil
}

// IsSessionRevoked checks a non-bearer login-session JTI against both the
// process cache and durable revocation rows. Invalid identifiers fail closed.
func (m *JWTManager) IsSessionRevoked(jti string) (bool, error) {
	return m.IsSessionRevokedContext(context.Background(), jti)
}

// IsSessionRevokedContext is the context-aware form used by ordinary
// authentication and long-lived connections. A bounded context lets callers
// fail closed instead of leaving a terminal validation goroutine blocked on a
// stalled database.
func (m *JWTManager) IsSessionRevokedContext(ctx context.Context, jti string) (bool, error) {
	if m == nil {
		return true, fmt.Errorf("session revocation manager unavailable")
	}
	return m.isSessionRevokedContext(ctx, jti, m.db)
}

// IsSessionRevokedWithDB checks durable revocations through the supplied database
// session, including an existing transaction, while retaining cached revocations.
// A prior non-revoked lookup never replaces a new durable read.
func (m *JWTManager) IsSessionRevokedWithDB(ctx context.Context, db *gorm.DB, jti string) (bool, error) {
	if db == nil {
		return true, fmt.Errorf("session revocation store unavailable")
	}
	return m.isSessionRevokedContext(ctx, jti, db)
}

// isSessionRevokedContext keeps the manager's cache semantics while allowing
// a narrowly scoped caller to provide a secret-safe database session. The
// public method above remains the ordinary path for all other authentication
// consumers.
func (m *JWTManager) isSessionRevokedContext(ctx context.Context, jti string, db *gorm.DB) (bool, error) {
	if m == nil {
		return true, fmt.Errorf("session revocation manager unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !lowerHexID(jti) {
		return true, fmt.Errorf("invalid session jti")
	}
	now := time.Now().UTC()
	key := "jti:" + jti
	m.mu.Lock()
	if now.Sub(m.lastPruneAt) > 30*time.Second {
		m.pruneRevokedLocked(now)
		m.lastPruneAt = now
	}
	expiresAt, revoked := m.revoked[key]
	m.mu.Unlock()
	if revoked && expiresAt.After(now) {
		return true, nil
	}
	if db == nil {
		return true, fmt.Errorf("session revocation store unavailable")
	}
	var row model.TokenRevocation
	result := db.WithContext(ctx).Select("token_hash", "expires_at").
		Where("token_hash = ? AND expires_at > ?", key, now).Limit(1).Find(&row)
	if result.Error != nil {
		return true, fmt.Errorf("query session revocation: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return false, nil
	}
	m.mu.Lock()
	m.revoked[key] = row.ExpiresAt
	m.mu.Unlock()
	return true, nil
}

func (m *JWTManager) parseToken(tokenString string, checkRevoked bool) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &Claims{}, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("不支持的签名算法")
		}
		return m.secret, nil
	}, jwt.WithStrictDecoding())
	if err != nil {
		return nil, err
	}
	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("token 无效")
	}
	if checkRevoked {
		key := revocationKey(claims, tokenString)
		now := time.Now().UTC()
		m.mu.Lock()
		if now.Sub(m.lastPruneAt) > 30*time.Second {
			m.pruneRevokedLocked(now)
			m.lastPruneAt = now
		}
		_, revoked := m.revoked[key]
		m.mu.Unlock()
		if revoked {
			return nil, fmt.Errorf("token 已注销")
		}
	}
	return claims, nil
}

func (m *JWTManager) pruneRevokedLocked(now time.Time) {
	for key, expiresAt := range m.revoked {
		if !expiresAt.After(now) {
			delete(m.revoked, key)
		}
	}
}

func generateTokenID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成 token id 失败: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func lowerHexID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func revocationKey(claims *Claims, tokenString string) string {
	if claims != nil && claims.ID != "" {
		return "jti:" + claims.ID
	}
	sum := sha256.Sum256([]byte(tokenString))
	return "tok:" + hex.EncodeToString(sum[:16])
}
