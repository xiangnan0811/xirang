package executor

import (
	"context"
	"crypto/sha256"
	"maps"
	"path"
	"slices"
	"strings"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

// An alias of a sealed configuration is itself a sealed configuration. Use
// the identical path expansion on preflight metadata and final staged files.
func composeSealPaths(item *backupsource.InventoryItem, paths []string) []string {
	required := map[string]bool{}
	groups := map[string]bool{}
	for _, name := range paths {
		required[name] = true
	}
	prefix := item.Output + "/"
	for _, entry := range item.Fidelity {
		name := strings.TrimPrefix(entry.Path, prefix)
		if path.Base(name) == ".env" {
			required[name] = true
		}
		if required[name] && entry.HardlinkGroup != "" {
			groups[entry.HardlinkGroup] = true
		}
	}
	for _, entry := range item.Fidelity {
		if groups[entry.HardlinkGroup] {
			required[strings.TrimPrefix(entry.Path, prefix)] = true
		}
	}
	return slices.Sorted(maps.Keys(required))
}

func (app *ComposeDiscovery) measureSealedScope(ctx context.Context, node model.Node, src backupsource.Source, items []recoverylaunch.Entry) error {
	roots := map[string]string{"": path.Clean(src.Path)}
	var skip []string
	for dir, p := range app.projects {
		skip = append(skip, path.Join(dir, ".xirang-images"), path.Join(dir, ".xirang-volumes"))
		for _, bind := range p.PGDataBindPaths {
			skip = append(skip, path.Join(dir, bind))
		}
		for key, volume := range p.Volumes {
			roots[path.Join(dir, ".xirang-volumes", key)] = volume
		}
	}
	for prefix, root := range roots {
		source := backupsource.Source{Path: root, Output: path.Join(src.Output, prefix), Kind: backupsource.KindFiles}
		var inventory []recoverylaunch.Entry
		if prefix == "" {
			inventory = items
		} else {
			var err error
			inventory, err = composeInventory(ctx, node, root)
			if err != nil {
				return errComposeSource
			}
		}
		names, kinds := []string{"."}, []string{"d"}
	entries:
		for _, entry := range inventory {
			if prefix == "" {
				for _, dir := range skip {
					if entry.Path == dir || strings.HasPrefix(entry.Path, dir+"/") {
						continue entries
					}
				}
			}
			if entry.Type != recoverylaunch.RegularFile {
				if path.Base(entry.Path) == ".env" {
					return errComposeSource
				}
				continue
			}
			names = append(names, entry.Path)
			kinds = append(kinds, "f")
		}
		metadata, err := readSourceMetadata(ctx, node, source, names, kinds)
		if err != nil {
			return errComposeSource
		}
		var configs []string
		if prefix == "" {
			configs = app.ConfigPaths
		}
		for _, name := range composeSealPaths(&backupsource.InventoryItem{Output: source.Output, Fidelity: metadata}, configs) {
			plain, err := readComposeSource(ctx, node, root, name)
			if err != nil {
				return errComposeSource
			}
			full := path.Join(prefix, name)
			digest := sha256.Sum256(plain)
			if old, ok := app.configs[full]; ok && digest != old {
				return errComposeSource
			}
			sealed, err := backupsource.SealConfig(path.Join(src.Output, full), plain)
			clear(plain)
			if err != nil || len(sealed) > backupsource.MaxSealedConfigBytes {
				return errComposeSource
			}
			app.sealBytes += int64(len(sealed))
			if app.sealBytes > backupsource.MaxSealedTotalBytes {
				return errComposeSource
			}
			app.configs[full] = digest
		}
	}
	app.ConfigPaths = slices.Sorted(maps.Keys(app.configs))
	app.ConfigFiles = len(app.ConfigPaths)
	app.SecretFiles = app.ConfigFiles - app.Projects
	return nil
}
