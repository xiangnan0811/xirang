package runtime

import (
	"testing"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/model"
)

func TestRecoveryBatchLegacyClusterDestination(t *testing.T) {
	item := RecoveryBatchItem{DatabaseScope: "cluster", StartAfterRestore: new(false)}
	plan := model.BackupAssetRecoveryPlan{TargetMode: "isolated", TargetNodeID: 8}
	point := catalog.RecoveryPointView{ProducingNodeID: 8, SourceProofStored: true}
	if batchStandaloneScope(item, plan, point) != "database_scope_invalid" {
		t.Fatal("cluster accepted on original node")
	}
	plan.TargetNodeID = 9
	if batchStandaloneScope(item, plan, point) != "" || !batchLaunchMatches(item, "postgres_cluster", false) {
		t.Fatal("isolated other-node import blocked")
	}
	point.SourceProofStored = false
	if batchStandaloneScope(item, plan, point) != "database_scope_invalid" {
		t.Fatal("missing namespace accepted")
	}
	point.SourceProofStored = true
	point.ProducingNodeID = 0
	if batchStandaloneScope(item, plan, point) != "database_scope_invalid" {
		t.Fatal("unknown original node accepted")
	}
	point.ProducingNodeID = 9
	item.DatabaseScope = ""
	if batchStandaloneScope(item, plan, point) != "" {
		t.Fatal("file-only recovery blocked")
	}
	point.ComposedSource = true
	item.DatabaseScope = "cluster"
	item.StartAfterRestore = new(true)
	if batchStandaloneScope(item, plan, point) != "" {
		t.Fatal("composed check wrongly replaced")
	}
}

func TestRecoveryBatchFinalPorts(t *testing.T) {
	pg := guidedPreviewService{importedPG: true, ports: []recoverylaunch.PortBinding{{HostPort: 5432, Protocol: "tcp"}}}
	a, b := recovery.GuidedPreviewInput{}, recovery.GuidedPreviewInput{}
	appendBatchPorts(&a, pg)
	appendBatchPorts(&b, pg)
	if len(a.Ports) != 0 || len(b.Ports) != 0 {
		t.Fatal("isolated PG still checks occupied host port")
	}
	web := guidedPreviewService{ports: []recoverylaunch.PortBinding{{HostPort: 8080, Protocol: "tcp"}}}
	appendBatchPorts(&a, web)
	appendBatchPorts(&b, web)
	if len(a.Ports) != 1 || !batchPortsOverlap(a.Ports[0], b.Ports[0]) || a.Ports[0].HostPort != 8080 {
		t.Fatal("real published conflict missed")
	}
}

func TestRecoveryBatchPointEligibility(t *testing.T) {
	plan := model.BackupAssetRecoveryPlan{RepositoryID: "repo", RecoveryPointID: "point", CatalogGenerationID: "generation"}
	p := catalog.RecoveryPointView{RecoveryPointDTO: backupasset.RecoveryPointDTO{ID: "point", RepositoryID: "repo", State: backupasset.RecoveryPointCommitted, EntryCount: 3, ManifestDigest: "digest"}}
	p.Catalog.Generation = &catalog.GenerationDTO{ID: "generation", State: catalog.GenerationComplete}
	p.Catalog.ContentAvailability.Available = true
	p.Catalog.Coverage = catalog.CoverageDTO{Status: catalog.CoverageComplete, ExpectedEntries: new(int64(3)), IndexedEntries: 3, ManifestDigest: "digest"}
	if !currentBatchPoint(plan, p) {
		t.Fatal("complete point refused")
	}
	p.State = backupasset.RecoveryPointObserved
	if currentBatchPoint(plan, p) {
		t.Fatal("mutable point accepted")
	}
	p.State = backupasset.RecoveryPointDegraded
	if currentBatchPoint(plan, p) {
		t.Fatal("degraded point accepted")
	}
	p.State = backupasset.RecoveryPointCommitted
	p.Catalog.Coverage.IndexedEntries = 2
	if currentBatchPoint(plan, p) {
		t.Fatal("partial index accepted")
	}
	p.Catalog.Coverage.IndexedEntries = 3
	p.Catalog.Generation.ID = "replaced"
	if currentBatchPoint(plan, p) {
		t.Fatal("replaced catalog accepted")
	}
}
