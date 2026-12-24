package capabilities

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"time"

	"xirang/backend/internal/backupasset/processing/capabilityspec"
)

const (
	bundledStoreRoot       = "/var/lib/xirang/asset-worker-bundles"
	bundledFingerprintPath = "/usr/local/share/xirang/bundled-processing-fingerprint"
	bundledSigtool         = "/usr/bin/sigtool"
)

// BuildImageProcessingBundle seals the image-owned databases already installed
// at the fixed seed path, independently of the standalone signed inbox.
func BuildImageProcessingBundle() error {
	if os.Geteuid() != 0 || runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		return fmt.Errorf("invalid bundle build environment")
	}
	staging := filepath.Join(bundledStoreRoot, "bundles", "seed")
	for _, path := range []string{staging, filepath.Join(staging, "clamav")} {
		if err := trustedDefinitionPath(path, true, 0); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil || !rootGroup(info) || info.Mode().Perm() != 0o555 {
			return fmt.Errorf("invalid seed directory")
		}
	}
	files := make([]StoredBundleFile, 0, 4)
	var total int64
	for _, name := range definitionNames {
		path := filepath.Join(staging, "clamav", name)
		info, err := os.Lstat(path)
		if err != nil || trustedDefinitionPath(path, false, 0) != nil || !rootGroup(info) || info.Mode().Perm() != 0o444 || info.Size() <= 512 || info.Size() > maximumStoredBundleBytes-total {
			return fmt.Errorf("invalid vendor database %s", name)
		}
		input, err := os.Open(path)
		if err != nil {
			return err
		}
		digest := sha256.New()
		size, readErr := io.Copy(digest, io.LimitReader(input, info.Size()+1))
		closeErr := input.Close()
		if readErr != nil || closeErr != nil || size != info.Size() {
			return fmt.Errorf("read vendor database %s", name)
		}
		total += size
		if err := verifyDefinitionSignature(path); err != nil {
			return fmt.Errorf("verify vendor database %s: %w", name, err)
		}
		header, err := parseDefinitionHeader(path)
		if err != nil {
			return fmt.Errorf("invalid vendor database header %s: %w", name, err)
		}
		if err := verifyDefinitionInfo(path, name, header); err != nil {
			return fmt.Errorf("invalid vendor database identity %s: %w", name, err)
		}
		files = append(files, StoredBundleFile{Path: "clamav/" + name, Mode: int64(info.Mode().Perm()), Size: size, SHA256: hex.EncodeToString(digest.Sum(nil))})
	}
	// Only metadata is added to the seed; the installed CVDs are never modified.
	if err := os.Chmod(staging, 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(staging, "toolchain"), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(ProductionRuntimeClosureManifestPath), 0o755); err != nil {
		return err
	}
	if err := writeRuntimeClosureManifest(ProductionRuntimeClosureManifestPath, runtime.GOOS+"/"+runtime.GOARCH,
		[]string{"/usr", "/lib", "/bin", "/sbin", "/etc/fonts"},
		bundledRuntimeClosureExcludedPaths()); err != nil {
		return fmt.Errorf("write runtime closure: %w", err)
	}
	manifest, err := os.ReadFile(ProductionRuntimeClosureManifestPath)
	if err != nil {
		return err
	}
	attestation, err := json.Marshal(runtimeClosureAttestations{SchemaVersion: 1, Attestations: []runtimeClosureAttestation{{
		Platform: runtime.GOOS + "/" + runtime.GOARCH, RuntimeManifestSHA256: SHA256Hex(manifest),
	}}})
	if err != nil {
		return err
	}
	attestationPath := filepath.Join(staging, filepath.FromSlash(ToolchainAttestationsBundlePath))
	if err := os.WriteFile(attestationPath, attestation, 0o444); err != nil {
		return err
	}
	if err := os.Chmod(attestationPath, 0o444); err != nil {
		return err
	}
	files = append(files, StoredBundleFile{Path: ToolchainAttestationsBundlePath, Mode: 0o444, Size: int64(len(attestation)), SHA256: SHA256Hex(attestation)})
	bundleDigest, err := bundledTarDigest(staging, files)
	if err != nil {
		return err
	}
	receipt := StoredBundleReceipt{SchemaVersion: 1, ManifestSchemaVersion: 1, Capabilities: bundledCapabilityMetadata(), Files: files, BundleSHA256: bundleDigest}
	receipt.BundleFingerprint, err = StoredBundleFingerprint(receipt)
	if err != nil {
		return err
	}
	payload, err := EncodeStoredBundleReceipt(receipt)
	if err != nil {
		return err
	}
	receiptPath := filepath.Join(staging, StoredBundleReceiptPath)
	if err := os.WriteFile(receiptPath, payload, 0o444); err != nil {
		return err
	}
	if err := os.Chmod(receiptPath, 0o444); err != nil {
		return err
	}
	for _, directory := range []string{filepath.Join(staging, "clamav"), filepath.Join(staging, "toolchain"), staging} {
		if err := os.Chmod(directory, 0o555); err != nil {
			return err
		}
	}
	if _, err := InspectStoredBundleTree(staging, receipt.BundleFingerprint); err != nil {
		return fmt.Errorf("verify generated bundle: %w", err)
	}
	if err := VerifyBundledRuntimeClosure(ProductionRuntimeClosureManifestPath, staging, runtime.GOOS, runtime.GOARCH, SHA256Hex(attestation)); err != nil {
		return fmt.Errorf("verify generated closure: %w", err)
	}
	if err := os.Symlink("bundles/seed", filepath.Join(bundledStoreRoot, "active")); err != nil {
		return err
	}
	if err := os.WriteFile(bundledFingerprintPath, []byte(receipt.BundleFingerprint+"\n"), 0o444); err != nil {
		return err
	}
	return os.Chmod(bundledFingerprintPath, 0o444)
}

func bundledRuntimeClosureExcludedPaths() []string {
	return []string{
		ProductionRuntimeClosureManifestPath, bundledFingerprintPath,
		"/lib/apk/db/lock", "/usr/share/nginx",
	}
}

func copyBundledFile(source, destination, relative string) (StoredBundleFile, error) {
	input, err := os.Open(source)
	if err != nil {
		return StoredBundleFile{}, err
	}
	defer func() { _ = input.Close() }()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if err != nil {
		return StoredBundleFile{}, err
	}
	digest := sha256.New()
	size, copyErr := io.Copy(io.MultiWriter(output, digest), input)
	chmodErr := output.Chmod(0o444)
	closeErr := output.Close()
	if copyErr != nil {
		return StoredBundleFile{}, copyErr
	}
	if chmodErr != nil {
		return StoredBundleFile{}, chmodErr
	}
	if closeErr != nil {
		return StoredBundleFile{}, closeErr
	}
	return StoredBundleFile{Path: relative, Mode: 0o444, Size: size, SHA256: hex.EncodeToString(digest.Sum(nil))}, nil
}

func bundledTarDigest(root string, files []StoredBundleFile) (string, error) {
	digest := sha256.New()
	writer := tar.NewWriter(digest)
	for _, file := range files {
		if err := writer.WriteHeader(&tar.Header{Name: file.Path, Mode: file.Mode, Size: file.Size, Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0).UTC(), Format: tar.FormatUSTAR}); err != nil {
			return "", err
		}
		input, err := os.Open(filepath.Join(root, filepath.FromSlash(file.Path)))
		if err != nil {
			return "", err
		}
		_, copyErr := io.Copy(writer, input)
		closeErr := input.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func bundledCapabilityMetadata() []StoredBundleCapability {
	profiles := capabilityspec.WorkerProfiles()
	values := make([]StoredBundleCapability, 0, len(profiles))
	for _, profile := range profiles {
		values = append(values, StoredBundleCapability{Capability: profile.Capability, Schema: profile.CapabilitySchema,
			Profiles: []string{profile.OutputProfile}, ToolRevision: "image-toolchain-v1", ModelRevision: "image-v1", DataRevision: "image-v1"})
	}
	sort.Slice(values, func(i, j int) bool {
		return values[i].Capability+"\x00"+values[i].Schema < values[j].Capability+"\x00"+values[j].Schema
	})
	return values
}
