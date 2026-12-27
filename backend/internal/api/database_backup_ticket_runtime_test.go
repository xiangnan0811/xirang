package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
	backupruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"
)

// This fixture persists synthetic scanner output in the real encrypted Derived
// store. The production evidence reader and Content broker perform all checks.
func seedHistoricalScannerEvidence(t *testing.T, base *rcloneHTTPFixture, artifact model.DatabaseBackupArtifact, generation model.CatalogGeneration, entry model.CatalogEntry) {
	t.Helper()
	ctx := context.Background()
	now := base.clock.Now().UTC().Truncate(time.Second)
	bundle := strings.Repeat("a", 64)
	updater := model.BackupAssetUpdaterMetadata{ID: strings.Repeat("1", 32), SourceKind: "admin_registered", SourceID: "fixture", Version: "1", ManifestDigest: strings.Repeat("2", 64), SigningKeyFingerprint: strings.Repeat("3", 64), BundleFingerprint: bundle, State: "active", VerifiedAt: &now, ActivatedAt: &now, CreatedAt: now, UpdatedAt: now}
	if err := base.db.Create(&updater).Error; err != nil {
		t.Fatal(err)
	}
	bundles := make(processing.CapabilityBundleFingerprints)
	for _, profile := range capabilityspec.WorkerProfiles() {
		bundles[profile.Capability] = []string{bundle}
	}
	registry, err := processing.NewProductionCapabilityRegistryWithBundles(bundles)
	if err != nil {
		t.Fatal(err)
	}
	pipeline, ok := registry.ActivePipelineFingerprint(capabilityspec.CapabilityMalwareScan, capabilityspec.ProfileSignatureScanV1)
	if !ok {
		t.Fatal("missing scanner pipeline")
	}
	result := capabilityspec.MalwareResult{SchemaVersion: 1, EngineFamily: "clamav", SignatureBundleFingerprint: bundle, Result: capabilityspec.ScanNoFinding, ScannedBytes: entry.Size, Completeness: capabilityspec.CoverageComplete, ScannedAt: now.Format(time.RFC3339)}
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := base.runtime.FoundationService().ProcessingConfig()
	if err != nil {
		t.Fatal(err)
	}
	keys := backupasset.NewKeyring(base.db, base.clock.Now)
	store, err := processing.NewDerivedStore(ctx, base.db, keys, processing.DerivedStoreConfig{Root: cfg.DerivedStore.Root, ChunkSize: cfg.DerivedStore.ChunkBytes, BlobMaxBytes: cfg.DerivedStore.BlobMaxBytes, GlobalMaxBytes: cfg.DerivedStore.GlobalMaxBytes, ValidateRoot: base.runtime.RepositoryService().ValidateDerivedRuntimeRoot}, base.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	blob, err := store.PutBlob(ctx, processing.DerivedBlobDeclaration{PlaintextSize: int64(len(payload)), PlaintextDigest: digest}, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	workerID, jobID, attemptID, setID, derivedID := strings.Repeat("4", 32), strings.Repeat("5", 32), strings.Repeat("6", 32), strings.Repeat("7", 32), strings.Repeat("8", 32)
	worker := model.BackupAssetWorkerIdentity{ID: workerID, TransportKind: "local", TransportFingerprint: strings.Repeat("9", 64), InstanceID: strings.Repeat("a", 32), IdentityRevision: 1, ProtocolVersion: 1, TrustState: "active", HealthState: "ready", BackgroundSlots: 1, LastSeenAt: now, CreatedAt: now, UpdatedAt: now}
	if err := base.db.Create(&worker).Error; err != nil {
		t.Fatal(err)
	}
	leaseCfg, err := base.runtime.FoundationService().LeaseConfig()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := backupasset.NewLeaseService(base.db, base.clock.Now, leaseCfg)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := leases.Acquire(ctx, backupasset.AcquireLeaseRequest{RecoveryPointID: artifact.PointID, HolderType: backupasset.LeaseHolderProcessingJob, OwnerID: jobID})
	if err != nil {
		t.Fatal(err)
	}
	job := map[string]any{"id": jobID, "work_key": strings.Repeat("b", 64), "descriptor_schema_version": 1, "descriptor_canonical": []byte(`{}`), "recovery_point_id": artifact.PointID, "catalog_generation_id": generation.ID, "entry_id": entry.EntryID, "source_fingerprint": generation.SourceFingerprint, "entry_fingerprint": entry.Fingerprint, "provider_capability_revision": 1, "capability": capabilityspec.CapabilityMalwareScan, "capability_schema": "malware.scan.v1", "pipeline_fingerprint": pipeline, "output_profile": capabilityspec.ProfileSignatureScanV1, "security_policy_revision": "security-policy-v1", "priority_class": "interactive", "effective_priority": 900, "state": "succeeded", "transition_revision": 2, "is_current": false, "queued_at": now, "finished_at": now, "absolute_deadline": now.Add(time.Hour), "created_at": now, "updated_at": now}
	if err := base.db.Table("backup_asset_processing_jobs").Create(job).Error; err != nil {
		t.Fatal(err)
	}
	attempt := map[string]any{"id": attemptID, "job_id": jobID, "attempt_number": 1, "worker_id": workerID, "slot_class": "interactive", "state": "succeeded", "worker_lease_expires_at": now.Add(time.Minute), "last_heartbeat_at": now, "recovery_point_lease_id": lease.ID, "recovery_point_attempt_id": lease.Fence.AttemptID, "recovery_point_fence_hash": strings.Repeat("c", 64), "absolute_deadline": now.Add(time.Hour), "is_current": false, "started_at": now, "finished_at": now, "created_at": now, "updated_at": now}
	if err := base.db.Table("backup_asset_processing_attempts").Create(attempt).Error; err != nil {
		t.Fatal(err)
	}
	set := model.BackupAssetDerivedArtifactSet{ID: setID, JobID: jobID, AttemptID: attemptID, WorkKey: strings.Repeat("b", 64), RecoveryPointID: artifact.PointID, CatalogGenerationID: generation.ID, EntryID: entry.EntryID, SourceFingerprint: generation.SourceFingerprint, SecurityPolicyRevision: "security-policy-v1", ManifestDigest: strings.Repeat("d", 64), State: "active", Completeness: "complete", ArtifactCount: 1, TotalPlaintextBytes: int64(len(payload)), CreatedAt: now, UpdatedAt: now}
	item := model.BackupAssetDerivedArtifact{ID: derivedID, ArtifactSetID: setID, Role: "metadata", MediaType: "application/json", PlaintextSize: int64(len(payload)), PlaintextDigest: digest, Completeness: "complete", CoverageCanonical: []byte(`{"schema_version":1,"kind":"all"}`), BlobID: blob.BlobID, CreatedAt: now}
	ref := model.BackupAssetDerivedBlobReference{ID: strings.Repeat("e", 32), BlobID: blob.BlobID, ArtifactID: derivedID, RecoveryPointID: artifact.PointID, CatalogGenerationID: generation.ID, EntryID: entry.EntryID, SourceFingerprint: generation.SourceFingerprint, State: "active", CreatedAt: now, UpdatedAt: now}
	for _, row := range []any{&set, &item, &ref} {
		if err := base.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := base.db.Model(&model.BackupAssetProcessingJob{}).Where("id = ?", jobID).Updates(map[string]any{"current_attempt_id": attemptID, "current_artifact_set_id": setID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := base.db.Model(&model.BackupAssetDerivedBlob{}).Where("id = ?", blob.BlobID).Update("ref_count", 1).Error; err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseBackupHistoricalTicketRuntime(t *testing.T) {
	t.Run("postgres-default", func(t *testing.T) { testHistoricalDatabaseTicketRuntime(t, false, false) })
	t.Run("redis-chunked", func(t *testing.T) { testHistoricalDatabaseTicketRuntime(t, true, false) })
	t.Run("postgres-host-drift", func(t *testing.T) { testHistoricalDatabaseTicketRuntime(t, false, true) })
}

func testHistoricalDatabaseTicketRuntime(t *testing.T, redis, drift bool) {
	derived := filepath.Join(t.TempDir(), "derived")
	exportRoot := filepath.Join(t.TempDir(), "export")
	base := newRcloneHTTPFixtureWithRuntimeSetup(t, "", nil, func(runtime *backupruntime.Runtime, _ *gorm.DB, setting *settings.Service) {
		if err := runtime.SetInterruptedRunReadiness(rcloneHTTPReadiness{}); err != nil {
			t.Fatal(err)
		}
		values := map[string]string{"backup_assets.worker_local_enabled": "true", "backup_assets.derived_store_root": derived, "backup_assets.export.enabled": "true", "backup_assets.export.root": exportRoot}
		if redis {
			values["backup_assets.content_request_max_bytes"] = "65536"
		}
		for key, value := range values {
			if err := setting.Update(key, value); err != nil {
				t.Fatal(err)
			}
		}
	})
	// Processing starts with the committed feature configuration on restart.
	base.restart()
	root := t.TempDir()
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", root)
	path := filepath.Join(root, "old.sql")
	payload := []byte("SELECT 'verified old copy';\n")
	if redis {
		payload = bytes.Repeat([]byte("historical redis bytes\n"), 7000)
	}
	if err := os.WriteFile(filepath.Join(root, "sibling.secret"), []byte("must not escape"), 0600); err != nil {
		t.Fatal(err)
	}
	var task model.Task
	var run model.TaskRun
	expectedName := "database-backup.sql"
	if drift {
		task, run, path = seedDatabaseHostDrift(t, base, root, payload)
	} else {
		if err := os.WriteFile(path, payload, 0600); err != nil {
			t.Fatal(err)
		}
		node := model.Node{Name: "historical-node", Host: "127.0.0.1", Port: 22, AuthType: "key", Username: "backup", BackupDir: "historical"}
		cred := model.AppCredential{Name: "historical-credential", Type: "docker-postgres", Config: `{"container_name":"database","user":"postgres"}`}
		source := "/tmp/xirang-docker-pg-backup.sql"
		if redis {
			cred.Type, cred.Config = "docker-redis", `{"container_name":"database"}`
			source, expectedName = "/tmp/xirang-docker-redis-backup.rdb", "database-backup.rdb"
		}
		for _, row := range []any{&node, &cred} {
			if err := base.db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
		}
		policy := model.Policy{Name: "historical-policy", SourcePath: source, TargetPath: root, AppProfile: cred.Type, AppCredentialID: &cred.ID, CronSpec: "0 2 29 * *"}
		if err := base.db.Create(&policy).Error; err != nil {
			t.Fatal(err)
		}
		if err := base.db.Create(&model.PolicyNode{PolicyID: policy.ID, NodeID: node.ID}).Error; err != nil {
			t.Fatal(err)
		}
		task = model.Task{Name: "historical-task", Source: "policy", NodeID: node.ID, PolicyID: &policy.ID, RsyncTarget: path, RsyncSource: policy.SourcePath, CronSpec: policy.CronSpec, ExecutorType: "rsync", Status: "failed"}
		if err := base.db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
		if err := base.db.Preload("Node").Preload("Policy").First(&task, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		manifest, err := model.EncodeRsyncCaptureManifest(model.RsyncCaptureManifest{Layout: "single_file", Entries: []model.RsyncCaptureManifestEntry{{Kind: "file", Size: int64(len(payload)), SHA256: fmt.Sprintf("%x", sha256.Sum256(payload))}}})
		if err != nil {
			t.Fatal(err)
		}
		sidecar, err := model.EncodeRsyncCaptureRootSidecar("")
		if err != nil {
			t.Fatal(err)
		}
		run = model.TaskRun{TaskID: task.ID, NodeIDSnapshot: node.ID, TriggerType: "manual", Status: "success", VerifyStatus: "passed", BackupGenerationState: "verified", BackupCaptureLayout: "single_file", BackupCaptureRoot: sidecar, BackupCaptureManifest: manifest, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
		if err := base.db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
	}
	repairURL := fmt.Sprintf("/api/v1/tasks/%d/database-repair", task.ID)
	var preview databaseDriftRepairView
	if drift {
		base.request(http.MethodGet, repairURL, nil, http.StatusOK, &preview)
		if preview.State != "available" || !preview.CanRepair || !preview.ConfigurationChanged || preview.OldCopy == nil || !preview.OldCopy.ConfigurationChanged || preview.OldCopy.RunID != run.ID {
			t.Fatalf("drift preview: %+v", preview)
		}
		var verified databaseDriftRepairView
		base.request(http.MethodPost, repairURL+"/verify", map[string]any{}, http.StatusOK, &verified)
		if verified.OldCopy == nil || verified.OldCopy.RunID != run.ID || verified.OldCopy.Integrity != "passed" || !verified.OldCopy.ConfigurationChanged {
			t.Fatalf("drift verification: %+v", verified)
		}
	}
	var registration struct {
		ID string `json:"artifact_id"`
	}
	base.request(http.MethodPost, repairURL+"/artifact", map[string]any{}, http.StatusOK, &registration)
	var artifact model.DatabaseBackupArtifact
	if err := base.db.Where("id = ?", registration.ID).Take(&artifact).Error; err != nil {
		t.Fatal(err)
	}
	server, completions := base.newPortableHTTPContentServer()
	t.Cleanup(server.Close)
	fixture := &recentRuntimeHTTPFixture{t: t, base: base, server: server, completions: completions}
	user := base.admin
	if err := base.db.Model(&user).Update("totp_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	proof, _, err := base.jwt.GenerateStepUpToken(user, auth.StepUpActionAssetDownload)
	if err != nil {
		t.Fatal(err)
	}
	url := "/api/v1/database-backup-artifacts/" + artifact.ID + "/delivery-ticket"
	unauthorized := fixture.request(http.MethodPost, url, `{"schema_version":1}`, base.token, "", "", "", nil)
	if unauthorized.err != nil || unauthorized.status != http.StatusForbidden {
		t.Fatalf("missing proof status=%d err=%v", unauthorized.status, unauthorized.err)
	}
	_, operatorToken := fixture.user("historical-operator", "operator")
	operator := fixture.request(http.MethodPost, url, `{"schema_version":1}`, operatorToken, "", proof, "", nil)
	if operator.err != nil || operator.status != http.StatusForbidden {
		t.Fatalf("operator status=%d err=%v", operator.status, operator.err)
	}
	pending := fixture.request(http.MethodPost, url, `{"schema_version":1}`, base.token, "", proof, "", nil)
	if pending.err != nil || pending.status != http.StatusOK || !strings.Contains(string(pending.body), `"state":"pending"`) || len(pending.cookies) != 0 {
		t.Fatalf("catalog pending status=%d body=%s err=%v", pending.status, pending.body, pending.err)
	}
	leaseCfg, err := base.runtime.FoundationService().LeaseConfig()
	if err != nil {
		t.Fatal(err)
	}
	catalogCfg, err := base.runtime.FoundationService().CatalogConfig()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := backupasset.NewLeaseService(base.db, base.clock.Now, leaseCfg)
	if err != nil {
		t.Fatal(err)
	}
	indexer, err := catalog.NewIndexer(catalog.IndexerDependencies{DB: base.db, Factory: base.runtime.RepositoryService(), Lease: lease, IdentityKeys: backupasset.NewKeyring(base.db, base.clock.Now), Now: base.clock.Now, Config: catalog.IndexerConfig{BatchSize: catalogCfg.BatchSize, BuildTimeout: catalogCfg.BuildTimeout, MaxEntries: catalogCfg.MaxEntries, HeartbeatInterval: catalogCfg.Lease.Heartbeat}})
	if err != nil {
		t.Fatal(err)
	}
	generation, err := indexer.Build(context.Background(), catalog.BuildRequest{RepositoryID: artifact.RepositoryID, RecoveryPointID: artifact.PointID, CorrelationID: "historical-ticket-test"})
	if err != nil {
		t.Fatal(err)
	}
	var entries []model.CatalogEntry
	if err := base.db.Where("generation_id = ?", generation.ID).Find(&entries).Error; err != nil || len(entries) != 1 {
		t.Fatalf("protected catalog entries=%d err=%v", len(entries), err)
	}
	if entries[0].Name != expectedName || entries[0].NormalizedPath != expectedName {
		t.Fatalf("historical catalog filename %q", entries[0].Name)
	}
	generic := "/api/v1/recovery-points/" + artifact.PointID + "/entries/" + entries[0].EntryID + "/delivery-tickets"
	response := fixture.request(http.MethodPost, generic, recentRuntimeDownload, base.token, "", proof, "", nil)
	if response.err != nil || response.status < 400 {
		t.Fatalf("generic ticket bypass status=%d err=%v", response.status, response.err)
	}
	claims, err := base.jwt.ParseToken(base.token)
	if err != nil {
		t.Fatal(err)
	}
	exportProof, _, err := base.jwt.GenerateStepUpToken(user, auth.StepUpActionAssetExportCreate, claims.ID)
	if err != nil {
		t.Fatal(err)
	}
	exportBody := fmt.Sprintf(`{"schema_version":1,"selection":{"schema_version":1,"kind":"explicit","refs":[{"recovery_point_id":%q,"entry_id":%q}]},"archive_format":"zip","archive_profile":"zip_deflate_v1"}`, artifact.PointID, entries[0].EntryID)
	exported := fixture.request(http.MethodPost, "/api/v1/asset-exports", exportBody, base.token, "historical-export-0001", exportProof, "", nil)
	if exported.err != nil || exported.status != http.StatusBadRequest {
		t.Fatalf("protected export status=%d body=%s err=%v", exported.status, exported.body, exported.err)
	}
	var blockedExports int64
	if err := base.db.Model(&model.BackupAssetAuditEvent{}).Where("action = ? AND outcome = ?", backupasset.AuditActionExportCreate, backupasset.AuditOutcomeBlocked).Count(&blockedExports).Error; err != nil || blockedExports != 1 {
		t.Fatalf("export rejection audit count=%d err=%v", blockedExports, err)
	}
	seedHistoricalScannerEvidence(t, base, artifact, generation, entries[0])
	response = fixture.request(http.MethodPost, url, `{"schema_version":1}`, base.token, "", proof, "", nil)
	if response.err != nil || response.status != http.StatusOK {
		var grants []model.BackupAssetDeliveryGrant
		base.db.Where("recovery_point_id = ?", artifact.PointID).Find(&grants)
		var repository model.BackupRepository
		base.db.Where("id = ?", artifact.RepositoryID).Take(&repository)
		t.Fatalf("ticket status=%d transport=%v body=%s grant_count=%d repository_name=%q", response.status, response.err, response.body, len(grants), repository.DisplayName)
	}
	var envelope struct {
		Data struct {
			State              string                   `json:"state"`
			Ticket             content.TicketDescriptor `json:"ticket"`
			Filename           string                   `json:"filename"`
			MaxRequestBytes    int64                    `json:"max_request_bytes"`
			MaxCumulativeBytes int64                    `json:"max_cumulative_bytes"`
			MaxRequests        int64                    `json:"max_requests"`
		} `json:"data"`
	}
	if json.Unmarshal(response.body, &envelope) != nil || envelope.Data.State != "ready" || len(response.cookies) != 1 {
		t.Fatalf("ticket response=%s", response.body)
	}
	var grant model.BackupAssetDeliveryGrant
	deliveryID := strings.TrimPrefix(envelope.Data.Ticket.ContentURL, "/api/v1/asset-content/")
	if err := base.db.Where("delivery_id = ?", deliveryID).Take(&grant).Error; err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Filename != expectedName || envelope.Data.MaxRequestBytes != grant.MaxBytesPerRequest || envelope.Data.MaxCumulativeBytes != grant.MaxCumulativeBytes || envelope.Data.MaxRequests != grant.MaxRequests {
		t.Fatalf("incorrect ticket limits or filename: %+v", envelope.Data)
	}
	if redis && (envelope.Data.MaxRequestBytes != 65536 || int64(len(payload)) <= envelope.Data.MaxRequestBytes) {
		t.Fatal("chunked case did not exceed actual grant limit")
	}
	ticket := recentRuntimeTicket{url: envelope.Data.Ticket.ContentURL, cookie: response.cookies[0]}
	serveAll := func(ticket recentRuntimeTicket) {
		if !redis {
			fixture.serve(ticket, http.MethodGet, "", http.StatusOK, string(payload))
			return
		}
		var assembled []byte
		for offset := int64(0); offset < int64(len(payload)); offset += envelope.Data.MaxRequestBytes {
			end := min(offset+envelope.Data.MaxRequestBytes, int64(len(payload)))
			part := fixture.request(http.MethodGet, ticket.url, "", "", "", "", fmt.Sprintf("bytes=%d-%d", offset, end-1), ticket.cookie)
			fixture.requireResponse(part, http.StatusPartialContent)
			assembled = append(assembled, part.body...)
		}
		if !bytes.Equal(assembled, payload) || sha256.Sum256(assembled) != sha256.Sum256(payload) {
			t.Fatal("ranged download did not reproduce original bytes")
		}
	}
	if !redis {
		fixture.serve(ticket, http.MethodHead, "", http.StatusOK, "")
	}
	serveAll(ticket)
	fixture.serve(ticket, http.MethodGet, "bytes=0-6", http.StatusPartialContent, string(payload[:7]))
	permissionTicketResponse := fixture.request(http.MethodPost, url, `{"schema_version":1}`, base.token, "", proof, "", nil)
	fixture.requireResponse(permissionTicketResponse, http.StatusOK)
	var permissionTicket struct {
		Data struct {
			State  string                   `json:"state"`
			Ticket content.TicketDescriptor `json:"ticket"`
		} `json:"data"`
	}
	if json.Unmarshal(permissionTicketResponse.body, &permissionTicket) != nil || permissionTicket.Data.State != "ready" || len(permissionTicketResponse.cookies) != 1 {
		t.Fatalf("permission ticket: %s", permissionTicketResponse.body)
	}
	if err := base.db.Model(&model.User{}).Where("id = ?", user.ID).Update("role", "viewer").Error; err != nil {
		t.Fatal(err)
	}
	denied := fixture.request(http.MethodGet, permissionTicket.Data.Ticket.ContentURL, "", "", "", "", "bytes=0-6", permissionTicketResponse.cookies[0])
	if err := base.db.Model(&model.User{}).Where("id = ?", user.ID).Update("role", "admin").Error; err != nil {
		t.Fatal(err)
	}
	if denied.err != nil || denied.status < 400 || len(denied.body) != 0 {
		t.Fatalf("revoked permission status=%d body=%q err=%v", denied.status, denied.body, denied.err)
	}
	var repair databaseDriftRepairView
	base.request(http.MethodGet, repairURL, nil, http.StatusOK, &repair)
	if repair.State != "available" || repair.NewLocation == "" || repair.NewLocation == path {
		t.Fatalf("unexpected repair preview: %+v", repair)
	}
	if drift {
		if err := base.db.Model(&model.Node{}).Where("id = ?", task.NodeID).Update("host", "192.0.2.30").Error; err != nil {
			t.Fatal(err)
		}
		base.request(http.MethodPost, repairURL, map[string]any{"revision": repair.Revision, "resume_schedule": false}, http.StatusConflict, nil)
		base.request(http.MethodGet, repairURL, nil, http.StatusOK, &repair)
		if !repair.CanRepair || !repair.ConfigurationChanged || repair.OldCopy == nil || !repair.OldCopy.ConfigurationChanged || repair.OldCopy.RunID != run.ID {
			t.Fatalf("refreshed drift preview: %+v", repair)
		}
	}
	base.request(http.MethodPost, repairURL, map[string]any{"revision": repair.Revision, "resume_schedule": false}, http.StatusOK, &repair)
	if repair.State != "ready" || repair.OldCopy == nil || repair.OldCopy.RunID != run.ID {
		t.Fatalf("repair did not complete: %+v", repair)
	}
	if drift {
		var repairedTask model.Task
		if err := base.db.First(&repairedTask, task.ID).Error; err != nil || repairedTask.RsyncTarget != repair.NewLocation || repairedTask.RsyncTarget == path || repairedTask.RsyncSource != "" || repairedTask.Enabled {
			t.Fatalf("unsafe repaired task: %+v err=%v", repairedTask, err)
		}
		if info, err := os.Stat(repair.NewLocation); err != nil || !info.IsDir() {
			t.Fatalf("new destination is not a directory: %v", err)
		}
		var verified databaseDriftRepairView
		base.request(http.MethodPost, repairURL+"/verify", map[string]any{}, http.StatusOK, &verified)
		if verified.OldCopy == nil || verified.OldCopy.RunID != run.ID || verified.OldCopy.Integrity != "passed" {
			t.Fatalf("after repair verification: %+v", verified)
		}
		var again struct {
			ID string `json:"artifact_id"`
		}
		base.request(http.MethodPost, repairURL+"/artifact", map[string]any{}, http.StatusOK, &again)
		if again.ID != artifact.ID {
			t.Fatalf("artifact identity changed after repair: %q != %q", again.ID, artifact.ID)
		}
		var count int64
		if err := base.db.Model(&model.TaskRun{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil || count != 6 {
			t.Fatalf("repair started a backup: count=%d err=%v", count, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, payload) {
			t.Fatalf("repair changed original bytes: %v", err)
		}
	}
	secondToken, err := base.jwt.GenerateToken(user)
	if err != nil {
		t.Fatal(err)
	}
	response = fixture.request(http.MethodPost, url, `{"schema_version":1}`, secondToken, "", proof, "", nil)
	fixture.requireResponse(response, http.StatusOK)
	var second struct {
		Data struct {
			State  string                   `json:"state"`
			Ticket content.TicketDescriptor `json:"ticket"`
		} `json:"data"`
	}
	if json.Unmarshal(response.body, &second) != nil || second.Data.State != "ready" || len(response.cookies) != 1 {
		t.Fatalf("second ticket response=%s", response.body)
	}
	secondCookie := response.cookies[0]
	serveAll(recentRuntimeTicket{url: second.Data.Ticket.ContentURL, cookie: secondCookie})
	if err := base.db.Model(&model.BackupAssetProcessingJob{}).Where("recovery_point_id = ?", artifact.PointID).Update("entry_fingerprint", strings.Repeat("f", 64)).Error; err != nil {
		t.Fatal(err)
	}
	response = fixture.request(http.MethodGet, ticket.url, "", "", "", "", "", ticket.cookie)
	if response.err != nil || response.status < 400 {
		t.Fatalf("stale clearance delivered status=%d err=%v", response.status, response.err)
	}
	if err := base.db.Model(&model.BackupAssetProcessingJob{}).Where("recovery_point_id = ?", artifact.PointID).Update("entry_fingerprint", entries[0].Fingerprint).Error; err != nil {
		t.Fatal(err)
	}
	response = fixture.request(http.MethodPost, url, `{"schema_version":1}`, base.token, "", proof, "", nil)
	fixture.requireResponse(response, http.StatusOK)
	var third struct {
		Data struct {
			State  string                   `json:"state"`
			Ticket content.TicketDescriptor `json:"ticket"`
		} `json:"data"`
	}
	if json.Unmarshal(response.body, &third) != nil || third.Data.State != "ready" || len(response.cookies) != 1 {
		t.Fatalf("third ticket response=%s", response.body)
	}
	thirdCookie := response.cookies[0]
	if err := base.jwt.RevokeToken(secondToken); err != nil {
		t.Fatal(err)
	}
	response = fixture.request(http.MethodGet, second.Data.Ticket.ContentURL, "", "", "", "", "", secondCookie)
	if response.err != nil || response.status < 400 {
		t.Fatalf("revoked session delivered status=%d err=%v", response.status, response.err)
	}
	changed := append([]byte(nil), payload...)
	changed[len(changed)-1] ^= 1
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	response = fixture.request(http.MethodGet, third.Data.Ticket.ContentURL, "", "", "", "", "bytes=0-6", thirdCookie)
	if response.err != nil || response.status < 400 {
		t.Fatalf("changed source delivered status=%d err=%v", response.status, response.err)
	}
}
