package recoverytarget

// ValidFidelity checks metadata independently of path and content validation.
// A selected subtree may contain only one member of a hard link group.
func ValidFidelity(items []Item) bool {
	var groups map[string]Item
	for _, item := range items {
		if item.Generated && (item.Path == "" || item.Mode != nil || item.SealedConfig != nil ||
			(item.Type != "directory" && item.Type != "regular")) {
			return false
		}
		if item.Mode == nil {
			if item.UID != nil || item.GID != nil || item.MtimeNS != nil || item.HardlinkGroup != "" {
				return false
			}
			continue
		}
		// The payload root belongs to the job, never to an individual source.
		if item.Path == "" || item.UID == nil || item.GID == nil || *item.Mode > 0o7777 || *item.UID == ^uint32(0) || *item.GID == ^uint32(0) {
			return false
		}
		group := item.HardlinkGroup
		if group == "" {
			continue
		}
		if item.Type != "regular" || !lowerHex(group, 64) {
			return false
		}
		if groups == nil {
			groups = make(map[string]Item)
		}
		if first, ok := groups[group]; ok {
			if first.Size != item.Size || first.SHA256 != item.SHA256 || *first.Mode != *item.Mode ||
				*first.UID != *item.UID || *first.GID != *item.GID || (first.MtimeNS == nil) != (item.MtimeNS == nil) ||
				(first.MtimeNS != nil && *first.MtimeNS != *item.MtimeNS) {
				return false
			}
		} else {
			groups[group] = item
		}
	}
	return true
}
