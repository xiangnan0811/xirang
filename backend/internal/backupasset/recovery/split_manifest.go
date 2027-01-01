package recovery

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"sort"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
)

// SplitAllocation is private to Core. Only the selected side's items may be
// used to construct a wire request. The inventory contains sealed role evidence.
type SplitAllocation struct {
	Application, Database []recoverytarget.Item  `json:"-"`
	Sources               map[string]SplitSource `json:"-"`
	Digest                string                 `json:"-"`
}

type SplitSource struct{ Role, Output string }

func (SplitAllocation) String() string     { return "SplitAllocation{redacted}" }
func (s SplitAllocation) GoString() string { return s.String() }

// SplitManifest derives both deliveries from the same authenticated whole-point
// selection and the compiler's archive paths. Never select a dump by extension.
func SplitManifest(entries []provider.RsyncComposedEntry, plan recoverylaunch.SplitPlan) (SplitAllocation, error) {
	var empty SplitAllocation
	if len(entries) == 0 || entries[0].Inventory == nil || entries[0].Inventory.Version != 2 || len(plan.DatabaseImages) == 0 || !recoverylaunch.ValidSplitDatabases(plan.DatabaseServices) {
		return empty, ErrRecoverySourceChanged
	}
	inv, point := entries[0].Inventory, entries[0].AssetRef.RecoveryPointID
	refs := make([]backupasset.AssetRef, len(entries))
	byName := make(map[string]*provider.RsyncComposedEntry, len(entries))
	for i := range entries {
		e := &entries[i]
		if e.Inventory != inv || e.AssetRef.RecoveryPointID != point || e.ManagedInputsMissing {
			return empty, ErrRecoverySourceChanged
		}
		refs[i] = e.AssetRef
		byName[e.RelativePath] = e
	}
	if _, err := ValidateComposedRecoveryEntries(entries, refs); err != nil {
		return empty, err
	}
	inventory := byName[backupsource.InventoryPath]
	if inventory == nil || inventory.Type != backupasset.CatalogEntryFile || inventory.SourceRoot != inventory.RelativePath || inventory.Size <= 0 {
		return empty, ErrRecoverySourceChanged
	}
	out := SplitAllocation{Sources: make(map[string]SplitSource, len(inv.Sources))}
	roots := make(map[string]string, len(inv.Sources))
	var dumps, files int
	for _, src := range inv.Sources {
		entry := byName[src.Output]
		if src.ID == "" || out.Sources[src.ID].Role != "" || roots[src.Output] != "" || !src.Verified || entry == nil || entry.SourceRoot != src.Output || src.Output == backupsource.InventoryPath {
			return empty, ErrRecoverySourceChanged
		}
		role := "application"
		switch src.Kind {
		case backupsource.KindPostgres:
			if entry.Type != backupasset.CatalogEntryFile || entry.Size <= 0 || entry.SealedConfig != nil || src.PGRoleEvidence == "" {
				return empty, ErrRecoverySourceChanged
			}
			role = "database"
			dumps++
		case backupsource.KindFiles:
			files++
		case backupsource.KindSQLite:
			if entry.Type != backupasset.CatalogEntryFile {
				return empty, ErrRecoverySourceChanged
			}
		default:
			return empty, ErrRecoverySourceChanged
		}
		roots[src.Output] = role
		out.Sources[src.ID] = SplitSource{Role: role, Output: src.Output}
		for _, name := range src.Generated {
			if e := byName[name]; e == nil || e.SourceRoot != src.Output {
				return empty, ErrRecoverySourceChanged
			}
		}
		for _, name := range src.SealedConfigs {
			if e := byName[name]; e == nil || e.SourceRoot != src.Output || e.SealedConfig == nil {
				return empty, ErrRecoverySourceChanged
			}
		}
		for _, meta := range src.Fidelity {
			if e := byName[meta.Path]; e == nil || e.SourceRoot != src.Output {
				return empty, ErrRecoverySourceChanged
			}
		}
	}
	if files == 0 || dumps == 0 {
		return empty, ErrRecoverySourceChanged
	}
	appImages := make(map[string]bool, len(plan.ApplicationImages))
	dbImages := make(map[string]bool, len(plan.DatabaseImages))
	for _, name := range plan.ApplicationImages {
		if e := byName[name]; e == nil || !IsManagedImageArchive(*e) || e.Size <= 0 {
			return empty, ErrRecoverySourceChanged
		}
		appImages[name] = true
	}
	for _, service := range plan.DatabaseServices {
		if !appImages[service.Archive] {
			return empty, ErrRecoverySourceChanged
		}
		dbImages[service.Archive] = true
	}
	if len(dbImages) != len(plan.DatabaseImages) {
		return empty, ErrRecoverySourceChanged
	}
	for i, name := range plan.DatabaseImages {
		if !dbImages[name] || (i > 0 && name <= plan.DatabaseImages[i-1]) {
			return empty, ErrRecoverySourceChanged
		}
	}
	retired := make(map[string]bool, len(plan.DatabaseVolumes))
	for _, name := range plan.DatabaseVolumes {
		if !validTargetRelativeLocator(name) || roots[name] != "" || path.Base(path.Dir(name)) != ".xirang-volumes" {
			return empty, ErrRecoverySourceChanged
		}
		retired[name] = true
	}
	items := make([]recoverytarget.Item, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		item := recoverytarget.Item{Path: e.RelativePath, Size: uint64(e.Size), SHA256: e.ContentDigest, LinkTarget: e.LinkTarget, Mode: e.Mode, UID: e.UID, GID: e.GID, MtimeNS: e.MtimeNS, HardlinkGroup: e.HardlinkGroup, SealedConfig: e.SealedConfig}
		switch e.Type {
		case backupasset.CatalogEntryDirectory:
			item.Type = "directory"
		case backupasset.CatalogEntryFile:
			item.Type = "regular"
		case backupasset.CatalogEntrySymlink:
			item.Type = "symlink"
		}
		if parent := path.Dir(item.Path); parent != "." && (byName[parent] == nil || byName[parent].Type != backupasset.CatalogEntryDirectory) {
			return empty, ErrRecoverySourceChanged
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	if markInventoryGenerated(items, inv) != nil || !recoverytarget.ValidFidelity(items) {
		return empty, ErrRecoverySourceChanged
	}
	imports, err := guidedSelectedImports(items, *inv, "database")
	if err != nil {
		return empty, err
	}
	if len(imports) != dumps {
		return empty, ErrRecoverySourceChanged
	}
	for _, cmd := range imports {
		if len(cmd.RoleEvidence) == 0 {
			return empty, ErrGuidedPGRoleBlocked
		}
	}
	root := recoverytarget.Item{Type: "directory"}
	out.Application = []recoverytarget.Item{root}
	out.Database = []recoverytarget.Item{root}
	dbParents := make(map[string]bool)
	appParents := make(map[string]bool)
	for output, role := range roots {
		if role == "application" {
			addSplitParents(appParents, output)
		}
	}
	for _, item := range items {
		name := item.Path
		if name == backupsource.InventoryPath {
			continue
		}
		e := byName[name]
		if roots[name] == "database" || dbImages[name] {
			if !item.Generated || item.Type != "regular" || item.SealedConfig != nil {
				return empty, ErrRecoverySourceChanged
			}
			out.Database = append(out.Database, item)
			addSplitParents(dbParents, name)
			if !dbImages[name] {
				continue
			}
		}
		if item.Generated && strings.HasSuffix(name, ".tar") && item.Type == "regular" && !appImages[name] {
			return empty, ErrRecoverySourceChanged
		}
		if len(retired) > 0 && insideSource(name, retired) {
			if roots[name] != "" || item.SealedConfig != nil || item.Generated || item.HardlinkGroup != "" {
				return empty, ErrRecoverySourceChanged
			}
			continue
		}
		if roots[e.SourceRoot] != "application" {
			if item.Type != "directory" || !item.Generated {
				return empty, ErrRecoverySourceChanged
			}
			if !appParents[name] {
				continue
			}
		}
		if item.Type == "symlink" {
			target := path.Join(path.Dir(name), item.LinkTarget)
			if insideSource(target, retired) || roots[target] == "database" {
				return empty, ErrRecoverySourceChanged
			}
		}
		out.Application = append(out.Application, item)
	}
	for name := range dbParents {
		out.Database = append(out.Database, recoverytarget.Item{Path: name, Type: "directory", Generated: true})
	}
	sort.Slice(out.Database, func(i, j int) bool { return out.Database[i].Path < out.Database[j].Path })
	// Bind the exact two manifests in role order and the committed inventory
	// digest, including original metadata, excluded volumes and role bindings.
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, value := range []any{"xirang/recovery/split-files/v1", point, inventory.ContentDigest, out.Sources, out.Application, out.Database} {
		if err := enc.Encode(value); err != nil {
			return empty, ErrRecoverySourceChanged
		}
	}
	out.Digest = hex.EncodeToString(h.Sum(nil))
	return out, nil
}

func addSplitParents(parents map[string]bool, name string) {
	for p := path.Dir(name); p != "." && !parents[p]; p = path.Dir(p) {
		parents[p] = true
	}
}

func splitMaterializedManifest(m ordinarySourceMaterialization, plan recoverylaunch.SplitPlan) (SplitAllocation, error) {
	if !m.snapshot.guided || !m.snapshot.composed || len(m.entriesByPlanItem) != len(m.snapshot.declarations) {
		return SplitAllocation{}, ErrRecoverySourceChanged
	}
	entries := make([]provider.RsyncComposedEntry, 0, len(m.snapshot.declarations))
	for _, decl := range m.snapshot.declarations {
		e := m.entriesByPlanItem[decl.planItemID].composed
		if e == nil || decl.targetRelativeLocator != guidedPayloadPrefix+e.RelativePath || e.AssetRef != decl.entry.AssetRef {
			return SplitAllocation{}, ErrRecoverySourceChanged
		}
		entries = append(entries, *e)
	}
	return SplitManifest(entries, plan)
}
