//go:build linux && followup_acceptance

package runtime

import (
	"context"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"os"
	"path/filepath"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	rt "xirang/backend/internal/backupasset/recoverytarget"
	repo "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/config"
	"xirang/backend/internal/database"
	"xirang/backend/internal/model"
	"xirang/backend/internal/repository"
	"xirang/backend/internal/settings"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
)

type followupApplicationFixture struct {
	db        *gorm.DB
	node      model.Node
	owner     uint
	keys      *backupasset.Keyring
	runtime   *Runtime
	publisher *repo.PublicationService
	manager   *task.Manager
}

func newFollowupApplication(t *testing.T, node model.Node) *followupApplicationFixture {
	t.Helper()
	ctx := t.Context()
	db, err := database.OpenQuiet(config.Config{DBType: "sqlite", SQLitePath: filepath.Join(t.TempDir(), "followup.db")})
	mustFollowup(t, err)
	pool, err := db.DB()
	mustFollowup(t, err)
	t.Cleanup(func() { pool.Close() })
	mustFollowup(t, database.RunMigrations(db, "sqlite"))
	owner := model.User{Username: "fixture", Role: "admin", PasswordHash: "disabled"}
	mustFollowup(t, db.Create(&owner).Error)
	mustFollowup(t, db.Create(&node).Error)
	keys := backupasset.NewKeyring(db, time.Now)
	t.Setenv("BACKUP_ASSETS_ENABLED", "true")
	foundation := backupasset.NewFoundationService(settings.NewService(db))
	history, err := repo.NewManagedHistoryResolver(repo.ManagedHistoryResolverDependencies{DB: db})
	mustFollowup(t, err)
	admission, err := NewAdmissionController(AdmissionControllerDependencies{Foundation: foundation, History: history})
	mustFollowup(t, err)
	mustFollowup(t, admission.InitializeManaged(ctx))
	lease, err := backupasset.NewLeaseService(db, time.Now, backupasset.LeaseConfig{Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: time.Hour})
	mustFollowup(t, err)
	strategy, err := provider.NewLocalRsyncTreePublicationStrategy(time.Now)
	mustFollowup(t, err)
	limits, err := provider.NewMetadataOperationLimits(time.Minute, 64<<20)
	mustFollowup(t, err)
	adapter, err := provider.NewRsyncAdapter(provider.NewCursorCodec(keys, time.Now, time.Minute), limits, 200, time.Now)
	mustFollowup(t, err)
	registry := provider.NewRegistry()
	mustFollowup(t, registry.Register(backupasset.ProviderRsync, provider.Registration{Prober: adapter, PublicationStrategy: strategy, CatalogReader: adapter}))
	writer, err := backupasset.NewAuditWriterWithConfigSource(db, keys, time.Now, foundation.AuditConfig)
	mustFollowup(t, err)
	audit := repo.NewAssetAuditSink(writer)
	publisher, err := repo.NewPublicationService(repo.PublicationDependencies{DB: db, Foundation: foundation, Registry: registry, Keyring: keys, Lease: lease, History: history, Admission: admission, Audit: audit, Metrics: publication.NoopMetrics{}, Now: time.Now})
	mustFollowup(t, err)
	service, err := repo.NewService(repo.Dependencies{DB: db, Foundation: foundation, Registry: registry, Keyring: keys, History: history, Admission: admission, Audit: audit, Publication: publisher, Now: time.Now})
	mustFollowup(t, err)
	manager := task.NewManager(db, executor.NewFactoryWithPublicationStrategies("rsync", nil, strategy), nil, nil, nil, nil, 2, 2)
	manager.SetPublicationCoordinator(publisher)
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := manager.Shutdown(stop); err != nil {
			t.Error(err)
		}
	})
	return &followupApplicationFixture{db: db, node: node, owner: owner.ID, keys: keys, runtime: &Runtime{contentAuthorizer: &runtimeContentAuthorizer{db: db}, repository: service}, publisher: publisher, manager: manager}
}

// Use the actual target responses to enter the same scope/probe/transaction
// path as the HTTP handler. This fixture does not mint a user session or grant.
func (f *followupApplicationFixture) migrate(t *testing.T, original model.Task, entries []provider.RsyncComposedEntry, request rt.Request, pg, app *rt.LaunchResult) model.Task {
	t.Helper()
	ctx := t.Context()
	dir := filepath.Join(request.Root, request.Name)
	delivery := GuidedRecoveryDeliveryView{JobID: request.JobID, DatabaseStatus: "imported", ProjectName: app.ProjectName, StartRequested: true, AppStarted: new(true), Management: "compose", FilesPublished: true}
	var previews []guidedPreviewService
	for _, svc := range app.ServicesEvidence {
		delivery.Services = append(delivery.Services, GuidedRecoveryServiceView{Name: svc.Service, ContainerID: svc.ContainerID})
		previews = append(previews, guidedPreviewService{name: svc.Service})
	}
	evidence, err := bindFollowupServices(delivery, dir, recovery.GuidedLaunchEffectReceipt{Effect: recovery.GuidedLaunchEffect{Kind: recovery.GuidedLaunchComposeUp}, ProjectName: app.ProjectName, ServicesEvidence: app.ServicesEvidence}, &recovery.GuidedLaunchEffectReceipt{PGImported: pg.PGImported, PGContainers: pg.PGContainers})
	mustFollowup(t, err)
	source := task.RecoveryFollowupSource{JobID: request.JobID, RequesterID: f.owner, TaskID: original.ID, NodeID: f.node.ID, Directory: dir, WholePoint: true, Evidence: evidence, MatchesNode: func(n model.Node) bool {
		return n.ID == f.node.ID && n.Host == f.node.Host && n.Port == f.node.Port && n.Username == f.node.Username
	}}
	scope, err := rebuildScope(original.BackupSourcesJSON, source, *entries[0].Inventory, entries, delivery, previews)
	mustFollowup(t, err)
	if err := f.runtime.bindFollowupCredentials(ctx, &scope); !errors.Is(err, task.ErrFollowupScope) {
		t.Fatal("source credential incorrectly used for new database")
	}
	targetName := recoverylaunch.ComposeContainerName(app.ProjectName, recoverylaunch.ComposeService{Name: "db"})
	targetCred := model.AppCredential{Name: "target", Type: "docker-postgres", Config: fmt.Sprintf(`{"container_name":"%s","user":"writer"}`, targetName)}
	mustFollowup(t, f.db.Create(&targetCred).Error)
	duplicate := model.AppCredential{Name: "ambiguous", Type: targetCred.Type, Config: fmt.Sprintf(`{"container_name":"%s","user":"writer"}`, targetName)}
	mustFollowup(t, f.db.Create(&duplicate).Error)
	if err := f.runtime.bindFollowupCredentials(ctx, &scope); !errors.Is(err, task.ErrFollowupScope) {
		t.Fatal("ambiguous target credential accepted")
	}
	mustFollowup(t, f.db.Delete(&duplicate).Error)
	mustFollowup(t, f.runtime.bindFollowupCredentials(ctx, &scope))
	source.Evidence.PGCredentials = scope.pgContainers
	source.MappedSources, err = backupsource.Encode(scope.config)
	mustFollowup(t, err)
	source.VerifySources = func(c context.Context) (map[uint]time.Time, error) { return f.runtime.probeFollowup(c, source, scope) }
	source.Activate = func(id uint, rev string) error {
		return f.runtime.repository.ActivateComposedBackup(ctx, id, rev, repo.RequestContext{})
	}
	grant := func(c context.Context, r repository.TaskRepository, id uint) error {
		return repo.SetAutoLinkGrantTx(c, r.(interface{ TransactionDB() *gorm.DB }).TransactionDB(), id, f.owner)
	}
	apply := func() (task.RecoveryFollowupView, error) {
		return task.ApplyRecoveryFollowup(ctx, f.db, f.manager, source, "migrate", task.TaskRevision(original), grant)
	}
	oldID := source.Evidence.ServiceIDs["web"]
	source.Evidence.ServiceIDs["web"] = source.Evidence.ServiceIDs["db"]
	if _, err := apply(); !errors.Is(err, task.ErrFollowupScope) {
		t.Fatalf("substituted application accepted: %v", err)
	}
	source.Evidence.ServiceIDs["web"] = oldID
	if os.Getenv("XIRANG_FOLLOWUP_CHILD") == "nginx" {
		digest := source.Evidence.ServiceRepositoryDigests["proxy"]
		delete(source.Evidence.ServiceRepositoryDigests, "proxy")
		if _, err := apply(); !errors.Is(err, task.ErrFollowupScope) {
			t.Fatalf("missing auxiliary provenance accepted: %v", err)
		}
		source.Evidence.ServiceRepositoryDigests["proxy"] = digest
		image := source.Evidence.ServiceImages["proxy"]
		source.Evidence.ServiceImages["proxy"] = source.Evidence.ServiceImages["web"]
		if _, err := apply(); !errors.Is(err, task.ErrFollowupScope) {
			t.Fatalf("replacement image accepted: %v", err)
		}
		source.Evidence.ServiceImages["proxy"] = image
		t.Log("migration rejected missing repository evidence and replacement image identity")
	}
	if os.Getenv("XIRANG_FOLLOWUP_CHILD") == "empty-bind" {
		unexpected := filepath.Join(dir, "store/data/unexpected")
		mustFollowup(t, os.WriteFile(unexpected, []byte("new unmanaged data"), 0600))
		if _, err := apply(); !errors.Is(err, task.ErrFollowupScope) {
			t.Fatalf("nonempty historical PG bind accepted: %v", err)
		}
		mustFollowup(t, os.Remove(unexpected))
		t.Log("nonempty historical PG bind correctly refused")
	}
	var current model.Task
	mustFollowup(t, f.db.First(&current, original.ID).Error)
	if !current.Enabled || current.CronSpec != original.CronSpec || current.BackupSourcesJSON != original.BackupSourcesJSON {
		t.Fatal("rejected migration changed old task")
	}
	t.Log("rejected missing or ambiguous target credential and substituted container; original schedule preserved")
	view, err := apply()
	if errors.Is(err, task.ErrFollowupScope) {
		var target model.Node
		mustFollowup(t, f.db.First(&target, source.NodeID).Error)
		probes := executor.ProbeComposedSourcesWithNodes(executor.WithRecoverySourceEvidence(ctx, evidence), model.Task{NodeID: source.NodeID, Node: target, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: source.MappedSources}, func(_ context.Context, id uint) (model.AppCredential, error) { return oldCredential(f, id) }, func(context.Context, uint) (model.Node, error) { return target, nil })
		for _, p := range probes {
			t.Logf("probe %s: %s %s", p.ID, p.Status, p.Code)
			if p.Compose != nil {
				t.Logf("ready=%v missing=%v configs=%d live=%d retired=%d services=%d", p.Compose.Ready, p.Compose.Missing, len(p.Compose.ConfigPaths), len(p.Compose.RecoveryVolumeKeys()), len(p.Compose.RecoveryRetiredPGVolumeKeys()), len(p.Compose.RecoveryServiceIDs()))
			}
		}
	}
	mustFollowup(t, err)
	var next model.Task
	mustFollowup(t, f.db.First(&next, view.TaskID).Error)
	mustFollowup(t, f.db.First(&current, original.ID).Error)
	if current.Enabled || current.CronSpec != "" || current.BackupSourcesJSON != original.BackupSourcesJSON || next.CronSpec != original.CronSpec || !next.Enabled || next.BackupSourcesJSON != source.MappedSources {
		t.Fatal("schedule ownership or mapped scope lost")
	}
	var refs []uint
	mustFollowup(t, f.db.Table("task_backup_source_credentials").Where("task_id = ?", next.ID).Pluck("credential_id", &refs).Error)
	if len(refs) != 1 || refs[0] != targetCred.ID {
		t.Fatal("target credential reference missing")
	}
	t.Log("successor activated with real repository, original disabled and new credential bound")
	return next
}

func (f *followupApplicationFixture) capture(t *testing.T, next model.Task) (string, []provider.RsyncComposedEntry) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	run, err := f.manager.TriggerManualBackup(ctx, next.ID, f.owner, "admin")
	mustFollowup(t, err)
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		var row model.TaskRun
		mustFollowup(t, f.db.First(&row, run).Error)
		if row.FinishedAt != nil {
			if row.Status != model.TaskRunStatusSuccess {
				t.Fatalf("successor capture: %s %s", row.Status, row.LastError)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
	var point model.RecoveryPoint
	mustFollowup(t, f.db.Where("producing_task_run_id = ?", run).First(&point).Error)
	result, err := f.publisher.ProcessPoint(ctx, point.ID)
	mustFollowup(t, err)
	if result.State != backupasset.RecoveryPointCommitted {
		t.Fatalf("publication %s", result.State)
	}
	mustFollowup(t, f.db.First(&point, "id = ?", point.ID).Error)
	return filepath.Join(next.RsyncTarget, "points", point.ID, "tree"), followupSelection(t, f.runtime.repository, f.db, f.keys, point, f.owner)
}
