package recoverytarget

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestSplitNetworkWireRequest(t *testing.T) {
	base := `"schema_version":1,"operation":"pg_network","job_id":"` + strings.Repeat("a", 32) + `","root":"/restore","parent":"","name":"destination"`
	id := strings.Repeat("a", 64)
	cases := []struct {
		name, frame string
		valid       bool
	}{
		{"basic", `{` + base + `}`, true},
		{"containers", `{` + base + `,"pg_containers":["` + id + `","` + strings.Repeat("b", 64) + `"]}`, true},
		{"empty containers", `{` + base + `,"pg_containers":[]}`, true},
		{"null containers", `{` + base + `,"pg_containers":null}`, false},
		{"duplicate containers", `{` + base + `,"pg_containers":["` + id + `","` + id + `"]}`, false},
		{"uppercase container", `{` + base + `,"pg_containers":["` + strings.Repeat("A", 64) + `"]}`, false},
		{"short container", `{` + base + `,"pg_containers":["abcd"]}`, false},
		{"direct parent", `{` + base + `,"direct_parent":{"device":1,"inode":2,"mount_id":3}}`, false},
		{"launch", `{` + base + `,"launch":{}}`, false},
		{"configs", `{` + base + `,"configs":[]}`, false},
		{"unknown", `{` + base + `,"other":true}`, false},
		{"case folded", `{` + base + `,"PG_Containers":[]}`, false},
		{"duplicate field", `{` + base + `,"operation":"pg_network"}`, false},
		{"legacy with containers", `{` + strings.Replace(base, `"pg_network"`, `"inspect"`, 1) + `,"pg_containers":[]}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := decodeRequest([]byte(tc.frame))
			if ok != tc.valid {
				t.Fatalf("decode validity = %v, want %v", ok, tc.valid)
			}
		})
	}
}

func TestSplitNetworkWireTypedValidation(t *testing.T) {
	base := Request{Version: SchemaVersion, Operation: "pg_network", JobID: strings.Repeat("a", 32), Root: "/restore", Name: "destination"}
	ids := make([]string, 129)
	for i := range ids {
		ids[i] = fmt.Sprintf("%064x", i)
	}
	base.PGContainers = ids[:128]
	if !ValidateRequest(base) {
		t.Fatal("128 unique container IDs rejected")
	}
	base.PGContainers = ids
	if ValidateRequest(base) {
		t.Fatal("129 container IDs accepted")
	}
	base.PGContainers = ids[:1]
	base.Operation = "inspect"
	if ValidateRequest(base) {
		t.Fatal("container IDs accepted on inspect")
	}
	base.Operation = "pg_network"
	base.PGContainers = nil
	base.Configs = []ConfigPublication{}
	if ValidateRequest(base) {
		t.Fatal("configs accepted on pg_network")
	}
}

func TestSplitNetworkWireResponseJSON(t *testing.T) {
	evidence := &PGNetwork{ID: "network", Name: "private"}
	frame, err := json.Marshal(Response{Version: SchemaVersion, Outcome: Ready, PGNetwork: evidence})
	if err != nil {
		t.Fatal(err)
	}
	var decoded Response
	if err := json.Unmarshal(frame, &decoded); err != nil || decoded.Outcome != Ready || decoded.PGNetwork == nil || *decoded.PGNetwork != *evidence {
		t.Fatalf("network response did not round trip: %v", err)
	}
	frame, err = json.Marshal(response(Ready))
	if err != nil || strings.Contains(string(frame), "pg_network") {
		t.Fatalf("legacy response includes network evidence: %s, %v", frame, err)
	}
}
