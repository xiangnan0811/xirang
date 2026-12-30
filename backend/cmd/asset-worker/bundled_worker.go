package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"time"

	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilities"
	"xirang/backend/internal/backupasset/processing/capabilityspec"
)

var errBundledChannel = errors.New("bundled worker channel unavailable")

// This mode is entered only through the single-threaded, confined launcher.
// Its sole protocol authority is the root-created socket inherited as fd 3.
func runBundledWorker(ctx context.Context) error {
	// This worker pulls one job at a time. Linux charges its own Go threads
	// against the sandboxed tools' per-UID process limit too. Leave room for
	// the thumbnail tool on many-core hosts without raising RLIMIT_NPROC.
	if runtime.GOMAXPROCS(0) > 2 {
		runtime.GOMAXPROCS(2)
	}
	options, err := parseAssetWorkerOptionsForTransport(nil, true)
	if err != nil {
		return err
	}
	options.tools.WorkspaceRoot = "/dev/shm/xirang-asset-jobs"
	options.runner.InstanceID, err = newAssetWorkerInstanceID()
	if err != nil {
		return errInvalidAssetWorkerConfig
	}
	client, err := processing.NewBundledWorkerClient(options.client, os.NewFile(3, "bundled-worker"))
	if err != nil {
		return errors.Join(errBundledChannel, err)
	}
	defer client.CloseIdleConnections()
	if err := client.WaitForBundledWorker(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return errors.Join(errBundledChannel, err)
	}

	toolRunner, toolErr := capabilities.NewBundledRunner(options.tools)
	bundle, bundleErr := loadImageSeedEvidence(options.bundleRoot, capabilities.ImageSeedFingerprint)
	preflight := capabilities.ToolchainPreflight{}
	if bundleErr == nil {
		preflight = capabilities.PreflightBundledToolchain(ctx, bundle.Root, bundle.ToolchainAttestationSHA256)
	}
	capabilitySet, err := processing.NewProductionWorkerCapabilitySetWithOptions(processing.ProductionWorkerCapabilityOptions{})
	if err != nil {
		return err
	}
	if toolErr == nil && bundleErr == nil && preflight.Fingerprint != "" {
		options.runner.RefreshCapabilities = bundledCapabilityRefresh(toolRunner, bundle.Fingerprint, preflight.AvailableCapabilities)
	}
	runner, err := processing.NewWorkerRunner(client, capabilitySet, options.runner)
	if err != nil {
		return err
	}
	return runner.Run(ctx)
}

// Called only between attempts; a published set and its bound runner stay immutable.
func bundledCapabilityRefresh(toolRunner *capabilities.Runner, seed string, available map[string]bool) func(context.Context) (*processing.WorkerCapabilitySet, error) {
	return newBundledCapabilityRefresh(seed, available, capabilities.ReadDefinitionStatus, capabilities.VerifyDefinitionSet,
		func(definition capabilities.DefinitionSet) (processing.ProductionToolRunner, error) {
			return toolRunner.WithBundledDefinition(definition)
		}, time.Now)
}

func newBundledCapabilityRefresh(
	seed string, available map[string]bool,
	read func() (capabilities.DefinitionStatus, error),
	verify func(capabilities.DefinitionSet, string) error,
	bind func(capabilities.DefinitionSet) (processing.ProductionToolRunner, error),
	now func() time.Time,
) func(context.Context) (*processing.WorkerCapabilitySet, error) {
	var previous capabilities.DefinitionSet
	var previousFresh bool
	var previousCandidate bool
	var previousActiveInvalid bool
	var cached *processing.WorkerCapabilitySet
	return func(ctx context.Context) (*processing.WorkerCapabilitySet, error) {
		status, err := read()
		if err != nil {
			return nil, processing.ErrWorkerTemporarilyUnavailable
		}
		definition := status.Desired()
		candidate := status.Candidate.Fingerprint != ""
		fresh := definition.Fresh(now().UTC()) && (candidate || !status.ActiveInvalid)
		sameDefinition := cached != nil && definition.Fingerprint == previous.Fingerprint && definition.DailyVersion == previous.DailyVersion &&
			definition.BuiltAt.Equal(previous.BuiltAt)
		if sameDefinition && fresh == previousFresh && candidate == previousCandidate && status.ActiveInvalid == previousActiveInvalid {
			return cached, nil
		}
		if fresh && (!sameDefinition || !previousFresh ||
			candidate && status.ActiveInvalid && (!previousCandidate || !previousActiveInvalid)) {
			if err := verify(definition, seed); err != nil {
				return nil, processing.ErrWorkerTemporarilyUnavailable
			}
		}
		bound, err := bind(definition)
		if err != nil {
			return nil, processing.ErrWorkerTemporarilyUnavailable
		}
		ready := make(map[string]bool, len(available))
		for capability, value := range available {
			ready[capability] = value
		}
		if !fresh {
			ready[capabilityspec.CapabilityMalwareScan] = false
		}
		set, err := processing.NewProductionWorkerCapabilitySetWithOptions(processing.ProductionWorkerCapabilityOptions{
			ToolRunner: bound, AvailableCapabilities: ready,
			BundleFingerprints: processing.BundledCapabilityBundles(seed, definition.Fingerprint),
			MalwareDefinitionFresh: func() bool {
				current, err := read()
				return err == nil && definition.Fresh(now().UTC()) &&
					(!current.ActiveInvalid || current.Active.Fingerprint != definition.Fingerprint)
			},
		})
		if err != nil {
			return nil, err
		}
		previous, previousFresh, previousCandidate, previousActiveInvalid, cached = definition, fresh, candidate, status.ActiveInvalid, set
		return cached, nil
	}
}
