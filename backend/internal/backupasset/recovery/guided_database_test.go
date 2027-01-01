package recovery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

type guidedOfflineAuthority struct {
	authorizationReceiptLiveRevalidator
}

func (guidedOfflineAuthority) ObserveRecoveryAuthority(context.Context, RecoveryAuthorityBinding) (RecoveryAuthorityObservation, error) {
	return RecoveryAuthorityObservation{binding: recoveryEligibilityBinding{sourceNamespace: &RecoverySourceNamespaceObservation{observation: &recoverySourceNamespaceObservation{captured: recoverySourceNamespaceSnapshot{offlineRsync: true}}}}}, nil
}

type guidedPGAuthority struct {
	authorizationReceiptLiveRevalidator
	hash string
	size int64
}

func (a guidedPGAuthority) GuidedComposedEntries() []provider.RsyncComposedEntry {
	return []provider.RsyncComposedEntry{{Inventory: &backupsource.Inventory{Version: 1}, Type: backupasset.CatalogEntryFile, RelativePath: ".xirang-postgres.sql", ContentDigest: a.hash, Size: a.size}}
}
func (a guidedPGAuthority) ObserveRecoveryAuthority(context.Context, RecoveryAuthorityBinding) (RecoveryAuthorityObservation, error) {
	var observation RecoveryAuthorityObservation
	observation.binding.security.PrivateEvidence = a
	return observation, nil
}

type guidedClusterPort struct {
	*guidedWorkerPort
	transport   *guidedTransport
	recordError string
}

func (p guidedClusterPort) Launch(ctx context.Context, permit GuidedDeliveryPermit, request GuidedDeliveryRequest, inspection GuidedDeliveryInspection, publication GuidedPublicationReceipt, items []recoverytarget.Item, callbacks GuidedLaunchCallbacks) (GuidedLaunchOutcome, error) {
	if p.recordError != "" {
		record := callbacks.RecordReceipt
		callbacks.RecordReceipt = func(ctx context.Context, r GuidedLaunchEffectReceipt) error {
			if r.Effect.Kind == guidedLaunchPGImport && p.recordError == "pg_commit_lost" {
				if err := record(ctx, r); err != nil {
					return err
				}
				return errors.New("commit response lost")
			}
			if r.Effect.Kind == GuidedLaunchComposeUp && p.recordError == "compose_rollback" {
				return errors.New("receipt transaction rolled back")
			}
			return record(ctx, r)
		}
	}
	return p.transport.Launch(ctx, permit, request, inspection, publication, items, callbacks)
}

func TestGuidedLegacyClusterWorker(t *testing.T) {
	for _, mode := range []string{"confirmed", "lost"} {
		t.Run(mode, func(t *testing.T) {
			fixture, coordinator, claim, source, port := guidedWorkerFixtureForMode(t, false, true, "postgres_cluster")
			read := func() model.BackupAssetRecoveryDelivery {
				var delivery model.BackupAssetRecoveryDelivery
				if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
					t.Fatal(err)
				}
				return delivery
			}
			calls := 0
			helper := &guidedTestHelper{run: func(_ context.Context, wire recoverytarget.Request) (recoverytarget.Response, error) {
				calls++
				delivery := read()
				unknown, known := GuidedReceiptDispatchUnknown(delivery)
				cmd := wire.Launch
				if !known || !unknown || delivery.Phase != "published" || delivery.LaunchManifestDigest != "" || cmd.Action != "pg_import" || len(cmd.PGImports) != 1 || cmd.PGImports[0].Scope != "cluster" || cmd.ManifestSHA256 != cmd.PGImports[0].SHA256 || cmd.PGContainers != nil {
					t.Fatal("missing independent dispatch or attempted application launch")
				}
				if mode == "lost" {
					return recoverytarget.Response{}, errors.New("reply lost")
				}
				response := guidedTestResponse(recoverytarget.Ready)
				response.Launch = &recoverytarget.LaunchResult{Status: recoverydocker.OK, PGImported: []string{cmd.ManifestSHA256}, PGContainers: []string{strings.Repeat("c", 64)}}
				return response, nil
			}}
			coordinator.guidedDelivery = guidedClusterPort{guidedWorkerPort: port, transport: guidedTestTransport(helper)}
			err := coordinator.ExecuteClaim(context.Background(), claim, source, "")
			delivery := read()
			facts := GuidedReceiptSummary(delivery)
			if calls != 1 || facts == nil || !facts.Published || facts.AppStarted != nil || len(facts.Services) != 0 || GuidedRecheckAvailable(delivery) {
				t.Fatalf("dispatches=%d phase=%s err=%v", calls, delivery.Phase, err)
			}
			if mode == "confirmed" {
				if err != nil || facts.DatabaseStatus != "imported" || delivery.Phase != "succeeded" {
					t.Fatalf("import status=%s phase=%s err=%v", facts.DatabaseStatus, delivery.Phase, err)
				}
			} else if !errors.Is(err, ErrGuidedDeliveryUnknown) || facts.DatabaseStatus != "unknown" || delivery.FailureCode != "dispatch_unknown" {
				t.Fatalf("unknown import: %v phase=%s", err, delivery.Phase)
			}
			if err := coordinator.ExecuteClaim(context.Background(), claim, source, ""); err == nil || calls != 1 {
				t.Fatal("settled import replayed")
			}
		})
	}
}

func TestGuidedPGDispatchSettlement(t *testing.T) {
	for _, tc := range []struct {
		mode, code, database string
		pending              GuidedLaunchEffectKind
		composeCalls         int
	}{
		{"post_write_unknown", "dispatch_unknown", "unknown", guidedLaunchPGImport, 0},
		{"contradictory", "dispatch_unknown", "unknown", guidedLaunchPGImport, 0},
		{"pre_write_rejected", "launch_failed", "failed", "", 0},
		{"pg_commit_lost", "unavailable", "imported", "", 0},
		{"file_conflict", "conflict", "imported", "", 1},
		{"compose_rejected", "launch_failed", "imported", "", 1},
		{"compose_disconnected", "dispatch_unknown", "imported", GuidedLaunchComposeUp, 1},
		{"compose_rollback", "dispatch_unknown", "imported", GuidedLaunchComposeUp, 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			fixture, coordinator, claim, source, port := guidedWorkerFixtureForMode(t, true, true, "compose")
			var delivery model.BackupAssetRecoveryDelivery
			if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&delivery).Error; err != nil {
				t.Fatal(err)
			}
			digest := delivery.LaunchManifestDigest
			id := strings.Repeat("c", 64)
			var imports, starts int
			helper := &guidedTestHelper{run: func(_ context.Context, wire recoverytarget.Request) (recoverytarget.Response, error) {
				if wire.Launch.ManifestSHA256 != digest || !validDigest(digest) {
					t.Fatal("authorized manifest identity changed")
				}
				response := guidedTestResponse(recoverytarget.Ready)
				result := &recoverytarget.LaunchResult{Status: recoverydocker.OK}
				response.Launch = result
				switch wire.Launch.Action {
				case "describe":
					result.Services = []string{"db"}
				case "pg_import":
					imports++
					switch tc.mode {
					case "post_write_unknown":
						result.Status = recoverydocker.Unknown
					case "contradictory":
						result.Status = recoverydocker.Unavailable
						result.PGContainers = []string{id}
					case "pre_write_rejected":
						result.Status = recoverydocker.Rejected
					default:
						result.PGImported = []string{wire.Launch.PGImports[0].SHA256}
						result.PGContainers = []string{id}
					}
				case "compose_up":
					starts++
					switch tc.mode {
					case "file_conflict":
						result.Status = recoverydocker.Conflict
					case "compose_rejected":
						result.Status = recoverydocker.Rejected
					case "compose_disconnected":
						return recoverytarget.Response{}, errors.New("reply lost")
					case "compose_rollback":
						result.ProjectName = "xirang-" + claim.JobID
						result.ServicesEvidence = []recoverytarget.LaunchServiceEvidence{{Service: "db", ContainerID: id, ImageID: "sha256:" + digest, NetworkID: digest, Started: new(true)}}
					default:
						t.Fatal("unexpected application dispatch")
					}
				default:
					t.Fatal(wire.Launch.Action)
				}
				return response, nil
			}}
			coordinator.guidedDelivery = guidedClusterPort{guidedWorkerPort: port, transport: guidedTestTransport(helper), recordError: tc.mode}
			ctx := context.Background()
			err := coordinator.ExecuteClaim(ctx, claim, source, "")
			if err == nil || imports != 1 || starts != tc.composeCalls {
				t.Fatalf("imports=%d starts=%d err=%v", imports, starts, err)
			}
			var settled model.BackupAssetRecoveryDelivery
			if err := fixture.db.Where("job_id = ?", claim.JobID).Take(&settled).Error; err != nil {
				t.Fatal(err)
			}
			r, err := readGuidedReceipts(settled)
			if err != nil {
				t.Fatal(err)
			}
			facts := GuidedReceiptSummary(settled)
			if settled.FailureCode != tc.code || facts.DatabaseStatus != tc.database || !facts.Published {
				t.Fatalf("phase=%s code=%s db=%s", settled.Phase, settled.FailureCode, facts.DatabaseStatus)
			}
			if tc.pending == "" {
				if settled.Phase != "failed" || r.PendingEffect != nil || r.EffectClaimDigest != "" {
					t.Fatal("confirmed rejection still pending")
				}
			} else if settled.Phase != "unknown" || r.PendingEffect == nil || r.PendingEffect.Kind != tc.pending || r.EffectClaimDigest == "" {
				t.Fatal("ambiguous effect lost")
			}
			if tc.database == "imported" && (len(facts.DatabaseContainerIDs) != 1 || facts.DatabaseContainerIDs[0] != id) {
				t.Fatal("lost verified PG container")
			}
			if tc.database != "imported" && len(facts.DatabaseContainerIDs) > 0 {
				t.Fatal("unconfirmed PG identity exposed")
			}
			if err := coordinator.ExecuteClaim(ctx, claim, source, ""); err == nil || imports != 1 || starts != tc.composeCalls {
				t.Fatal("replayed durable effect")
			}
		})
	}
}

func TestGuidedManifestPreservesExplicitDirectory(t *testing.T) {
	mode, uid, gid := uint32(0750), uint32(0), uint32(42)
	digest := strings.Repeat("a", 64)
	parent := ordinarySourceDeclaration{planItemID: "parent", operationKind: RecoveryOperationCreate, targetRelativeLocator: guidedPayloadPrefix + "app", displayClass: RecoveryDisplayClassDirectory, expectedPostIdentityDigest: recoveryStructuralIdentityDigest(TargetEntryDirectory, "")}
	child := ordinarySourceDeclaration{planItemID: "child", operationKind: RecoveryOperationCreate, targetRelativeLocator: guidedPayloadPrefix + "app/data", displayClass: RecoveryDisplayClassRegular, expectedPostIdentityDigest: digest}
	m := ordinarySourceMaterialization{snapshot: ordinarySourceDeclarationSnapshot{guided: true, declarations: []ordinarySourceDeclaration{parent, child}}, entriesByPlanItem: map[string]ordinarySourceMaterializedEntry{
		"parent": {structural: TargetStructuralExpectation{Kind: TargetEntryDirectory}, composed: &provider.RsyncComposedEntry{Mode: &mode, UID: &uid, GID: &gid}},
		"child":  {entry: provider.RestoreEntry{ExpectedDigest: digest}},
	}}
	manifest, err := guidedManifest(m)
	if err != nil || len(manifest) != 3 || manifest[1].Path != "app" || manifest[1].Mode == nil || *manifest[1].Mode != mode || *manifest[1].UID != 0 || *manifest[1].GID != gid {
		t.Fatalf("parent metadata lost: %v", err)
	}
	m.entriesByPlanItem["parent"].composed.GID = nil
	if _, err := guidedManifest(m); !errors.Is(err, ErrRecoverySourceChanged) {
		t.Fatalf("partial metadata accepted: %v", err)
	}
}

func TestGuidedV2SourceEvidence(t *testing.T) {
	inventory := backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{{ID: "app", Kind: "files"}, {ID: "cache", Kind: "sqlite"}, {ID: "db", Kind: "postgres"}}}
	evidence := backupsource.NamespaceEvidence{Operands: []backupsource.NamespaceOperand{{SourceID: "app", NodeID: 1, Kind: "files", Path: "/srv", FilesystemIDs: []uint64{1}}}}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		evidence.Operands = append(evidence.Operands, backupsource.NamespaceOperand{SourceID: "cache", NodeID: 2, Kind: "sqlite", Path: "/srv/state" + suffix, FilesystemIDs: []uint64{2}})
	}
	if !guidedInventoryMatches(inventory, evidence) {
		t.Fatal("valid offline capture rejected")
	}
	evidence.Operands = append(evidence.Operands, backupsource.NamespaceOperand{SourceID: "app", NodeID: 1, Kind: "files", Path: "/volume", FilesystemIDs: []uint64{3}})
	if !guidedInventoryMatches(inventory, evidence) {
		t.Fatal("same-host named volume rejected")
	}
	evidence.Operands[5].NodeID = 2
	if guidedInventoryMatches(inventory, evidence) {
		t.Fatal("foreign volume accepted")
	}
	evidence.Operands[5].NodeID = 1
	evidence.Operands[2].NodeID = 1
	if guidedInventoryMatches(inventory, evidence) {
		t.Fatal("sidecar on a different host accepted")
	}
	evidence.Operands[2].NodeID = 2
	evidence.Operands[0].SourceID = "cache"
	if guidedInventoryMatches(inventory, evidence) {
		t.Fatal("missing files source accepted")
	}
	if guidedInventoryMatches(backupsource.Inventory{Version: 1}, evidence) {
		t.Fatal("v2 evidence treated as legacy")
	}
}

func TestGuidedDatabaseScopeBindsProofAndSelection(t *testing.T) {
	fixture, request := guidedStartFixture(t)
	ctx := context.Background()
	request.Management = "compose"
	request.DatabaseScope = "database"
	intent, err := fixture.service.GuidedStartIntentDigest(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	request.DatabaseScope = "cluster"
	other, err := fixture.service.GuidedStartIntentDigest(ctx, request)
	if err != nil || intent == other {
		t.Fatal("database and cluster scopes share proof")
	}
	request.Management = "engine"
	if _, err := fixture.service.GuidedStartIntentDigest(ctx, request); !errors.Is(err, ErrInvalidRecoveryAuthorization) {
		t.Fatalf("engine import: %v", err)
	}
	inventory := backupsource.Inventory{Version: 2, Sources: []backupsource.InventoryItem{{ID: "db1", Kind: "postgres", Output: "db1", Verified: true}, {ID: "db2", Kind: "postgres", Output: "db2", Verified: true}}}
	items := []recoverytarget.Item{{Path: "db1", Type: "regular", Size: 42, SHA256: strings.Repeat("e", 64)}}
	imports, err := guidedSelectedImports(items, inventory, "database")
	if err != nil || len(imports) != 1 || imports[0].SHA256 != items[0].SHA256 {
		t.Fatalf("selected dump: %v", err)
	}
	for _, scope := range []string{"", "cluster"} {
		if _, err := guidedSelectedImports(items, inventory, scope); err == nil {
			t.Fatalf("accepted wrong scope %q", scope)
		}
	}
	items[0].Path = ".xirang-postgres.sql"
	if _, err := guidedSelectedImports(items, backupsource.Inventory{}, "database"); err == nil {
		t.Fatal("cluster promoted from database scope")
	}
	if imports, err := guidedSelectedImports(items, backupsource.Inventory{}, "cluster"); err != nil || len(imports) != 1 || imports[0].Scope != "cluster" {
		t.Fatalf("cluster scope: %v", err)
	}
}

func TestGuidedImportPrecedesComposeAndStopsOnUnknown(t *testing.T) {
	for _, mode := range []string{"success", "lost", "wrong_hash", "receipt_error", "replaced", "role_blocked"} {
		t.Run(mode, func(t *testing.T) {
			request, _, inspection, payload, items := guidedTestValues()
			request.Management = "compose"
			permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error { return nil }}
			hash, id := strings.Repeat("b", 64), strings.Repeat("c", 64)
			items = append(items, recoverytarget.Item{Path: "db.dump", Type: "regular", Size: 12, SHA256: hash})
			publication := GuidedPublicationReceipt{Identity: payload.Identity, ItemCount: 3, LogicalBytes: 16}
			imports := []recoverytarget.PGImportCommand{{Scope: "database", SHA256: hash}}
			var pending GuidedLaunchEffectKind
			var imported, started bool
			var importCalls, composeCalls int
			helper := &guidedTestHelper{run: func(_ context.Context, wire recoverytarget.Request) (recoverytarget.Response, error) {
				response := guidedTestResponse(recoverytarget.Ready)
				result := &recoverytarget.LaunchResult{Status: recoverydocker.OK}
				response.Launch = result
				switch wire.Launch.Action {
				case "describe":
					result.Services = []string{"db"}
				case "pg_import":
					importCalls++
					if pending != guidedLaunchPGImport || len(wire.Launch.PGImports) != 1 || wire.Launch.PGImports[0].SHA256 != hash {
						t.Fatal("import before dispatch record or changed scope")
					}
					if mode == "role_blocked" {
						result.Status, result.PGRoleBlocked = recoverydocker.Rejected, true
						return response, nil
					}
					if mode == "lost" {
						return recoverytarget.Response{}, errors.New("lost reply")
					}
					result.PGContainers = []string{id}
					result.PGImported = []string{hash}
					if mode == "wrong_hash" {
						result.PGImported[0] = strings.Repeat("f", 64)
					}
				case "compose_up":
					composeCalls++
					if !imported || pending != GuidedLaunchComposeUp || len(wire.Launch.PGContainers) != 1 || wire.Launch.PGContainers[0] != id {
						t.Fatal("compose did not wait for bound database")
					}
					container := id
					if mode == "replaced" {
						container = strings.Repeat("e", 64)
					}
					result.ProjectName = "xirang-" + request.JobID
					result.ServicesEvidence = []recoverytarget.LaunchServiceEvidence{{Service: "db", ContainerID: container, ImageID: "sha256:" + hash, NetworkID: hash, Started: new(true)}}
				case "recheck":
					if !started {
						t.Fatal("readiness before receipt")
					}
					result.Status, result.ObjectID, result.Ready = recoverydocker.Running, id, true
				default:
					t.Fatal(wire.Launch.Action)
				}
				return response, nil
			}}
			callbacks := GuidedLaunchCallbacks{pgImports: imports, BeginEffect: func(_ context.Context, e GuidedLaunchEffect) error {
				if pending != "" {
					t.Fatal("pending effect replayed")
				}
				pending = e.Kind
				return nil
			}, RecordReceipt: func(_ context.Context, r GuidedLaunchEffectReceipt) error {
				if r.Effect.Kind != pending {
					t.Fatal("wrong receipt")
				}
				if pending == guidedLaunchPGImport {
					if mode == "receipt_error" {
						return errors.New("commit unknown")
					}
					imported = matchesGuidedImports(imports, r.PGImported) && r.PGContainers[0] == id
				} else {
					started = true
				}
				pending = ""
				return nil
			}, BeginChecking: func(context.Context) (time.Time, error) { return time.Now().Add(time.Minute), nil }}
			outcome, err := guidedTestTransport(helper).Launch(context.Background(), permit, request, inspection, publication, items, callbacks)
			if importCalls != 1 {
				t.Fatalf("imports=%d err=%v", importCalls, err)
			}
			if mode == "role_blocked" {
				if !errors.Is(err, ErrGuidedPGRoleBlocked) || composeCalls != 0 {
					t.Fatalf("role refusal: %v", err)
				}
				return
			}
			if mode == "success" {
				if err != nil || !started || len(outcome.Services) != 1 || !outcome.Services[0].Ready {
					t.Fatalf("launch: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrGuidedDeliveryUnknown) || started || mode != "replaced" && composeCalls != 0 {
				t.Fatalf("err=%v compose=%d", err, composeCalls)
			}
		})
	}
}

func TestGuidedDatabaseReceiptSurvivesLaunchFailure(t *testing.T) {
	delivery, r := readinessFixture(t)
	r.DatabaseScope = "database"
	hash := strings.Repeat("a", 64)
	r.Publication.FidelityLimited = new(true)
	effect := guidedImportEffect(r.IntentDigest, []recoverytarget.PGImportCommand{{SHA256: hash}})
	r.Database = &GuidedLaunchEffectReceipt{Effect: effect, PGImported: []string{hash}, PGContainers: []string{r.Effects[0].ServicesEvidence[0].ContainerID}}
	stored := readinessEncode(t, delivery, r)
	if !GuidedRecheckAvailable(stored) {
		t.Fatal("confirmed database blocked readiness recheck")
	}
	r.Effects = nil
	delivery.FailureCode = "launch_failed"
	facts := GuidedReceiptSummary(readinessEncode(t, delivery, r))
	if facts == nil || !facts.Published || !facts.FidelityLimited || facts.DatabaseStatus != "imported" || facts.AppStarted != nil {
		t.Fatalf("lost partial success: %+v", facts)
	}
	r.Database = nil
	r.PendingEffect = &effect
	delivery.Phase = "unknown"
	delivery.FailureCode = "dispatch_unknown"
	stored = readinessEncode(t, delivery, r)
	if unknown, known := GuidedReceiptDispatchUnknown(stored); !known || !unknown || GuidedReceiptSummary(stored).DatabaseStatus != "unknown" || GuidedRecheckAvailable(stored) {
		t.Fatal("unknown import reported as complete")
	}
}
