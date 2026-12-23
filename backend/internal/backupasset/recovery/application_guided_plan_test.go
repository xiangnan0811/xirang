package recovery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

type guidedApplicationTargetTestAuthority struct {
	rootDigest string
	corrupt    string
}

func (authority *guidedApplicationTargetTestAuthority) EnumerateRecoveryPlanTarget(ctx context.Context, request RecoveryPlanTargetEnumerationRequest) (RecoveryPlanTargetEnumeration, error) {
	root := RecoveryEligibilityTargetRootSnapshot{LocatorDigest: authority.rootDigest}
	products, err := enumerateRecoveryPlanTargetOperations(ctx, nil, root, recoveryEligibilityTargetState{}, request)
	if err != nil {
		return RecoveryPlanTargetEnumeration{}, err
	}
	if authority.corrupt != "" {
		rows := append([]RecoveryOperation(nil), products.Rows...)
		switch authority.corrupt {
		case "path":
			rows[0].TargetPathDigest = strings.Repeat("a", 64)
		case "semantic":
			rows[0].SemanticTargetDigest = strings.Repeat("b", 64)
		}
		products, err = NewOperationProducts(RecoveryOperationProductsInput{
			TargetMode: request.TargetMode, ConflictPolicy: request.ConflictPolicy, Operations: rows,
			Limits: RecoveryOperationLimits{MaxRows: request.MaxRows, MaxItems: request.MaxRows, MaxBytes: request.MaxBytes, MaxImpactRows: request.MaxRows},
		})
		if err != nil {
			return RecoveryPlanTargetEnumeration{}, err
		}
	}
	anchor := request.Items[0].TargetRelativeLocator
	anchorDigest, err := TargetPathDigest(request.TargetRootID, authority.rootDigest, anchor)
	if err != nil {
		return RecoveryPlanTargetEnumeration{}, err
	}
	return RecoveryPlanTargetEnumeration{
		Target: TargetBinding{
			Mode: request.TargetMode, NodeID: request.TargetNodeID, RootID: request.TargetRootID,
			EncryptedRelativePath: anchor, RootLocatorDigest: authority.rootDigest, PathDigest: anchorDigest,
			BaseNodeRevision: "node-v1", CredentialScopeRevision: "credential-v1",
			RootRevision: "root-v1", FilesystemRevision: "filesystem-v1",
		},
		TargetRevision: "target-v1", Node: RecoveryPlanTargetNodeEvidence{Registered: true, Online: true, Authorized: true},
		Operations: products,
	}, nil
}

func TestGuidedPlanFrozenPathsAndPreflightUseEndpointProvenance(t *testing.T) {
	for _, tc := range []struct{ name, endpoint, want string }{
		{"guided", GuidedPlanEndpoint, "payload/payload"},
		{"legacy", "/api/v1/recovery-plans", "payload"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newPlanServiceTestFixture(t, false)
			if err := fixture.db.AutoMigrate(&model.BackupAssetRecoveryNodeLease{}); err != nil {
				t.Fatal(err)
			}
			validator, err := NewSourceValidator(fixture.db)
			if err != nil {
				t.Fatal(err)
			}
			planAuthority, err := NewRecoveryApplicationPlanAuthority(fixture.db)
			if err != nil {
				t.Fatal(err)
			}
			original := fixture.request.Selection
			selection, err := validator.FreezeSelection(context.Background(), SourceSelectionRequest{
				RepositoryID: original.RepositoryID, RecoveryPointID: original.RecoveryPointID,
				CatalogGenerationID: original.CatalogGenerationID, AssetRefs: []backupasset.AssetRef{original.AssetRefs[0]},
				MaxItems: 1, TargetMode: TargetModeIsolated,
			})
			if err != nil {
				t.Fatal(err)
			}
			decision, err := NewPreflightSecurityDecision(PreflightSecurityDecisionInput{
				FindingSetDigest: strings.Repeat("b", 64), PolicyRevision: "security-v1",
			})
			if err != nil {
				t.Fatal(err)
			}
			evidence := &recoveryPlanSecurityAuthorityFake{evidence: RecoveryPlanSecurityEvidence{
				SelectionDigest: selection.SelectionDigest, Provider: backupasset.ProviderRestic,
				CapabilityRevision: "capability-v1", Security: decision, ObservedAt: fixture.now,
				Items: []RecoveryPlanSourceItemEvidence{{AssetRef: selection.AssetRefs[0], TargetRelativeLocator: "payload", ContentDigest: strings.Repeat("c", 64), Bytes: 1, DisplayClass: RecoveryDisplayClassRegular}},
			}}
			target := &guidedApplicationTargetTestAuthority{rootDigest: fixture.resolver.resolution.LocatorDigest}
			materializer, err := NewProductionApplicationMaterializer(ProductionApplicationMaterializerDependencies{
				Selections: validator, Plans: planAuthority, Security: evidence, Targets: target,
				Policy: RecoveryApplicationMaterializationPolicy{MaxSelectionItems: 4, MaxLogicalBytes: 100, MaxTargetRows: 4, MaxTargetBytes: 100, ObservationTimeout: time.Second, PreflightTTL: time.Hour},
				Now:    func() time.Time { return fixture.now }, NewRevision: func() (string, error) { return "preflight-v1", nil },
				NewID: func() (string, error) { return strings.Repeat("f", 32), nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			intent := CreatePlanIntentRequest{
				RequesterID: 31, Endpoint: tc.endpoint, IdempotencyKey: "guided-plan-test-key-0001",
				RepositoryID: selection.RepositoryID, RecoveryPointID: selection.RecoveryPointID,
				CatalogGenerationID: selection.CatalogGenerationID, EntryIDs: []string{selection.AssetRefs[0].EntryID},
				TargetMode: TargetModeIsolated, TargetNodeID: 27, TargetRootID: "recovery-root", ConflictPolicy: ConflictFailOnConflict,
			}
			if tc.endpoint == GuidedPlanEndpoint {
				for _, invalid := range []struct {
					mode   TargetMode
					policy ConflictPolicy
				}{
					{TargetModeInPlace, ConflictFailOnConflict},
					{TargetModeIsolated, ConflictSkipExisting},
				} {
					changed := intent
					changed.TargetMode, changed.ConflictPolicy = invalid.mode, invalid.policy
					if _, err := materializer.MaterializeCreatePlan(context.Background(), changed); !errors.Is(err, ErrInvalidRecoveryPlan) {
						t.Fatalf("guided mode/policy %s/%s error=%v", invalid.mode, invalid.policy, err)
					}
				}
			}
			private, err := materializer.MaterializeCreatePlan(context.Background(), intent)
			if err != nil {
				t.Fatalf("create materialization: %v", err)
			}
			if !evidence.request.RequestMissingScans || (evidence.request.GuidedScanOwnerKey != "") != (tc.endpoint == GuidedPlanEndpoint) ||
				evidence.request.RequireComposedNamespaceProof != (tc.endpoint == GuidedPlanEndpoint) ||
				evidence.request.TargetMode != intent.TargetMode || evidence.request.TargetNodeID != intent.TargetNodeID {
				t.Fatalf("wrong create scan authority: %+v", evidence.request)
			}
			if tc.endpoint == GuidedPlanEndpoint {
				firstKey := evidence.request.GuidedScanOwnerKey
				if _, err := materializer.MaterializeCreatePlan(context.Background(), intent); err != nil || evidence.request.GuidedScanOwnerKey != firstKey {
					t.Fatalf("guided scan owner not stable: %v", err)
				}
				changed := intent
				changed.IdempotencyKey += "-other"
				if _, err := materializer.MaterializeCreatePlan(context.Background(), changed); err != nil || evidence.request.GuidedScanOwnerKey == firstKey {
					t.Fatalf("guided scan owner did not bind idempotency: %v", err)
				}
			}
			if private.Endpoint != tc.endpoint || private.Selection.SelectionDigest != selection.SelectionDigest ||
				private.EstimatedItems != 1 || private.Plan.Binding.Target.EncryptedRelativePath != tc.want || evidence.evidence.Items[0].TargetRelativeLocator != "payload" {
				t.Fatalf("wrong frozen plan/source: %+v", private)
			}
			created, err := fixture.service.CreatePlan(context.Background(), private)
			if err != nil {
				t.Fatalf("persist plan: %v", err)
			}
			snapshot, err := planAuthority.LoadRecoveryApplicationPlan(context.Background(), RecoveryApplicationPlanRequest{
				RequesterID: intent.RequesterID, PlanID: created.PlanID, ExpectedRevision: 1, ObservedAt: fixture.now,
			})
			if err != nil || snapshot.Endpoint != tc.endpoint || snapshot.Selection.SelectionDigest != selection.SelectionDigest {
				t.Fatalf("reload endpoint/source: %+v, %v", snapshot, err)
			}
			request := RecoveryPreflightRequest{RequesterID: intent.RequesterID, PlanID: created.PlanID, ExpectedPlanRevision: 1}
			preflight, err := materializer.MaterializePreflight(context.Background(), request)
			if err != nil {
				t.Fatalf("preflight materialization: %v", err)
			}
			if evidence.request.RequestMissingScans || evidence.request.GuidedScanOwnerKey != "" ||
				evidence.request.RequireComposedNamespaceProof != (tc.endpoint == GuidedPlanEndpoint) ||
				evidence.request.TargetMode != intent.TargetMode || evidence.request.TargetNodeID != intent.TargetNodeID {
				t.Fatal("wrong preflight security authority")
			}
			calls := evidence.calls
			wrongOwner := request
			wrongOwner.RequesterID++
			wrongRevision := request
			wrongRevision.ExpectedPlanRevision++
			for _, invalid := range []RecoveryPreflightRequest{wrongOwner, wrongRevision} {
				if _, err := materializer.MaterializePreflight(context.Background(), invalid); err == nil || evidence.calls != calls {
					t.Fatalf("invalid owner/revision reached security: calls=%d err=%v", evidence.calls, err)
				}
			}
			if len(preflight.Input.Operations.Rows) != 1 {
				t.Fatalf("unexpected operation count: %+v", preflight.Input.Operations)
			}
			op := preflight.Input.Operations.Rows[0]
			pathDigest := mustTargetPathDigest(t, intent.TargetRootID, target.rootDigest, tc.want)
			semanticDigest, err := SemanticTargetDigest(TargetModeIsolated, intent.TargetRootID, target.rootDigest, tc.want)
			if err != nil || op.TargetRelativeLocator != tc.want || op.TargetPathDigest != pathDigest || op.SemanticTargetDigest != semanticDigest ||
				op.Source.AssetRef == nil || *op.Source.AssetRef != selection.AssetRefs[0] || op.ExpectedPostIdentityDigest != strings.Repeat("c", 64) ||
				preflight.Input.Operations.OperationSetDigest != private.Plan.Binding.OperationSetDigest {
				t.Fatalf("wrong frozen operation: %+v (%v)", op, err)
			}
			evidence.evidence.Items[0].TargetRelativeLocator = "changed"
			if _, err := materializer.MaterializePreflight(context.Background(), request); !errors.Is(err, ErrRecoveryTargetChanged) {
				t.Fatalf("source path drift error=%v", err)
			}
			evidence.evidence.Items[0].TargetRelativeLocator = "payload"
			evidence.evidence.Items[0].ContentDigest = strings.Repeat("d", 64)
			if _, err := materializer.MaterializePreflight(context.Background(), request); !errors.Is(err, ErrRecoveryTargetChanged) {
				t.Fatalf("source content drift error=%v", err)
			}
			evidence.evidence.Items[0].ContentDigest = strings.Repeat("c", 64)
			if tc.endpoint == GuidedPlanEndpoint {
				for _, corruption := range []string{"path", "semantic"} {
					target.corrupt = corruption
					if _, err := materializer.MaterializePreflight(context.Background(), request); !errors.Is(err, ErrRecoveryTargetChanged) {
						t.Fatalf("%s digest mismatch error=%v", corruption, err)
					}
				}
			}
		})
	}
}

func TestGuidedTargetProductsKeepStructuralAncestryWithoutSyntheticSelection(t *testing.T) {
	point := strings.Repeat("1", 32)
	items := []RecoveryPlanSourceItemEvidence{
		{AssetRef: backupasset.AssetRef{RecoveryPointID: point, EntryID: strings.Repeat("2", 64)}, TargetRelativeLocator: "tree", ContentDigest: recoveryStructuralIdentityDigest(TargetEntryDirectory, ""), DisplayClass: RecoveryDisplayClassDirectory},
		{AssetRef: backupasset.AssetRef{RecoveryPointID: point, EntryID: strings.Repeat("3", 64)}, TargetRelativeLocator: "tree/nested/file", ContentDigest: strings.Repeat("c", 64), Bytes: 1, DisplayClass: RecoveryDisplayClassRegular},
	}
	security := recoveryPlanTargetSecurity(GuidedPlanEndpoint, RecoveryPlanSecurityEvidence{Items: items})
	authority := &guidedApplicationTargetTestAuthority{rootDigest: strings.Repeat("d", 64)}
	result, err := authority.EnumerateRecoveryPlanTarget(context.Background(), RecoveryPlanTargetEnumerationRequest{
		RequesterID: 1, SelectionDigest: strings.Repeat("a", 64), TargetMode: TargetModeIsolated, TargetNodeID: 2, TargetRootID: "root",
		ConflictPolicy: ConflictFailOnConflict, Items: security.Items, MaxRows: 2, MaxBytes: 10, ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Operations.Rows) != 2 || result.Operations.Impact.EstimatedItems != 2 || items[0].TargetRelativeLocator != "tree" {
		t.Fatalf("structural parent became a synthetic selection: %+v", result.Operations)
	}
	paths := make(map[string]RecoveryDisplayClass)
	for _, row := range result.Operations.Rows {
		paths[row.TargetRelativeLocator] = row.DisplayClass
	}
	if paths["payload/tree"] != RecoveryDisplayClassDirectory || paths["payload/tree/nested/file"] != RecoveryDisplayClassRegular {
		t.Fatalf("wrong structural paths: %+v", paths)
	}
}
