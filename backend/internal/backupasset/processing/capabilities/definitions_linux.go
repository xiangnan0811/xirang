//go:build linux

package capabilities

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const definitionStatusName = "definitions-status.json"

var definitionNames = []string{"bytecode.cvd", "daily.cvd", "main.cvd"}

var seedDefinitionCache struct {
	sync.Mutex
	fingerprint string
	status      definitionDiskStatus
}

type definitionHeader struct {
	Version int64  `json:"version"`
	BuiltAt int64  `json:"built_at"`
	SHA256  string `json:"sha256"`
}

type definitionDiskStatus struct {
	DefinitionStatus
	HighWater map[string]definitionHeader `json:"high_water"`
}

type definitionStore struct {
	root              string
	pin               string
	verifySignature   func(string) error
	now               func() time.Time
	owner             uint32
	checkPinAncestors bool
}

func productionDefinitionStore() definitionStore {
	return definitionStore{root: bundledStoreRoot, pin: bundledFingerprintPath, verifySignature: verifyDefinitionSignature, now: time.Now, checkPinAncestors: true}
}

// ImageSeedFingerprint reads the canonical, image-owned seed pin.
func ImageSeedFingerprint() (string, error) {
	return productionDefinitionStore().seed()
}

func DefinitionDirectory(fingerprint string) (string, error) {
	return productionDefinitionStore().directory(fingerprint)
}

func (s definitionStore) directory(fingerprint string) (string, error) {
	seed, err := s.seed()
	if err != nil || !lowerHexToolchain(fingerprint, 64) {
		return "", ErrInvalidInvocation
	}
	return filepath.Join(s.resolvedBundle(fingerprint, seed), "clamav"), nil
}

func (s definitionStore) resolvedBundle(fingerprint, seed string) string {
	if fingerprint == seed {
		return filepath.Join(s.root, "bundles", "seed")
	}
	return s.bundle(fingerprint)
}

func (s definitionStore) bundle(fingerprint string) string {
	return filepath.Join(s.root, "bundles", fingerprint)
}

func (s definitionStore) seed() (string, error) {
	if s.checkPinAncestors {
		for path := filepath.Dir(s.pin); ; path = filepath.Dir(path) {
			if err := trustedDefinitionPath(path, true, s.owner); err != nil {
				return "", err
			}
			if path == string(os.PathSeparator) {
				break
			}
		}
	}
	if err := trustedDefinitionPath(s.pin, false, s.owner); err != nil {
		return "", err
	}
	payload, err := os.ReadFile(s.pin)
	if err != nil {
		return "", err
	}
	if len(payload) != 65 || payload[64] != '\n' {
		return "", ErrInvalidInvocation
	}
	fingerprint := string(payload[:64])
	if !lowerHexToolchain(fingerprint, 64) {
		return "", ErrInvalidInvocation
	}
	return fingerprint, nil
}

func rootGroup(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Gid == 0
}

func trustedDefinitionPath(path string, directory bool, owner uint32) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != owner || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o022 != 0 || directory != info.IsDir() || (!directory && !info.Mode().IsRegular()) {
		return ErrInvalidInvocation
	}
	return nil
}

func (s definitionStore) roots() error {
	for _, path := range []string{s.root, filepath.Join(s.root, "bundles")} {
		if err := trustedDefinitionPath(path, true, s.owner); err != nil {
			return err
		}
	}
	return nil
}

func parseDefinitionHeader(path string) (definitionHeader, error) {
	file, err := os.Open(path)
	if err != nil {
		return definitionHeader{}, err
	}
	defer func() { _ = file.Close() }()
	var header [512]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return definitionHeader{}, err
	}
	return parseDefinitionHeaderLine(strings.TrimRight(string(header[:]), " \x00"))
}

func parseDefinitionHeaderLine(line string) (definitionHeader, error) {
	fields := strings.Split(line, ":")
	if len(fields) != 9 || fields[0] != "ClamAV-VDB" {
		return definitionHeader{}, ErrInvalidInvocation
	}
	version, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || version <= 0 {
		return definitionHeader{}, ErrInvalidInvocation
	}
	built, err := strconv.ParseInt(fields[8], 10, 64)
	if err != nil || built <= 0 {
		return definitionHeader{}, ErrInvalidInvocation
	}
	date, err := time.Parse("02 Jan 2006 15-04 -0700", fields[1])
	if err != nil || !date.Equal(time.Unix(built, 0).Truncate(time.Minute)) {
		return definitionHeader{}, ErrInvalidInvocation
	}
	return definitionHeader{Version: version, BuiltAt: built}, nil
}

// The legacy CVD signature authenticates the archive, so the mutable outer
// header must agree with the matching .info entry inside that archive.
func verifyDefinitionInfo(path, name string, outer definitionHeader) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if _, err = file.Seek(512, io.SeekStart); err != nil {
		return err
	}
	input := bufio.NewReader(file)
	magic, err := input.Peek(2)
	if err != nil {
		return err
	}
	var archive io.Reader = input
	if magic[0] == 0x1f && magic[1] == 0x8b {
		gz, gzipErr := gzip.NewReader(input)
		if gzipErr != nil {
			return gzipErr
		}
		defer func() { _ = gz.Close() }()
		archive = gz
	}
	limited := &io.LimitedReader{R: archive, N: 8 << 30}
	reader := tar.NewReader(limited)
	wanted := strings.TrimSuffix(name, ".cvd") + ".info"
	found := false
	for {
		entry, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return nextErr
		}
		if entry.Name != wanted {
			continue
		}
		if found || entry.Typeflag != tar.TypeReg || entry.Size <= 0 || entry.Size > 1<<20 {
			return ErrInvalidInvocation
		}
		found = true
		line, readErr := bufio.NewReader(io.LimitReader(reader, 4097)).ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if len(line) > 4096 {
			return ErrInvalidInvocation
		}
		inner, parseErr := parseDefinitionHeaderLine(strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"))
		if parseErr != nil || inner.Version != outer.Version || inner.BuiltAt != outer.BuiltAt {
			return ErrInvalidInvocation
		}
	}
	if !found || limited.N <= 0 {
		return ErrInvalidInvocation
	}
	return nil
}

func (s definitionStore) inspect(fingerprint, seedFingerprint string) (DefinitionSet, map[string]definitionHeader, error) {
	if !lowerHexToolchain(fingerprint, 64) || !lowerHexToolchain(seedFingerprint, 64) {
		return DefinitionSet{}, nil, ErrInvalidInvocation
	}
	if err := s.roots(); err != nil {
		return DefinitionSet{}, nil, err
	}
	pin, err := s.seed()
	if err != nil || pin != seedFingerprint {
		return DefinitionSet{}, nil, ErrInvalidInvocation
	}
	seedRoot, root := s.resolvedBundle(seedFingerprint, pin), s.resolvedBundle(fingerprint, pin)
	dirs := []string{seedRoot}
	if root != seedRoot {
		dirs = append(dirs, root)
	}
	for _, dir := range dirs {
		if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			return trustedDefinitionPath(path, entry.IsDir(), s.owner)
		}); err != nil {
			return DefinitionSet{}, nil, err
		}
	}
	seedEvidence, err := InspectStoredBundleTree(seedRoot, seedFingerprint)
	if err != nil {
		return DefinitionSet{}, nil, err
	}
	evidence := seedEvidence
	if root != seedRoot {
		evidence, err = InspectStoredBundleTree(root, fingerprint)
	}
	if err != nil || evidence.ToolchainAttestationSHA256 == "" || evidence.ToolchainAttestationSHA256 != seedEvidence.ToolchainAttestationSHA256 {
		return DefinitionSet{}, nil, ErrInvalidInvocation
	}
	payload, err := os.ReadFile(filepath.Join(root, StoredBundleReceiptPath))
	if err != nil {
		return DefinitionSet{}, nil, err
	}
	receipt, err := DecodeStoredBundleReceipt(payload)
	if err != nil || len(receipt.Files) != 4 {
		return DefinitionSet{}, nil, ErrInvalidInvocation
	}
	headers := make(map[string]definitionHeader, 3)
	for _, file := range receipt.Files {
		if file.Path == ToolchainAttestationsBundlePath {
			continue
		}
		name := strings.TrimPrefix(file.Path, "clamav/")
		if file.Path != "clamav/"+name || !isDefinitionName(name) {
			return DefinitionSet{}, nil, ErrInvalidInvocation
		}
		path := filepath.Join(root, "clamav", name)
		header, err := parseDefinitionHeader(path)
		if err != nil {
			return DefinitionSet{}, nil, err
		}
		if err = verifyDefinitionInfo(path, name, header); err != nil {
			return DefinitionSet{}, nil, err
		}
		header.SHA256 = file.SHA256
		headers[name] = header
	}
	if len(headers) != 3 {
		return DefinitionSet{}, nil, ErrInvalidInvocation
	}
	daily := headers["daily.cvd"]
	return DefinitionSet{Fingerprint: fingerprint, DailyVersion: daily.Version, BuiltAt: time.Unix(daily.BuiltAt, 0).UTC()}, headers, nil
}

func isDefinitionName(name string) bool {
	for _, candidate := range definitionNames {
		if name == candidate {
			return true
		}
	}
	return false
}

// VerifyDefinitionSet verifies content, ownership, the seed attestation, and the signed header identity.
func VerifyDefinitionSet(set DefinitionSet, seedFingerprint string) error {
	store := productionDefinitionStore()
	seed, err := store.seed()
	if err != nil || seed != seedFingerprint {
		return ErrInvalidInvocation
	}
	actual, _, err := store.inspect(set.Fingerprint, seed)
	if err != nil {
		return err
	}
	if actual.Fingerprint != set.Fingerprint || actual.DailyVersion != set.DailyVersion || !actual.BuiltAt.Equal(set.BuiltAt) {
		return ErrInvalidInvocation
	}
	return nil
}

func validDefinitionSet(set DefinitionSet, optional bool) bool {
	if set.Fingerprint == "" {
		return optional && set.DailyVersion == 0 && set.BuiltAt.IsZero()
	}
	return lowerHexToolchain(set.Fingerprint, 64) && set.DailyVersion > 0 && !set.BuiltAt.IsZero()
}

func (s definitionStore) read() (definitionDiskStatus, error) {
	if err := s.roots(); err != nil {
		return definitionDiskStatus{}, err
	}
	path := filepath.Join(s.root, definitionStatusName)
	if err := trustedDefinitionPath(path, false, s.owner); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return definitionDiskStatus{}, err
		}
		seed, err := s.seed()
		if err != nil {
			return definitionDiskStatus{}, err
		}
		if s.root == bundledStoreRoot && s.pin == bundledFingerprintPath && s.owner == 0 {
			seedDefinitionCache.Lock()
			defer seedDefinitionCache.Unlock()
			if seedDefinitionCache.fingerprint != seed {
				set, headers, inspectErr := s.inspect(seed, seed)
				if inspectErr != nil {
					return definitionDiskStatus{}, inspectErr
				}
				seedDefinitionCache.fingerprint = seed
				seedDefinitionCache.status = definitionDiskStatus{DefinitionStatus: DefinitionStatus{Active: set}, HighWater: headers}
			}
			return seedDefinitionCache.status, nil
		}
		set, headers, err := s.inspect(seed, seed)
		return definitionDiskStatus{DefinitionStatus: DefinitionStatus{Active: set}, HighWater: headers}, err
	}
	payload, err := os.ReadFile(path)
	if err != nil || len(payload) > 16<<10 {
		return definitionDiskStatus{}, ErrInvalidInvocation
	}
	var status definitionDiskStatus
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&status) != nil || decoder.Decode(new(any)) != io.EOF || !validDefinitionSet(status.Active, false) || !validDefinitionSet(status.Previous, true) || !validDefinitionSet(status.Candidate, true) || len(status.HighWater) != 3 || len(status.Failure) > 128 {
		return definitionDiskStatus{}, ErrInvalidInvocation
	}
	for _, name := range definitionNames {
		h, ok := status.HighWater[name]
		if !ok || h.Version <= 0 || h.BuiltAt <= 0 || !lowerHexToolchain(h.SHA256, 64) {
			return definitionDiskStatus{}, ErrInvalidInvocation
		}
	}
	return status, nil
}

func ReadDefinitionStatus() (DefinitionStatus, error) {
	status, err := productionDefinitionStore().read()
	return status.DefinitionStatus, err
}

func (s definitionStore) save(status definitionDiskStatus) error {
	payload, err := json.Marshal(status)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(s.root, ".definitions-status-")
	if err != nil {
		return err
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if err = file.Chmod(0o644); err == nil {
		_, err = file.Write(payload)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, filepath.Join(s.root, definitionStatusName)); err != nil {
		return err
	}
	return syncDefinitionDir(s.root)
}

func syncDefinitionDir(path string) error { return syncDefinitionFile(path) }

func syncDefinitionFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	return file.Sync()
}

func InitializeDefinitions(seedFingerprint string, verify func(DefinitionSet) error) (DefinitionStatus, error) {
	return productionDefinitionStore().initialize(seedFingerprint, verify)
}

func (s definitionStore) initialize(seedFingerprint string, verify func(DefinitionSet) error) (DefinitionStatus, error) {
	seed, err := s.seed()
	if err != nil || seed != seedFingerprint || verify == nil {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	seedSet, _, err := s.inspect(seed, seed)
	if err != nil {
		return DefinitionStatus{}, err
	}
	status, err := s.read()
	if err != nil {
		return DefinitionStatus{}, err
	}
	original := status.DefinitionStatus
	active := seedSet
	var activeErr error
	if status.Active.Fingerprint != seed {
		active, _, activeErr = s.inspect(status.Active.Fingerprint, seed)
	}
	if activeErr == nil && !sameDefinition(active, status.Active) {
		activeErr = ErrInvalidInvocation
	}
	if status.Candidate.Fingerprint != "" {
		candidate, _, candidateErr := s.inspect(status.Candidate.Fingerprint, seed)
		if candidateErr == nil && sameDefinition(candidate, status.Candidate) && candidate.Fresh(s.now()) {
			candidateErr = verify(candidate)
			if isDefinitionCancellation(candidateErr) {
				return DefinitionStatus{}, candidateErr
			}
		} else {
			candidateErr = ErrInvalidInvocation
		}
		if candidateErr != nil {
			status.Candidate = DefinitionSet{}
		}
	}
	if activeErr != nil {
		status.ActiveInvalid = true
	}
	if status.ActiveInvalid && status.Candidate.Fingerprint == "" {
		for _, fallback := range []DefinitionSet{status.Previous, {Fingerprint: seed}} {
			if fallback.Fingerprint == "" || fallback.Fingerprint == status.Active.Fingerprint {
				continue
			}
			actual, _, inspectErr := s.inspect(fallback.Fingerprint, seed)
			if inspectErr != nil || (fallback.DailyVersion != 0 && !sameDefinition(actual, fallback)) || !actual.Fresh(s.now()) {
				continue
			}
			verifyErr := verify(actual)
			if isDefinitionCancellation(verifyErr) {
				return DefinitionStatus{}, verifyErr
			}
			if verifyErr != nil {
				continue
			}
			status.Candidate = actual
			break
		}
		if status.Candidate.Fingerprint == "" {
			status.Failure = "active_invalid"
		}
	}
	if status.DefinitionStatus == original {
		return status.DefinitionStatus, nil
	}
	if err := s.save(status); err != nil {
		return DefinitionStatus{}, err
	}
	if err := s.clean(status, seed); err != nil {
		return status.DefinitionStatus, err
	}
	return status.DefinitionStatus, nil
}

func isDefinitionCancellation(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func sameDefinition(left, right DefinitionSet) bool {
	return left.Fingerprint == right.Fingerprint && left.DailyVersion == right.DailyVersion && left.BuiltAt.Equal(right.BuiltAt)
}

func verifyDefinitionSignature(path string) error {
	account, err := user.Lookup("clamav")
	if err != nil {
		return err
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil || uid == 0 {
		return ErrInvalidInvocation
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil || gid == 0 {
		return ErrInvalidInvocation
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bundledSigtool, "--info="+path)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), NoSetGroups: false}}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("definition signature verification failed: %w", err)
	}
	return nil
}

// unchangedDefinitionSource compares full bytes with the root-controlled,
// content-addressed receipt only after rechecking the active tree itself.
func (s definitionStore) unchangedDefinitionSource(sourceDir string, status definitionDiskStatus) bool {
	if status.ActiveInvalid || !status.Active.Fresh(s.now()) {
		return false
	}
	seed, err := s.seed()
	if err != nil || !lowerHexToolchain(status.Active.Fingerprint, 64) {
		return false
	}
	root := s.resolvedBundle(status.Active.Fingerprint, seed)
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		return trustedDefinitionPath(path, entry.IsDir(), s.owner)
	}); err != nil {
		return false
	}
	if _, err := InspectStoredBundleTree(root, status.Active.Fingerprint); err != nil {
		return false
	}
	payload, err := os.ReadFile(filepath.Join(root, StoredBundleReceiptPath))
	if err != nil {
		return false
	}
	receipt, err := DecodeStoredBundleReceipt(payload)
	if err != nil || len(receipt.Files) != 4 {
		return false
	}
	matched := 0
	for _, item := range receipt.Files {
		if item.Path == ToolchainAttestationsBundlePath {
			continue
		}
		name := strings.TrimPrefix(item.Path, "clamav/")
		if item.Path != "clamav/"+name || !isDefinitionName(name) {
			return false
		}
		fd, openErr := unix.Open(filepath.Join(sourceDir, name), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		if openErr != nil {
			return false
		}
		input := os.NewFile(uintptr(fd), name)
		info, statErr := input.Stat()
		hash := sha256.New()
		var size int64
		var readErr error
		if statErr == nil && info.Mode().IsRegular() && info.Size() == item.Size {
			size, readErr = io.Copy(hash, io.LimitReader(input, item.Size+1))
		} else {
			readErr = ErrInvalidInvocation
		}
		closeErr := input.Close()
		if readErr != nil || closeErr != nil || size != item.Size || hex.EncodeToString(hash.Sum(nil)) != item.SHA256 {
			return false
		}
		matched++
	}
	return matched == len(definitionNames)
}

func StageDefinitions(sourceDir, seedFingerprint string, verify func(DefinitionSet) error) (DefinitionStatus, error) {
	return productionDefinitionStore().stage(sourceDir, seedFingerprint, verify)
}

func (s definitionStore) stage(sourceDir, seedFingerprint string, verify func(DefinitionSet) error) (DefinitionStatus, error) {
	if uint32(os.Geteuid()) != s.owner || verify == nil || !filepath.IsAbs(sourceDir) || filepath.Clean(sourceDir) != sourceDir {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	seed, err := s.seed()
	if err != nil || seed != seedFingerprint {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	status, err := s.read()
	if err != nil {
		return DefinitionStatus{}, err
	}
	if status.Candidate.Fingerprint != "" {
		return status.DefinitionStatus, nil
	}
	if s.unchangedDefinitionSource(sourceDir, status) {
		return status.DefinitionStatus, nil
	}
	if _, _, err = s.inspect(seed, seed); err != nil {
		return DefinitionStatus{}, err
	}
	stage, err := os.MkdirTemp(filepath.Join(s.root, "bundles"), ".definitions-")
	if err != nil {
		return DefinitionStatus{}, err
	}
	preserveStage := false
	defer func() {
		if preserveStage {
			return
		}
		_ = os.Chmod(stage, 0o700)
		_ = os.Chmod(filepath.Join(stage, "clamav"), 0o700)
		_ = os.Chmod(filepath.Join(stage, "toolchain"), 0o700)
		_ = os.RemoveAll(stage)
	}()
	if err = os.Chmod(stage, 0o755); err != nil {
		return DefinitionStatus{}, err
	}
	for _, name := range []string{"clamav", "toolchain"} {
		if err = os.Mkdir(filepath.Join(stage, name), 0o755); err != nil {
			return DefinitionStatus{}, err
		}
	}
	files := make([]StoredBundleFile, 0, 4)
	headers := make(map[string]definitionHeader, 3)
	var total int64
	var olderThanWatermark bool
	for _, name := range definitionNames {
		fd, openErr := unix.Open(filepath.Join(sourceDir, name), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		if openErr != nil {
			return DefinitionStatus{}, openErr
		}
		input := os.NewFile(uintptr(fd), name)
		info, statErr := input.Stat()
		if statErr != nil || !info.Mode().IsRegular() || info.Size() <= 512 || info.Size() > maximumStoredBundleBytes-total {
			_ = input.Close()
			return DefinitionStatus{}, ErrInvalidInvocation
		}
		relative := "clamav/" + name
		file, copyErr := copyDefinitionSnapshot(input, filepath.Join(stage, relative), relative, info.Size())
		_ = input.Close()
		if copyErr != nil {
			return DefinitionStatus{}, copyErr
		}
		total += file.Size
		header, headerErr := parseDefinitionHeader(filepath.Join(stage, relative))
		if headerErr != nil {
			return DefinitionStatus{}, headerErr
		}
		header.SHA256 = file.SHA256
		if header.BuiltAt > s.now().Unix() {
			return DefinitionStatus{}, ErrInvalidInvocation
		}
		old := status.HighWater[name]
		if header.Version < old.Version || header.Version == old.Version && (header.SHA256 != old.SHA256 || header.BuiltAt != old.BuiltAt) || header.Version > old.Version && header.BuiltAt < old.BuiltAt {
			olderThanWatermark = true
		}
		headers[name] = header
		files = append(files, file)
	}
	attestation, err := copyBundledFile(filepath.Join(s.resolvedBundle(seed, seed), filepath.FromSlash(ToolchainAttestationsBundlePath)), filepath.Join(stage, filepath.FromSlash(ToolchainAttestationsBundlePath)), ToolchainAttestationsBundlePath)
	if err != nil {
		return DefinitionStatus{}, err
	}
	files = append(files, attestation)
	if err = syncDefinitionFile(filepath.Join(stage, filepath.FromSlash(ToolchainAttestationsBundlePath))); err != nil {
		return DefinitionStatus{}, err
	}
	for _, name := range definitionNames {
		if err = s.verifySignature(filepath.Join(stage, "clamav", name)); err != nil {
			return DefinitionStatus{}, err
		}
	}
	digest, err := bundledTarDigest(stage, files)
	if err != nil {
		return DefinitionStatus{}, err
	}
	receipt := StoredBundleReceipt{SchemaVersion: 1, ManifestSchemaVersion: 1, Capabilities: bundledCapabilityMetadata(), Files: files, BundleSHA256: digest}
	receipt.BundleFingerprint, err = StoredBundleFingerprint(receipt)
	if err != nil {
		return DefinitionStatus{}, err
	}
	payload, err := EncodeStoredBundleReceipt(receipt)
	if err != nil {
		return DefinitionStatus{}, err
	}
	if err = os.WriteFile(filepath.Join(stage, StoredBundleReceiptPath), payload, 0o444); err != nil {
		return DefinitionStatus{}, err
	}
	if err = syncDefinitionFile(filepath.Join(stage, StoredBundleReceiptPath)); err != nil {
		return DefinitionStatus{}, err
	}
	for _, dir := range []string{filepath.Join(stage, "clamav"), filepath.Join(stage, "toolchain"), stage} {
		if err = os.Chmod(dir, 0o555); err != nil {
			return DefinitionStatus{}, err
		}
		if err = syncDefinitionDir(dir); err != nil {
			return DefinitionStatus{}, err
		}
	}
	set := DefinitionSet{Fingerprint: receipt.BundleFingerprint, DailyVersion: headers["daily.cvd"].Version, BuiltAt: time.Unix(headers["daily.cvd"].BuiltAt, 0).UTC()}
	if !set.Fresh(s.now()) {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	repair := set.Fingerprint == status.Active.Fingerprint
	repairingKnownContent := repair && status.ActiveInvalid && sameDefinition(set, status.Active)
	if olderThanWatermark && !repairingKnownContent {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	if repair && !sameDefinition(set, status.Active) {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	if repair && !status.ActiveInvalid {
		actual, _, inspectErr := s.inspect(set.Fingerprint, seed)
		if inspectErr == nil && sameDefinition(actual, status.Active) {
			return status.DefinitionStatus, nil
		}
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	if set.Fingerprint == seed {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	destination := s.bundle(set.Fingerprint)
	exchanged, placed := false, false
	if repair {
		if set.Fingerprint == seed {
			return DefinitionStatus{}, ErrInvalidInvocation
		}
		actual, _, inspectErr := s.inspect(set.Fingerprint, seed)
		if inspectErr == nil && sameDefinition(actual, set) {
			// The previous repair may already have installed these exact bytes.
			// Leave the old generation in place until a handshake drains readers.
		} else if err = trustedDefinitionPath(destination, true, s.owner); errors.Is(err, os.ErrNotExist) {
			err = os.Rename(stage, destination)
			placed = err == nil
		} else if err == nil {
			err = unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, destination, unix.RENAME_EXCHANGE)
			exchanged = err == nil
			preserveStage = exchanged
		}
		if err != nil {
			return DefinitionStatus{}, err
		}
	} else if err = os.Rename(stage, destination); err != nil {
		if _, _, inspectErr := s.inspect(set.Fingerprint, seed); inspectErr != nil {
			return DefinitionStatus{}, err
		}
	}
	restore := func() error {
		if exchanged {
			return unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, destination, unix.RENAME_EXCHANGE)
		}
		if placed {
			return os.Rename(destination, stage)
		}
		return nil
	}
	if err = syncDefinitionDir(filepath.Join(s.root, "bundles")); err == nil {
		var actual DefinitionSet
		actual, _, err = s.inspect(set.Fingerprint, seed)
		if err == nil && !sameDefinition(actual, set) {
			err = ErrInvalidInvocation
		}
	}
	if err == nil {
		err = verify(set)
	}
	if err != nil {
		if repair {
			if restoreErr := restore(); restoreErr != nil {
				preserveStage = true
				return DefinitionStatus{}, errors.Join(err, restoreErr)
			}
			preserveStage = false
			if syncErr := syncDefinitionDir(filepath.Join(s.root, "bundles")); syncErr != nil {
				return DefinitionStatus{}, errors.Join(err, syncErr)
			}
		} else {
			_ = s.clean(status, seed)
		}
		return DefinitionStatus{}, err
	}
	status.Candidate = set
	watermark := make(map[string]definitionHeader, len(status.HighWater))
	for name, header := range status.HighWater {
		watermark[name] = header
	}
	status.HighWater = watermark
	for name, h := range headers {
		if h.Version > status.HighWater[name].Version {
			status.HighWater[name] = h
		}
	}
	if err = s.save(status); err != nil {
		return DefinitionStatus{}, err
	}
	if err = s.clean(status, seed); err != nil {
		return status.DefinitionStatus, err
	}
	return status.DefinitionStatus, nil
}

func copyDefinitionSnapshot(input *os.File, destination, relative string, size int64) (StoredBundleFile, error) {
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o444)
	if err != nil {
		return StoredBundleFile{}, err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(output, hash), io.LimitReader(input, size+1))
	if err == nil && n != size {
		err = ErrInvalidInvocation
	}
	if err == nil {
		err = output.Chmod(0o444)
	}
	if err == nil {
		err = output.Sync()
	}
	if closeErr := output.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return StoredBundleFile{}, err
	}
	return StoredBundleFile{Path: relative, Mode: 0o444, Size: n, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

func ConfirmDefinitions(fingerprint string) (DefinitionStatus, error) {
	return productionDefinitionStore().confirm(fingerprint)
}

func (s definitionStore) confirm(fingerprint string) (DefinitionStatus, error) {
	status, err := s.read()
	if err != nil {
		return DefinitionStatus{}, err
	}
	if status.Candidate.Fingerprint == "" || status.Candidate.Fingerprint != fingerprint {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	seed, err := s.seed()
	if err != nil {
		return DefinitionStatus{}, err
	}
	actual, _, err := s.inspect(fingerprint, seed)
	if err != nil || !sameDefinition(actual, status.Candidate) || !actual.Fresh(s.now()) {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	if status.Active.Fingerprint != status.Candidate.Fingerprint {
		if _, _, err = s.inspect(status.Active.Fingerprint, seed); err == nil {
			status.Previous = status.Active
		} else {
			status.Previous = DefinitionSet{}
		}
	}
	status.Active, status.Candidate = status.Candidate, DefinitionSet{}
	status.ActiveInvalid = false
	if status.Failure == "active_invalid" {
		status.Failure = ""
	}
	if err = s.save(status); err != nil {
		return DefinitionStatus{}, err
	}
	if err = s.clean(status, seed); err != nil {
		return status.DefinitionStatus, err
	}
	return status.DefinitionStatus, nil
}

// DiscardDefinitionCandidate cancels the named unconfirmed generation.
// The supervisor must serialize this with confirmations and Core's publication fence.
func DiscardDefinitionCandidate(fingerprint string) (DefinitionStatus, error) {
	return productionDefinitionStore().discard(fingerprint)
}

func (s definitionStore) discard(fingerprint string) (DefinitionStatus, error) {
	status, err := s.read()
	if err != nil {
		return DefinitionStatus{}, err
	}
	if status.Candidate.Fingerprint == "" || status.Candidate.Fingerprint != fingerprint {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	status.Candidate = DefinitionSet{}
	if err = s.save(status); err != nil {
		return DefinitionStatus{}, err
	}
	seed, err := s.seed()
	if err != nil {
		return status.DefinitionStatus, err
	}
	if err = s.clean(status, seed); err != nil {
		return status.DefinitionStatus, err
	}
	return status.DefinitionStatus, nil
}

// RollbackDefinitions proposes a verified previous generation for the normal handshake.
func RollbackDefinitions(seedFingerprint string, verify func(DefinitionSet) error) (DefinitionStatus, error) {
	return productionDefinitionStore().rollback(seedFingerprint, verify)
}

func (s definitionStore) rollback(seedFingerprint string, verify func(DefinitionSet) error) (DefinitionStatus, error) {
	seed, err := s.seed()
	if err != nil || seed != seedFingerprint || verify == nil {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	status, err := s.read()
	if err != nil {
		return DefinitionStatus{}, err
	}
	if !status.ActiveInvalid {
		status.ActiveInvalid = true
		if err = s.save(status); err != nil {
			return DefinitionStatus{}, err
		}
	}
	if status.Candidate.Fingerprint == "" {
		for _, fallback := range []DefinitionSet{status.Previous, {Fingerprint: seed}} {
			if fallback.Fingerprint == "" || fallback.Fingerprint == status.Active.Fingerprint {
				continue
			}
			actual, _, inspectErr := s.inspect(fallback.Fingerprint, seed)
			if inspectErr != nil || (fallback.DailyVersion != 0 && !sameDefinition(actual, fallback)) || !actual.Fresh(s.now()) {
				continue
			}
			verifyErr := verify(actual)
			if isDefinitionCancellation(verifyErr) {
				return DefinitionStatus{}, verifyErr
			}
			if verifyErr != nil {
				continue
			}
			status.Candidate = actual
			break
		}
	}
	if status.Candidate.Fingerprint == "" {
		status.Failure = "active_invalid"
	}
	if err = s.save(status); err != nil {
		return DefinitionStatus{}, err
	}
	if err = s.clean(status, seed); err != nil {
		return status.DefinitionStatus, err
	}
	return status.DefinitionStatus, nil
}

func RecordDefinitionCheck(checkedAt, nextCheck time.Time, failure string) (DefinitionStatus, error) {
	s := productionDefinitionStore()
	status, err := s.read()
	if err != nil {
		return DefinitionStatus{}, err
	}
	if len(failure) > 128 || strings.ContainsAny(failure, "\r\n\x00") {
		return DefinitionStatus{}, ErrInvalidInvocation
	}
	status.CheckedAt, status.NextCheck, status.Failure = checkedAt.UTC(), nextCheck.UTC(), failure
	if err = s.save(status); err != nil {
		return DefinitionStatus{}, err
	}
	return status.DefinitionStatus, nil
}

func (s definitionStore) clean(status definitionDiskStatus, seed string) error {
	entries, err := os.ReadDir(filepath.Join(s.root, "bundles"))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || (!lowerHexToolchain(name, 64) && !strings.HasPrefix(name, ".definitions-")) || (status.ActiveInvalid && strings.HasPrefix(name, ".definitions-")) || name == seed || name == status.Active.Fingerprint || name == status.Previous.Fingerprint || name == status.Candidate.Fingerprint {
			continue
		}
		root := s.bundle(name)
		if err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				return os.Chmod(path, 0o700)
			}
			return nil
		}); err != nil {
			return err
		}
		if err = os.RemoveAll(root); err != nil {
			return err
		}
	}
	return syncDefinitionDir(filepath.Join(s.root, "bundles"))
}
