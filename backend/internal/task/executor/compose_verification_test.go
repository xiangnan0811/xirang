package executor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os/exec"
	"slices"
	"testing"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

func TestComposeEffectiveEnvironment(t *testing.T) {
	// Use the same on-node comparator as both the original and recovered paths.
	cases := []struct {
		actual, defaults, keys []string
		overrides              string
		want                   bool
	}{
		{[]string{"A=base"}, []string{"A=base"}, nil, "", true},
		{[]string{"A=old"}, []string{"A=base"}, nil, "", false},
		{[]string{"A=old", "B=kept"}, []string{"A=base"}, []string{"B"}, "B=kept\x00", false},
		{[]string{"A="}, nil, nil, "", false},
		{nil, []string{"A="}, nil, "", false},
		{[]string{"A="}, []string{"A=base"}, []string{"A"}, "A=\x00", true},
		{[]string{"A=left=right"}, []string{"A=base"}, []string{"A"}, "A=left=right\x00", true},
		{nil, nil, nil, "", true},
	}
	var requests [][4]any
	for _, tc := range cases {
		digest := sha256.Sum256([]byte(tc.overrides))
		requests = append(requests, [4]any{tc.actual, tc.defaults, tc.keys, hex.EncodeToString(digest[:])})
	}
	data, err := json.Marshal(requests)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "python3", "-I", "-c", composeEnvironmentProof+`print(json.dumps([matches(environment(a),environment(d),keys,h) for a,d,keys,h in json.load(sys.stdin)]))`)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	var results []bool
	if err != nil || json.Unmarshal(out, &results) != nil || len(results) != len(cases) {
		t.Fatal("could not compare effective environments")
	}
	for i, tc := range cases {
		if results[i] != tc.want {
			t.Errorf("unexpected environment decision %d", i)
		}
	}
}

func TestComposePG18ExactBindComponents(t *testing.T) {
	for _, named := range []bool{false, true} {
		storage, actual := "state", "/source/project/state"
		p := composeProject{Volumes: map[string]string{"other": "/other"}}
		if named {
			storage, actual = ".xirang-volumes/state", "state"
			p.Volumes["state"] = "/volume"
		}
		svc := recoverylaunch.ComposeService{SourceName: "db", Image: "postgres:18", Mounts: []recoverylaunch.DataMount{{Type: recoverylaunch.Directory, Source: storage, Target: pgParent}}}
		c := composeContainer{Running: true, PGDataVerified: true, Mounts: map[string]string{pgParent: actual}}
		for _, wrong := range []string{pgParent + "/18", pgParent + "/18/other", pgParent + "/17/docker", pgParent + "/data"} {
			c.PGData = wrong
			if retirePhysicalMount(&p, svc, c, "/source", "project") {
				t.Fatal("unexpected data subdirectory excluded")
			}
		}
		c.PGData = pg18Data
		if !retirePhysicalMount(&p, svc, c, "/source", "project") {
			t.Fatal("verified layout rejected")
		}
		if named {
			if len(p.pgBindComponents) != 0 || len(p.PGDataBindPaths) != 0 || p.Volumes["state"] != "" || p.Volumes["other"] != "/other" {
				t.Fatal("exclusion escaped the declared named volume")
			}
		} else if !slices.Equal(p.PGDataBindPaths, []string{"state"}) || !slices.Equal(p.pgBindComponents, []string{"state", "state/18", "state/18/docker"}) {
			t.Fatal("excluded a path outside the proven bind chain")
		}
	}
}
