package provider

import (
	"context"
	"fmt"

	"xirang/backend/internal/backupasset"
)

// validateRsyncCommittedReadFidelity checks retained trees without changing the
// stronger staging and publication reconciliation rules.
func validateRsyncCommittedReadFidelity(ctx context.Context, tree *rsyncManagedTree, request RsyncCommittedPointReadRequest, input RsyncTreeReconcileInput, manifest rsyncTreeManifest) error {
	ctx, cancel := context.WithTimeout(ctx, request.ManifestLimits.Timeout)
	defer cancel()
	attempt := request.Attempt
	if attempt.PublicationMode == backupasset.PublicationVersionedHardlink {
		exists, err := tree.finalComponentExists(attempt.ParentRecoveryPointID)
		if err != nil {
			return err
		}
		if exists {
			if err := validateRsyncTreeReconcileFidelity(ctx, tree, attempt, input, manifest); err != nil {
				return err
			}
		} else {
			proof := request.PurgedParent
			if proof == nil {
				return fmt.Errorf("%w: missing managed Rsync parent deletion proof", backupasset.ErrConflict)
			}
			digest, err := deletionReceiptDigest(backupasset.ProviderRsync, proof.Outcome, proof.OperationID, attempt.ParentRecoveryPointID+":"+attempt.ParentCommitDigest)
			if err != nil || digest != proof.ReceiptDigest {
				return fmt.Errorf("%w: invalid managed Rsync parent deletion proof", backupasset.ErrConflict)
			}
		}
	}
	if !request.HardlinkRepository && attempt.PublicationMode == backupasset.PublicationVersionedFullCopy {
		return validateRsyncTreeFullCopyFidelityContext(ctx, manifest)
	}
	return validateRsyncRetainedLinks(ctx, tree, request, manifest)
}
