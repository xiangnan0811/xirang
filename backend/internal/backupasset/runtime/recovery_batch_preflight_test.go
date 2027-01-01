package runtime

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recovery"
)

func TestRecoveryBatchPlacement(t *testing.T) {
	early := time.Unix(1, 0)
	late := early.Add(time.Hour)
	rows := []RecoveryBatchResult{{TaskID: 1}, {TaskID: 2}, {TaskID: 3}}
	a := batchObservation{node: 10, destination: "/srv/app", filesystem: "x", captured: &early, upstream: 2, required: 6, available: 11, ports: []recovery.GuidedPreviewPort{{HostPort: 5432, Protocol: "tcp"}}, containers: []string{"store"}, databases: []batchDatabase{{"store", "app"}}}
	b := a
	b.destination = "/srv/app/db"
	b.upstream = 4
	b.captured = &late
	b.ports = []recovery.GuidedPreviewPort{{HostIP: "127.0.0.1", HostPort: 5432, Protocol: "tcp"}}
	c := a
	c.node = 20
	c.upstream = 0
	compareBatchItems(rows, []batchObservation{a, b, c})
	for i := range 2 {
		if !rows[i].Blocked {
			t.Fatal("colliding item passed")
		}
		for _, code := range []string{"capacity", "path_conflict", "container_conflict", "database_conflict", "port_conflict", "point_time_differs"} {
			if !slices.ContainsFunc(rows[i].Issues, func(issue RecoveryBatchIssue) bool { return issue.Code == code }) {
				t.Fatalf("missing %s: %+v", code, rows[i])
			}
		}
	}
	if !slices.Contains(rows[0].Issues, RecoveryBatchIssue{"dependency_selected", 2}) || !slices.Contains(rows[1].Issues, RecoveryBatchIssue{"dependency_missing", 4}) {
		t.Fatal(rows)
	}
	if rows[2].Blocked || len(rows[2].Issues) != 1 || rows[2].Issues[0].Code != "point_time_differs" {
		t.Fatalf("unrelated machine blocked: %+v", rows[2])
	}
}

func TestRecoveryBatchIndependentResourcesAndCapacity(t *testing.T) {
	now := time.Unix(2, 0)
	a := batchObservation{node: 2, destination: "/srv/a", filesystem: "a", captured: &now, required: 5, available: 10, ports: []recovery.GuidedPreviewPort{{HostPort: 1234, Protocol: "tcp", HostIP: "127.0.0.1"}}, databases: []batchDatabase{{"alpha", "db"}}}
	b := a
	b.destination = "/srv/ab"
	b.databases = []batchDatabase{{"beta", "db"}}
	b.ports = []recovery.GuidedPreviewPort{{HostPort: 1234, Protocol: "udp"}, {HostPort: 1234, Protocol: "tcp", HostIP: "127.0.0.2"}}
	for _, tc := range []struct {
		fs         string
		free, need uint64
		blocked    bool
	}{{"a", 10, 5, false}, {"a", 9, 5, true}, {"b", 5, 5, false}, {"a", math.MaxUint64, math.MaxUint64, true}} {
		rows := []RecoveryBatchResult{{TaskID: 1}, {TaskID: 2}}
		a.available = tc.free
		b.filesystem, b.required, b.available = tc.fs, tc.need, tc.free
		if tc.fs == "b" {
			a.available = 10
		}
		compareBatchItems(rows, []batchObservation{a, b})
		if rows[0].Blocked != tc.blocked || rows[1].Blocked != tc.blocked {
			t.Fatalf("%+v: %+v", tc, rows)
		}
	}
}

func TestRecoveryBatchExactSelection(t *testing.T) {
	item := RecoveryBatchItem{TaskID: 1, PlanID: strings.Repeat("a", 32), PreflightID: strings.Repeat("b", 32), RecoveryPointID: strings.Repeat("c", 32), Destination: "restored", StartAfterRestore: new(false)}
	req := RecoveryBatchRequest{SchemaVersion: 1, Items: []RecoveryBatchItem{item}}
	if !req.Valid() {
		t.Fatal("single task rejected")
	}
	req.Items = append(req.Items, item)
	if req.Valid() {
		t.Fatal("duplicate task accepted")
	}
	req.Items[1].TaskID = 2
	if req.Valid() {
		t.Fatal("duplicate plan accepted")
	}
	req.Items = req.Items[:1]
	req.Items[0].DatabaseScope = "cluster"
	if !req.Valid() || !batchLaunchMatches(req.Items[0], "postgres_cluster", false) || batchLaunchMatches(req.Items[0], "docker_compose", true) || batchLaunchMatches(req.Items[0], "postgres_cluster", true) {
		t.Fatal("historical import must bind a non-composed cluster point without app startup")
	}
	req.Items[0].DatabaseScope = "database"
	if req.Valid() {
		t.Fatal("import without startup")
	}
	req.Items[0].StartAfterRestore = new(true)
	if batchLaunchMatches(req.Items[0], "postgres_cluster", false) || !batchLaunchMatches(req.Items[0], "docker_compose", true) {
		t.Fatal("application startup and standalone cluster import must not alias")
	}
	if !req.Valid() {
		t.Fatal("explicit isolated database rejected")
	}
	req.Items[0].Destination = "../existing"
	if req.Valid() {
		t.Fatal("unsafe destination accepted")
	}
}
