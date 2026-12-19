package requiredpostgres

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeListingFailuresUseSortedPackageOrder(t *testing.T) {
	bin := t.TempDir()
	fake := `#!/bin/sh
case "$2" in
 ./internal/*_failed) printf '%s\n' TestWanted; exit 42 ;;
 ./internal/*_missing) printf '%s\n' TestOther ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	cases := []struct {
		name     string
		packages []string
		want     string
	}{
		{"nonzero with matching output", []string{"./internal/a_failed"}, "native test listing failed for ./internal/a_failed"},
		{"missing before failed", []string{"./internal/z_failed", "./internal/a_missing"}, "native test missing: ./internal/a_missing/TestWanted"},
		{"failed before missing", []string{"./internal/z_missing", "./internal/a_failed"}, "native test listing failed for ./internal/a_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := Inventory{}
			for _, pkg := range tc.packages {
				inv.Groups = append(inv.Groups, Group{Package: pkg, Tests: []Test{{Name: "TestWanted"}}})
			}
			err := ValidateNative(inv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("ValidateNative() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestNativeDeclarationsArePackageQualified(t *testing.T) {
	bin := t.TempDir()
	fake := `#!/bin/sh
case "$2" in
 ./internal/one) printf '%s\n' TestSame TestExcluded ;;
 ./internal/two) printf '%s\n' TestDifferent ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOFLAGS", "-run=hostile")
	inv := Inventory{Groups: []Group{{Package: "./internal/one", Tests: []Test{{Name: "TestSame"}}}, {Package: "./internal/two", Tests: []Test{{Name: "TestSame"}}}}, Exclusions: []Exclusion{{Package: "./internal/one", Name: "TestExcluded", Reason: "fixture"}}}
	if err := ValidateNative(inv); err == nil {
		t.Fatal("same name in a different package satisfied missing declaration")
	}
	inv.Groups[1].Tests[0].Name = "TestDifferent"
	if err := ValidateNative(inv); err != nil {
		t.Fatal(err)
	}
	inv.Exclusions[0].Name = "TestMissing"
	if err := ValidateNative(inv); err == nil {
		t.Fatal("missing excluded declaration accepted")
	}
}
