package recoveryhelpertransport

import (
	"encoding/json"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoverytarget"
)

func TestSplitNetworkWireTransport(t *testing.T) {
	id := strings.Repeat("a", 64)
	req := Request{Version: recoverytarget.SchemaVersion, Operation: "pg_network", JobID: strings.Repeat("b", 32), Root: "/restore", Name: "destination", PGContainers: []string{id}}
	frame, err := Prepare(req)
	if err != nil {
		t.Fatalf("prepare network request: %v", err)
	}
	var decoded Request
	if err := json.Unmarshal(frame.payload, &decoded); err != nil || len(decoded.PGContainers) != 1 || decoded.PGContainers[0] != id {
		t.Fatalf("transport changed container IDs: %v", err)
	}
	req.PGContainers = []string{id, id}
	if _, err := Prepare(req); err == nil {
		t.Fatal("transport accepted duplicate container IDs")
	}

	response := Response{Version: recoverytarget.SchemaVersion, Outcome: recoverytarget.Ready, PGNetwork: &recoverytarget.PGNetwork{ID: "network", Name: "private"}}
	payload, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if outcome, ok := responseOutcome(payload); !ok || outcome != recoverytarget.Ready {
		t.Fatalf("transport rejected network response: %s", payload)
	}
	if _, ok := responseOutcome([]byte(`{"schema_version":1,"outcome":"ready","pg_network":{"unexpected":true}}`)); ok {
		t.Fatal("transport accepted unknown network evidence field")
	}
	if _, ok := responseOutcome(append(payload, []byte(` {}`)...)); ok {
		t.Fatal("transport accepted trailing response")
	}
}
