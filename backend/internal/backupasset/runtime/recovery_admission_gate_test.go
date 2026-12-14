package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/settings"
)

func TestRecoverySettingsGateClosesUntilFailureRestoredAndDisableCommitted(t *testing.T) {
	service := settings.NewService(openRuntimeTestDB(t))
	if err := service.UpdateMany(map[string]string{"backup_assets.enabled": "true", "backup_assets.recovery.enabled": "true"}); err != nil {
		t.Fatal(err)
	}
	current, err := service.BackupAssetSettingsSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	configs, err := foundationTransitionConfigsFromValues(current, current)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := newManagedRecoveryRuntime(managedRecoveryRuntimeDependencies{
		Build: func(_ context.Context, cfg backupasset.RecoveryConfig) (*managedRecoveryGraph, error) {
			return &managedRecoveryGraph{admissionEnabled: cfg.Enabled, reconcileMetadata: func(context.Context) error { return nil }}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartupWithConfig(context.Background(), configs.Prior.Recovery); err != nil {
		t.Fatal(err)
	}
	assertAdmission := func(want bool) {
		t.Helper()
		_, release, ok := manager.publication.acquireAdmission()
		if ok {
			release()
		}
		if ok != want {
			t.Fatalf("admission=%t, want %t", ok, want)
		}
	}
	assertAdmission(true)
	events := []string{}
	runtime := &Runtime{recoveryManager: manager, exportManager: &runtimeExportSettingsManagerFake{events: &events},
		transitioner: &runtimeFeatureTransitionerFake{events: &events}, contentManager: &runtimeContentManagerFake{events: &events}, settings: service}
	effective := make(map[string]string, len(current))
	for key, value := range current {
		effective[key] = value
	}
	effective["backup_assets.enabled"] = "false"
	overlay := map[string]string{"backup_assets.enabled": "false"}
	entered, unblock := make(chan struct{}), make(chan struct{})
	injected := errors.New("injected persistence failure")
	done := make(chan error, 1)
	go func() {
		done <- runtime.TransitionBackupAssetSettingsContextWithRestore(context.Background(), current, overlay, effective, backupasset.ExportConfig{},
			func(context.Context) error { close(entered); <-unblock; return injected }, func(context.Context) error { return nil })
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("persistence was not reached")
	}
	assertAdmission(false)
	close(unblock)
	if err := <-done; !errors.Is(err, injected) {
		t.Fatalf("transition error=%v", err)
	}
	assertAdmission(true)
	if err := runtime.TransitionBackupAssetSettingsContextWithRestore(context.Background(), current, overlay, effective, backupasset.ExportConfig{},
		func(context.Context) error { return service.UpdateMany(overlay) }, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertAdmission(false)
	_, release, ok := manager.publication.acquire()
	if !ok {
		t.Fatal("maintenance graph unavailable after global disable")
	}
	release()
	if !manager.runtimeConfig.Recovery.Enabled || manager.runtimeConfig.GlobalAllowed {
		t.Fatalf("recovery configuration lost: %+v", manager.runtimeConfig)
	}
	if err := manager.TransitionCurrentWithRestore(context.Background(), func() error { return nil }, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if manager.runtimeConfig.GlobalAllowed {
		t.Fatal("target transition reopened global permission")
	}
	assertAdmission(false)
}

func TestRecoveryRegistrationNotificationRequiresFreshSafeReconciliation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		result  recovery.RecoveryReconciliationResult
		err     error
		scanner bool
		want    bool
	}{
		{name: "valid scanner and guided target", result: recovery.RecoveryReconciliationResult{State: recovery.RecoveryReconciliationBlocked, AdmissionReady: true}, scanner: true, want: true},
		{name: "scannerless registration", result: recovery.RecoveryReconciliationResult{State: recovery.RecoveryReconciliationClear, Complete: true, AdmissionReady: true}},
		{name: "offline target", err: recovery.ErrRecoveryReconciliationUnavailable, scanner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registration := make(chan struct{})
			results := make(chan bool, 2)
			var scanner atomic.Bool
			graph := &managedRecoveryGraph{admissionEnabled: true}
			graph.admissionCheck = func() bool { return graph.reconciliationReady.Load() && scanner.Load() }
			publication := newManagedRecoveryPublication()
			if err := publication.publish(graph); err != nil {
				t.Fatal(err)
			}
			owner, err := newManagedRecoveryReconciliationOwner(managedRecoveryReconciliationOwnerDependencies{
				Reconciler: &managedRecoveryDowngradeReconcilerFake{result: tc.result, err: tc.err}, Generation: "generation", Cadence: time.Hour,
				RegistrationResult: registration, Record: graph.setReconciliationState,
				SecurityReady: func(context.Context) bool { return scanner.Load() },
				RecordAdmission: func(_ context.Context, ready bool) {
					ready = ready && scanner.Load()
					graph.reconciliationReady.Store(ready)
					results <- ready
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { owner.Run(ctx); close(done) }()
			defer func() {
				cancel()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("reconciler did not join")
				}
			}()
			select {
			case ready := <-results:
				if ready {
					t.Fatal("admitted before scanner registration")
				}
			case <-time.After(time.Second):
				t.Fatal("initial scan missing")
			}
			scanner.Store(tc.scanner)
			close(registration)
			select {
			case ready := <-results:
				if ready != tc.want {
					t.Fatalf("reconciled readiness=%t want %t", ready, tc.want)
				}
			case <-time.After(time.Second):
				t.Fatal("registration did not trigger scan")
			}
			_, release, ok := publication.acquireAdmission()
			if ok {
				release()
			}
			if ok != tc.want {
				t.Fatalf("admission=%t want %t", ok, tc.want)
			}
			publication.admissionBlocked.Store(true)
			if _, release, ok := publication.acquireAdmission(); ok {
				release()
				t.Fatal("global gate allowed admission")
			}
		})
	}
}

type blockingRecoveryRegistrationScan struct {
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (scan *blockingRecoveryRegistrationScan) ReconcileDowngradeReadiness(ctx context.Context, _ recovery.RecoveryDowngradeReconciliationRequest) (recovery.RecoveryReconciliationResult, error) {
	if scan.calls.Add(1) == 1 {
		close(scan.started)
		select {
		case <-scan.release:
		case <-ctx.Done():
			return recovery.RecoveryReconciliationResult{}, ctx.Err()
		}
	}
	return recovery.RecoveryReconciliationResult{State: recovery.RecoveryReconciliationClear, Complete: true, AdmissionReady: true}, nil
}

func TestRecoveryRegistrationDuringScanRequiresAnotherPass(t *testing.T) {
	registration := make(chan struct{})
	scan := &blockingRecoveryRegistrationScan{started: make(chan struct{}), release: make(chan struct{})}
	results := make(chan bool, 2)
	var scanner atomic.Bool
	owner, err := newManagedRecoveryReconciliationOwner(managedRecoveryReconciliationOwnerDependencies{
		Reconciler: scan, Generation: "generation", Cadence: time.Hour, RegistrationResult: registration,
		SecurityReady:   func(context.Context) bool { return scanner.Load() },
		Record:          func(recovery.RecoveryReconciliationState) {},
		RecordAdmission: func(_ context.Context, ready bool) { results <- ready && scanner.Load() },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { owner.Run(ctx); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("reconciler did not join")
		}
	}()
	select {
	case <-scan.started:
	case <-time.After(time.Second):
		t.Fatal("scan did not start")
	}
	scanner.Store(true)
	close(registration)
	close(scan.release)
	for _, want := range []bool{false, true} {
		select {
		case got := <-results:
			if got != want {
				t.Fatalf("readiness=%t, want %t", got, want)
			}
		case <-time.After(time.Second):
			t.Fatal("missing reconciliation result")
		}
	}
}

func TestRecoverySecurityChangesReconcileExpiryAndRecovery(t *testing.T) {
	changes := make(chan struct{}, 1)
	results := make(chan bool, 4)
	var scanner atomic.Bool
	scanner.Store(true)
	owner, err := newManagedRecoveryReconciliationOwner(managedRecoveryReconciliationOwnerDependencies{
		Reconciler: &managedRecoveryDowngradeReconcilerFake{result: recovery.RecoveryReconciliationResult{
			State: recovery.RecoveryReconciliationClear, Complete: true, AdmissionReady: true,
		}},
		Generation: "generation", Cadence: time.Hour, SecurityChanges: changes,
		SecurityReady:   func(context.Context) bool { return scanner.Load() },
		Record:          func(recovery.RecoveryReconciliationState) {},
		RecordAdmission: func(_ context.Context, ready bool) { results <- ready && scanner.Load() },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { owner.Run(ctx); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("reconciler did not join")
		}
	}()
	check := func(want bool) {
		t.Helper()
		select {
		case got := <-results:
			if got != want {
				t.Fatalf("readiness=%t, want %t", got, want)
			}
		case <-time.After(time.Second):
			t.Fatal("missing reconciliation after security change")
		}
	}
	check(true)
	scanner.Store(false)
	changes <- struct{}{}
	check(false)
	scanner.Store(true)
	changes <- struct{}{}
	check(true)
}

type recoveryAdmissionTestTimer struct {
	ticks chan time.Time
	reset chan struct{}
}

func (timer *recoveryAdmissionTestTimer) Chan() <-chan time.Time { return timer.ticks }
func (timer *recoveryAdmissionTestTimer) Stop() bool             { return true }
func (timer *recoveryAdmissionTestTimer) Reset(time.Duration) bool {
	select {
	case timer.reset <- struct{}{}:
	default:
	}
	return true
}

func TestRecoveryWorkerClosesClaimsAndTakeoversWithGlobalGate(t *testing.T) {
	coordinator := &managedRecoveryWorkerCoordinatorFake{claims: make(chan struct{}, 4), takeovers: make(chan struct{}, 4)}
	timer := &recoveryAdmissionTestTimer{ticks: make(chan time.Time, 1), reset: make(chan struct{}, 2)}
	worker, err := newManagedRecoveryWorker(managedRecoveryWorkerDependencies{
		Coordinator: coordinator, WorkerID: "recovery-worker-test", WorkerConcurrency: 1,
		TakeoverCadence: time.Hour, RetryBase: time.Second, RetryMaxDelay: time.Minute,
		Policy: managedRecoveryWorkerPolicyForTest(), NewTimer: func(time.Duration) managedRecoveryTimer { return timer },
	})
	if err != nil {
		t.Fatal(err)
	}
	publication := newManagedRecoveryPublication()
	graph := &managedRecoveryGraph{admissionEnabled: true, worker: worker}
	if err := publication.publish(graph); err != nil {
		t.Fatal(err)
	}
	worker.acquireAdmission = func() (func(), bool) {
		current, release, ok := publication.acquireAdmission()
		if !ok || current != graph {
			release()
			return func() {}, false
		}
		return release, true
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { worker.Run(ctx); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("worker did not join")
		}
	}()
	select {
	case <-coordinator.claims:
	case <-time.After(time.Second):
		t.Fatal("initial admission did not check queue")
	}
	publication.admissionBlocked.Store(true)
	timer.ticks <- time.Now()
	select {
	case <-timer.reset:
	case <-time.After(time.Second):
		t.Fatal("blocked takeover did not finish")
	}
	select {
	case <-coordinator.claims:
		t.Fatal("claim crossed disabled gate")
	default:
	}
	select {
	case <-coordinator.takeovers:
		t.Fatal("takeover crossed disabled gate")
	default:
	}
	publication.admissionBlocked.Store(false)
	timer.ticks <- time.Now()
	select {
	case <-coordinator.claims:
	case <-time.After(time.Second):
		t.Fatal("claim did not resume")
	}
	select {
	case <-coordinator.takeovers:
	case <-time.After(time.Second):
		t.Fatal("takeover did not resume")
	}
}
