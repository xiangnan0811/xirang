package runtime

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

func splitBatchFixture() recovery.GuidedSplitView {
	s := recovery.GuidedSplitView{Verified: true, DatabaseNodeID: 20, DatabaseDirectory: "/srv/pg", ApplicationFilesystem: "appfs", DatabaseFilesystem: "dbfs", ApplicationBytes: 4, DatabaseBytes: 8, ApplicationAvailable: 5, DatabaseAvailable: 10}
	s.DatabaseNetwork.ID = "dedicated"
	return s
}

func TestRecoveryBatchSplitRecheckDuringProbe(t *testing.T) {
	before := recovery.GuidedPreflightStatus{Status: "ready", RemainingMS: 60000, PlanRevision: "7", PreflightID: "pf", DatabaseTargetNodeID: 20, DatabaseAbsoluteDestination: "/restore/database"}
	after := before
	after.RemainingMS = 1
	if !sameSplitPreflight(before, after) {
		t.Fatal("valid preflight rejected as clock advanced")
	}
	for _, change := range []func(*recovery.GuidedPreflightStatus){
		func(s *recovery.GuidedPreflightStatus) { s.Status = "expired" }, func(s *recovery.GuidedPreflightStatus) { s.RemainingMS = 0 },
		func(s *recovery.GuidedPreflightStatus) { s.PlanRevision = "8" }, func(s *recovery.GuidedPreflightStatus) { s.PreflightID = "new" },
		func(s *recovery.GuidedPreflightStatus) { s.DatabaseTargetNodeID = 21 }, func(s *recovery.GuidedPreflightStatus) { s.DatabaseAbsoluteDestination = "/restore/other" },
	} {
		stale := after
		change(&stale)
		if sameSplitPreflight(before, stale) {
			t.Fatal("changed preflight accepted")
		}
	}
}

func TestRecoveryBatchSplitClaims(t *testing.T) {
	plan := model.BackupAssetRecoveryPlan{TargetNodeID: 10, DatabaseTargetNodeID: 20}
	input := RecoveryBatchItem{StartAfterRestore: new(true), DatabaseScope: "database", Management: "compose"}
	if !splitBatchScope(input, plan, true) || splitBatchScope(input, plan, false) {
		t.Fatal("only explicit managed applications are eligible")
	}
	for _, change := range []func(*RecoveryBatchItem){func(i *RecoveryBatchItem) { i.StartAfterRestore = new(false) }, func(i *RecoveryBatchItem) { i.Management = "engine" }, func(i *RecoveryBatchItem) { i.Management = "" }, func(i *RecoveryBatchItem) { i.DatabaseScope = "cluster" }, func(i *RecoveryBatchItem) { i.DatabaseScope = "" }} {
		wrong := input
		change(&wrong)
		if splitBatchScope(wrong, plan, true) {
			t.Fatal("split silently treated as same-host")
		}
	}
	view := splitBatchFixture()
	x := batchObservation{node: 10, destination: "/srv/app", required: 12}
	if !x.bindSplit(20, &view) || x.required != 4 || x.database == nil || x.database.required != 8 {
		t.Fatal("physical allocation was not applied")
	}
	probe := recovery.GuidedPreviewInput{}
	x.observeService(&probe, guidedPreviewService{containerName: "pg", databaseName: "orders", importedPG: true, ports: []recoverylaunch.PortBinding{{HostPort: 5432}}}, "database")
	x.observeService(&probe, guidedPreviewService{containerName: "app", ports: []recoverylaunch.PortBinding{{HostPort: 8080, Protocol: "tcp"}}}, "database")
	if !slices.Equal(x.containers, []string{"app"}) || !slices.Equal(x.database.containers, []string{"pg"}) || len(probe.Ports) != 1 || probe.Ports[0].HostPort != 8080 {
		t.Fatal("raw PG binding leaked onto application target")
	}
	for _, reverse := range []bool{false, true} {
		obs := []batchObservation{x, {node: 20, filesystem: "dbfs", available: 10, required: 3, destination: "/srv/pg/nested", containers: []string{"pg"}, databases: []batchDatabase{{"pg", "orders"}}}, {node: 30, filesystem: "dbfs", destination: "/srv/pg", containers: []string{"pg"}}}
		if reverse {
			obs[0], obs[1] = obs[1], obs[0]
		}
		rows := []RecoveryBatchResult{{TaskID: 1}, {TaskID: 2}, {TaskID: 3}}
		compareBatchItems(rows, obs)
		for i := range 2 {
			for _, code := range []string{"capacity", "path_conflict", "container_conflict", "database_conflict"} {
				if !slices.ContainsFunc(rows[i].Issues, func(issue RecoveryBatchIssue) bool { return issue.Code == code }) {
					t.Fatalf("missing %s: %+v", code, rows[i])
				}
			}
		}
		if rows[2].Blocked {
			t.Fatal("unrelated host affected")
		}
	}
	// Two split jobs cannot reserve the same initially empty overlay.
	other := batchObservation{node: 11, destination: "/app2"}
	if !other.bindSplit(20, &view) {
		t.Fatal("fixture")
	}
	rows := []RecoveryBatchResult{{TaskID: 1}, {TaskID: 2}}
	compareBatchItems(rows, []batchObservation{x, other})
	if !slices.Contains(rows[0].Issues, RecoveryBatchIssue{Code: "database_target_unavailable", TaskID: 2}) || !slices.Contains(rows[1].Issues, RecoveryBatchIssue{Code: "path_conflict", TaskID: 1}) {
		t.Fatal("Y-to-Y or exclusive overlay conflict missed", rows)
	}
	raw, err := json.Marshal(rows)
	if err != nil || strings.Contains(string(raw), "/srv") || strings.Contains(string(raw), "dedicated") {
		t.Fatal("private target evidence exposed")
	}
}

func TestRecoveryBatchSplitRejectsStaleTarget(t *testing.T) {
	x := batchObservation{node: 10}
	if x.bindSplit(20, nil) {
		t.Fatal("missing proof")
	}
	for _, change := range []func(*recovery.GuidedSplitView){func(s *recovery.GuidedSplitView) { s.Verified = false }, func(s *recovery.GuidedSplitView) { s.DatabaseNodeID = 10 }, func(s *recovery.GuidedSplitView) { s.DatabaseNodeID = 30 }, func(s *recovery.GuidedSplitView) { s.DatabaseDirectory = "/private/../x" }, func(s *recovery.GuidedSplitView) { s.DatabaseNetwork.ID = "" }, func(s *recovery.GuidedSplitView) { s.DatabaseFilesystem = "" }} {
		s := splitBatchFixture()
		change(&s)
		if x.bindSplit(20, &s) {
			t.Fatal("stale split target accepted")
		}
	}
}

func TestRecoveryBatchSplitIndependentReceipts(t *testing.T) {
	job := strings.Repeat("0", 32)
	appID, pgID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	view := GuidedRecoveryDeliveryView{JobID: job, ProjectName: "xirang-" + job, DatabaseStatus: "imported", Services: []GuidedRecoveryServiceView{{Name: "web", ContainerID: appID}}}
	split := splitBatchFixture()
	split.Application = recovery.GuidedLaunchEffectReceipt{Effect: recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchComposeUp}, ProjectName: view.ProjectName, ServicesEvidence: []recoverytarget.LaunchServiceEvidence{{Service: "web", ImageID: "sha256:" + appID, ContainerID: appID, Started: new(true)}}}
	split.Database = recovery.GuidedLaunchEffectReceipt{PGImported: []string{strings.Repeat("1", 64), strings.Repeat("2", 64)}, PGContainers: []string{pgID, pgID}, ServicesEvidence: []recoverytarget.LaunchServiceEvidence{{Service: "db", ImageID: "sha256:" + pgID, ContainerID: pgID, Started: new(true)}}}
	merged, e, err := splitServiceEvidence(view, "/srv/app", &split)
	if err != nil || len(merged.Services) != 2 || len(view.Services) != 1 || e.DatabaseNodeID != 20 || e.DatabaseServiceIDs["db"] != pgID || len(e.ServiceIDs) != 2 || !slices.Equal(e.PGDigests["db"], split.Database.PGImported) {
		t.Fatal("delivery evidence lost ordered Y ownership", err)
	}
	reject := func() {
		t.Helper()
		if _, _, err := splitServiceEvidence(view, "/srv/app", &split); err == nil {
			t.Fatal("invalid service evidence accepted")
		}
	}
	split.Database.PGContainers[0] = appID
	reject()
	split.Database.PGContainers[0] = pgID
	split.Database.ServicesEvidence[0].Service = "web"
	reject()
	split.Database.ServicesEvidence[0].Service = "db"
	split.Database.ServicesEvidence[0].Started = nil
	reject()
}

func TestRecoveryBatchSplitVolumePlacement(t *testing.T) {
	scope := followupScope{config: backupsource.Config{Version: 2, Sources: []backupsource.Source{{ID: "site", Output: "project-a"}, {ID: "other", Output: "project-b"}}}, volumes: map[string][]string{"site": {".xirang-volumes/data", ".xirang-volumes/uploads"}, "other": {".xirang-volumes/data"}}}
	scope.excludeRetiredVolumes([]string{"project-a/.xirang-volumes/data"})
	if !slices.Equal(scope.volumes["site"], []string{".xirang-volumes/uploads"}) || !slices.Equal(scope.volumes["other"], []string{".xirang-volumes/data"}) {
		t.Fatal("different project's live volume removed")
	}
}

func TestRecoveryBatchSplitAssignment(t *testing.T) {
	inv := backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{{ID: "app", Kind: "files", Verified: true, Output: "app"}, {ID: "db", Kind: "postgres", Verified: true, Output: "orders.dump"}, {ID: "state", Kind: "sqlite", Verified: true, Output: "app/state"}}}
	placement := map[string]recovery.SplitSource{"app": {Role: "application", Output: "app"}, "state": {Role: "application", Output: "app/state"}, "db": {Role: "database", Output: "orders.dump"}}
	if !splitSourcePlacement(inv, placement) {
		t.Fatal("verified assignment rejected")
	}
	placement["db"] = recovery.SplitSource{Role: "application", Output: "orders.dump"}
	if splitSourcePlacement(inv, placement) {
		t.Fatal("archive on X accepted")
	}
	placement["db"] = recovery.SplitSource{Role: "database", Output: "unrelated.dump"}
	if splitSourcePlacement(inv, placement) {
		t.Fatal("substitute archive accepted")
	}
	delete(placement, "db")
	if splitSourcePlacement(inv, placement) {
		t.Fatal("missing database accepted")
	}
}
