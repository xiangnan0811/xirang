package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverytarget"
	backupruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
)

func TestGuidedSplitDeliveryFidelityHTTP(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_SPLIT_DELIVERY_KEY_FOR_TEST_ONLY")
	for _, d := range settings.NewService(nil).Registry() {
		if strings.HasPrefix(d.Key, "backup_assets.") && d.EnvVar != "" {
			t.Setenv(d.EnvVar, "")
		}
	}
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	must(err)
	pool, err := db.DB()
	must(err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = pool.Close() })
	must(db.AutoMigrate(&model.SystemSetting{}, &model.TokenRevocation{}, &model.WrappedDomainKey{}, &model.BackupAssetRecoveryDelivery{}, &model.BackupAssetGuidedTarget{},
		&model.BackupAssetDeliveryGrant{}, &model.BackupAssetDeliveryRequest{}, &model.BackupAssetDeliveryUsage{},
		&model.RecoveryPointLease{}, &model.DatabaseBackupArtifact{}))
	jwt := auth.NewJWTManager("FAKE_SPLIT_HTTP_JWT_SECRET_FOR_TEST_ONLY", time.Hour)
	jwt.SetDB(db)
	rt, err := backupruntime.New(backupruntime.Dependencies{DB: db, Settings: settings.NewService(db), SessionRevocations: jwt, Metrics: publication.NoopMetrics{}})
	must(err)
	t.Cleanup(func() { _ = rt.Shutdown(context.Background()) })
	plan, job := strings.Repeat("a", 32), strings.Repeat("b", 32)
	must(db.Exec(`CREATE TABLE backup_asset_recovery_plans (id TEXT PRIMARY KEY,requester_id INTEGER,endpoint TEXT,target_mode TEXT,conflict_policy TEXT,target_node_id INTEGER,target_root_id TEXT,encrypted_target_root_locator TEXT,root_locator_digest TEXT)`).Error)
	must(db.Exec(`CREATE TABLE backup_asset_recovery_jobs (id TEXT PRIMARY KEY,plan_id TEXT,state TEXT,workspace_phase TEXT,failure_category TEXT)`).Error)
	must(db.Exec(`CREATE TABLE backup_asset_recovery_attempts (id TEXT PRIMARY KEY,job_id TEXT,created_at DATETIME,closed_at DATETIME,owner_id TEXT,fence INTEGER,state TEXT)`).Error)
	must(db.Exec(`CREATE TABLE backup_asset_recovery_node_leases (attempt_id TEXT,job_id TEXT,owner_id TEXT,fence INTEGER,state TEXT)`).Error)
	must(db.Exec(`INSERT INTO backup_asset_recovery_plans(id,requester_id,endpoint) VALUES (?,7,?)`, plan, recovery.GuidedPlanEndpoint).Error)
	must(db.Exec(`INSERT INTO backup_asset_recovery_jobs VALUES (?,?,?,?,?)`, job, plan, recovery.JobStateQueued, recovery.WorkspacePhaseNone, "").Error)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.CtxUserID, uint(7))
		c.Set(middleware.CtxUsername, "test-admin")
		c.Set(middleware.CtxRole, "admin")
		c.Set(middleware.CtxSessionBinding, middleware.SessionBinding{JTI: strings.Repeat("9", 32), UserID: 7, Role: "admin", TokenVersion: 1, ExpiresAt: time.Now().UTC().Add(time.Hour)})
		c.Next()
	})
	fixtures := &backupRecoveryLifecycleServiceFake{}
	router.GET("/api/v1/recovery-jobs/:id/delivery", NewGuidedRecoveryHandler(fixtures, fixtures, jwt, rt).Delivery)
	hash, netID := strings.Repeat("c", 64), strings.Repeat("n", 25)
	id := recoverytarget.Identity{Device: 1, Inode: 2, MountID: 3}
	pub := func(flag *bool) recovery.GuidedPublicationReceipt {
		return recovery.GuidedPublicationReceipt{Identity: id, ItemCount: 2, LogicalBytes: 64, FidelityLimited: flag}
	}
	for _, tc := range []struct {
		name          string
		state         recovery.JobState
		phase, code   string
		x, y, limited bool
	}{
		{"initial", recovery.JobStateQueued, "awaiting_files", "", false, false, false},
		{"uploading", recovery.JobStateRunning, "awaiting_files", "", false, false, false},
		{"failed", recovery.JobStateFailed, "failed", "unavailable", false, false, false},
		{"canceled", recovery.JobStateCanceled, "awaiting_files", "", false, false, false},
		{"unknown", recovery.JobStateNeedsAttention, "unknown", "dispatch_unknown", false, false, false},
		{"y_only", recovery.JobStateRunning, "awaiting_files", "", false, true, false},
		{"y_unproven", recovery.JobStateRunning, "awaiting_files", "", false, true, true},
		{"y_limited", recovery.JobStateRunning, "published", "", true, true, true},
		{"x_limited", recovery.JobStateRunning, "published", "", true, true, true},
		{"both_limited", recovery.JobStateRunning, "published", "", true, true, true},
		{"success", recovery.JobStateSucceeded, "succeeded", "", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			split := map[string]any{"NodeID": 2, "Directory": "/db/new", "NetworkID": netID, "TargetDigest": hash}
			receipt := map[string]any{"version": 1, "intent_digest": hash, "management": "compose", "database_scope": "database", "split": split}
			d := model.BackupAssetRecoveryDelivery{JobID: job, RequesterID: 7, IntentDigest: hash, EncryptedDestination: "app", LaunchManifestDigest: hash, Phase: tc.phase, FailureCode: tc.code}
			if tc.name == "uploading" || tc.name == "unknown" || tc.y {
				split["Workspace"] = true
				split["Marker"] = hash
				split["Inspection"] = recovery.GuidedDeliveryInspection{Identity: recoverytarget.IdentitySet{Root: id, Parent: id}}
				split["Payload"] = recovery.GuidedPayloadReceipt{Identity: id}
				if !tc.y {
					split["Pending"] = hash
					split["ClaimDigest"] = hash
				}
			}
			if tc.name == "uploading" {
				attempt := strings.Repeat("5", 32)
				now := time.Now().UTC()
				must(db.Exec(`INSERT INTO backup_asset_recovery_attempts (id,job_id,created_at,owner_id,fence,state) VALUES (?,?,?,'worker',1,'running')`, attempt, job, now).Error)
				must(db.Exec(`INSERT INTO backup_asset_recovery_node_leases VALUES (?,?,'worker',1,'active')`, attempt, job).Error)
				defer func() {
					must(db.Exec(`DELETE FROM backup_asset_recovery_node_leases`).Error)
					must(db.Exec(`DELETE FROM backup_asset_recovery_attempts`).Error)
				}()
				receipt["progress"] = recovery.GuidedProgress{AttemptID: attempt, Stage: "uploading", StartedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Hour), ItemIndex: new(1), ItemBytes: new(int64(64)), TransferredBytes: new(int64(16)), TransferConfirmedBytes: new(int64(0)), Events: []recovery.GuidedProgressEvent{{Stage: "uploading", At: now}}}
			}
			if tc.y {
				flag := new(tc.name == "y_limited" || tc.name == "both_limited")
				if tc.name == "y_unproven" {
					flag = nil
				}
				split["Publication"] = pub(flag)
				split["PublicationDigest"] = hash
				split["Cleaned"] = true
			}
			if tc.x {
				receipt["publication"] = pub(new(tc.name == "x_limited" || tc.name == "both_limited"))
				d.PublishedAt = new(time.Now().UTC())
				d.PublicationEvidenceDigest = hash
			}
			if tc.name == "success" {
				split["Verified"] = true
				h := sha256.New()
				put := func(s string) { h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(s)))); h.Write([]byte(s)) }
				put("xirang/recovery/guided-pg-import/v1")
				h.Write(binary.BigEndian.AppendUint64(nil, 2))
				put(hash)
				put(hash)
				receipt["database"] = recovery.GuidedLaunchEffectReceipt{Effect: recovery.GuidedLaunchEffect{Kind: "pg_import", EffectID: hex.EncodeToString(h.Sum(nil))}, PGIdentities: []string{hash}, PGContainers: []string{hash}, PGImported: []string{hash}}
				receipt["effects"] = []recovery.GuidedLaunchEffectReceipt{{Effect: recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchComposeUp, EffectID: hash}, ProjectName: "xirang-" + job, SplitNetwork: netID, ServicesEvidence: []recoverytarget.LaunchServiceEvidence{{Service: "app", ContainerID: strings.Repeat("d", 64), ImageID: "sha256:" + hash, NetworkID: netID, Started: new(true)}}}}
			}
			data, err := json.Marshal(receipt)
			must(err)
			d.EncryptedExecutionReceipts = string(data)
			must(db.Exec(`UPDATE backup_asset_recovery_jobs SET state=? WHERE id=?`, tc.state, job).Error)
			must(db.Save(&d).Error)
			response := guidedHandlerRequest(router, http.MethodGet, "/api/v1/recovery-jobs/"+job+"/delivery", "", false)
			var result struct {
				Data struct {
					X        bool   `json:"files_published"`
					Y        *bool  `json:"database_files_published"`
					Limited  *bool  `json:"fidelity_limited"`
					Database string `json:"database_status"`
				} `json:"data"`
			}
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Data.Limited == nil || *result.Data.Limited != tc.limited || result.Data.X != tc.x || result.Data.Y == nil || *result.Data.Y != tc.y || tc.name == "success" && result.Data.Database != "imported" {
				t.Fatalf("delivery status=%d body=%s", response.Code, response.Body.String())
			}
			if tc.name == "uploading" && !strings.Contains(response.Body.String(), `"stage":"uploading"`) {
				t.Fatal("active upload lost progress")
			}
			if testing.Verbose() {
				t.Logf("split-delivery %s %s", tc.name, response.Body.String())
			}
		})
	}
}
