package recovery

import (
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

type batchComposedEntries []provider.RsyncComposedEntry

func (entries batchComposedEntries) GuidedComposedEntries() []provider.RsyncComposedEntry {
	return entries
}

// CheckGuidedBatchScope uses source evidence, never the requested database name.
func CheckGuidedBatchScope(management, scope string, entries []provider.RsyncComposedEntry) error {
	if management == "postgres_cluster" || !validGuidedManagement(management, scope) {
		return ErrAuthorizationDenied
	}
	if err := authorizeGuidedDatabase(scope, batchComposedEntries(entries)); err != nil {
		return err
	}
	// Single-file recovery can select a subset. Batch startup is always whole-point.
	if scope == "database" {
		selected := map[string]bool{}
		for _, entry := range entries {
			if entry.Type == backupasset.CatalogEntryFile {
				selected[entry.RelativePath] = true
			}
		}
		for _, src := range entries[0].Inventory.Sources {
			if src.Kind != backupsource.KindPostgres {
				continue
			}
			if !selected[src.Output] {
				return ErrAuthorizationDenied
			}
			if src.PGRoleEvidence == "" {
				return ErrGuidedPGRoleBlocked
			}
		}
	}
	return nil
}

// Historical success and matching counts cannot prove an empty branch existed.
func GuidedWholeTreeConfirmed(plan model.BackupAssetRecoveryPlan, delivery model.BackupAssetRecoveryDelivery) bool {
	if !plan.WholeTree {
		return false
	}
	receipts, err := readGuidedReceipts(delivery)
	return err == nil && receipts.Publication != nil && receipts.Publication.WholeTree
}

// Missing evidence is distinct from a successful publication of an old job.
func GuidedFidelityConfirmed(delivery model.BackupAssetRecoveryDelivery) bool {
	receipts, err := readGuidedReceipts(delivery)
	return err == nil && delivery.PublishedAt != nil && validDigest(delivery.PublicationEvidenceDigest) && receipts.Publication != nil && receipts.Publication.FidelityLimited != nil && !*receipts.Publication.FidelityLimited
}
