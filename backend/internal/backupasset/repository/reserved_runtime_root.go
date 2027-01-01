package repository

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task/localpaths"
	"xirang/backend/internal/util"
)

type runtimeMount struct {
	device string
	root   string
	point  string
}

// validateReservedRuntimeSources considers only operands visible to the local
// executor. Mount identities cover aliases, including mounts below a source.
func (service *Service) validateReservedRuntimeSources(ctx context.Context, candidate string) error {
	if err := validateReservedRuntimeParent(candidate); err != nil {
		return err
	}
	mounts, err := readRuntimeMounts()
	if err != nil {
		return fmt.Errorf("%w: mount proof unavailable", ErrUnsafePrivateRuntimeRoot)
	}
	for _, mount := range mounts {
		if runtimePathWithin(mount.point, candidate) {
			return fmt.Errorf("%w: unexpected store mount", ErrUnsafePrivateRuntimeRoot)
		}
	}
	check := func(source string) error {
		if strings.TrimSpace(source) == "" || util.IsRemotePathSpec(source) {
			return nil
		}
		if err := proveRuntimeSourceSeparation(ctx, candidate, source, mounts); err != nil {
			return fmt.Errorf("%w: backup source overlap or proof unavailable", ErrUnsafePrivateRuntimeRoot)
		}
		return nil
	}
	var tasks []struct {
		RsyncSource       string
		RsyncTarget       string
		ExecutorType      string
		BackupSourcesJSON string
		Host              string
	}
	if err := service.db.WithContext(ctx).Table("tasks").Select("tasks.rsync_source, tasks.rsync_target, tasks.executor_type, tasks.backup_sources_json, COALESCE(nodes.host, '') AS host").Joins("LEFT JOIN nodes ON nodes.id = tasks.node_id").Scan(&tasks).Error; err != nil {
		return fmt.Errorf("%w: task source proof unavailable", ErrUnsafePrivateRuntimeRoot)
	}
	resolve := func(ctx context.Context, id uint) (model.Node, error) {
		var node model.Node
		err := service.db.WithContext(ctx).Table("nodes").Select("id", "host").Where("id = ?", id).Take(&node).Error
		return node, err
	}
	for _, task := range tasks {
		// Restic and legacy Rclone execute both operands over SSH on the node.
		// Rsync destinations, including those with a remote source, are local.
		switch strings.ToLower(strings.TrimSpace(task.ExecutorType)) {
		case "restic", "rclone":
			continue
		}
		if err := check(task.RsyncTarget); err != nil {
			return err
		}
		if strings.TrimSpace(task.Host) == "" {
			if err := check(task.RsyncSource); err != nil {
				return err
			}
		}
		if task.ExecutorType == backupsource.ExecutorType {
			sources, err := localpaths.Sources(ctx, model.Task{ExecutorType: task.ExecutorType, BackupSourcesJSON: task.BackupSourcesJSON, Node: model.Node{Host: task.Host}}, resolve)
			if err != nil {
				return fmt.Errorf("%w: composed source proof unavailable", ErrUnsafePrivateRuntimeRoot)
			}
			for _, source := range sources {
				if err := check(source); err != nil {
					return err
				}
			}
		}
	}
	var links []model.TaskRepositoryLink
	if err := service.db.WithContext(ctx).Select("id", "repository_id", "encrypted_legacy_locator").Find(&links).Error; err != nil {
		return fmt.Errorf("%w: repository source proof unavailable", ErrUnsafePrivateRuntimeRoot)
	}
	var repositoryIDs []string
	for _, link := range links {
		repositoryIDs = append(repositoryIDs, link.RepositoryID)
	}
	providers := make(map[string]string, len(repositoryIDs))
	if len(repositoryIDs) != 0 {
		var repositories []model.BackupRepository
		if err := service.db.WithContext(ctx).Select("id", "provider_kind").Where("id IN ?", repositoryIDs).Find(&repositories).Error; err != nil {
			return fmt.Errorf("%w: repository source proof unavailable", ErrUnsafePrivateRuntimeRoot)
		}
		for _, repository := range repositories {
			providers[repository.ID] = repository.ProviderKind
		}
	}
	for _, link := range links {
		kind, found := providers[link.RepositoryID]
		if !found {
			return fmt.Errorf("%w: repository source proof unavailable", ErrUnsafePrivateRuntimeRoot)
		}
		if kind == string(backupasset.ProviderRestic) || kind == string(backupasset.ProviderRclone) {
			continue
		}
		if err := check(link.EncryptedLegacyLocator); err != nil {
			return err
		}
	}
	var bindings []model.RepositoryAccessBinding
	if err := service.db.WithContext(ctx).Where("status = ?", bindingStatusActive).Find(&bindings).Error; err != nil {
		return fmt.Errorf("%w: repository binding proof unavailable", ErrUnsafePrivateRuntimeRoot)
	}
	for _, binding := range bindings {
		document, err := decodeStoredBindingDocument(binding.EncryptedConfig)
		if err != nil {
			return fmt.Errorf("%w: repository binding proof unavailable", ErrUnsafePrivateRuntimeRoot)
		}
		switch {
		case document.V1 != nil && document.V1.Provider != backupasset.ProviderRestic && document.V1.Provider != backupasset.ProviderRclone:
			err = check(document.V1.Locator)
		case document.ManagedRsyncV2 != nil:
			err = check(document.ManagedRsyncV2.ManagedRootLocator)
		case document.ManagedRcloneV3 != nil && document.ManagedRcloneV3.Portable != nil && document.ManagedRcloneV3.Portable.Backend == "local":
			return fmt.Errorf("%w: local remote source proof unavailable", ErrUnsafePrivateRuntimeRoot)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
func validateReservedRuntimeParent(candidate string) error {
	parent := filepath.Dir(candidate)
	info, err := os.Lstat(parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return ErrUnsafePrivateRuntimeRoot
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return ErrUnsafePrivateRuntimeRoot
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return ErrUnsafePrivateRuntimeRoot
	}
	for _, entry := range entries {
		if entry.Name() != "derived" && entry.Name() != "export" {
			return ErrUnsafePrivateRuntimeRoot
		}
	}
	return nil
}

// ValidateReservedRuntimeSourceSeparation checks a Core-local operand against
// one of the two active packaged ciphertext roots without exposing its path.
func ValidateReservedRuntimeSourceSeparation(ctx context.Context, reservedRoot, localOperand string) error {
	if reservedRoot != "/data/.xirang-asset-runtime/derived" && reservedRoot != "/data/.xirang-asset-runtime/export" {
		return ErrUnsafePrivateRuntimeRoot
	}
	if strings.TrimSpace(localOperand) == "" || util.IsRemotePathSpec(localOperand) || unsafePrivateRuntimeFilesystem(reservedRoot) {
		return ErrUnsafePrivateRuntimeRoot
	}
	if ctx == nil {
		ctx = context.Background()
	}
	mounts, err := readRuntimeMounts()
	if err != nil || proveRuntimeSourceSeparation(ctx, reservedRoot, localOperand, mounts) != nil {
		return ErrUnsafePrivateRuntimeRoot
	}
	return nil
}

// validatePrivateRuntimeReservations reserves both packaged store identities
// for their roles even when a configured root reaches one through a bind mount.
func validatePrivateRuntimeReservations(ctx context.Context, candidate, authorized string) error {
	info, err := os.Stat("/data")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() {
		return ErrUnsafePrivateRuntimeRoot
	}
	mounts, err := readRuntimeMounts()
	if err != nil {
		return ErrUnsafePrivateRuntimeRoot
	}
	return provePrivateRuntimeReservations(ctx, candidate, authorized, []string{
		"/data/.xirang-asset-runtime/derived",
		"/data/.xirang-asset-runtime/export",
	}, mounts)
}

func provePrivateRuntimeReservations(ctx context.Context, candidate, authorized string, reserved []string, mounts []runtimeMount) error {
	for _, root := range reserved {
		if candidate == root && authorized == root {
			continue
		}
		resolved, _, err := resolveRuntimePath(root)
		if err != nil || proveRuntimeSourceSeparation(ctx, resolved, candidate, mounts) != nil {
			return fmt.Errorf("%w: reserved runtime root overlap or proof unavailable", ErrUnsafePrivateRuntimeRoot)
		}
	}
	return nil
}

func proveRuntimeSourceSeparation(ctx context.Context, candidate, source string, mounts []runtimeMount) error {
	absolute, err := filepath.Abs(strings.TrimSpace(source))
	if err != nil {
		return err
	}
	resolved, exists, err := resolveRuntimePath(absolute)
	if err != nil || privateRuntimePathsRelated(candidate, resolved) {
		return ErrUnsafePrivateRuntimeRoot
	}
	storeDevice, storePath, err := runtimeBackingPath(candidate, mounts)
	if err != nil {
		return err
	}
	checkBacking := func(path string) error {
		device, backing, err := runtimeBackingPath(path, mounts)
		if err != nil || device == storeDevice && privateRuntimePathsRelated(backing, storePath) {
			return ErrUnsafePrivateRuntimeRoot
		}
		return nil
	}
	if err := checkBacking(resolved); err != nil {
		return err
	}
	for _, mount := range mounts {
		if runtimePathWithin(mount.point, resolved) {
			if err := checkBacking(mount.point); err != nil {
				return err
			}
		}
	}
	// The provider's descriptor proof adds inode and ancestry checks when both
	// operands exist and the store's parent has already been created.
	if exists {
		if _, err := os.Stat(filepath.Dir(candidate)); err == nil {
			if err := provider.ValidateRsyncManagedRootBootstrapSourceSeparation(ctx, candidate, resolved); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func resolveRuntimePath(path string) (string, bool, error) {
	current := filepath.Clean(path)
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			rel, err := filepath.Rel(current, path)
			if err != nil {
				return "", false, err
			}
			return filepath.Clean(filepath.Join(resolved, rel)), current == path, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", false, err
		}
		if info, statErr := os.Lstat(current); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", false, ErrUnsafePrivateRuntimeRoot
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", false, err
		}
		current = parent
	}
}

func runtimePathWithin(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func runtimeBackingPath(path string, mounts []runtimeMount) (string, string, error) {
	var selected *runtimeMount
	ambiguous := false
	for i := range mounts {
		mount := &mounts[i]
		if !runtimePathWithin(path, mount.point) {
			continue
		}
		if selected == nil || len(mount.point) > len(selected.point) {
			selected, ambiguous = mount, false
		} else if len(mount.point) == len(selected.point) {
			ambiguous = true
		}
	}
	if selected == nil || ambiguous {
		return "", "", ErrUnsafePrivateRuntimeRoot
	}
	rel, err := filepath.Rel(selected.point, path)
	if err != nil {
		return "", "", err
	}
	return selected.device, filepath.Join(selected.root, rel), nil
}

func readRuntimeMounts() ([]runtimeMount, error) {
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return parseRuntimeMounts(file)
}

func parseRuntimeMounts(input io.Reader) ([]runtimeMount, error) {
	var mounts []runtimeMount
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 {
			return nil, ErrUnsafePrivateRuntimeRoot
		}
		separator := -1
		for i := 6; i < len(fields); i++ {
			if fields[i] == "-" {
				separator = i
				break
			}
		}
		if separator < 6 || len(fields) < separator+4 {
			return nil, ErrUnsafePrivateRuntimeRoot
		}
		root, err := decodeRuntimeMountPath(fields[3])
		if err != nil {
			return nil, err
		}
		if !filepath.IsAbs(root) {
			if fields[separator+1] != "nsfs" || !validRuntimeNamespaceRoot(root) {
				return nil, ErrUnsafePrivateRuntimeRoot
			}
			// nsfs exposes namespace objects as non-directory bind mounts. Its
			// kernel root is an opaque namespace identity, not a path.
			root = "/" + root
		}
		point, err := decodeRuntimeMountPath(fields[4])
		if err != nil || !filepath.IsAbs(point) {
			return nil, ErrUnsafePrivateRuntimeRoot
		}
		mounts = append(mounts, runtimeMount{device: fields[2], root: filepath.Clean(root), point: filepath.Clean(point)})
	}
	if err := scanner.Err(); err != nil || len(mounts) == 0 {
		return nil, ErrUnsafePrivateRuntimeRoot
	}
	return mounts, nil
}

func validRuntimeNamespaceRoot(root string) bool {
	kind, inode, ok := strings.Cut(root, ":[")
	if !ok || kind == "" || !strings.HasSuffix(inode, "]") {
		return false
	}
	for _, char := range kind {
		if (char < 'a' || char > 'z') && char != '_' {
			return false
		}
	}
	_, err := strconv.ParseUint(strings.TrimSuffix(inode, "]"), 10, 64)
	return err == nil
}

func decodeRuntimeMountPath(value string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '\\' {
			out.WriteByte(value[i])
			continue
		}
		if i+3 >= len(value) {
			return "", ErrUnsafePrivateRuntimeRoot
		}
		n, err := strconv.ParseUint(value[i+1:i+4], 8, 8)
		if err != nil {
			return "", err
		}
		out.WriteByte(byte(n))
		i += 3
	}
	return out.String(), nil
}
