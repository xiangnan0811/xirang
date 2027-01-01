package processing

import (
	"fmt"
	"strings"

	"xirang/backend/internal/backupasset/processing/capabilityspec"
)

const finalScanPolicySuffix = "/sealed-config-v1"

const managedImagePolicySuffix = "/managed-image-v1"

// ManagedImageScanPolicy gives authenticated image copies a distinct work key.
// The revision is assigned by Core, never a user-provided tool parameter.
func ManagedImageScanPolicy(base string) string { return base + managedImagePolicySuffix }

func (d WorkDescriptorV1) managedImageScan() bool {
	return strings.HasSuffix(d.SecurityPolicyRevision, managedImagePolicySuffix)
}

func (d WorkDescriptorV1) activeScanPolicy(base string) string {
	switch {
	case d.FinalSHA256V1 != "":
		return FinalScanPolicy(base)
	case d.managedImageScan():
		return ManagedImageScanPolicy(base)
	default:
		return base
	}
}

// FinalScanPolicy separates final plaintext scans from ordinary source scans.
func FinalScanPolicy(base string) string {
	return base + finalScanPolicySuffix
}

// A Worker receives a wire copy without the final fields. Durable descriptors
// and work keys must instead carry the final digest whenever the policy is used.
func validateFinalScanDescriptor(value WorkDescriptorV1, durable bool) error {
	if value.managedImageScan() && (strings.TrimSpace(strings.TrimSuffix(value.SecurityPolicyRevision, managedImagePolicySuffix)) == "" ||
		value.Capability != capabilityspec.CapabilityMalwareScan || value.CapabilitySchema != "malware.scan.v1" ||
		value.OutputProfile != capabilityspec.ProfileSignatureScanV1 || !lowerHex(value.EntryFingerprint, 64)) {
		return fmt.Errorf("%w: invalid managed image scan", ErrInvalidContract)
	}
	finalPolicy := strings.HasSuffix(value.SecurityPolicyRevision, finalScanPolicySuffix)
	if value.FinalSHA256V1 == "" {
		if value.FinalSizeV1 != 0 || (durable && finalPolicy) {
			return fmt.Errorf("%w: invalid final scan fields", ErrInvalidContract)
		}
		return nil
	}
	if !finalPolicy || strings.TrimSpace(strings.TrimSuffix(value.SecurityPolicyRevision, finalScanPolicySuffix)) == "" ||
		value.Capability != capabilityspec.CapabilityMalwareScan || value.CapabilitySchema != "malware.scan.v1" ||
		value.OutputProfile != capabilityspec.ProfileSignatureScanV1 ||
		!lowerHex(value.EntryFingerprint, 64) || !lowerHex(value.FinalSHA256V1, 64) || value.FinalSizeV1 < 0 {
		return fmt.Errorf("%w: invalid final scan descriptor", ErrInvalidContract)
	}
	return nil
}
