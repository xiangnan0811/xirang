package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
)

type historicalTicketIssuerFake struct {
	calls   int
	request content.IssueRequest
	pending bool
	ticket  content.IssuedTicket
}

func (fake *historicalTicketIssuerFake) IssueHistoricalDatabaseTicket(_ context.Context, _ string, request content.IssueRequest) (content.IssuedTicket, bool, error) {
	fake.calls++
	fake.request = request
	return fake.ticket, fake.pending, nil
}

func TestHistoricalDatabaseTicketRequiresAdminExactProofAndReturnsCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "proof.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.TokenRevocation{}, &model.DatabaseBackupArtifact{}, &model.BackupRepository{}, &model.BackupAssetDeliveryGrant{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "admin", PasswordHash: "test", Role: "admin", TokenVersion: 1, TOTPEnabled: true}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	pointID, repositoryID := strings.Repeat("c", 32), strings.Repeat("b", 32)
	for _, row := range []any{
		&model.DatabaseBackupArtifact{ID: strings.Repeat("a", 32), TaskID: 1, RunID: 1, NodeID: 1, RepositoryID: repositoryID, PointID: pointID},
		&model.BackupRepository{ID: repositoryID, DisplayName: "database-backup.sql"},
		&model.BackupAssetDeliveryGrant{ID: strings.Repeat("e", 32), DeliveryID: strings.Repeat("d", 32), RecoveryPointID: &pointID, OwnerUserID: user.ID, SessionJTI: strings.Repeat("f", 32), State: string(content.DeliveryActive), MaxBytesPerRequest: 65536, MaxCumulativeBytes: 262144, MaxRequests: 7},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	jwt := auth.NewJWTManager("FAKE_CONTENT_PROOF_JWT_SECRET_FOR_TEST_ONLY", time.Hour)
	jwt.SetDB(db)
	proof, _, err := jwt.GenerateStepUpToken(user, auth.StepUpActionAssetDownload)
	if err != nil {
		t.Fatal(err)
	}
	wrong, _, err := jwt.GenerateStepUpToken(user, auth.StepUpActionAssetSecretReveal, strings.Repeat("f", 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, role, body, proof string
		pending                 bool
		status                  int
	}{
		{"operator denied", "operator", `{"schema_version":1}`, proof, false, http.StatusForbidden},
		{"wrong proof", "admin", `{"schema_version":1}`, wrong, false, http.StatusForbidden},
		{"unknown path rejected", "admin", `{"schema_version":1,"path":"/secret"}`, proof, false, http.StatusBadRequest},
		{"pending", "admin", `{"schema_version":1}`, proof, true, http.StatusOK},
		{"ready", "admin", `{"schema_version":1}`, proof, false, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issuer := &historicalTicketIssuerFake{pending: tc.pending, ticket: backupContentHandlerTestTicket(t, content.DeliveryDownload, content.RendererAttachment, content.ProfileOriginalV1)}
			base := NewBackupContentHandler(nil, db, jwt, func(context.Context) (BackupContentHandlerConfig, error) {
				return BackupContentHandlerConfig{TicketTimeout: 5 * time.Second}, nil
			})
			handler := &DatabaseBackupDownloadHandler{Content: base, Issuer: issuer}
			router := gin.New()
			router.POST("/database-backup-artifacts/:artifactId/delivery-ticket", func(c *gin.Context) {
				c.Set(middleware.CtxUserID, user.ID)
				c.Set(middleware.CtxUsername, user.Username)
				c.Set(middleware.CtxRole, tc.role)
				c.Set(middleware.CtxSessionBinding, middleware.SessionBinding{JTI: strings.Repeat("f", 32), UserID: user.ID, Role: tc.role, TokenVersion: 1, ExpiresAt: time.Now().Add(time.Hour)})
				c.Next()
			}, handler.Issue)
			req := httptest.NewRequest(http.MethodPost, "https://xirang.example/database-backup-artifacts/"+strings.Repeat("a", 32)+"/delivery-ticket", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(StepUpHeaderName, tc.proof)
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
			}
			if tc.status != http.StatusOK {
				if issuer.calls != 0 || len(res.Header().Values("Set-Cookie")) != 0 {
					t.Fatal("rejected request reached issuer or received cookie")
				}
				return
			}
			if issuer.calls != 1 || issuer.request.Session.JTI != strings.Repeat("f", 32) || issuer.request.Proof == nil || issuer.request.Proof.Action != auth.StepUpActionAssetDownload {
				t.Fatalf("bad issuance request: %+v", issuer.request)
			}
			if tc.pending {
				if !strings.Contains(res.Body.String(), `"state":"pending"`) || len(res.Header().Values("Set-Cookie")) != 0 {
					t.Fatalf("pending response: %s", res.Body.String())
				}
			} else if !strings.Contains(res.Body.String(), `"state":"ready"`) || !strings.Contains(res.Body.String(), `"filename":"database-backup.sql"`) || !strings.Contains(res.Body.String(), `"max_request_bytes":65536`) || !strings.Contains(res.Body.String(), `"max_cumulative_bytes":262144`) || !strings.Contains(res.Body.String(), `"max_requests":7`) || len(res.Header().Values("Set-Cookie")) != 1 {
				t.Fatalf("ready response: %s", res.Body.String())
			}
		})
	}
}
