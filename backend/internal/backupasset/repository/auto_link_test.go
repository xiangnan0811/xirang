package repository

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
)

type autoLinkContextProber func(context.Context, provider.AccessBinding) (provider.RepositoryObservation, error)

func (probe autoLinkContextProber) Probe(ctx context.Context, binding provider.AccessBinding, _ provider.OperationLimits) (provider.RepositoryObservation, error) {
	return probe(ctx, binding)
}

type autoLinkGrantQueryTrace struct {
	logger.Interface
	rows   []int64
	sizes  []int
	onRisk func(context.Context)
}

func (trace *autoLinkGrantQueryTrace) Trace(ctx context.Context, begin time.Time, query func() (string, int64), err error) {
	sql, rows := query()
	if strings.Contains(sql, "backup_asset_auto_links AS g") {
		trace.rows = append(trace.rows, rows)
		size := 0
		if _, tail, ok := strings.Cut(sql, "g.task_id IN ("); ok {
			values, _, _ := strings.Cut(tail, ")")
			size = strings.Count(values, ",") + 1
			if trace.onRisk != nil {
				hook := trace.onRisk
				trace.onRisk = nil
				hook(ctx)
			}
		}
		trace.sizes = append(trace.sizes, size)
	}
	trace.Interface.Trace(ctx, begin, func() (string, int64) { return sql, rows }, err)
}

func tracedAutoLinkDB(db *gorm.DB) (*gorm.DB, *autoLinkGrantQueryTrace) {
	trace := &autoLinkGrantQueryTrace{Interface: db.Logger}
	return db.Session(&gorm.Session{Logger: trace}), trace
}

func seedAutoLinkResticSuccess(t *testing.T, db *gorm.DB, taskID uint) {
	t.Helper()
	var task model.Task
	if err := db.Preload("Node").First(&task, taskID).Error; err != nil {
		t.Fatal(err)
	}
	if task.PolicyID != nil {
		var policy model.Policy
		if err := db.First(&policy, *task.PolicyID).Error; err != nil {
			t.Fatal(err)
		}
		task.Policy = &policy
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, TriggerType: "manual", Status: model.TaskRunStatusSuccess, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
}

type timedAutoLinkTransport struct {
	delay     time.Duration
	remaining []time.Duration
}

func (transport *timedAutoLinkTransport) Run(ctx context.Context, invocation provider.CommandInvocation, _ provider.OperationLimits) (provider.CommandOutput, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return provider.CommandOutput{}, errors.New("command deadline missing")
	}
	transport.remaining = append(transport.remaining, time.Until(deadline))
	timer := time.NewTimer(transport.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return provider.CommandOutput{}, ctx.Err()
	case <-timer.C:
	}
	switch invocation.Operation {
	case provider.OperationResticVersion:
		return provider.CommandOutput{Stdout: []byte("restic 0.18.0")}, nil
	case provider.OperationResticConfig:
		return provider.CommandOutput{Stdout: []byte(`{"version":2,"id":"` + strings.Repeat("a", 64) + `"}`)}, nil
	default:
		return provider.CommandOutput{}, errors.New("unexpected operation")
	}
}

func (*timedAutoLinkTransport) Open(context.Context, provider.CommandInvocation, provider.OperationLimits, int64) (provider.ReadHandle, error) {
	return nil, errors.New("unexpected stream")
}

func TestAutoConnectHealthyProbeAllowsFullCommandBudgets(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	settings := completeRepositoryFoundationSettings(true)
	settings["backup_assets.provider_operation_timeout"] = "5s"
	limits, err := provider.NewMetadataOperationLimits(5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	transport := &timedAutoLinkTransport{delay: 3 * time.Second}
	adapter, err := provider.NewResticAdapter(transport, provider.NewCursorCodec(backupasset.NewKeyring(db, time.Now), time.Now, time.Hour), limits, 100, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRestic, provider.Registration{Prober: adapter}); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{DB: db, Foundation: backupasset.NewFoundationService(settings), Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	started := time.Now()
	if err := service.AutoConnectBackground(context.Background(), context.Background()); err != nil {
		t.Fatalf("two healthy commands totaling over one operation timeout: %v", err)
	}
	if time.Since(started) <= 5*time.Second || len(transport.remaining) != 2 {
		t.Fatalf("probe duration=%s command deadlines=%v", time.Since(started), transport.remaining)
	}
	for _, remaining := range transport.remaining {
		if remaining <= 2*time.Second || remaining > 5*time.Second {
			t.Fatalf("command did not receive a fresh timeout: %v", transport.remaining)
		}
	}
}

type stalledAutoLinkTransport struct {
	deadline chan time.Duration
}

func (transport *stalledAutoLinkTransport) Run(ctx context.Context, _ provider.CommandInvocation, _ provider.OperationLimits) (provider.CommandOutput, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		transport.deadline <- 0
	} else {
		transport.deadline <- time.Until(deadline)
	}
	<-ctx.Done()
	return provider.CommandOutput{}, ctx.Err()
}

func (*stalledAutoLinkTransport) Open(context.Context, provider.CommandInvocation, provider.OperationLimits, int64) (provider.ReadHandle, error) {
	return nil, errors.New("unexpected stream")
}

type autoLinkAuditContextSpy struct {
	contexts []error
}

func (spy *autoLinkAuditContextSpy) Write(ctx context.Context, _ backupasset.AuditEventInput) error {
	spy.contexts = append(spy.contexts, ctx.Err())
	return nil
}

func TestAutoConnectBackgroundRejectsExpiredOrdinaryContext(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	service, _ := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, &scriptedProber{})
	ordinary, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := service.AutoConnectBackground(context.Background(), ordinary); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired ordinary context was revived: %v", err)
	}
}

func TestAutoConnectRiskPreflightOutlivesOrdinaryDeadline(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	for i := range 101 {
		task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
		seedAutoLinkResticSuccess(t, db, task.ID)
		autoLinkIntegrationGrant(t, db, task.ID, 1)
	}
	traced, trace := tracedAutoLinkDB(db)
	ordinary, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var preflightRemaining time.Duration
	trace.onRisk = func(ctx context.Context) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("risk preflight has no deadline")
		}
		preflightRemaining = time.Until(deadline)
		<-ordinary.Done()
	}
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		digest := sha256.Sum256([]byte(binding.Locator))
		return testObservation(backupasset.ProviderRestic, fmt.Sprintf("%s%x", provider.NativeResticIdentityPrefix, digest)), nil
	}}
	service, wakes := autoLinkIntegrationService(t, traced, backupasset.ProviderRestic, prober)
	if err := service.AutoConnectBackground(context.Background(), ordinary); err != nil {
		t.Fatalf("risk preflight after ordinary expiry: %v", err)
	}
	if ordinary.Err() != context.DeadlineExceeded || prober.calls != 101 || *wakes != 1 || preflightRemaining <= 6*time.Minute || preflightRemaining > 6*time.Minute+3*time.Second {
		t.Fatalf("ordinary=%v probes=%d wakes=%d preflight budget=%s", ordinary.Err(), prober.calls, *wakes, preflightRemaining)
	}
}

func TestAutoConnectRiskPreflightHonorsShutdownAndManualDeadline(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(fmt.Sprintf("manual=%t", manual), func(t *testing.T) {
			db := autoLinkIntegrationDB(t)
			for i := range 2 {
				task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
				seedAutoLinkResticSuccess(t, db, task.ID)
				autoLinkIntegrationGrant(t, db, task.ID, 1)
			}
			traced, trace := tracedAutoLinkDB(db)
			prober := &scriptedProber{}
			service, wakes := autoLinkIntegrationService(t, traced, backupasset.ProviderRestic, prober)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if manual {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, time.Second)
				defer stop()
			}
			trace.onRisk = func(context.Context) {
				if !manual {
					cancel()
				}
				<-ctx.Done()
			}
			var err error
			if manual {
				err = service.AutoConnect(ctx)
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("manual deadline: %v", err)
				}
			} else {
				err = service.AutoConnectBackground(ctx, ctx)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("shutdown: %v", err)
				}
			}
			if prober.calls != 0 || *wakes != 0 {
				t.Fatalf("canceled preflight: probes=%d wakes=%d", prober.calls, *wakes)
			}
		})
	}
}

func TestAutoConnectProbeBoundsStalledTransportAndKeepsAuditContext(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	for i := range 2 {
		task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
		seedAutoLinkResticSuccess(t, db, task.ID)
		autoLinkIntegrationGrant(t, db, task.ID, 1)
	}
	settings := completeRepositoryFoundationSettings(true)
	settings["backup_assets.provider_operation_timeout"] = "5s"
	transport := &stalledAutoLinkTransport{deadline: make(chan time.Duration, 1)}
	limits, err := provider.NewMetadataOperationLimits(5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := provider.NewResticAdapter(transport, provider.NewCursorCodec(backupasset.NewKeyring(db, time.Now), time.Now, time.Hour), limits, 100, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRestic, provider.Registration{Prober: adapter}); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{DB: db, Foundation: backupasset.NewFoundationService(settings), Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- service.AutoConnectBackground(ctx, ctx) }()
	var remaining time.Duration
	select {
	case remaining = <-transport.deadline:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("provider did not reach transport setup")
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown did not cancel stalled transport: %v", err)
	}
	if remaining <= 0 || remaining > 5*time.Second {
		t.Fatalf("stalled setup inherited excessive deadline: %s", remaining)
	}

	spy := &autoLinkAuditContextSpy{}
	fresh := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		digest := sha256.Sum256([]byte(binding.Locator))
		return testObservation(backupasset.ProviderRestic, fmt.Sprintf("%s%x", provider.NativeResticIdentityPrefix, digest)), nil
	}}
	retry, _ := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, fresh)
	retry.audit = spy
	if err := retry.AutoConnect(context.Background()); err != nil {
		t.Fatalf("retry after canceled setup: %v", err)
	}
	if len(spy.contexts) != 2 || spy.contexts[0] != nil || spy.contexts[1] != nil {
		t.Fatalf("success audit used canceled probe context: %v", spy.contexts)
	}
}

func TestAutoConnectExpiredFirstKeyRollsBackWholeCommit(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	now := time.Now().UTC()
	expires := now.Add(time.Minute)
	key := model.SSHKey{Name: "early-expiry", Username: "reader", KeyType: "auto", PrivateKey: "fixture", Fingerprint: "early-expiry", ExpiresAt: &expires}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
		if i == 0 {
			if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Updates(map[string]any{"auth_type": "key", "ssh_key_id": key.ID}).Error; err != nil {
				t.Fatal(err)
			}
		}
		seedAutoLinkResticSuccess(t, db, task.ID)
		autoLinkIntegrationGrant(t, db, task.ID, 1)
	}
	changed := false
	if err := db.Callback().Create().After("gorm:create").Register("test:expire-first-probe-key", func(tx *gorm.DB) {
		if tx.Statement.Table == "task_repository_links" && !changed {
			changed = true
			now = expires
		}
	}); err != nil {
		t.Fatal(err)
	}
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		digest := sha256.Sum256([]byte(binding.Locator))
		return testObservation(backupasset.ProviderRestic, fmt.Sprintf("%s%x", provider.NativeResticIdentityPrefix, digest)), nil
	}}
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	service.now = func() time.Time { return now }
	err := service.AutoConnect(context.Background())
	if !changed || !errors.Is(err, backupasset.ErrConflict) || *wakes != 0 {
		t.Fatalf("expired key after first write: changed=%t error=%v wakes=%d", changed, err, *wakes)
	}
	if counts := autoLinkIntegrationCounts(t, db); counts != [4]int64{} {
		t.Fatalf("expired key committed partial group: counts=%v", counts)
	}
}

func TestAutoConnectRetryRechecksExpiredCredential(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	now := time.Now().UTC()
	expires := now.Add(time.Minute)
	key := model.SSHKey{Name: "retry-expiry", Username: "reader", KeyType: "auto", PrivateKey: "fixture", Fingerprint: "retry-expiry", ExpiresAt: &expires}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Updates(map[string]any{"auth_type": "key", "ssh_key_id": key.ID}).Error; err != nil {
		t.Fatal(err)
	}
	seedAutoLinkResticSuccess(t, db, task.ID)
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	attempts := 0
	if err := db.Callback().Create().After("gorm:create").Register("test:expire-before-retry", func(tx *gorm.DB) {
		if tx.Statement.Table == "task_repository_links" {
			attempts++
			now = expires
			_ = tx.AddError(errConnectRepositoryPrelockRetry)
		}
	}); err != nil {
		t.Fatal(err)
	}
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+strings.Repeat("a", 64))}
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	service.now = func() time.Time { return now }
	err := service.AutoConnect(context.Background())
	if attempts != 1 || !errors.Is(err, backupasset.ErrConflict) || *wakes != 0 {
		t.Fatalf("expired retry: attempts=%d error=%v wakes=%d", attempts, err, *wakes)
	}
	if counts := autoLinkIntegrationCounts(t, db); counts != [4]int64{} {
		t.Fatalf("expired retry committed: counts=%v", counts)
	}
}

func TestAutoConnectKeyExpiryCancelsStalledTransaction(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	// As in serializeFirstBackupTestDB, pin the shared-memory DB and leave
	// one slot so counts wait for database/sql's asynchronous rollback.
	pool.SetMaxOpenConns(2)
	keep, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := keep.Close(); err != nil {
			t.Error(err)
		}
	}()
	expires := time.Now().Add(time.Second)
	key := model.SSHKey{Name: "stalled-expiry", Username: "reader", KeyType: "auto", PrivateKey: "fixture", Fingerprint: "stalled-expiry", ExpiresAt: &expires}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Updates(map[string]any{"auth_type": "key", "ssh_key_id": key.ID}).Error; err != nil {
		t.Fatal(err)
	}
	seedAutoLinkResticSuccess(t, db, task.ID)
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	stalled := false
	if err := db.Callback().Create().After("gorm:create").Register("test:stall-until-key-expiry", func(tx *gorm.DB) {
		if tx.Statement.Table == "task_repository_links" && !stalled {
			stalled = true
			<-tx.Statement.Context.Done()
		}
	}); err != nil {
		t.Fatal(err)
	}
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+strings.Repeat("a", 64))}
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	service.now = time.Now
	err = service.AutoConnect(context.Background())
	if !stalled || !errors.Is(err, context.DeadlineExceeded) || *wakes != 0 {
		t.Fatalf("transaction was not canceled at key expiry: stalled=%t error=%v wakes=%d", stalled, err, *wakes)
	}
	if counts := autoLinkIntegrationCounts(t, db); counts != [4]int64{} {
		t.Fatalf("expired transaction committed: counts=%v", counts)
	}
}

func TestAutoConnectBudgetCoversTwoResticCommandsPerRisk(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	for i := range 200 {
		task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
		seedAutoLinkResticSuccess(t, db, task.ID)
		autoLinkIntegrationGrant(t, db, task.ID, 1)
	}
	settings := completeRepositoryFoundationSettings(true)
	settings["backup_assets.provider_operation_timeout"] = "5s"
	var remaining time.Duration
	prober := autoLinkContextProber(func(ctx context.Context, binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		digest := sha256.Sum256([]byte(binding.Locator))
		return testObservation(backupasset.ProviderRestic, fmt.Sprintf("%s%x", provider.NativeResticIdentityPrefix, digest)), nil
	})
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRestic, provider.Registration{Prober: prober}); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{DB: db, Foundation: backupasset.NewFoundationService(settings), Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	service.SetAutoConnectAdmission(func(ctx context.Context, _ *gorm.DB) error {
		if deadline, ok := ctx.Deadline(); ok {
			remaining = time.Until(deadline)
		}
		return nil
	})
	if err := service.AutoConnectBackground(context.Background(), context.Background()); err != nil {
		t.Fatal(err)
	}
	if remaining <= 200*2*5*time.Second {
		t.Fatalf("200 Restic version and config commands lack budget and commit reserve: %s", remaining)
	}
}

func TestAutoConnectOfflineNonRiskResticDoesNotStarveHealthy(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	insertManagedHistoryLatchFixture(t, db, "installation", "", time.Now().UTC())
	for i := range 2 {
		task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
		seedAutoLinkResticSuccess(t, db, task.ID)
		autoLinkIntegrationGrant(t, db, task.ID, 1)
	}
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		if binding.Locator == "/repo-0" {
			return provider.RepositoryObservation{}, errors.New("offline")
		}
		return testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+strings.Repeat("a", 64)), nil
	}}
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	if err := service.AutoConnect(context.Background()); AutoConnectReason(err) != "probe_failed" {
		t.Fatalf("offline reason=%s error=%v", AutoConnectReason(err), err)
	}
	var links []model.TaskRepositoryLink
	if err := db.Find(&links).Error; err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || prober.calls != 2 || *wakes != 1 {
		t.Fatalf("healthy link starved: links=%d probes=%d wakes=%d", len(links), prober.calls, *wakes)
	}
}

func TestAutoConnectExpiresUsedSSHKeyBeforeCommit(t *testing.T) {
	for _, kind := range []string{"restic", "rsync"} {
		t.Run(kind, func(t *testing.T) {
			db := autoLinkIntegrationDB(t)
			now := time.Now().UTC()
			expires := now.Add(time.Minute)
			key := model.SSHKey{Name: "expiry-key", Username: "reader", KeyType: "auto", PrivateKey: "fixture", Fingerprint: "expiry", ExpiresAt: &expires}
			if err := db.Create(&key).Error; err != nil {
				t.Fatal(err)
			}
			task := seedTask(t, db, kind, "/repo", `{"repository_password":"secret"}`)
			if err := db.Model(&model.Node{}).Where("id = ?", task.NodeID).Updates(map[string]any{"auth_type": "key", "ssh_key_id": key.ID}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Preload("Node.SSHKey").First(&task, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: model.TaskRunStatusSuccess, BackupGenerationState: model.TaskRunGenerationStateVerified, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
			if err := db.Create(&run).Error; err != nil {
				t.Fatal(err)
			}
			autoLinkIntegrationGrant(t, db, task.ID, 1)
			prober := scopedObservationProber(backupasset.ProviderRsync)
			if kind == "restic" {
				prober = &scriptedProber{observation: testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+strings.Repeat("a", 64))}
			}
			underlying := prober.probe
			prober.probe = func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
				now = expires
				if underlying != nil {
					return underlying(binding)
				}
				return prober.observation, nil
			}
			service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderKind(kind), prober)
			service.now = func() time.Time { return now }
			err := service.AutoConnect(context.Background())
			if kind == "restic" && (!errors.Is(err, backupasset.ErrConflict) || *wakes != 0) {
				t.Fatalf("expired SSH key accepted: error=%v wakes=%d", err, *wakes)
			}
			if kind == "rsync" && (err != nil || *wakes != 1) {
				t.Fatalf("local Rsync used SSH key: error=%v wakes=%d", err, *wakes)
			}
		})
	}
}

func TestAutoConnectReportsPhysicalIdentityDriftWithUnchangedScope(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := isolatedRsyncDirectoryIdentity(file)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "rsync", target, "")
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	targetIdentity := identity + "|" + isolatedStagePrefix(target) + "test"
	if err := db.Model(&autoLinkGrant{}).Where("task_id = ?", task.ID).Update("target_identity", targetIdentity).Error; err != nil {
		t.Fatal(err)
	}
	beforeScope, err := autoLinkScope(db, task.ID)
	if err != nil || !verifiedIsolatedRsyncTarget(task, targetIdentity) {
		t.Fatalf("initial target identity invalid: %v", err)
	}
	if err := os.Rename(target, target+"-previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	afterScope, err := autoLinkScope(db, task.ID)
	if err != nil || afterScope != beforeScope || verifiedIsolatedRsyncTarget(task, targetIdentity) {
		t.Fatalf("fixture did not isolate physical identity drift: scope unchanged=%t error=%v", afterScope == beforeScope, err)
	}
	prober := scopedObservationProber(backupasset.ProviderRsync)
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRsync, prober)
	err = service.AutoConnect(context.Background())
	if !errors.Is(err, backupasset.ErrConflict) || AutoConnectReason(err) != "risk_or_identity_changed" || prober.calls != 0 || *wakes != 0 {
		t.Fatalf("identity drift: error=%v reason=%s probes=%d wakes=%d", err, AutoConnectReason(err), prober.calls, *wakes)
	}
}

func TestAutoConnectOrdinaryMutablePageRemainsBounded(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	for i := range 101 {
		task := seedTask(t, db, "rsync", fmt.Sprintf("/repo-%d", i), `{}`)
		if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: model.TaskRunStatusSuccess, BackupGenerationState: model.TaskRunGenerationStateVerified, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		autoLinkIntegrationGrant(t, db, task.ID, 1)
	}
	prober := scopedObservationProber(backupasset.ProviderRsync)
	traced, trace := tracedAutoLinkDB(db)
	service, _ := autoLinkIntegrationService(t, traced, backupasset.ProviderRsync, prober)
	if err := service.AutoConnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 100 || prober.calls != 100 || len(trace.rows) != 1 || trace.rows[0] != 100 || trace.sizes[0] != 0 {
		t.Fatalf("first page: links=%d probes=%d query rows=%v sizes=%v", count, prober.calls, trace.rows, trace.sizes)
	}
}

func TestAutoConnectCoversMoreThanOneGrantPage(t *testing.T) {
	for _, size := range []int{99, 100, 101, 200} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			db := autoLinkIntegrationDB(t)
			prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
				digest := sha256.Sum256([]byte(binding.Locator))
				return testObservation(backupasset.ProviderRestic, fmt.Sprintf("%s%x", provider.NativeResticIdentityPrefix, digest)), nil
			}}
			for i := range size {
				task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
				seedAutoLinkResticSuccess(t, db, task.ID)
				autoLinkIntegrationGrant(t, db, task.ID, 1)
			}
			traced, trace := tracedAutoLinkDB(db)
			service, wakes := autoLinkIntegrationService(t, traced, backupasset.ProviderRestic, prober)
			if err := service.AutoConnect(context.Background()); err != nil {
				t.Fatalf("complete authorized risk group: %v", err)
			}
			var count int64
			if err := db.Model(&model.TaskRepositoryLink{}).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if count != int64(size) || *wakes != 1 || prober.calls != size {
				t.Fatalf("links=%d wakes=%d probes=%d, want %d links and probes and one wake", count, *wakes, prober.calls, size)
			}
			if len(trace.rows) != 1+(size+99)/100 {
				t.Fatalf("grant queries rows=%v sizes=%v", trace.rows, trace.sizes)
			}
			for i, pageSize := range trace.sizes[1:] {
				if pageSize < 1 || pageSize > 100 || trace.rows[i+1] != int64(pageSize) {
					t.Fatalf("risk query rows=%v sizes=%v", trace.rows, trace.sizes)
				}
			}
			if err := service.AutoConnect(context.Background()); err != nil || *wakes != 1 || prober.calls != size {
				t.Fatalf("duplicate retry: error=%v wakes=%d probes=%d", err, *wakes, prober.calls)
			}
		})
	}
}

func TestAutoConnectReportsBlockedAuthorization(t *testing.T) {
	for _, change := range []string{"actor", "scope"} {
		t.Run(change, func(t *testing.T) {
			db := autoLinkIntegrationDB(t)
			task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
			seedAutoLinkResticSuccess(t, db, task.ID)
			autoLinkIntegrationGrant(t, db, task.ID, 1)
			var err error
			want := "authorization"
			if change == "actor" {
				err = db.Model(&autoLinkGrant{}).Where("task_id = ?", task.ID).Update("actor_id", 0).Error
			} else {
				want = "risk_or_identity_changed"
				err = db.Model(&model.Task{}).Where("id = ?", task.ID).Update("rsync_target", "/changed").Error
			}
			if err != nil {
				t.Fatal(err)
			}
			prober := &scriptedProber{}
			service, _ := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
			err = service.AutoConnect(context.Background())
			if err == nil || AutoConnectReason(err) != want || prober.calls != 0 {
				t.Fatalf("blocked grant: reason=%s error=%v probes=%d", AutoConnectReason(err), err, prober.calls)
			}
		})
	}
}

func TestAutoConnectRejectsChangedGrantActorDuringProbe(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	if err := db.Create(&model.User{ID: 2, Username: "other-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
		if err := db.Model(&autoLinkGrant{}).Where("task_id = ?", task.ID).Update("actor_id", 2).Error; err != nil {
			t.Fatal(err)
		}
		return testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+strings.Repeat("a", 64)), nil
	}}
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	if err := service.AutoConnect(context.Background()); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("changed actor accepted: %v", err)
	}
	if counts := autoLinkIntegrationCounts(t, db); counts != [4]int64{} || *wakes != 0 {
		t.Fatalf("changed actor committed: counts=%v wakes=%d", counts, *wakes)
	}
}

func TestAutoConnectRejectsRevocationDuringProbe(t *testing.T) {
	for _, change := range []string{"grant", "administrator"} {
		t.Run(change, func(t *testing.T) {
			db := autoLinkIntegrationDB(t)
			task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
			seedAutoLinkResticSuccess(t, db, task.ID)
			autoLinkIntegrationGrant(t, db, task.ID, 1)
			prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
				var err error
				if change == "grant" {
					err = db.Where("task_id = ?", task.ID).Delete(&autoLinkGrant{}).Error
				} else {
					err = db.Model(&model.User{}).Where("id = ?", 1).Update("role", "operator").Error
				}
				if err != nil {
					t.Fatal(err)
				}
				return testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+strings.Repeat("a", 64)), nil
			}}
			service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
			if err := service.AutoConnect(context.Background()); err == nil {
				t.Fatal("revoked authorization accepted")
			}
			if counts := autoLinkIntegrationCounts(t, db); counts != [4]int64{} || *wakes != 0 {
				t.Fatalf("revocation committed: counts=%v wakes=%d", counts, *wakes)
			}
		})
	}
}

func TestAutoConnectRejectsNewRiskDuringProbe(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	mutable := seedTask(t, db, "rsync", "/mutable", `{}`)
	if err := db.Preload("Node").First(&mutable, mutable.ID).Error; err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: mutable.ID, NodeIDSnapshot: mutable.NodeID, Status: model.TaskRunStatusSuccess, BackupGenerationState: model.TaskRunGenerationStateVerified, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(mutable)}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, mutable.ID, 1)
	prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
		seedTask(t, db, "rsync", "/new-legacy", `{}`)
		return testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+strings.Repeat("a", 64)), nil
	}}
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRestic, provider.Registration{Prober: prober}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(backupasset.ProviderRsync, provider.Registration{Prober: scopedObservationProber(backupasset.ProviderRsync)}); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	if err := service.AutoConnect(context.Background()); !errors.Is(err, backupasset.ErrConflict) || AutoConnectReason(err) != "risk_or_identity_changed" {
		t.Fatalf("new risk accepted: %v reason=%s", err, AutoConnectReason(err))
	}
	var links []model.TaskRepositoryLink
	if err := db.Find(&links).Error; err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || *links[0].TaskID != mutable.ID {
		t.Fatalf("new risk: links=%+v", links)
	}
}

func TestAutoConnectBackgroundExtendsOnlyProtectedGroup(t *testing.T) {
	for _, protected := range []bool{false, true} {
		t.Run(fmt.Sprintf("protected=%t", protected), func(t *testing.T) {
			db := autoLinkIntegrationDB(t)
			kind := backupasset.ProviderRsync
			if protected {
				kind = backupasset.ProviderRestic
			}
			for i := range 2 {
				task := seedTask(t, db, string(kind), fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
				if protected {
					seedAutoLinkResticSuccess(t, db, task.ID)
				} else {
					if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
						t.Fatal(err)
					}
					run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: model.TaskRunStatusSuccess, BackupGenerationState: model.TaskRunGenerationStateVerified, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
					if err := db.Create(&run).Error; err != nil {
						t.Fatal(err)
					}
				}
				autoLinkIntegrationGrant(t, db, task.ID, 1)
			}
			ordinary, cancelOrdinary := context.WithCancel(context.Background())
			defer cancelOrdinary()
			var remaining time.Duration
			probe := autoLinkContextProber(func(ctx context.Context, binding provider.AccessBinding) (provider.RepositoryObservation, error) {
				if deadline, ok := ctx.Deadline(); ok {
					remaining = time.Until(deadline)
				}
				cancelOrdinary()
				if ctx.Err() != nil {
					return provider.RepositoryObservation{}, ctx.Err()
				}
				digest := sha256.Sum256([]byte(binding.Locator))
				return testObservation(backupasset.ProviderRestic, fmt.Sprintf("%s%x", provider.NativeResticIdentityPrefix, digest)), nil
			})
			registry := provider.NewRegistry()
			if err := registry.Register(kind, provider.Registration{Prober: probe}); err != nil {
				t.Fatal(err)
			}
			service, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: registry})
			if err != nil {
				t.Fatal(err)
			}
			service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
			err = service.AutoConnectBackground(context.Background(), ordinary)
			if !protected {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("ordinary deadline ignored: %v", err)
				}
			} else if err != nil || remaining <= 3*time.Minute || remaining > 4*time.Minute {
				t.Fatalf("protected group budget=%s error=%v", remaining, err)
			}
		})
	}
}

func TestAutoConnectCrossPageCancellationRestartsFromDurableFacts(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	for i := range 101 {
		task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
		seedAutoLinkResticSuccess(t, db, task.ID)
		autoLinkIntegrationGrant(t, db, task.ID, 1)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		calls++
		if calls == 101 {
			cancel()
			return provider.RepositoryObservation{}, context.Canceled
		}
		digest := sha256.Sum256([]byte(binding.Locator))
		return testObservation(backupasset.ProviderRestic, fmt.Sprintf("%s%x", provider.NativeResticIdentityPrefix, digest)), nil
	}}
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	if err := service.AutoConnect(ctx); !errors.Is(err, context.Canceled) || calls != 101 {
		t.Fatalf("interrupted cross-page preparation: calls=%d error=%v", calls, err)
	}
	if counts := autoLinkIntegrationCounts(t, db); counts != [4]int64{} || *wakes != 0 {
		t.Fatalf("interrupted cross-page preparation committed: counts=%v wakes=%d", counts, *wakes)
	}
	retryProber := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		digest := sha256.Sum256([]byte(binding.Locator))
		return testObservation(backupasset.ProviderRestic, fmt.Sprintf("%s%x", provider.NativeResticIdentityPrefix, digest)), nil
	}}
	restarted, retryWakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, retryProber)
	if err := restarted.AutoConnect(context.Background()); err != nil {
		t.Fatalf("new service retry: %v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Count(&count).Error; err != nil || count != 101 || retryProber.calls != 101 || *retryWakes != 1 {
		t.Fatalf("restart links=%d probes=%d wakes=%d error=%v", count, retryProber.calls, *retryWakes, err)
	}
}

func TestAutoConnectCancellationDiscardsPreparedGroupAndRetries(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	for i := range 2 {
		task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
		seedAutoLinkResticSuccess(t, db, task.ID)
		autoLinkIntegrationGrant(t, db, task.ID, 1)
	}
	ctx, cancel := context.WithCancel(context.Background())
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		cancel()
		return provider.RepositoryObservation{}, context.Canceled
	}}
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	if err := service.AutoConnect(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled preparation: %v", err)
	}
	if counts := autoLinkIntegrationCounts(t, db); counts != [4]int64{} || *wakes != 0 {
		t.Fatalf("canceled group committed: counts=%v wakes=%d", counts, *wakes)
	}
	prober.probe = func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		digest := sha256.Sum256([]byte(binding.Locator))
		return testObservation(backupasset.ProviderRestic, fmt.Sprintf("%s%x", provider.NativeResticIdentityPrefix, digest)), nil
	}
	if err := service.AutoConnect(context.Background()); err != nil {
		t.Fatalf("retry after cancellation: %v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 || *wakes != 1 {
		t.Fatalf("retry links=%d wakes=%d", count, *wakes)
	}
}

func TestAutoConnectConcurrentWaitHonorsCancellation(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	prober := &blockedAutoLinkProber{ready: make(chan struct{}), proceed: make(chan struct{})}
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRestic, provider.Registration{Prober: prober}); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- service.AutoConnect(ctx) }()
	select {
	case <-prober.ready:
	case err := <-result:
		t.Fatalf("first connection failed: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waiting, stop := context.WithCancel(ctx)
	stop()
	if err := service.AutoConnect(waiting); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting connection: %v", err)
	}
	close(prober.proceed)
	if err := <-result; err != nil {
		t.Fatalf("first connection: %v", err)
	}
}

func TestAutoConnectReportsProviderTimeoutSeparately(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	prober := &scriptedProber{err: &provider.CapabilityError{Reason: backupasset.CapabilityReason{Code: backupasset.CapabilityProviderOperationTimeout}}}
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	err := service.AutoConnect(context.Background())
	if !errors.Is(err, backupasset.ErrConflict) || AutoConnectReason(err) != "provider_timeout" || *wakes != 0 {
		t.Fatalf("provider timeout: error=%v reason=%s wakes=%d", err, AutoConnectReason(err), *wakes)
	}
}

func TestAutoConnectDeadlineStopsProviderAndRollsBack(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	prober := &blockedAutoLinkProber{ready: make(chan struct{}), proceed: make(chan struct{})}
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRestic, provider.Registration{Prober: prober}); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := service.AutoConnect(ctx); !errors.Is(err, context.DeadlineExceeded) || AutoConnectReason(err) != "deadline" {
		t.Fatalf("deadline error=%v reason=%s", err, AutoConnectReason(err))
	}
	select {
	case <-prober.ready:
	default:
		t.Fatal("deadline expired before provider probe")
	}
	if counts := autoLinkIntegrationCounts(t, db); counts != [4]int64{} {
		t.Fatalf("deadline committed: counts=%v", counts)
	}
}

func TestAutoConnectOfflineProtectedGroupPreservesMutableProgress(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	for i := range 2 {
		task := seedTask(t, db, "restic", fmt.Sprintf("/offline-%d", i), `{"repository_password":"secret"}`)
		seedAutoLinkResticSuccess(t, db, task.ID)
		autoLinkIntegrationGrant(t, db, task.ID, 1)
	}
	var mutable []uint
	for _, kind := range []string{"rsync", "rclone"} {
		target := "/mutable"
		if kind == "rclone" {
			target = "remote:mutable"
		}
		task := seedTask(t, db, kind, target, `{}`)
		if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		finished := time.Now().UTC().Truncate(time.Microsecond)
		run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: model.TaskRunStatusSuccess, FinishedAt: &finished, BackupGenerationState: model.TaskRunGenerationStateVerified, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
		model.SetTaskRunResourceIdentity(&run, task)
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		autoLinkIntegrationGrant(t, db, task.ID, 1)
		mutable = append(mutable, task.ID)
	}
	offline := &scriptedProber{err: errors.New("offline")}
	registry := provider.NewRegistry()
	for kind, prober := range map[backupasset.ProviderKind]*scriptedProber{
		backupasset.ProviderRestic: offline,
		backupasset.ProviderRsync:  scopedObservationProber(backupasset.ProviderRsync),
		backupasset.ProviderRclone: scopedObservationProber(backupasset.ProviderRclone),
	} {
		if err := registry.Register(kind, provider.Registration{Prober: prober}); err != nil {
			t.Fatal(err)
		}
	}
	service, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	if err := service.AutoConnect(context.Background()); !errors.Is(err, backupasset.ErrConflict) || AutoConnectReason(err) != "probe_failed" {
		t.Fatalf("offline group: %v reason=%s", err, AutoConnectReason(err))
	}
	var links []model.TaskRepositoryLink
	if err := db.Find(&links).Error; err != nil {
		t.Fatal(err)
	}
	if offline.calls != 1 || len(links) != 2 || *links[0].TaskID != mutable[0] || *links[1].TaskID != mutable[1] {
		t.Fatalf("offline probes=%d mutable links=%+v", offline.calls, links)
	}
}

func TestAutoConnectMissingGrantOnLaterPagePreventsResticProbe(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	for i := range 101 {
		task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
		seedAutoLinkResticSuccess(t, db, task.ID)
		if i != 100 {
			autoLinkIntegrationGrant(t, db, task.ID, 1)
		}
	}
	prober := &scriptedProber{}
	service, wakes := autoLinkIntegrationService(t, db, backupasset.ProviderRestic, prober)
	if err := service.AutoConnect(context.Background()); !errors.Is(err, backupasset.ErrConflict) || AutoConnectReason(err) != "authorization" {
		t.Fatalf("missing final grant: %v reason=%s", err, AutoConnectReason(err))
	}
	if prober.calls != 0 || *wakes != 0 {
		t.Fatalf("missing grant: probes=%d wakes=%d", prober.calls, *wakes)
	}
}

func TestAutoConnectDoesNotProbeIncompleteLegacyRisk(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: 1, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	approved := seedTask(t, db, "restic", "/approved", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, approved.ID)
	seedTask(t, db, "restic", "/unapproved", `{"repository_password":"secret"}`)
	prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
		t.Fatal("incomplete legacy risk was probed")
		return provider.RepositoryObservation{}, nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	ctx := context.Background()
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, approved.ID, 1) }); err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("incomplete legacy risk error=%v", err)
	}
}

func TestAutoConnectRejectsTaskRebindingDuringProbe(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: 1, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "restic", "/approved", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	var probed string
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("e", 64)
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		probed = binding.Locator
		if err := db.Model(&model.Task{}).Where("id = ?", task.ID).Update("rsync_target", "/operator-changed").Error; err != nil {
			return provider.RepositoryObservation{}, err
		}
		return testObservation(backupasset.ProviderRestic, identity), nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	ctx := context.Background()
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 1) }); err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("rebound scope accepted: %v", err)
	}
	if probed != "/approved" {
		t.Fatalf("unapproved locator probed: %q", probed)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("rebound task was linked")
	}
}

func TestAutoConnectRechecksDisabledSettingAfterProbe(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: 1, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	enabled := true
	disableDuringProbe := true
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("d", 64)
	prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
		if disableDuringProbe {
			enabled = false
		}
		return testObservation(backupasset.ProviderRestic, identity), nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error {
		if !enabled {
			return backupasset.ErrForbidden
		}
		return nil
	})
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	ctx := context.Background()
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 1) }); err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrForbidden) {
		t.Fatalf("disabled during probe: %v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("disabled automatic connection committed")
	}
	enabled = true
	disableDuringProbe = false
	if err := service.AutoConnect(ctx); err != nil {
		t.Fatalf("re-enabled automatic connection: %v", err)
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("re-enabled link count=%d error=%v", count, err)
	}
}

func TestAutoConnectRollsBackWholeRiskGroup(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.BackupAssetConfigImportRef{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE backup_repository_import_candidates (repository_id TEXT NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	importedIdentity := provider.NativeResticIdentityPrefix + strings.Repeat("b", 64)
	freshIdentity := provider.NativeResticIdentityPrefix + strings.Repeat("c", 64)
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		identity := importedIdentity
		if binding.Locator == "/fresh" {
			identity = freshIdentity
		}
		return testObservation(backupasset.ProviderRestic, identity), nil
	}}
	if err := db.Create(&model.User{ID: 1, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	wakes := 0
	service.SetAutoConnectWake(func() { wakes++ })
	ctx := context.Background()
	owner := seedTask(t, db, "restic", "/owner", `{"repository_password":"owner"}`)
	connected, err := service.Connect(ctx, ConnectRequest{TaskID: owner.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_repository_import_candidates (repository_id) VALUES (?)`, connected.Repository.ID).Error; err != nil {
		t.Fatal(err)
	}
	fresh := seedTask(t, db, "restic", "/fresh", `{"repository_password":"fresh"}`)
	imported := seedTask(t, db, "restic", "/imported", `{"repository_password":"imported"}`)
	seedAutoLinkResticSuccess(t, db, fresh.ID)
	seedAutoLinkResticSuccess(t, db, imported.ID)
	for _, id := range []uint{fresh.ID, imported.ID} {
		if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, id, 1) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("batch error=%v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id IN ?", []uint{fresh.ID, imported.ID}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 || wakes != 0 {
		t.Fatalf("failed batch committed links=%d wake=%d", count, wakes)
	}
}

func TestAutoConnectSharedResticRejectsImportedRepository(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.BackupAssetConfigImportRef{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE backup_repository_import_candidates (repository_id TEXT NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("a", 64)
	if err := db.Create(&model.User{ID: 1, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)})
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	wakes := 0
	service.SetAutoConnectWake(func() { wakes++ })
	ctx := context.Background()
	first := seedTask(t, db, "restic", "/first", `{"repository_password":"first"}`)
	if _, err := service.Connect(ctx, ConnectRequest{TaskID: first.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	second := seedTask(t, db, "restic", "/second", `{"repository_password":"second"}`)
	seedAutoLinkResticSuccess(t, db, second.ID)
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, second.ID, 1) }); err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); err != nil {
		t.Fatal(err)
	}
	var links []model.TaskRepositoryLink
	if err := db.Where("task_id IN ? AND unlinked_at IS NULL", []uint{first.ID, second.ID}).Find(&links).Error; err != nil {
		t.Fatal(err)
	}
	if len(links) != 2 || links[0].RepositoryID != links[1].RepositoryID || wakes != 1 {
		t.Fatalf("shared links=%+v wake=%d", links, wakes)
	}
	third := seedTask(t, db, "restic", "/third", `{"repository_password":"third"}`)
	seedAutoLinkResticSuccess(t, db, third.ID)
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, third.ID, 1) }); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO backup_repository_import_candidates (repository_id) VALUES (?)`, links[0].RepositoryID).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.AutoConnect(ctx); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("imported repository auto-connect error=%v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", third.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 || wakes != 1 {
		t.Fatalf("imported repository was linked or woke: links=%d wakes=%d", count, wakes)
	}
}

func TestAutoLinkAuthorizationFencesScopeAndRuns(t *testing.T) {
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&autoLinkGrant{}); err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "rsync", "/srv/backup", "")
	if err := db.First(&task.Node, task.NodeID).Error; err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: model.TaskRunStatusSuccess, BackupGenerationState: model.TaskRunGenerationStateVerified, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
	if err := db.Create(&model.User{ID: 7, Username: "grant-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 7) }); err != nil {
		t.Fatal(err)
	}
	var grant autoLinkGrant
	if err := db.First(&grant, "task_id = ?", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	request := ConnectRequest{TaskID: task.ID, autoLinkFingerprint: grant.Fingerprint}
	service := &Service{db: db, autoConnectAdmission: func(context.Context, *gorm.DB) error { return nil }}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("unproven backup accepted: %v", err)
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); err != nil {
		t.Fatalf("approved scope rejected: %v", err)
	}
	if err := db.Create(&model.User{ID: 9, Username: "owner", Role: "operator", PasswordHash: "unused"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.NodeOwner{NodeID: task.NodeID, UserID: 9}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("owner change accepted: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 7) }); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&grant, "task_id = ?", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	request.autoLinkFingerprint = grant.Fingerprint
	active := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: "running"}
	if err := db.Create(&active).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("active run accepted: %v", err)
	}
	if err := db.Delete(&active).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return validateAutoLinkCommit(tx, request, task, model.BackupRepository{}, false)
	}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("unproven repository accepted: %v", err)
	}
	now := time.Now().UTC()
	link := model.TaskRepositoryLink{ID: strings.Repeat("a", 32), TaskID: &task.ID, RepositoryID: strings.Repeat("b", 32), PublicationMode: "legacy_mutable", LinkedAt: now, UnlinkedAt: &now}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("disconnected task reconnected: %v", err)
	}
	if err := db.Delete(&link).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.User{}).Where("id = ?", 7).Update("role", "operator").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, backupasset.ErrForbidden) {
		t.Fatalf("demoted issuer remained valid: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 0) }); err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadAutoLinkTaskSnapshot(ctx, request); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("revoked scope accepted: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return SetAutoLinkGrantTx(ctx, tx, task.ID, 7) }); !errors.Is(err, backupasset.ErrForbidden) {
		t.Fatalf("demoted actor granted authorization: %v", err)
	}
}
