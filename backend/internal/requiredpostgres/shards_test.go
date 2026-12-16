package requiredpostgres

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func shardFixture(t *testing.T) (Inventory, []byte, string) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
pkg="xirang/backend/${2#./}"
if [ "$FAKE_SHARD_FAIL" = 1 ]; then
  printf '{"Action":"run","Package":"%s","Test":"TestOne"}\n' "$pkg"
  echo 'fixture failure' >&2
  exit 7
fi
printf '{"Action":"run","Package":"%s","Test":"TestOne"}\n' "$pkg"
printf '{"Action":"run","Package":"%s","Test":"TestOne/optional"}\n' "$pkg"
printf '{"Action":"skip","Package":"%s","Test":"TestOne/optional"}\n' "$pkg"
printf '{"Action":"run","Package":"%s","Test":"TestOne/postgres"}\n' "$pkg"
printf '{"Action":"pass","Package":"%s","Test":"TestOne/postgres"}\n' "$pkg"
printf '{"Action":"pass","Package":"%s","Test":"TestOne"}\n' "$pkg"
printf '{"Action":"pass","Package":"%s"}\n' "$pkg"
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_POSTGRES_DSN", "postgres://contract.invalid/fake")
	t.Setenv("FAKE_SHARD_FAIL", "")
	t.Setenv("GITHUB_REPOSITORY", "owner/project")
	t.Setenv("GITHUB_RUN_ID", "123")
	t.Setenv("GITHUB_RUN_ATTEMPT", "2")
	t.Setenv("GITHUB_SHA", strings.Repeat("a", 40))
	inv := Inventory{Version: 1, Exclusions: []Exclusion{}}
	for n := 1; n <= 3; n++ {
		inv.Groups = append(inv.Groups, Group{Shard: n, Package: fmt.Sprintf("./internal/fixture%d", n), Timeout: "20m", Tests: []Test{{Name: "TestOne", RequiredPaths: []string{"TestOne/postgres"}}}})
	}
	inventory, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for n := 1; n <= 3; n++ {
		dir := filepath.Join(root, fmt.Sprintf("required-postgres-123-2-%d", n))
		if err := RunShard(inv, inventory, dir, n); err != nil {
			t.Fatal(err)
		}
	}
	return inv, inventory, root
}

func copyShardFixture(t *testing.T, root string) string {
	t.Helper()
	clone := t.TempDir()
	for n := 1; n <= 3; n++ {
		name := fmt.Sprintf("required-postgres-123-2-%d", n)
		dir := filepath.Join(clone, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			data, err := os.ReadFile(filepath.Join(root, name, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, e.Name()), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return clone
}

func TestShardMerge(t *testing.T) {
	inv, inventory, root := shardFixture(t)
	t.Setenv("FAKE_SHARD_FAIL", "1")
	failed := filepath.Join(t.TempDir(), "failed")
	if err := RunShard(inv, inventory, failed, 1); err == nil {
		t.Fatal("failed shard accepted")
	}
	for _, name := range groupFiles(1) {
		if _, err := os.Stat(filepath.Join(failed, name)); err != nil {
			t.Fatalf("missing failure evidence %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(failed, "shard.json")); !os.IsNotExist(err) {
		t.Fatal("failed shard produced a descriptor")
	}
	t.Setenv("FAKE_SHARD_FAIL", "")
	t.Setenv("TEST_POSTGRES_DSN", "")
	output := filepath.Join(t.TempDir(), "flat")
	if err := Merge(inv, inventory, root, output); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 3; n++ {
		for _, name := range groupFiles(n) {
			want, err := os.ReadFile(filepath.Join(root, fmt.Sprintf("required-postgres-123-2-%d", n), name))
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(output, name))
			if err != nil || string(got) != string(want) {
				t.Fatalf("flat evidence %s differs: %v", name, err)
			}
		}
	}
	cases := []string{"missing artifact", "extra artifact", "missing file", "extra file", "corrupt file", "wrong repository", "wrong run", "wrong attempt", "wrong sha", "wrong inventory", "wrong owner", "wrong selector", "duplicate group", "exit", "summary", "required skip", "duplicate event"}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			clone := copyShardFixture(t, root)
			dir := filepath.Join(clone, "required-postgres-123-2-1")
			path := filepath.Join(dir, "shard.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var desc shardDescriptor
			if err := json.Unmarshal(data, &desc); err != nil {
				t.Fatal(err)
			}
			switch tc {
			case "missing artifact":
				err = os.Rename(dir, filepath.Join(clone, "wrong"))
			case "extra artifact":
				err = os.Mkdir(filepath.Join(clone, "extra"), 0700)
			case "missing file":
				err = os.Remove(filepath.Join(dir, "001.stderr"))
			case "extra file":
				err = os.WriteFile(filepath.Join(dir, "extra"), nil, 0600)
			case "corrupt file":
				err = os.WriteFile(filepath.Join(dir, "001.stderr"), []byte("corrupt"), 0600)
			case "wrong repository":
				desc.Identity.Repository = "owner/other"
			case "wrong run":
				desc.Identity.RunID = "124"
			case "wrong attempt":
				desc.Identity.Attempt = "1"
			case "wrong sha":
				desc.Identity.SHA = strings.Repeat("b", 40)
			case "wrong inventory":
				desc.Inventory = digest([]byte("other"))
			case "wrong owner":
				desc.Groups[0].Index = 2
			case "wrong selector":
				desc.Groups[0].Selector = "TestWrong"
			case "duplicate group":
				desc.Groups = append(desc.Groups, desc.Groups[0])
			case "exit", "summary":
				file := filepath.Join(dir, "001.summary.json")
				summary, readErr := os.ReadFile(file)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if tc == "exit" {
					summary = []byte(strings.Replace(string(summary), `"exit": 0`, `"exit": 1`, 1))
				} else {
					summary = append(summary, ' ')
				}
				err = os.WriteFile(file, summary, 0600)
				desc.Groups[0].Files["001.summary.json"] = digest(summary)
			case "required skip", "duplicate event":
				file := filepath.Join(dir, "001.jsonl")
				events, readErr := os.ReadFile(file)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if tc == "required skip" {
					events = []byte(strings.Replace(string(events), `"Action":"pass","Package":"xirang/backend/internal/fixture1","Test":"TestOne/postgres"`, `"Action":"skip","Package":"xirang/backend/internal/fixture1","Test":"TestOne/postgres"`, 1))
				} else {
					events = append(events, events...)
				}
				err = os.WriteFile(file, events, 0600)
				desc.Groups[0].Files["001.jsonl"] = digest(events)
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err = json.MarshalIndent(desc, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if tc != "missing artifact" {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := Merge(inv, inventory, clone, filepath.Join(t.TempDir(), "out")); err == nil {
				t.Fatal("invalid shard accepted")
			}
		})
	}
}

func TestShardPlanValidation(t *testing.T) {
	inv := Inventory{Version: 1, Exclusions: []Exclusion{}, Groups: []Group{{Shard: 1, Package: "./internal/one", Timeout: "1m", Tests: []Test{{Name: "TestOne", RequiredPaths: []string{}}}}}}
	if err := shardPlan(inv); err == nil {
		t.Fatal("empty shards accepted")
	}
	inv.Groups[0].Shard = 0
	if err := inv.Validate(); err == nil {
		t.Fatal("missing shard accepted")
	}
	inv.Groups[0].Shard = 4
	if err := inv.Validate(); err == nil {
		t.Fatal("out-of-range shard accepted")
	}
	inv.Groups[0].Shard = 1
	inv.Groups = append(inv.Groups, inv.Groups[0])
	if err := inv.Validate(); err == nil {
		t.Fatal("duplicate package accepted")
	}
}
