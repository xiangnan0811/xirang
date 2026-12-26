package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/ga"
)

type startupInventorySource struct{ fail bool }

func (source *startupInventorySource) LoadFacts(context.Context) (ga.InventoryFacts, error) {
	if source.fail {
		return ga.InventoryFacts{}, errors.New("inventory read failed")
	}
	return ga.InventoryFacts{HasManagedHistory: true}, nil
}

type startupInventoryStore struct{}

func (startupInventoryStore) CurrentClass(context.Context) (ga.InstallationClass, error) {
	return ga.InstallationExisting, nil
}
func (startupInventoryStore) PersistRun(context.Context, ga.InventoryDocument) error { return nil }
func (startupInventoryStore) PersistFailedRun(context.Context, string) error {
	return errors.New("failed run could not be recorded")
}

func TestStartupInventoryFailureBlocksStaleReadinessUntilSuccessfulInventory(t *testing.T) {
	ctx := context.Background()
	source := &startupInventorySource{}
	inventory := ga.NewInventoryService(ga.InventoryDependencies{Source: source, Store: startupInventoryStore{}})
	document, err := inventory.DryRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := ga.ReadinessSnapshot{Class: ga.InstallationExisting, Status: ga.ReadinessReady, InventoryComplete: true, InventoryDigest: document.Digest, ExportRootValid: true, KeyDomainsReady: true}
	runtime := EnablementRuntime(gaStaticReadiness{snapshot: snapshot}, nil).
		WithFoundation(backupasset.NewFoundationService(runtimeFoundationSettings(true))).WithInventory(inventory)
	source.fail = true
	if err := runtime.authorizeRequestedStartupEnablement(ctx); !errors.Is(err, ga.ErrEnablementBlocked) {
		t.Fatalf("startup authorization=%v, want blocked", err)
	}
	if runtime.featureTransitionFenced.Load() {
		t.Fatal("inventory failure set the settings compensation fence")
	}
	if live, err := runtime.FeatureLive(); err != nil || live {
		t.Fatalf("stale FeatureLive=%t err=%v", live, err)
	}
	if err := runtime.authorizeEnablement(ctx); !errors.Is(err, ga.ErrEnablementBlocked) {
		t.Fatalf("stale enablement=%v", err)
	}
	// This fixture's inventory has no database; omit it only while reading the report.
	runtime.enablement = gaStaticReadiness{snapshot: snapshot}
	runtime.inventory = nil
	report, err := runtime.Readiness(ctx)
	runtime.inventory = inventory
	if err != nil || report.Snapshot.InventoryComplete || ga.EvaluateEnablement(report.Snapshot) == nil {
		t.Fatalf("stale report=%+v err=%v", report, err)
	}
	if _, err := runtime.RunInventory(ctx); err == nil || !runtime.startupInventoryUnobserved.Load() {
		t.Fatalf("failed retry cleared observation: %v", err)
	}
	source.fail = false
	mismatched := snapshot
	mismatched.InventoryDigest = strings.Repeat("b", 64)
	runtime.enablement = gaStaticReadiness{snapshot: mismatched}
	report, err = runtime.RunInventory(ctx)
	if err != nil || ga.EvaluateEnablement(report.Snapshot) == nil || !runtime.startupInventoryUnobserved.Load() {
		t.Fatalf("mismatched retry=%+v err=%v", report, err)
	}
	runtime.enablement = gaStaticReadiness{snapshot: snapshot}
	report, err = runtime.RunInventory(ctx)
	if err != nil || ga.EvaluateEnablement(report.Snapshot) != nil || runtime.startupInventoryUnobserved.Load() {
		t.Fatalf("successful retry=%+v err=%v", report, err)
	}
	if live, err := runtime.FeatureLive(); err != nil || !live {
		t.Fatalf("recovered FeatureLive=%t err=%v", live, err)
	}
	if err := runtime.authorizeEnablement(ctx); err != nil {
		t.Fatalf("recovered enablement: %v", err)
	}
}

func TestCanceledInventoryBeforeGateDoesNotInvalidateEvidence(t *testing.T) {
	runtime := EnablementRuntime(readyGAEnablement(), nil).WithInventory(ga.NewInventoryService(ga.InventoryDependencies{Source: &startupInventorySource{}, Store: startupInventoryStore{}}))
	release, err := runtime.acquireGAGate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runtime.RunInventory(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled inventory error=%v", err)
	}
	if runtime.startupInventoryUnobserved.Load() {
		t.Fatal("canceled gate wait invalidated evidence")
	}
}
