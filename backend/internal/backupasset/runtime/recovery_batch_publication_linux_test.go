//go:build linux && followup_acceptance

package runtime

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	rt "xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

// Adapted from repository/recovery_application_acceptance_linux_test.go for
// the successor runtime. Keep the target transport and inventory checks real.
func followupSelection(t *testing.T, service *repository.Service, db *gorm.DB, keys *backupasset.Keyring, point model.RecoveryPoint, ownerID uint) []provider.RsyncComposedEntry {
	t.Helper()
	ctx := t.Context()
	if _, err := keys.Ensure(ctx, backupasset.KeyDomainEntryIdentity); err != nil {
		t.Fatal(err)
	}
	lease, err := backupasset.NewLeaseService(db, time.Now, backupasset.LeaseConfig{Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	indexer, err := catalog.NewIndexer(catalog.IndexerDependencies{DB: db, Factory: service, Lease: lease, IdentityKeys: keys, Now: time.Now, Config: catalog.IndexerConfig{BatchSize: 100, BuildTimeout: time.Minute, MaxEntries: 100, HeartbeatInterval: time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	gen, err := indexer.Build(ctx, catalog.BuildRequest{RepositoryID: point.RepositoryID, RecoveryPointID: point.ID})
	if err != nil {
		t.Fatalf("offline catalog: %v", err)
	}
	ownership, err := catalog.NewOwnership(db)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := catalog.NewService(catalog.ServiceDependencies{DB: db, Ownership: ownership, Cursor: catalog.NewCursorCodec(keys, time.Now, time.Minute), IdentityKeys: keys, Now: time.Now, ReconcileInterval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	page, err := reader.ListEntries(ctx, point.ID, catalog.AuthorizationScope{Role: "admin", UserID: ownerID}, catalog.EntryListRequest{CatalogGenerationID: gen.ID, Limit: 100})
	if err != nil || page.NextCursor != "" {
		t.Fatalf("whole point catalog: %v", err)
	}
	roots := make([]backupasset.AssetRef, 0, len(page.Items))
	for _, entry := range page.Items {
		roots = append(roots, backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: entry.EntryID})
	}
	validator, err := recovery.NewSourceValidator(db)
	if err != nil {
		t.Fatal(err)
	}
	sel, err := validator.FreezeSelection(ctx, recovery.SourceSelectionRequest{RepositoryID: point.RepositoryID, RecoveryPointID: point.ID, CatalogGenerationID: gen.ID, AssetRefs: roots, MaxItems: 100, TargetMode: recovery.TargetModeIsolated})
	if err != nil {
		t.Fatalf("freeze whole point: %v", err)
	}
	refs := sel.AssetRefs
	shapes, err := service.ResolveRsyncComposedSelection(ctx, provider.RsyncComposedSelectionRequest{RequesterID: ownerID, RepositoryID: point.RepositoryID, RecoveryPointID: point.ID, CatalogGenerationID: gen.ID, SelectionDigest: sel.SelectionDigest, SourceRevisionDigest: sel.SourceRevisionDigest, ManifestDigest: point.ManifestDigest, AssetRefs: refs})
	if err != nil {
		t.Fatalf("authenticated selection: %v", err)
	}
	if _, err := recovery.ValidateComposedRecoveryEntries(shapes, refs); err != nil {
		t.Fatalf("plan entries: %v", err)
	}
	if len(shapes) == 0 || shapes[0].Inventory == nil || shapes[0].Inventory.Version != 2 || len(shapes[0].Inventory.Sources) != 4 {
		t.Fatal("incomplete v2 inventory")
	}
	for _, s := range shapes[0].Inventory.Sources {
		if !s.Verified || s.StartedAt == nil || s.StartedAt.After(s.CapturedAt) {
			t.Fatal("invalid capture window")
		}
	}
	if int64(len(shapes)) != int64(point.EntryCount) {
		t.Fatalf("incomplete frozen point: %d of %d", len(shapes), point.EntryCount)
	}
	slices.SortFunc(shapes, func(a, b provider.RsyncComposedEntry) int { return strings.Compare(a.RelativePath, b.RelativePath) })
	return shapes
}

func followupTargetRequest(t *testing.T, req rt.Request) rt.Response {
	t.Helper()
	frame, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := rt.Serve(bytes.NewReader(frame), &out); err != nil {
		t.Fatal(err)
	}
	var result rt.Response
	if json.Unmarshal(out.Bytes(), &result) != nil {
		t.Fatal("invalid target frame")
	}
	return result
}

func followupPublication(t *testing.T, job, tree string, shapes []provider.RsyncComposedEntry) rt.Request {
	t.Helper()
	req := rt.Request{Version: rt.SchemaVersion, JobID: job, Operation: "inspect", Root: t.TempDir(), Name: "restored"}
	seen := followupTargetRequest(t, req)
	if seen.Outcome != rt.Ready || seen.Identity == nil {
		t.Fatal("target inspection failed")
	}
	req.DirectParent = &seen.Identity.Parent
	req.Operation = "create_workspace"
	req.WorkspaceMarker = []byte(rand.Text())
	if got := followupTargetRequest(t, req); got.Outcome != rt.Ready {
		t.Fatalf("workspace: %s", got.Outcome)
	}
	req.ExpectedWorkspaceMarkerSHA256 = fmt.Sprintf("%x", sha256.Sum256(req.WorkspaceMarker))
	req.WorkspaceMarker = nil
	req.Operation, req.Expected = "prepare", seen.Identity
	prepared := followupTargetRequest(t, req)
	if prepared.Outcome != rt.Prepared || prepared.PayloadIdentity == nil {
		t.Fatalf("prepare: %s", prepared.Outcome)
	}
	stage := filepath.Join(req.Root, ".xirang-guided-jobs", job, "payload")
	req.Operation, req.ExpectedPayloadIdentity = "publish", prepared.PayloadIdentity
	req.Items = []rt.Item{{Type: "directory"}}
	var entries []recoverylaunch.Entry
	for _, s := range shapes {
		item := rt.Item{Path: s.RelativePath, Mode: s.Mode, UID: s.UID, GID: s.GID, MtimeNS: s.MtimeNS, HardlinkGroup: s.HardlinkGroup, SealedConfig: s.SealedConfig}
		dst := filepath.Join(stage, item.Path)
		switch s.Type {
		case backupasset.CatalogEntryDirectory:
			item.Type = "directory"
			if err := os.Mkdir(dst, 0700); err != nil {
				t.Fatal(err)
			}
			entries = append(entries, recoverylaunch.Entry{Path: item.Path, Type: recoverylaunch.Directory})
		case backupasset.CatalogEntryFile:
			item.Type, item.SHA256, item.Size = "regular", s.ContentDigest, uint64(s.Size)
			in, err := os.Open(filepath.Join(tree, item.Path))
			if err != nil {
				t.Fatal(err)
			}
			out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				_ = in.Close()
				t.Fatal(err)
			}
			n, copyErr := io.Copy(out, in)
			closeIn, closeOut := in.Close(), out.Close()
			if copyErr != nil || closeIn != nil || closeOut != nil || n != s.Size {
				t.Fatal("incomplete staged entry")
			}
			entries = append(entries, recoverylaunch.Entry{Path: item.Path, Type: recoverylaunch.RegularFile})
		default:
			t.Fatal("unexpected entry type")
		}
		req.Items = append(req.Items, item)
	}
	preview, spec, err := recoverylaunch.CompileProjects(entries, func(name string) ([]byte, error) {
		data, err := os.ReadFile(filepath.Join(tree, name))
		if err != nil {
			return nil, err
		}
		if recoverylaunch.IsManifest(name) {
			return backupsource.OpenSealedConfig(name, data)
		}
		return data, nil
	})
	if err != nil || preview.Status != recoverylaunch.Supported || spec == nil || len(spec.Manifests) != 2 {
		t.Fatal("cross-project preview rejected")
	}
	for _, service := range spec.Services {
		if service.Copy == nil || service.Copy.Archive == "" {
			t.Fatal("missing authenticated image copy")
		}
	}
	if err := rt.PrepareConfigPublication(&req); err != nil {
		t.Fatal(err)
	}
	published := followupTargetRequest(t, req)
	if published.Outcome != rt.Published || published.PublishedIdentity == nil {
		t.Fatalf("publish: %s", published.Outcome)
	}
	req.Items, err = rt.PrepareConfigLaunch(req.Items)
	if err != nil {
		t.Fatal(err)
	}
	req.Operation, req.ExpectedPublishedIdentity = "launch", published.PublishedIdentity
	req.ExpectedPayloadIdentity, req.ExpectedWorkspaceMarkerSHA256, req.Configs = nil, "", nil
	req.Launch = &rt.LaunchCommand{Action: "pg_import", ManifestSHA256: preview.ManifestSHA256}
	return req
}
