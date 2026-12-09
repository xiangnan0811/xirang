package capabilities

import (
	"context"
	"runtime"
)

// VerifyBundledRuntimeClosure verifies the native-only attestation carried by
// an image-owned bundle. The caller must first authenticate the immutable image
// and inspect the stored bundle receipt to obtain expectedAttestationSHA256.
func VerifyBundledRuntimeClosure(runtimeManifestPath, activeBundleRoot, goos, goarch, expectedAttestationSHA256 string) error {
	return verifyRuntimeClosureFiles(runtimeManifestPath, activeBundleRoot, goos, goarch, expectedAttestationSHA256, verifyBundledAttestationPayloads)
}

func verifyBundledAttestationPayloads(manifestPayload, attestationPayload []byte, expectedAttestationSHA256, goos, goarch string) (string, error) {
	if !lowerHexToolchain(expectedAttestationSHA256, 64) || SHA256Hex(attestationPayload) != expectedAttestationSHA256 {
		return "", ErrInvalidInvocation
	}
	platform := goos + "/" + goarch
	if platform != "linux/amd64" && platform != "linux/arm64" {
		return "", ErrInvalidInvocation
	}
	var attestations runtimeClosureAttestations
	if err := decodeCanonicalToolchainJSON(attestationPayload, 64<<10, &attestations); err != nil ||
		attestations.SchemaVersion != 1 || len(attestations.Attestations) != 1 || attestations.Attestations[0].Platform != platform {
		return "", ErrInvalidInvocation
	}
	return verifyRuntimeClosureManifestPayload(manifestPayload, platform, attestations.Attestations[0].RuntimeManifestSHA256)
}

// PreflightBundledToolchain checks the installed tools and the image-backed
// native closure. Unlike the signed inbox path it never accepts another platform
// as evidence for the current installation.
func PreflightBundledToolchain(ctx context.Context, activeBundleRoot, expectedAttestationSHA256 string) ToolchainPreflight {
	inventory := productionToolchainInventory()
	fingerprint, err := toolchainFingerprint(inventory)
	if err != nil {
		return newToolchainPreflight("", nil, ErrInvalidInvocation)
	}
	inspection := inspectProductionToolchain(ctx, inventory)
	ready := evaluateToolchainPreflight(ctx, inventory, inspection)
	closureErr := VerifyBundledRuntimeClosure(ProductionRuntimeClosureManifestPath, activeBundleRoot, runtime.GOOS, runtime.GOARCH, expectedAttestationSHA256)
	return newToolchainPreflight(fingerprint, ready, closureErr)
}
