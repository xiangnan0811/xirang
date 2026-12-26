package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/ga"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/config"
	"xirang/backend/internal/database"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"

	"gorm.io/gorm"
)

type pendingPublicationCheck struct{ pending bool }

func (p *pendingPublicationCheck) ReconcileInterruptedRuns(context.Context, int) (bool, error) {
	return p.pending, nil
}

func TestPublicationResumeCannotEnableOtherOperations(t *testing.T) {
	fixture := newAdmissionControllerFixture(t, false, nil)
	fixture.initialize(t)
	r := &Runtime{admission: fixture.controller, automation: &assetAutomation{}}
	r.automation.pendingStartup.Store(true)
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), resumePublicationKey{}, &resumePublication{owner: r}))
	defer cancel()
	for _, operation := range allResticOperations {
		token, err := r.admission.Acquire(ctx, operation)
		if err != nil {
			t.Fatal(err)
		}
		settlement := operation == publication.OperationReconcile || operation == publication.OperationManifest
		if (token.Mode() == publication.AdmissionManaged) != settlement {
			t.Errorf("%s granted mode %s", operation, token.Mode())
		}
		_ = token.Close()
	}
	if r.businessReady() {
		t.Fatal("prospective reconciliation opened user access")
	}
	cancel()
	if publicationResume(ctx) != nil {
		t.Fatal("settlement context survived cancellation")
	}
	if mode, err := r.admission.CurrentMode(); err != nil || mode != publication.AdmissionPristineLegacy {
		t.Fatalf("changed public mode: %s %v", mode, err)
	}
}

func TestAutomaticAssetRecoverySQLite(t *testing.T) {
	testAutomaticAssetRecovery(t, openAutomationSQLite(t), false)
}

func TestAutomaticAssetInterruptedPublicationAndShutdown(t *testing.T) {
	testAutomaticAssetRecovery(t, openAutomationSQLite(t), true)
}

func openAutomationSQLite(t *testing.T) *gorm.DB {
	t.Helper()
	enableRuntimeLifecycleAcceptanceEncryption(t)
	db, err := database.Open(config.Config{DBType: "sqlite", SQLitePath: filepath.Join(t.TempDir(), "assets.db")})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := database.RunMigrations(db, "sqlite"); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestAutomaticAssetRecoveryPostgres(t *testing.T) {
	testAutomaticAssetRecovery(t, newRuntimeLifecycleAcceptancePostgresDB(t), false)
}

func TestAutomaticAssetInterruptedPublicationAndShutdownPostgres(t *testing.T) {
	testAutomaticAssetRecovery(t, newRuntimeLifecycleAcceptancePostgresDB(t), true)
}

func testAutomaticAssetRecovery(t *testing.T, db *gorm.DB, late bool) {
	t.Helper()
	t.Setenv("BACKUP_ASSETS_ENABLED", "")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	svc := settings.NewService(db)
	if err := svc.Update("backup_assets.content_cache_enabled", "false"); err != nil {
		t.Fatal(err)
	}
	clock := &runtimeLifecycleAcceptanceClock{now: time.Now().UTC().Truncate(time.Microsecond)}
	var unresolved model.RecoveryPoint
	if late {
		now := clock.Now()
		repo := model.BackupRepository{ID: strings.Repeat("7", 32), ProviderKind: "restic", DisplayName: "pending", VersionMode: "native_snapshot", Status: "offline", CapabilityRevision: 1, ImmutabilityLevel: "mutable"}
		if err := db.Create(&repo).Error; err != nil {
			t.Fatal(err)
		}
		lineage, err := backupasset.EncodePublicationLineage(backupasset.PublicationLineageV1{Version: 1, TaskRepositoryLinkID: strings.Repeat("8", 32), TaskID: 51, TaskRunID: 52, Trigger: "manual", PublicationMode: "native_snapshot", PointCodecVersion: 1, TagCodecVersion: 1, StartedAt: now.Add(-time.Minute), PreparedAt: now.Add(-time.Second), PointDeadlineAt: now.Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		consistency, err := backupasset.EncodePublicationConsistency(backupasset.PublicationConsistencyV1{Version: 1, PublicationRevision: 1, Provider: backupasset.ProviderRestic, LastAttemptAt: &now, AttemptCount: 1})
		if err != nil {
			t.Fatal(err)
		}
		unresolved = model.RecoveryPoint{ID: strings.Repeat("9", 32), RepositoryID: repo.ID, Semantics: "native_snapshot", State: "preparing", LineageJSON: lineage, ConsistencyJSON: consistency, FidelityJSON: "{}", CapabilitiesJSON: "{}", CapabilityRevision: 1, ImmutabilityLevel: "mutable", PhysicalAvailability: "unknown", HoldState: "none"}
		if err := db.Create(&unresolved).Error; err != nil {
			t.Fatal(err)
		}
	}
	transport := &runtimeTransportFake{}
	r, err := New(Dependencies{DB: db, Settings: svc, Now: clock.Now, Transport: transport, StreamTransport: transport, StagedPayload: &runtimeStagedPayloadFake{}, Metrics: publication.NoopMetrics{}, ContentMetrics: content.NoopMetrics{}, SessionRevocations: &runtimeSessionRevocationsFake{}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := r.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	}()
	interrupted := &pendingPublicationCheck{pending: true}
	if err := r.SetInterruptedRunReadiness(interrupted); err != nil {
		t.Fatal(err)
	}
	// Simulate a temporarily unavailable key domain at boot. No inventory
	// acknowledgement or second startup is allowed between these observations.
	ready := r.enablement
	if !late {
		r.enablement = ExistingInstallBlocked()
	}
	if err := r.StartupPass(ctx); err != nil {
		t.Fatal(err)
	}
	if live, err := r.FeatureLive(); err != nil || live {
		t.Fatalf("blocked startup %v/%v", live, err)
	}
	if err := r.allowRetentionClaim(ctx, db, "repo"); err == nil {
		t.Fatal("cleanup while blocked")
	}
	r.enablement = ready
	if pending, err := r.RunInventory(ctx); err != nil || pending.State != "checking" || !pending.Retrying || pending.Capabilities.Publication {
		t.Fatalf("pending publication: %+v/%v", pending, err)
	}
	if live, err := r.FeatureLive(); err != nil || live {
		t.Fatalf("pending publication opened the gate: %v/%v", live, err)
	}
	interrupted.pending = false
	if late {
		// Remain explicitly off until the old attempt's deadline. Re-enable via
		// DELETE override: the committed switch is still false during settlement.
		if err := r.TransitionFeature(ctx, false, func() error { return svc.Update("backup_assets.enabled", "false") }); err != nil {
			t.Fatal(err)
		}
		clock.Set(clock.Now().Add(2 * time.Minute))
		err := svc.WithBackupAssetMutation(ctx, func(current map[string]string) error {
			effective := make(map[string]string, len(current))
			for k, v := range current {
				effective[k] = v
			}
			effective["backup_assets.enabled"] = "true"
			return r.TransitionBackupAssetSettingsContext(ctx, current, map[string]string{"backup_assets.enabled": "true"}, effective, backupasset.ExportConfig{}, func(ctx context.Context) error {
				var point model.RecoveryPoint
				if err := db.WithContext(ctx).First(&point, "id = ?", unresolved.ID).Error; err != nil {
					return err
				}
				if point.State != "failed" || svc.GetEffective("backup_assets.enabled") != "false" {
					return errors.New("publication still unresolved before reopening")
				}
				return svc.DeleteContext(ctx, "backup_assets.enabled")
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	report, err := r.RunInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.State != "running" || report.Source != "default" || !report.Requested || !report.Capabilities.Publication || !report.Capabilities.Content || !report.Capabilities.Search || report.LastCheckedAt == nil {
		t.Fatalf("incomplete recovery %+v", report)
	}
	token, err := r.admission.Acquire(ctx, publication.OperationEvidenceBackup)
	if err != nil {
		t.Fatal(err)
	}
	if mode := token.Mode(); mode != publication.AdmissionManaged {
		t.Errorf("unexpected mode %s", mode)
	}
	if err := token.Close(); err != nil {
		t.Fatal(err)
	}
	var install model.BackupAssetInstallation
	if err := db.Where("slot=1").First(&install).Error; err != nil {
		t.Fatal(err)
	}
	if install.EnablementSucceededAt == nil || install.AckAt != nil || install.AckActorID != nil {
		t.Fatalf("unexpected success/ack: %+v", install)
	}
	var overrides int64
	if err := db.Model(&model.SystemSetting{}).Where("key=?", "backup_assets.enabled").Count(&overrides).Error; err != nil || overrides != 0 {
		t.Fatalf("auto enable changed user setting %d/%v", overrides, err)
	}
	if err := r.allowRetentionClaim(ctx, db, "repo"); err == nil {
		t.Fatal("missing repository allowed to claim a recovery point")
	}
	identity := "test-verified-repository"
	repo := model.BackupRepository{ID: strings.Repeat("1", 32), RepositoryIdentity: &identity, ProviderKind: "restic", DisplayName: "verified", VersionMode: "native_snapshot", Status: "online", CapabilityRevision: 1, ImmutabilityLevel: "mutable"}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	binding := model.RepositoryAccessBinding{ID: strings.Repeat("2", 32), RepositoryID: repo.ID, BindingKind: "restic", EncryptedConfig: `{}`, ConfigFingerprint: strings.Repeat("a", 64), Status: "active"}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.allowRetentionClaim(ctx, db, repo.ID); err != nil {
		t.Fatalf("active repository rejected by runtime: %v", err)
	}
	if err := db.Model(&repo).Update("status", "disconnected").Error; err != nil {
		t.Fatal(err)
	}
	if err := r.allowRetentionClaim(ctx, db, repo.ID); err == nil {
		t.Fatal("disconnected repository admitted")
	}
	r.startupInventoryUnobserved.Store(true)
	if _, err := r.admission.Acquire(ctx, publication.OperationEvidenceBackup); err == nil {
		t.Fatal("issued publication after inventory failure")
	}
	if err := r.allowAutoConnect(ctx, db); !errors.Is(err, ga.ErrEnablementBlocked) {
		t.Fatalf("auto connect gate %v", err)
	}
	if _, err := r.RunInventory(ctx); err != nil {
		t.Fatal(err)
	}
	// A worker claim admitted earlier must drain before close, and one
	// arriving after drain starts must observe the resulting disabled mode.
	release, err := r.acquireClaimLease(ctx)
	if err != nil {
		t.Fatal(err)
	}
	draining := make(chan struct{})
	finishClose := make(chan struct{})
	closeResult := make(chan error, 1)
	go func() {
		closeResult <- r.TransitionFeature(ctx, false, func() error {
			close(draining)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-finishClose:
			}
			return svc.Update("backup_assets.enabled", "false")
		})
	}()
	release()
	select {
	case <-draining:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := r.allowAutoConnect(ctx, db); !errors.Is(err, ga.ErrEnablementBlocked) {
		t.Errorf("automatic connection admitted during settings transition: %v", err)
	}
	waiting, stop := context.WithCancel(ctx)
	stop()
	if _, err := r.acquireClaimLease(waiting); !errors.Is(err, context.Canceled) {
		t.Errorf("claim admitted while closing: %v", err)
	}
	close(finishClose)
	if err := <-closeResult; err != nil {
		t.Fatal(err)
	}
	if _, err := r.acquireClaimLease(ctx); err == nil {
		t.Fatal("claim admitted after close")
	}
	disabled, err := r.RunInventory(ctx)
	if err != nil || disabled.State != "disabled" || disabled.Requested || disabled.Capabilities.Publication {
		t.Fatalf("explicit close was ignored %+v/%v", disabled, err)
	}
	// While a committed enable is still being prepared, neither manual nor
	// automatic connection may treat the transient database value as live.
	injected := errors.New("post-persist preparation failed")
	err = r.TransitionFeature(ctx, true, func() error {
		if err := svc.Update("backup_assets.enabled", "true"); err != nil {
			return err
		}
		if err := r.allowAutoConnect(ctx, db); !errors.Is(err, ga.ErrEnablementBlocked) {
			t.Errorf("transient true enabled auto-link: %v", err)
		}
		return injected
	})
	if !errors.Is(err, injected) || svc.GetEffective("backup_assets.enabled") != "false" {
		t.Fatalf("activation rollback %v", err)
	}
	if !late {
		return
	}
	// Interrupt a real, in-flight inventory pass and verify Shutdown joins it
	// even when its Run parent has not been canceled by the caller.
	if err := svc.Update("backup_assets.enabled", "true"); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	const hook = "test:hold-automation-task-observation"
	if err := db.Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) {
		if tx.Statement.Table != "tasks" {
			return
		}
		select {
		case <-entered:
			return
		default:
			close(entered)
		}
		<-tx.Statement.Context.Done()
		_ = tx.AddError(tx.Statement.Context.Err())
	}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Callback().Query().Remove(hook) }()
	go r.runAutomation(ctx)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	closeCtx, closeCancel := context.WithTimeout(ctx, 3*time.Second)
	defer closeCancel()
	if err := r.Shutdown(closeCtx); err != nil {
		t.Fatal(err)
	}
	if r.automation.checking() {
		t.Fatal("inventory still running after shutdown")
	}
}
