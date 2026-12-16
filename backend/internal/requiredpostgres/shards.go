package requiredpostgres

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
)

type runIdentity struct {
	Repository string `json:"repository"`
	RunID      string `json:"run_id"`
	Attempt    string `json:"attempt"`
	SHA        string `json:"sha"`
}

type shardGroup struct {
	Index    int               `json:"index"`
	Package  string            `json:"package"`
	Selector string            `json:"selector"`
	Files    map[string]string `json:"files"`
}

type shardDescriptor struct {
	Version   int          `json:"version"`
	Identity  runIdentity  `json:"identity"`
	Inventory string       `json:"inventory_sha256"`
	Shard     int          `json:"shard"`
	Groups    []shardGroup `json:"groups"`
}

var repositoryIdentity = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
var decimalIdentity = regexp.MustCompile(`^[1-9][0-9]*$`)
var shaIdentity = regexp.MustCompile(`^[0-9a-f]{40}$`)

func currentIdentity() (runIdentity, error) {
	id := runIdentity{os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_RUN_ID"), os.Getenv("GITHUB_RUN_ATTEMPT"), os.Getenv("GITHUB_SHA")}
	if !repositoryIdentity.MatchString(id.Repository) || !decimalIdentity.MatchString(id.RunID) || !decimalIdentity.MatchString(id.Attempt) || !shaIdentity.MatchString(id.SHA) {
		return id, fmt.Errorf("invalid GitHub run identity")
	}
	return id, nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func shardPlan(inv Inventory) error {
	if err := inv.Validate(); err != nil {
		return err
	}
	var counts [4]int
	for _, g := range inv.Groups {
		counts[g.Shard]++
	}
	for n := 1; n <= 3; n++ {
		if counts[n] == 0 {
			return fmt.Errorf("shard %d is empty", n)
		}
	}
	return nil
}

func descriptor(inv Inventory, inventory []byte, id runIdentity, shard int) shardDescriptor {
	d := shardDescriptor{Version: 1, Identity: id, Inventory: digest(inventory), Shard: shard, Groups: []shardGroup{}}
	for i, g := range inv.Groups {
		if g.Shard == shard {
			d.Groups = append(d.Groups, shardGroup{Index: i + 1, Package: g.Package, Selector: selector(g), Files: map[string]string{}})
		}
	}
	return d
}

func groupFiles(index int) []string {
	prefix := fmt.Sprintf("%03d", index)
	return []string{prefix + ".jsonl", prefix + ".stderr", prefix + ".summary.json"}
}

// RunShard executes a subset only after the caller has performed the full census and native listing.
func RunShard(inv Inventory, inventory []byte, evidenceDir string, shard int) error {
	if err := shardPlan(inv); err != nil {
		return err
	}
	if shard < 1 || shard > 3 || evidenceDir == "" {
		return fmt.Errorf("shard and evidence directory are required")
	}
	id, err := currentIdentity()
	if err != nil {
		return err
	}
	if err := run(inv, evidenceDir, shard); err != nil {
		return err
	}
	d := descriptor(inv, inventory, id, shard)
	for i := range d.Groups {
		for _, name := range groupFiles(d.Groups[i].Index) {
			data, err := os.ReadFile(filepath.Join(evidenceDir, name))
			if err != nil {
				return err
			}
			d.Groups[i].Files[name] = digest(data)
		}
	}
	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(evidenceDir, "shard.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// Merge verifies every shard against the current inventory and run before copying flat evidence.
func Merge(inv Inventory, inventory []byte, mergeDir, evidenceDir string) error {
	if err := shardPlan(inv); err != nil {
		return err
	}
	if mergeDir == "" || evidenceDir == "" {
		return fmt.Errorf("merge and evidence directories are required")
	}
	id, err := currentIdentity()
	if err != nil {
		return err
	}
	rootEntries, err := os.ReadDir(mergeDir)
	if err != nil {
		return err
	}
	if len(rootEntries) != 3 {
		return fmt.Errorf("expected exactly three shard artifacts")
	}
	type verifiedFile struct{ path, digest string }
	allFiles := map[string]verifiedFile{}
	for shard := 1; shard <= 3; shard++ {
		artifact := fmt.Sprintf("required-postgres-%s-%s-%d", id.RunID, id.Attempt, shard)
		dir := filepath.Join(mergeDir, artifact)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		want := descriptor(inv, inventory, id, shard)
		expected := map[string]bool{"shard.json": true}
		for _, group := range want.Groups {
			for _, name := range groupFiles(group.Index) {
				expected[name] = true
			}
		}
		if len(entries) != len(expected) {
			return fmt.Errorf("unexpected files in shard %d", shard)
		}
		files := map[string][]byte{}
		for _, entry := range entries {
			if !expected[entry.Name()] || !entry.Type().IsRegular() {
				return fmt.Errorf("unexpected shard file %s", entry.Name())
			}
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				return err
			}
			files[entry.Name()] = data
		}
		for i := range want.Groups {
			group := &want.Groups[i]
			for _, name := range groupFiles(group.Index) {
				group.Files[name] = digest(files[name])
			}
			result := parseEvents(bytes.NewReader(files[groupFiles(group.Index)[0]]), inv.Groups[group.Index-1])
			if result.Exit != 0 || len(result.Errors) != 0 {
				return fmt.Errorf("invalid event evidence for %s", group.Package)
			}
			summary, err := json.MarshalIndent(result, "", "  ")
			if err != nil {
				return err
			}
			if !bytes.Equal(summary, files[groupFiles(group.Index)[2]]) {
				return fmt.Errorf("invalid summary for %s", group.Package)
			}
			for _, name := range groupFiles(group.Index) {
				if _, exists := allFiles[name]; exists {
					return fmt.Errorf("duplicate evidence %s", name)
				}
				allFiles[name] = verifiedFile{filepath.Join(dir, name), group.Files[name]}
			}
		}
		var got shardDescriptor
		if err := json.Unmarshal(files["shard.json"], &got); err != nil {
			return err
		}
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("invalid shard descriptor %d", shard)
		}
		canonical, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			return err
		}
		if !bytes.Equal(canonical, files["shard.json"]) {
			return fmt.Errorf("invalid shard descriptor encoding %d", shard)
		}
	}
	if err := os.MkdirAll(evidenceDir, 0700); err != nil {
		return err
	}
	for name, source := range allFiles {
		data, err := os.ReadFile(source.path)
		if err != nil {
			return err
		}
		if digest(data) != source.digest {
			return fmt.Errorf("shard file changed during merge: %s", name)
		}
		f, err := os.OpenFile(filepath.Join(evidenceDir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, writeErr := f.Write(data)
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}
