package repository

import (
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
)

// bindSourceMetadata joins original attributes to the authenticated tree by
// exact path. Staging ownership and permissions are never recovery evidence.
func (proof *composedSourceProof) bindSourceMetadata() error {
	var groups map[string]string
	var configs map[string]bool
	for _, source := range proof.inventory.Sources {
		for i := range source.Fidelity {
			meta := &source.Fidelity[i]
			entry, ok := proof.byPath[meta.Path]
			if !ok || proof.metadata[meta.Path] != nil || meta.Mode > 0o7777 || meta.UID == ^uint32(0) || meta.GID == ^uint32(0) ||
				composedManifestRoot(meta.Path, entry.Type, proof.roots) != source.Output {
				return invalidRsyncRestoreSourceRef()
			}
			if group := meta.HardlinkGroup; group != "" {
				if entry.Type != backupasset.CatalogEntryFile || !isLowerHex64(group) || groups[group] != "" && groups[group] != source.ID {
					return invalidRsyncRestoreSourceRef()
				}
				if groups == nil {
					groups = make(map[string]string)
				}
				groups[group] = source.ID
			}
			if proof.metadata == nil {
				proof.metadata = make(map[string]*backupsource.FileMetadata, len(source.Fidelity))
			}
			proof.metadata[meta.Path] = meta
		}
		for _, name := range source.SealedConfigs {
			entry, ok := proof.byPath[name]
			if !ok || configs[name] || source.Kind != backupsource.KindFiles || entry.Type != backupasset.CatalogEntryFile ||
				entry.Size <= 0 || entry.Size > backupsource.MaxSealedConfigBytes || composedManifestRoot(name, entry.Type, proof.roots) != source.Output {
				return invalidRsyncRestoreSourceRef()
			}
			if configs == nil {
				configs = make(map[string]bool)
			}
			configs[name] = true
		}
	}
	return nil
}
