package recovery

import (
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
)

// guidedRecheckServices validates the same durable evidence for the delivery
// view, recheck command and readiness projection. A missing Started value is
// unknown, including in legacy receipts that reached checking.
func guidedRecheckServices(delivery model.BackupAssetRecoveryDelivery, receipts guidedReceipts) ([]recoverytarget.LaunchCommand, error) {
	if delivery.PublishedAt == nil || delivery.PublishedAt.IsZero() ||
		!validDigest(delivery.PublicationEvidenceDigest) || !validDigest(delivery.LaunchManifestDigest) ||
		receipts.Inspection == nil || !guidedInspectionValid(*receipts.Inspection) ||
		receipts.Payload == nil || receipts.Publication == nil ||
		!guidedIdentityValid(receipts.Publication.Identity) || receipts.Publication.Identity != receipts.Payload.Identity ||
		receipts.PendingEffect != nil {
		return nil, ErrRecoveryAPIConflict
	}
	// guidedStartedFacts also validates aggregate startup across every created
	// service. Its legacy phase fallback must not establish recheck eligibility.
	evidence := delivery
	evidence.Phase = "failed"
	if !guidedAllServicesStarted(evidence, receipts) {
		return nil, ErrRecoveryAPIConflict
	}
	services, err := guidedObservedServices(receipts, delivery.JobID)
	if err != nil {
		return nil, err
	}
	for _, effect := range receipts.Effects {
		if effect.Effect.Kind != GuidedLaunchResolveImage {
			continue
		}
		found := false
		for _, service := range services {
			if service.Service == effect.Effect.Service {
				found = true
				break
			}
		}
		if !found {
			return nil, ErrRecoveryAPIConflict
		}
	}
	return services, nil
}

// GuidedRecheckAvailable reports whether the decrypted delivery contains the
// durable publication and startup evidence needed for a read-only recheck.
func GuidedRecheckAvailable(delivery model.BackupAssetRecoveryDelivery) bool {
	receipts, err := readGuidedReceipts(delivery)
	if err != nil {
		return false
	}
	_, err = guidedRecheckServices(delivery, receipts)
	return err == nil
}

// ProjectGuidedReadiness returns the latest durable observation only when the
// original terminal outcome and delivery evidence support interpreting it as
// the current readiness of the published application. The receipt must already
// be decrypted by the caller.
func ProjectGuidedReadiness(state JobState, failureCategory string, delivery model.BackupAssetRecoveryDelivery) *GuidedLastCheck {
	switch {
	case state == JobStateSucceeded && delivery.Phase == "succeeded" && failureCategory == "" && delivery.FailureCode == "":
	case (state == JobStateFailed || state == JobStateNeedsAttention) && failureCategory == "guided_delivery_failed" && delivery.Phase == "failed":
		switch delivery.FailureCode {
		case "readiness_timeout", "readiness_failed", "execution_timeout", "unavailable":
		default:
			return nil
		}
	default:
		return nil
	}
	receipts, err := readGuidedReceipts(delivery)
	if err != nil || receipts.LastCheck == nil {
		return nil
	}
	// A timeout or local settlement failure can occur in any stage. Only a
	// recorded readiness check lets a later observation resolve that outcome.
	if delivery.FailureCode == "execution_timeout" || delivery.FailureCode == "unavailable" {
		if !validGuidedReceiptProgress(receipts.Progress) || receipts.Progress.Stage != "checking" {
			return nil
		}
	}
	if _, err := guidedRecheckServices(delivery, receipts); err != nil {
		return nil
	}
	check := receipts.LastCheck
	if check.CheckedAt.IsZero() || check.CheckedAt.Before(*delivery.PublishedAt) {
		return nil
	}
	switch check.Status {
	case "ready", "not_ready", "unknown":
		result := *check
		result.CheckedAt = result.CheckedAt.UTC()
		return &result
	default:
		return nil
	}
}
