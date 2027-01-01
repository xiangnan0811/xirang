package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/settings"
)

func splitFixture9() (*splitTarget, SplitAllocation) {
	x := recoverytarget.PGNetwork{ID: strings.Repeat("n", 25), Name: "test-net", Cluster: strings.Repeat("s", 25), Node: strings.Repeat("x", 25), Peer: strings.Repeat("y", 25), Engine: strings.Repeat("1", 64), Platform: "linux/amd64", Digest: strings.Repeat("2", 64)}
	y := x
	y.Node, y.Peer = y.Peer, y.Node
	y.Engine = strings.Repeat("3", 64)
	img, hash := strings.Repeat("4", 64), strings.Repeat("5", 64)
	archive := "app/.xirang-images/" + img + ".tar"
	svc := recoverylaunch.SplitDatabaseService{Name: "db", SourceName: "db", ProjectDir: "app", Image: "postgres:17", ImageID: "sha256:" + img, Archive: archive, Platform: x.Platform}
	app := []recoverytarget.Item{{Type: "directory"}, {Path: "compose.yml", Type: "regular", SHA256: img, Size: 4}}
	database := []recoverytarget.Item{{Type: "directory"}, {Path: "db.dump", Type: "regular", SHA256: hash, Size: 12, Generated: true}}
	s := &splitTarget{
		X:                splitEndpoint{NodeID: 1, Directory: "/srv/app", Parent: recoverytarget.Identity{Device: 1, Inode: 2, MountID: 3}, Network: x},
		Y:                splitEndpoint{NodeID: 2, Directory: "/data/db", Parent: recoverytarget.Identity{Device: 4, Inode: 5, MountID: 6}, Network: y},
		Plan:             recoverylaunch.SplitPlan{ApplicationPlatforms: []string{x.Platform}, DatabaseServices: []recoverylaunch.SplitDatabaseService{svc}},
		ApplicationItems: app, ManifestDigest: img, SelectionDigest: hash, AllocationDigest: hash,
		Clients: []recoverytarget.PGClient{{Service: "db", Database: "app", User: "app", Password: "private-test-only"}},
		Imports: []recoverytarget.PGImportCommand{{Scope: "database", ProjectPath: "app", Service: "db", SHA256: hash, RoleEvidence: json.RawMessage(`{"database":"app","roots":["app"],"logins":["app"],"edges":[]}`)}},
	}
	return s, SplitAllocation{Application: app, Database: database, Digest: s.AllocationDigest}
}
func TestGuidedSplitPlanPersistenceReplayAndRevocation(t *testing.T) {
	ctx := context.Background()
	fixture := newPlanServiceTestFixture(t, false)
	db, src := fixture.db, fixture.source
	if err := db.AutoMigrate(&model.Node{}, &model.SSHKey{}, &model.SystemSetting{}, &model.BackupAssetGuidedTarget{}, &model.BackupAssetRecoverySplitTarget{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.BackupRepository{}).Where("id=?", src.repositoryID).Update("provider_kind", backupasset.ProviderRsync).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id=?", src.recoveryPointID).Update("composed_source", true).Error; err != nil {
		t.Fatal(err)
	}
	request := fixture.request
	request.Endpoint = GuidedPlanEndpoint
	validator, err := NewSourceValidator(db)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := validator.FreezeSelection(ctx, SourceSelectionRequest{RepositoryID: src.repositoryID, RecoveryPointID: src.recoveryPointID, CatalogGenerationID: src.catalogGenerationID, AssetRefs: []backupasset.AssetRef{src.directoryRef}, TargetMode: TargetModeIsolated, MaxItems: 8})
	if err != nil {
		t.Fatal(err)
	}
	replacePlanSelection(t, &request, selection)
	request.EstimatedItems = int64(len(selection.AssetRefs))
	s, _ := splitFixture9()
	s.SelectionDigest = selection.SelectionDigest
	for _, endpoint := range []*splitEndpoint{&s.X, &s.Y} {
		name := endpoint.Network.Node
		node := model.Node{ID: endpoint.NodeID, Name: name, BackupDir: name, Host: name + ".invalid", Username: "tester", AuthType: "password", Password: "test-only"}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		c, err := guidedCapture(t, db, node.ID)
		if err != nil {
			t.Fatal(err)
		}
		parent, leaf, _ := splitGuidedAbsoluteDestination(endpoint.Directory)
		endpoint.RootID = guidedDirectRootID(request.RequesterID, request.IdempotencyKey)
		endpoint.LocatorDigest, err = settings.RecoveryTargetRootLocatorDigest(node.ID, endpoint.RootID, parent)
		if err != nil {
			t.Fatal(err)
		}
		endpoint.NodeRevision, endpoint.CredentialRevision = c.revisions.NodeRevision, c.revisions.CredentialRevision
		endpoint.RootRevision = guidedDirectRootRevision(endpoint.LocatorDigest, endpoint.Parent, name)
		if node.ID == s.X.NodeID {
			request.directTarget = &guidedDirectTargetCandidate{parent: parent, leaf: leaf, identity: endpoint.Parent, credential: c}
		}
	}
	b := &request.Plan.Binding.Target
	b.NodeID, b.RootID, b.RootLocatorDigest, b.RootRevision = s.X.NodeID, s.X.RootID, s.X.LocatorDigest, s.X.RootRevision
	b.BaseNodeRevision, b.CredentialScopeRevision = s.X.NodeRevision, s.X.CredentialRevision
	b.PathDigest = mustTargetPathDigest(t, b.RootID, b.RootLocatorDigest, b.EncryptedRelativePath)
	request.split = s
	// A rotation after target observation must roll back the inserted plan,
	// preserving the key for the unchanged, still-authorized request.
	oldY := s.Y.CredentialRevision
	s.Y.CredentialRevision = strings.Repeat("e", 64)
	if _, err := fixture.service.CreatePlan(ctx, request); !errors.Is(err, ErrSplitTargetUnavailable) {
		t.Fatalf("target conflict lost at commit: %v", err)
	}
	var count int64
	if err := db.Model(&model.BackupAssetRecoveryPlan{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("stale target consumed the plan key")
	}
	s.Y.CredentialRevision = oldY
	result, err := fixture.service.CreatePlan(ctx, request)
	if err != nil {
		t.Fatalf("save two targets: %v", err)
	}
	var plan model.BackupAssetRecoveryPlan
	if err := db.Where("id=?", result.PlanID).Take(&plan).Error; err != nil {
		t.Fatal(err)
	}
	if plan.DatabaseTargetNodeID != s.Y.NodeID || plan.EncryptedTargetRootLocator != "/srv" {
		t.Fatal("wrong frozen plan")
	}
	api, err := NewAPIService(APIServiceDependencies{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	view, err := api.GetPlan(ctx, request.RequesterID, result.PlanID)
	if err != nil || view.DatabaseTargetNodeID != 2 || view.DatabaseAbsoluteDestination != "/data/db" || view.AbsoluteDestination != "/srv/app" {
		t.Fatalf("owner read: %+v %v", view, err)
	}
	preflight, err := ReadGuidedPreflight(ctx, db, request.RequesterID, result.PlanID, fixture.now)
	if err != nil || preflight.DatabaseAbsoluteDestination != "/data/db" || preflight.AbsoluteDestination != "/srv/app" {
		t.Fatalf("preflight read: %+v %v", preflight, err)
	}
	y := &GuidedDatabaseTarget{NodeID: 2, Directory: s.Y.Directory, Resolve: func(context.Context) (GuidedSplitSource, error) {
		t.Fatal("replayed plan probed the source")
		return GuidedSplitSource{}, nil
	}}
	intent := CreatePlanIntentRequest{RequesterID: request.RequesterID, Endpoint: GuidedPlanEndpoint, IdempotencyKey: request.IdempotencyKey, RepositoryID: src.repositoryID, RecoveryPointID: src.recoveryPointID, CatalogGenerationID: src.catalogGenerationID, EntryIDs: []string{src.directoryRef.EntryID}, TargetMode: TargetModeIsolated, ConflictPolicy: ConflictFailOnConflict, TargetNodeID: s.X.NodeID, AbsoluteDestination: s.X.Directory, DatabaseTarget: y}
	if replay, found, err := fixture.service.ReplayGuidedDirectPlan(ctx, intent); err != nil || !found || replay.PlanID != result.PlanID {
		t.Fatalf("replay: %v", err)
	}
	changedX := intent
	changedX.AbsoluteDestination = "/other/app"
	if _, _, err := fixture.service.ReplayGuidedDirectPlan(ctx, changedX); !errors.Is(err, ErrPlanIdempotencyConflict) {
		t.Fatal("same leaf with different parent accepted")
	}
	for _, other := range []*GuidedDatabaseTarget{nil, {NodeID: 3, Directory: s.Y.Directory, Resolve: y.Resolve}, {NodeID: 2, Directory: "/data/changed", Resolve: y.Resolve}} {
		intent.DatabaseTarget = other
		if _, _, err := fixture.service.ReplayGuidedDirectPlan(ctx, intent); !errors.Is(err, ErrPlanIdempotencyConflict) {
			t.Fatalf("redirected replay: %v", err)
		}
	}
	check := func() error { return db.Transaction(func(tx *gorm.DB) error { return BindSplitPlan(ctx, tx, plan) }) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Node{}).Where("id=?", s.Y.NodeID).Update("username", "changed").Error; err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil {
		t.Fatal("changed Y identity accepted")
	}
}

func TestGuidedSplitPreflightChecksOnlyAssignedApplicationCapacity(t *testing.T) {
	var input TargetPreflightInput
	input.ProbeRequest.RequiredBytes, input.ProbeRequest.RequiredInodes = 5000, 100
	facts := TargetRootProbeFacts{FreeBytes: 1010, FreeInodes: 11}
	external := PreflightExternalEvidence{ReservedBytes: 10, ReservedInodes: 1, proof: &preflightExternalEvidenceProof{production: true}}
	insufficient := func() (bool, bool) {
		reasons := observedPreflightReasons(input, facts, external)
		return slices.Contains(reasons, TargetPreflightInsufficientBytes), slices.Contains(reasons, TargetPreflightInsufficientInodes)
	}
	if bytes, inodes := insufficient(); !bytes || !inodes {
		t.Fatal("single target no longer checks whole point")
	}
	root := &external.proof.authority.binding.targetRoot
	root.splitBytes, root.splitInodes = 1000, 10
	if bytes, inodes := insufficient(); bytes || inodes {
		t.Fatal("database archive incorrectly charged to X")
	}
	facts.FreeBytes--
	facts.FreeInodes--
	if bytes, inodes := insufficient(); !bytes || !inodes {
		t.Fatal("registered reserves ignored")
	}
	if b, i := root.applicationRequirements(0, 0); b != 0 || i != 0 {
		t.Fatal("re-reserved completed allocation")
	}
}

func TestGuidedSplitBindingAndFrames(t *testing.T) {
	s, allocation := splitFixture9()
	id := strings.Repeat("1", 32)
	if !s.validPair() || !s.compatiblePlatforms() || recoverytarget.ValidateSplitPGImports(s.Plan.DatabaseServices, s.Clients, s.Imports) != nil {
		t.Fatal("valid pair rejected")
	}
	if err := s.validateFrames(id, allocation); err != nil {
		t.Fatal(err)
	}
	var req CreatePlanRequest
	req.Selection.SourceRevision.Immutable = nil
	primary := planIntentDigestForSplitTest(t, req, s)
	for _, mutate := range []func(*splitTarget){func(s *splitTarget) { s.Y.NodeID++ }, func(s *splitTarget) { s.Y.Directory = "/srv/other" }, func(s *splitTarget) { s.Y.CredentialRevision = "changed" }, func(s *splitTarget) { s.X.Network.Digest = strings.Repeat("9", 64) }, func(s *splitTarget) { s.Clients[0].Password = "changed" }, func(s *splitTarget) { s.AllocationDigest = strings.Repeat("9", 64) }, func(s *splitTarget) { s.Plan.DatabaseServices[0].Name = "other" }} {
		changed, _ := splitFixture9()
		mutate(changed)
		if planIntentDigestForSplitTest(t, req, changed) == primary {
			t.Fatal("changed evidence shared the same plan commitment")
		}
	}
	plan := model.BackupAssetRecoveryPlan{TargetNodeID: 1, DatabaseTargetNodeID: 2, SelectionDigest: s.SelectionDigest}
	start := GuidedStartRequest{Management: "compose", DatabaseScope: "database", LaunchManifestDigest: s.ManifestDigest}
	if !s.accepts(plan, start) {
		t.Fatal("exact launch rejected")
	}
	for _, scope := range []string{"", "cluster"} {
		start.DatabaseScope = scope
		if s.accepts(plan, start) {
			t.Fatal("scope downgraded")
		}
	}
	s.Y.Network.Engine = s.X.Network.Engine
	if s.validPair() {
		t.Fatal("same engine under different node IDs accepted")
	}
	s, _ = splitFixture9()
	s.Plan.ApplicationPlatforms = append(s.Plan.ApplicationPlatforms, "linux/arm64")
	if s.compatiblePlatforms() {
		t.Fatal("mixed architecture admitted")
	}
	s, _ = splitFixture9()
	s.Y.Network.Platform = "linux/arm64"
	if s.compatiblePlatforms() {
		t.Fatal("wrong database architecture admitted")
	}
}
func planIntentDigestForSplitTest(t *testing.T, req CreatePlanRequest, s *splitTarget) string {
	t.Helper()
	req.split = s
	req.Selection.SourceRevision.Immutable = &ImmutableSourceRevision{}
	return planIntentDigest(req)
}
func TestGuidedSplitHTTPDeadlineBeforeStaging(t *testing.T) {
	s, _ := splitFixture9()
	request := s.Y.request(strings.Repeat("1", 32))
	wire := guidedFrame(request, "pg_network")
	wire.DirectParent = nil
	short, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, parent := range []context.Context{context.Background(), short} {
		check := func(ctx context.Context) {
			deadline, ok := ctx.Deadline()
			if !ok || !deadline.After(time.Now()) || time.Until(deadline) > guidedCommandTimeout {
				t.Fatal("helper staging requires a live bounded request")
			}
			if upstream, ok := parent.Deadline(); ok && !deadline.Equal(upstream) {
				t.Fatal("caller deadline was extended")
			}
		}
		// Refuse the authorization before opening SSH, just as a revoked
		// credential should. The same deadline is passed into Stage and Run.
		_, err := runSplitRead(parent, guidedCredentialCandidate{}, s.Y, wire, func(ctx context.Context) error { check(ctx); return ErrRecoveryWorkerFenceLost })
		if !errors.Is(err, ErrRecoveryWorkerFenceLost) {
			t.Fatalf("read permit: %v", err)
		}
		transport := guidedTransport{open: func(ctx context.Context, _ GuidedDeliveryPermit, _ GuidedDeliveryRequest, _ recoveryhelpertransport.Frame, _ string) (guidedHelper, error) {
			check(ctx)
			return &guidedTestHelper{run: func(context.Context, recoverytarget.Request) (recoverytarget.Response, error) {
				return guidedTestResponse(recoverytarget.Ready), nil
			}}, nil
		}}
		permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error { return nil }}
		if err := transport.splitWorkspace(parent, permit, request, []byte("marker"), nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGuidedSplitNetworkEvidenceOnlyForNetworkProbe(t *testing.T) {
	s, _ := splitFixture9()
	request := s.X.request(strings.Repeat("1", 32))
	permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error { return nil }}
	for _, op := range []string{"pg_network", "inspect"} {
		wire := guidedFrame(request, op)
		if op == "pg_network" {
			wire.DirectParent = nil
		}
		frame, err := guidedPrepareFrame(wire)
		if err != nil {
			t.Fatal(err)
		}
		helper := &guidedTestHelper{run: func(context.Context, recoverytarget.Request) (recoverytarget.Response, error) {
			resp := guidedTestResponse(recoverytarget.Ready)
			resp.PGNetwork = &s.X.Network
			return resp, nil
		}}
		result, err := guidedRun(context.Background(), helper, permit, request, frame, wire)
		if op == "pg_network" {
			if err != nil || result.PGNetwork == nil || *result.PGNetwork != s.X.Network {
				t.Fatal("network proof not preserved")
			}
		} else if !errors.Is(err, ErrGuidedDeliveryUnknown) {
			t.Fatal("network payload accepted for ordinary inspection")
		}
	}
}

func TestGuidedSplitApprovedApplicationPorts(t *testing.T) {
	s, allocation := splitFixture9()
	pg := GuidedLaunchEffectReceipt{PGIdentities: []string{s.SelectionDigest}, PGContainers: []string{s.ManifestDigest}}
	id := strings.Repeat("1", 32)
	if cmd := s.applicationCommand(pg); cmd.ApplicationPorts != nil {
		t.Fatal("invented application port")
	}
	before := planIntentDigestForSplitTest(t, CreatePlanRequest{}, s)
	s.Plan.ApplicationPorts = []recoverylaunch.SplitPort{{Service: "app", HostIP: "127.0.0.1", HostPort: 18080, ContainerPort: 8080, Protocol: "tcp"}}
	approved := planIntentDigestForSplitTest(t, CreatePlanRequest{}, s)
	if approved == before || s.validateFrames(id, allocation) != nil {
		t.Fatal("application mappings not bound to a usable plan")
	}
	if s.verifyCommand(pg, pg.PGContainers).ApplicationPorts != nil || s.importCommand().ApplicationPorts != nil {
		t.Fatal("database action carried business mappings")
	}
	s.Plan.ApplicationPorts[0].HostPort++
	if planIntentDigestForSplitTest(t, CreatePlanRequest{}, s) == approved {
		t.Fatal("changed host port retained approval")
	}
	s.Plan.ApplicationPorts[0].HostPort = 0
	if s.validateFrames(id, allocation) == nil {
		t.Fatal("invalid compose_up mapping survived pre-write validation")
	}
}

// A non-existent root keeps Serve away from the engine. Unavailable is
// returned only after both strict frame decoding and typed validation pass.
func requireSplitRecheckWire(t *testing.T, wire recoverytarget.Request, expected []recoverytarget.LaunchPort) {
	t.Helper()
	cmd := wire.Launch
	if cmd == nil || cmd.Action != "recheck" || cmd.Ports == nil || !slices.Equal(*cmd.Ports, expected) || cmd.BridgeID != strings.Repeat("e", 64) || cmd.NetworkID != strings.Repeat("n", 25) {
		t.Fatal("incomplete authorized endpoint identity")
	}
	wire.Root = t.TempDir() + "/absent"
	if _, err := recoveryhelpertransport.Prepare(wire); err != nil {
		t.Fatal(err)
	}
	frame, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := recoverytarget.Serve(bytes.NewReader(frame), &out); err != nil {
		t.Fatal(err)
	}
	var result recoverytarget.Response
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Outcome != recoverytarget.Unavailable {
		t.Fatalf("target refused serialized recheck: %v %s", err, result.Outcome)
	}
}

func TestGuidedSplitManualRecheckWire(t *testing.T) {
	s, _ := splitFixture9()
	d, r := readinessFixture(t)
	d.LaunchManifestDigest = s.ManifestDigest
	ports := []recoverytarget.LaunchPort{{HostIP: "127.0.0.1", HostPort: 18080, ContainerPort: 8080, Protocol: "tcp"}, {HostIP: "127.0.0.1", HostPort: 18081, ContainerPort: 8081, Protocol: "tcp"}}
	r.DatabaseScope = "database"
	r.Split = &splitDeliveryReceipt{TargetDigest: s.digest(), NodeID: s.Y.NodeID, Directory: s.Y.Directory, NetworkID: s.X.Network.ID, Verified: true, Workspace: true, Marker: s.ManifestDigest, Inspection: r.Inspection, Payload: &GuidedPayloadReceipt{Identity: s.Y.Parent}, Publication: &GuidedPublicationReceipt{Identity: s.Y.Parent}, PublicationDigest: s.ManifestDigest}
	r.Database = &GuidedLaunchEffectReceipt{Effect: guidedImportEffect(r.IntentDigest, s.Imports), PGImported: []string{s.Imports[0].SHA256}, PGContainers: []string{s.ManifestDigest}, PGIdentities: []string{s.ManifestDigest}}
	r.Effects[0].SplitNetwork = s.X.Network.ID
	service := &r.Effects[0].ServicesEvidence[0]
	service.NetworkID = s.X.Network.ID
	service.BridgeID = strings.Repeat("e", 64)
	service.Metadata = &recoverytarget.LaunchServiceMetadata{Image: "web:1", Ports: ports, Mounts: []recoverytarget.LaunchMount{}}
	stored := readinessEncode(t, d, r)
	retained, err := readGuidedReceipts(stored)
	if err != nil {
		t.Fatal(err)
	}
	commands, err := guidedRecheckServices(stored, retained)
	if err != nil || len(commands) != 1 {
		t.Fatalf("receipt not recheckable: %v", err)
	}
	wire := guidedFrame(s.X.request(d.JobID), "recheck")
	wire.Expected = &retained.Inspection.Identity
	wire.ExpectedPublishedIdentity = &retained.Publication.Identity
	wire.Launch = &commands[0]
	wire.Launch.ManifestSHA256 = d.LaunchManifestDigest
	requireSplitRecheckWire(t, wire, ports)
}

func TestGuidedSplitDispatchAndIdentity(t *testing.T) {
	for _, tc := range []struct {
		mode   string
		events []string
	}{
		{"ok", []string{"describe", "pg_import", "pg_verify", "compose_up", "recheck"}},
		{"network_changed", []string{"describe"}},
		{"import_lost", []string{"describe", "pg_import"}},
		{"wrong_identity", []string{"describe", "pg_import", "pg_verify"}},
		{"login_failed", []string{"describe", "pg_import", "pg_verify"}},
		{"verify_commit_failed", []string{"describe", "pg_import", "pg_verify"}},
		{"changed_after_import", []string{"describe", "pg_import"}},
		{"changed_after_verify", []string{"describe", "pg_import", "pg_verify"}},
		{"changed_during_authority", []string{"describe", "pg_import", "pg_verify"}},
		{"verify_lost", []string{"describe", "pg_import", "pg_verify"}},
		{"verify_cleanup_unknown", []string{"describe", "pg_import", "pg_verify"}},
		{"not_ready", []string{"describe", "pg_import", "pg_verify"}},
		{"launch_lost", []string{"describe", "pg_import", "pg_verify", "compose_up"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			s, a := splitFixture9()
			approved := recoverylaunch.SplitPort{Service: "app", HostIP: "127.0.0.1", HostPort: 18080, ContainerPort: 8080, Protocol: "tcp"}
			s.Plan.ApplicationPorts = []recoverylaunch.SplitPort{approved}
			s.Plan.ApplicationBridgeServices = []string{"app"}
			ctx := context.Background()
			x := s.X.request(strings.Repeat("1", 32))
			x.DatabaseNodeID = 2
			x.Management = "compose"
			x.LaunchManifestDigest = s.ManifestDigest
			x.IntentDigest = s.digest()
			y := s.request(x)
			permit := func(req GuidedDeliveryRequest) GuidedDeliveryPermit {
				return GuidedDeliveryPermit{request: req, validate: func(context.Context) error { return nil }}
			}
			inspect := func(r GuidedDeliveryRequest) GuidedDeliveryInspection {
				return GuidedDeliveryInspection{Identity: recoverytarget.IdentitySet{Root: r.ExpectedParent, Parent: r.ExpectedParent}}
			}
			pub := GuidedPublicationReceipt{Identity: x.ExpectedParent, ItemCount: 2, LogicalBytes: 4}
			pgID, identity, appID := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
			l := &splitLaunch{x: x, y: y, target: s, allocation: a, inspection: inspect(y), publication: GuidedPublicationReceipt{Identity: y.ExpectedParent, ItemCount: 2, LogicalBytes: 12}, authorizeImport: permit(y)}
			var imported, verified, probing bool
			var changedDuringAuthority bool
			l.verifyTargets = func(_ context.Context, _ GuidedPublicationReceipt, ids []string) error {
				if imported != (len(ids) == 1) || imported && ids[0] != pgID {
					t.Fatal("wrong database identity for network proof")
				}
				if changedDuringAuthority || tc.mode == "network_changed" || tc.mode == "changed_after_import" && imported || tc.mode == "changed_after_verify" && verified {
					return ErrSplitTargetUnavailable
				}
				return nil
			}
			l.beginConnection = func(_ context.Context, r GuidedLaunchEffectReceipt) error {
				if !imported || probing || verified {
					t.Fatal("probe dispatched without import or replayed")
				}
				probing = true
				return nil
			}
			l.confirmConnection = func(_ context.Context, r GuidedLaunchEffectReceipt, ok bool) error {
				if !imported || r.PGIdentities[0] != identity {
					t.Fatal("unbound verification")
				}
				if tc.mode == "verify_commit_failed" {
					return errors.New("commit failed")
				}
				if !probing {
					t.Fatal("probe was not dispatched")
				}
				probing, verified = false, ok
				return nil
			}
			var events []string
			var pending GuidedLaunchEffectKind
			callbacks := GuidedLaunchCallbacks{split: l, pgImports: s.Imports, BeginEffect: func(_ context.Context, e GuidedLaunchEffect) error {
				if pending != "" || e.Kind == GuidedLaunchComposeUp && !verified {
					t.Fatal("unverified or overlapping dispatch")
				}
				pending = e.Kind
				return nil
			}, RecordReceipt: func(_ context.Context, r GuidedLaunchEffectReceipt) error {
				if r.Effect.Kind != pending {
					t.Fatal("receipt for wrong node")
				}
				pending = ""
				if r.Effect.Kind == guidedLaunchPGImport {
					imported = len(r.PGIdentities) == 1 && r.PGIdentities[0] == identity && r.PGContainers[0] == pgID
				} else if len(r.ServicesEvidence) != 1 || r.ServicesEvidence[0].ContainerID != appID || r.SplitNetwork != s.X.Network.ID {
					t.Fatal("application included a foreign service")
				}
				return nil
			}, BeginChecking: func(context.Context) (time.Time, error) { return time.Now().Add(time.Minute), nil }}
			transport := &guidedTransport{open: func(_ context.Context, _ GuidedDeliveryPermit, req GuidedDeliveryRequest, _ recoveryhelpertransport.Frame, _ string) (guidedHelper, error) {
				return &guidedTestHelper{run: func(_ context.Context, wire recoverytarget.Request) (recoverytarget.Response, error) {
					cmd := wire.Launch
					events = append(events, cmd.Action)
					if cmd.Action == "compose_up" {
						if req != x || len(cmd.ApplicationPorts) != 1 || cmd.ApplicationPorts[0] != approved {
							t.Fatal("lost frozen application mapping")
						}
					} else if cmd.ApplicationPorts != nil {
						t.Fatalf("%s received application mappings", cmd.Action)
					}
					resp := guidedTestResponse(recoverytarget.Ready)
					out := &recoverytarget.LaunchResult{Status: recoverydocker.OK}
					resp.Launch = out
					if cmd.Action == "pg_import" {
						if req != y || wire.Root != "/data" || wire.Items[1].Path != "db.dump" || len(cmd.PGSplit.Clients) != 1 || len(cmd.DatabaseServices) != 1 || pending != guidedLaunchPGImport {
							t.Fatal("database routed to application or missing dispatch")
						}
						if tc.mode == "import_lost" {
							return recoverytarget.Response{}, errors.New("connection lost")
						}
						out.PGImported = []string{s.Imports[0].SHA256}
						out.PGContainers = []string{pgID}
						out.PGIdentities = []string{identity}
						return resp, nil
					}
					if req != x || cmd.PGSplit != nil && cmd.PGSplit.Clients != nil || cmd.DatabaseServices != nil || len(wire.Items) > 0 && wire.Items[1].Path != "compose.yml" {
						t.Fatal("database material leaked to application")
					}
					switch cmd.Action {
					case "describe":
						out.Services = []string{"app"}
					case "pg_verify":
						if !probing {
							t.Fatal("unrecorded probe")
						}
						if tc.mode == "verify_lost" {
							return recoverytarget.Response{}, errors.New("probe disconnected")
						}
						if tc.mode == "verify_cleanup_unknown" {
							return guidedTestResponse(recoverytarget.Unknown), nil
						}
						if tc.mode == "not_ready" {
							out.Status = recoverydocker.NotReady
							return resp, nil
						}
						if !imported || cmd.PGSplit.Identities[0] != identity {
							t.Fatal("verified before import")
						}
						out.Ready = true
						out.PGIdentities = []string{identity}
						if tc.mode == "wrong_identity" {
							out.PGIdentities[0] = appID
						}
						if tc.mode == "login_failed" {
							out.Status = recoverydocker.Rejected
							out.Ready = false
							out.PGIdentities = nil
						}
					case "compose_up":
						if !verified || pending != GuidedLaunchComposeUp || cmd.PGContainers[0] != pgID || cmd.PGSplit.Identities[0] != identity {
							t.Fatal("application launched before durable verification")
						}
						if tc.mode == "launch_lost" {
							return recoverytarget.Response{}, errors.New("lost")
						}
						out.ProjectName = "xirang-" + x.JobID
						out.ServicesEvidence = []recoverytarget.LaunchServiceEvidence{{Service: "app", ContainerID: appID, NetworkID: s.X.Network.ID, BridgeID: strings.Repeat("e", 64), ImageID: "sha256:" + s.ManifestDigest, Started: new(true), Metadata: &recoverytarget.LaunchServiceMetadata{Image: "web:1", Mounts: []recoverytarget.LaunchMount{}, Ports: []recoverytarget.LaunchPort{{HostIP: approved.HostIP, HostPort: approved.HostPort, ContainerPort: approved.ContainerPort, Protocol: approved.Protocol}}}}}
					case "recheck":
						requireSplitRecheckWire(t, wire, []recoverytarget.LaunchPort{{HostIP: approved.HostIP, HostPort: approved.HostPort, ContainerPort: approved.ContainerPort, Protocol: approved.Protocol}})
						out.Status = recoverydocker.Running
						out.ObjectID = appID
						out.Ready = true
					default:
						t.Fatal(cmd.Action)
					}
					return resp, nil
				}}, nil
			}}
			applicationPermit := permit(x)
			if tc.mode == "changed_during_authority" {
				applicationPermit.validate = func(context.Context) error {
					if pending == GuidedLaunchComposeUp {
						changedDuringAuthority = true
					}
					return nil
				}
			}
			outcome, err := transport.Launch(ctx, applicationPermit, x, inspect(x), pub, a.Application, callbacks)
			if tc.mode == "changed_during_authority" && (!changedDuringAuthority || !errors.Is(err, GuidedDeliveryFailure{Code: "unavailable"})) {
				t.Fatalf("did not stop before SSH dispatch: %v", err)
			}
			if !slices.Equal(tc.events, events) {
				t.Fatalf("events %v err=%v", events, err)
			}
			if tc.mode == "ok" {
				if err != nil || len(outcome.Services) != 1 || !outcome.Services[0].Ready {
					t.Fatalf("failed readiness: %v", err)
				}
			} else if err == nil {
				t.Fatal("unconfirmed result accepted")
			}
			uncertain := tc.mode == "verify_lost" || tc.mode == "verify_cleanup_unknown" || tc.mode == "verify_commit_failed" || tc.mode == "wrong_identity"
			if probing != uncertain || uncertain && !errors.Is(err, ErrGuidedDeliveryUnknown) {
				t.Fatalf("pending probe=%t err=%v", probing, err)
			}
			if (tc.mode == "launch_lost" || tc.mode == "import_lost") && (!errors.Is(err, ErrGuidedDeliveryUnknown) || pending == "") {
				t.Fatal("lost reply cleared pending dispatch")
			}
		})
	}
}
func TestGuidedSplitUnknownAndPartialSuccess(t *testing.T) {
	s, _ := splitFixture9()
	r := guidedReceipts{Version: 1, Management: "compose", DatabaseScope: "database", IntentDigest: s.digest(), Split: &splitDeliveryReceipt{Directory: s.Y.Directory, NodeID: s.Y.NodeID, TargetDigest: s.digest(), NetworkID: s.Y.Network.ID}}
	d := model.BackupAssetRecoveryDelivery{Phase: "failed", IntentDigest: r.IntentDigest}
	for _, op := range []string{"workspace", "prepare", "publish", "cleanup", s.ManifestDigest} {
		if err := r.Split.begin(op, s.SelectionDigest); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(r.Split.begin(op, s.SelectionDigest), ErrGuidedDeliveryUnknown) || r.Split.finish(op, s.ManifestDigest) == nil {
			t.Fatal("accepted replay or foreign fence")
		}
		stored := readinessEncode(t, d, r)
		unknown, known := GuidedReceiptDispatchUnknown(stored)
		if !unknown || !known || GuidedReceiptSummary(stored).DatabasePhase != "unknown" {
			t.Fatal("lost outstanding database dispatch")
		}
		if err := r.Split.finish(op, s.SelectionDigest); err != nil {
			t.Fatal(err)
		}
	}
	r.Split.Marker = s.ManifestDigest
	r.Split.Workspace = true
	r.Split.Inspection = &GuidedDeliveryInspection{}
	r.Split.Payload = &GuidedPayloadReceipt{Identity: s.Y.Parent}
	r.Split.Publication = &GuidedPublicationReceipt{Identity: s.Y.Parent}
	r.Split.PublicationDigest = s.ManifestDigest
	r.Publication = &GuidedPublicationReceipt{Identity: s.X.Parent}
	d.PublishedAt = new(time.Now())
	d.PublicationEvidenceDigest = s.ManifestDigest
	r.Database = &GuidedLaunchEffectReceipt{Effect: guidedImportEffect(r.IntentDigest, s.Imports), PGIdentities: []string{s.ManifestDigest}, PGImported: []string{s.Imports[0].SHA256}, PGContainers: []string{s.ManifestDigest}}
	facts := GuidedReceiptSummary(readinessEncode(t, d, r))
	if facts == nil || facts.DatabasePhase != "succeeded" || !facts.DatabaseFilesPublished || facts.DatabaseConnectionVerified || facts.DatabaseStatus != "imported" || facts.AppStarted == nil || *facts.AppStarted {
		t.Fatalf("lost confirmed partial success: %+v", facts)
	}
	r.Split.Cleaned = true
	if err := r.beginSplitProbe("starting", *r.Database, s.SelectionDigest); err != nil {
		t.Fatal(err)
	}
	// Cancellation or a process restart cannot erase the outstanding probe.
	d.Phase, d.FailureCode = "unknown", "dispatch_unknown"
	persisted := readinessEncode(t, d, r)
	if unknown, known := GuidedReceiptDispatchUnknown(persisted); !unknown || !known {
		t.Fatal("pending login probe lost")
	}
	reloaded, err := readGuidedReceipts(persisted)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(reloaded.beginSplitProbe("starting", *r.Database, s.SelectionDigest), ErrGuidedDeliveryUnknown) {
		t.Fatal("replayed unknown probe")
	}
	facts = GuidedReceiptSummary(persisted)
	if facts.DatabaseStatus != "imported" || facts.DatabaseConnectionVerified || facts.AppStarted == nil || *facts.AppStarted {
		t.Fatal("probe confused with application dispatch")
	}
	if r.Split.finish("pg_verify", s.ManifestDigest) == nil {
		t.Fatal("foreign probe settlement")
	}
	if err := r.Split.finish("pg_verify", s.SelectionDigest); err != nil {
		t.Fatal(err)
	}
	r.PendingEffect = &GuidedLaunchEffect{Kind: GuidedLaunchComposeUp}
	if validGuidedDatabaseState(r) {
		t.Fatal("start without connection proof")
	}
	r.Split.Verified = true
	if facts := GuidedReceiptSummary(readinessEncode(t, d, r)); facts == nil || facts.AppStarted != nil || facts.DatabaseStatus != "imported" {
		t.Fatal("unknown compose dispatch projected as a refusal")
	}
}
