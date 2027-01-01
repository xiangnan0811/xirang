package recovery

import (
	"errors"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

// ErrGuidedPGRoleBlocked omits role names and private membership evidence.
var ErrGuidedPGRoleBlocked = errors.New("PostgreSQL role recovery blocked")

type guidedComposedSelection interface {
	GuidedComposedEntries() []provider.RsyncComposedEntry
}

func guidedEntriesMatchNamespace(entries []provider.RsyncComposedEntry, evidence backupsource.NamespaceEvidence) bool {
	if len(entries) == 0 || entries[0].Inventory == nil {
		return false
	}
	return guidedInventoryMatches(*entries[0].Inventory, evidence)
}

// Reject an incomplete or mismatched scope before consuming the proof. The
// worker repeats this check against the actual files prior to launch.
func authorizeGuidedDatabase(scope string, evidence any) error {
	selection, ok := evidence.(guidedComposedSelection)
	if !ok {
		if scope != "" {
			return ErrAuthorizationDenied
		}
		return nil
	}
	entries := selection.GuidedComposedEntries()
	if len(entries) == 0 || entries[0].Inventory == nil {
		return ErrAuthorizationDenied
	}
	items := make([]recoverytarget.Item, 0, len(entries))
	for _, entry := range entries {
		if entry.Type == backupasset.CatalogEntryFile {
			items = append(items, recoverytarget.Item{Path: entry.RelativePath, Type: "regular", Size: uint64(entry.Size), SHA256: entry.ContentDigest})
		}
	}
	_, err := guidedSelectedImports(items, *entries[0].Inventory, scope)
	return err
}

// Source IDs bind each physical capture to a single host. PostgreSQL is a
// logical export and has no filesystem operand. Never consult a live task.
func guidedInventoryMatches(inventory backupsource.Inventory, evidence backupsource.NamespaceEvidence) bool {
	if inventory.Version == 1 {
		for _, operand := range evidence.Operands {
			if operand.SourceID != "" || operand.NodeID != 0 {
				return false
			}
		}
		return true
	}
	if inventory.Version != 2 {
		return false
	}
	groups := make(map[string][]backupsource.NamespaceOperand)
	for _, operand := range evidence.Operands {
		if operand.SourceID == "" || operand.NodeID == 0 {
			return false
		}
		groups[operand.SourceID] = append(groups[operand.SourceID], operand)
	}
	for _, source := range inventory.Sources {
		if source.Kind == backupsource.KindPostgres {
			continue
		}
		operands := groups[source.ID]
		if len(operands) == 0 || operands[0].Kind != source.Kind {
			return false
		}
		if source.Kind == backupsource.KindSQLite {
			if len(operands) != 4 {
				return false
			}
			for i, suffix := range []string{"", "-wal", "-shm", "-journal"} {
				if operands[i].Kind != source.Kind || operands[i].NodeID != operands[0].NodeID || operands[i].Path != operands[0].Path+suffix {
					return false
				}
			}
		} else {
			// A files source may include independently observed named volumes.
			for _, volume := range operands[1:] {
				if volume.Kind != source.Kind || volume.NodeID != operands[0].NodeID {
					return false
				}
			}
		}
		delete(groups, source.ID)
	}
	return len(groups) == 0
}

func validGuidedManagement(mode, scope string) bool {
	if mode == "postgres_cluster" {
		return scope == "cluster"
	}
	if scope != "" {
		return mode == "compose" && (scope == "database" || scope == "cluster")
	}
	return mode == "" || mode == "engine" || mode == "compose"
}

// The private digest comes from a complete read of the single selected SQL.
// Match it to the same immutable file before issuing and consuming the proof.
func guidedClusterPreflight(preflight model.BackupAssetRecoveryPreflight, digest string) bool {
	rows, err := decodeRecoveryOperationRows(preflight.EncryptedOperationRows)
	if err != nil || len(rows) != 1 {
		return false
	}
	row := rows[0]
	if row.Kind != RecoveryOperationCreate || row.DisplayClass != RecoveryDisplayClassRegular || row.Source.AssetRef == nil || row.ExpectedPostIdentityDigest != digest || !strings.HasPrefix(row.TargetRelativeLocator, guidedPayloadPrefix) || row.ExpectedPostBytes <= 0 {
		return false
	}
	imports, err := PGImportScopes([]recoverytarget.Item{{Path: strings.TrimPrefix(row.TargetRelativeLocator, guidedPayloadPrefix), Type: "regular", Size: uint64(row.ExpectedPostBytes), SHA256: digest}}, backupsource.Inventory{}, true)
	return err == nil && len(imports) == 1 && imports[0].Scope == "cluster"
}

func guidedLaunchPhase(management string) string {
	if management == "postgres_cluster" {
		return "published"
	}
	return "starting"
}

func guidedDatabaseImports(materialized ordinarySourceMaterialization, manifest []recoverytarget.Item, scope string) ([]recoverytarget.PGImportCommand, error) {
	var inventory backupsource.Inventory
	if materialized.snapshot.composed {
		for _, entry := range materialized.entriesByPlanItem {
			if entry.composed != nil && entry.composed.Inventory != nil {
				inventory = *entry.composed.Inventory
				break
			}
		}
		if inventory.Version == 0 {
			return nil, ErrRecoverySourceChanged
		}
	}
	return guidedSelectedImports(manifest, inventory, scope)
}

func guidedSelectedImports(manifest []recoverytarget.Item, inventory backupsource.Inventory, scope string) ([]recoverytarget.PGImportCommand, error) {
	// Never start an application against an empty replacement when the
	// inventory declares a database and the selection omits its export.
	if scope == "" {
		for _, source := range inventory.Sources {
			if source.Kind == backupsource.KindPostgres {
				return nil, ErrAuthorizationDenied
			}
		}
	}
	imports, err := PGImportScopes(manifest, inventory, scope == "cluster")
	if errors.Is(err, errPGRoleEvidence) {
		return nil, ErrGuidedPGRoleBlocked
	}
	if err != nil || (scope != "") != (len(imports) != 0) {
		return nil, ErrAuthorizationDenied
	}
	for _, item := range imports {
		if item.Scope != scope {
			return nil, ErrAuthorizationDenied
		}
	}
	return imports, nil
}

func guidedImportEffect(intent string, imports []recoverytarget.PGImportCommand) GuidedLaunchEffect {
	fields := []string{intent}
	for _, item := range imports {
		fields = append(fields, item.SHA256)
	}
	return GuidedLaunchEffect{Kind: guidedLaunchPGImport, EffectID: framedDigest("xirang/recovery/guided-pg-import/v1", fields...)}
}

func matchesGuidedImports(imports []recoverytarget.PGImportCommand, hashes []string) bool {
	if len(imports) == 0 || len(imports) != len(hashes) {
		return false
	}
	for i, item := range imports {
		if hashes[i] != item.SHA256 {
			return false
		}
	}
	return true
}

func validGuidedContainers(ids []string, count int) bool {
	if len(ids) != count {
		return false
	}
	for _, id := range ids {
		if !validDigest(id) {
			return false
		}
	}
	return true
}

func guidedContainsDatabase(receipt GuidedLaunchEffectReceipt, ids []string) bool {
	for _, id := range ids {
		found := false
		for _, service := range receipt.ServicesEvidence {
			if service.ContainerID == id {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func validGuidedDatabaseState(r guidedReceipts) bool {
	if r.Split != nil && !validSplitReceipts(r) {
		return false
	}
	if r.Split == nil && (r.Database != nil && r.Database.PGIdentities != nil || len(r.Effects) > 0 && r.Effects[0].SplitNetwork != "") {
		return false
	}
	if r.Management == "postgres_cluster" {
		if !validDigest(r.ClusterDigest) || len(r.Effects) != 0 || (r.PendingEffect != nil && r.PendingEffect.Kind != guidedLaunchPGImport) || (r.Database != nil && (len(r.Database.PGImported) != 1 || r.Database.PGImported[0] != r.ClusterDigest)) {
			return false
		}
	} else if r.ClusterDigest != "" {
		return false
	}
	pending := r.PendingEffect != nil && r.PendingEffect.Kind == guidedLaunchPGImport
	if r.DatabaseScope == "" {
		return r.Database == nil && !pending
	}
	if r.Database == nil {
		return len(r.Effects) == 0 && (r.PendingEffect == nil || pending)
	}
	db := r.Database
	if pending || r.Publication == nil || db.Effect.Kind != guidedLaunchPGImport || !validGuidedEffect(db.Effect) || len(db.PGImported) == 0 || len(db.PGImported) > 128 {
		return false
	}
	if !validGuidedContainers(db.PGContainers, len(db.PGImported)) || len(r.Effects) > 1 || (r.Split == nil && len(r.Effects) == 1 && !guidedContainsDatabase(r.Effects[0], db.PGContainers)) {
		return false
	}
	for _, hash := range db.PGImported {
		if !validDigest(hash) {
			return false
		}
	}
	return db.Effect.EffectID == framedDigest("xirang/recovery/guided-pg-import/v1", append([]string{r.IntentDigest}, db.PGImported...)...)
}

func guidedDatabaseStatus(delivery model.BackupAssetRecoveryDelivery, r guidedReceipts, published bool) string {
	switch {
	case r.DatabaseScope == "":
		return "not_requested"
	case r.Database != nil && published:
		return "imported"
	case delivery.Phase == "unknown" || delivery.Phase == "succeeded" || r.Database != nil || (delivery.Phase == "failed" && r.PendingEffect != nil):
		return "unknown"
	case delivery.Phase == "failed":
		return "failed"
	default:
		return "pending"
	}
}
