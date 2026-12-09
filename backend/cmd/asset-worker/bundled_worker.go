package main

import (
	"context"
	"os"

	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilities"
)

// This mode is entered only through the single-threaded, confined launcher.
// Its sole protocol authority is the root-created socket inherited as fd 3.
func runBundledWorker(ctx context.Context) error {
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
		return err
	}
	defer client.CloseIdleConnections()
	if err := client.WaitForBundledWorker(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}

	toolRunner, toolErr := capabilities.NewBundledRunner(options.tools)
	bundle, bundleErr := loadActiveBundleEvidence(options.bundleRoot)
	preflight := capabilities.ToolchainPreflight{}
	if bundleErr == nil {
		preflight = capabilities.PreflightBundledToolchain(ctx, bundle.Root, bundle.ToolchainAttestationSHA256)
	}
	production := processing.ProductionWorkerCapabilityOptions{}
	if toolErr == nil && bundleErr == nil && preflight.Fingerprint != "" {
		production.ToolRunner = toolRunner
		production.AvailableCapabilities = preflight.AvailableCapabilities
		production.BundleFingerprints = assetWorkerBundleFingerprints(bundle.Fingerprint)
	}
	capabilitySet, err := processing.NewProductionWorkerCapabilitySetWithOptions(production)
	if err != nil {
		return err
	}
	runner, err := processing.NewWorkerRunner(client, capabilitySet, options.runner)
	if err != nil {
		return err
	}
	return runner.Run(ctx)
}
