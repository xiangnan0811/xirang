//go:build linux

package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp/totp"
	"gorm.io/gorm"
	"xirang/backend/internal/alerting"
	"xirang/backend/internal/api/handlers"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/repository"
	backupruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/config"
	"xirang/backend/internal/database"
	"xirang/backend/internal/model"
	gormrepo "xirang/backend/internal/repository/gorm"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/scheduler"
	"xirang/backend/internal/task/testutil"
)

func coreCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func coreID() string { var n [16]byte; rand.Read(n[:]); return hex.EncodeToString(n[:]) }

type coreAcceptance struct {
	t                 *testing.T
	db                *gorm.DB
	admin             model.User
	token             string
	factor            string
	runtime           *backupruntime.Runtime
	router            *gin.Engine
	root              string
	running           bool
	manager           *task.Manager
	cron              *scheduler.CronScheduler
	next              model.Node
	appImage, pgImage string
	backups           map[string][]byte
	split             *splitFixture
}

func (c *coreAcceptance) docker(input string, args ...string) string {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/docker", append([]string{"--host=unix:///run/docker.sock"}, args...)...)
	cmd.Env = []string{"HOME=" + c.root + "/home", "PATH=/usr/bin:/bin", "DOCKER_CONFIG=" + c.root + "/home"}
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		c.t.Fatalf("docker %s: %v", args[0], err)
	}
	return strings.TrimSpace(string(out))
}
func (c *coreAcceptance) wait(stage string, ready func() bool) {
	c.t.Helper()
	limit := 10 * time.Minute
	if c.split != nil {
		limit = 45 * time.Minute
	}
	ctx, cancel := context.WithTimeout(c.t.Context(), limit)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			c.t.Fatalf("deadline at %s", stage)
		case <-ticker.C:
		}
	}
	c.t.Log(stage)
}
func (c *coreAcceptance) post(route, key, proof string, payload any, out any) int {
	c.t.Helper()
	data, err := json.Marshal(payload)
	coreCheck(c.t, err)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/"+route, bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	if proof != "" {
		r.Header.Set(handlers.StepUpHeaderName, proof)
	}
	w := httptest.NewRecorder()
	started := time.Now()
	c.router.ServeHTTP(w, r)
	var body struct {
		Data json.RawMessage `json:"data"`
	}
	coreCheck(c.t, json.Unmarshal(w.Body.Bytes(), &body))
	if w.Code >= 300 {
		var failure struct {
			Reason struct {
				Code string `json:"code"`
			} `json:"reason"`
		}
		_ = json.Unmarshal(body.Data, &failure)
		if c.split != nil {
			var plans, bindings int64
			coreCheck(c.t, c.db.Model(&model.BackupAssetRecoveryPlan{}).Count(&plans).Error)
			coreCheck(c.t, c.db.Model(&model.BackupAssetRecoverySplitTarget{}).Count(&bindings).Error)
			c.t.Logf("split request elapsed=%s persisted plans=%d bindings=%d", time.Since(started), plans, bindings)
		}
		c.t.Fatalf("%s HTTP %d code=%s", route, w.Code, failure.Reason.Code)
	}
	if out != nil {
		coreCheck(c.t, json.Unmarshal(body.Data, out))
	}
	return w.Code
}

// Only the offline test definition is provisioned at startup. Scan rows,
// attempts, grants and encrypted artifacts must all be produced by Core.
func newAcceptanceCore(t *testing.T, root string) *coreAcceptance {
	c := &coreAcceptance{root: root, t: t}
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", coreID()+coreID())
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	gin.SetMode(gin.TestMode)
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "true")
	t.Setenv("SSH_KNOWN_HOSTS_PATH", filepath.Join(root, "known_hosts"))
	t.Setenv("BACKUP_ASSETS_CONTENT_CACHE_ENABLED", "false")
	t.Setenv("BACKUP_ASSETS_EXPORT_ROOT", filepath.Join(root, "export"))
	t.Setenv("BACKUP_ASSETS_ENABLED", "true")
	// The default 15-minute reconciliation exceeds this fixture's wait bound.
	t.Setenv("BACKUP_ASSETS_REPOSITORY_RECONCILE_INTERVAL", "1m")
	db, err := database.OpenQuiet(config.Config{DBType: "sqlite", SQLitePath: filepath.Join(root, "core.sqlite")})
	coreCheck(t, err)
	c.db = db
	pool, err := db.DB()
	coreCheck(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	coreCheck(t, database.RunMigrations(db, "sqlite"))
	s := settings.NewService(db)
	jwt := auth.NewJWTManager(coreID()+coreID(), 2*time.Hour)
	jwt.SetDB(db)
	factor, err := auth.GenerateTOTPSecret("isolated", "fixture")
	coreCheck(t, err)
	c.admin = model.User{Username: "fixture", Role: "admin", Onboarded: true, PasswordHash: "disabled", TokenVersion: 1, TOTPEnabled: true, TOTPSecret: factor.Secret()}
	c.factor = factor.Secret()
	coreCheck(t, db.Create(&c.admin).Error)
	c.token, err = jwt.GenerateToken(c.admin)
	coreCheck(t, err)
	t.Setenv("BACKUP_ASSETS_WORKER_LOCAL_ENABLED", "true")
	t.Setenv("BACKUP_ASSETS_DERIVED_STORE_ROOT", filepath.Join(root, "derived"))
	t.Setenv("BACKUP_ASSETS_RECOVERY_ENABLED", "true")
	t.Setenv("BACKUP_ASSETS_WORKER_LOCAL_SOCKET", filepath.Join(root, "socket", "worker.sock"))
	now := time.Now().UTC()
	sig := fmt.Sprintf("XirangSmoke.Marker:0:*:%x\n", "XIRANG_CLAM_SMOKE_MARKER_20260722")
	fp := fmt.Sprintf("%x", sha256.Sum256([]byte(sig)))
	coreCheck(t, db.Create(&model.BackupAssetUpdaterMetadata{ID: coreID(), SourceKind: "builtin", SourceID: "offline-test-definition", Version: "1.0.0", ManifestDigest: fp, SigningKeyFingerprint: strings.Repeat("1", 64), BundleFingerprint: fp, State: "active", ActivatedAt: &now, VerifiedAt: &now}).Error)
	dispatcher := alerting.NewDispatcher(db, s, nil)
	rt, err := backupruntime.New(backupruntime.Dependencies{DB: db, Settings: s, SessionRevocations: jwt, AlertDispatcher: dispatcher, Metrics: publication.NoopMetrics{}})
	coreCheck(t, err)
	c.runtime = rt
	factory := executor.NewFactoryWithPublicationStrategies("rsync", rt.ResticPublicationStrategy(), rt.RsyncTreePublicationStrategy(), rt.RclonePublicationStrategy())
	c.cron = scheduler.NewCronScheduler()
	c.cron.Start()
	t.Cleanup(func() { c.cron.Stop() })
	c.manager = task.NewManager(db, factory, nil, c.cron, s, nil, 2, 2)
	c.manager.SetPublicationCoordinator(rt.PublicationCoordinator())
	c.manager.SetLineageGuard(rt.LineageGuard())
	c.manager.SetNodeWriteAdmission(rt.NodeWriteCoordinator())
	c.manager.SetBackupSourceCompletionObserver(rt.RepositoryService())
	coreCheck(t, rt.SetCommitObserver(c.manager))
	coreCheck(t, rt.SetInterruptedRunReporter(c.manager))
	coreCheck(t, rt.SetInterruptedRunReadiness(c.manager))
	_, err = rt.RunInventory(t.Context())
	coreCheck(t, err)
	coreCheck(t, rt.StartupPass(t.Context()))
	if live, err := rt.FeatureLive(); err != nil || !live {
		t.Fatalf("Core not live: %v", err)
	}
	c.router = NewRouter(Dependencies{DB: db, JWTManager: jwt, SettingsService: s, BackupAssets: rt, TaskManager: c.manager, AlertDispatcher: dispatcher})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		coreCheck(t, rt.Shutdown(ctx))
	})
	t.Cleanup(func() {
		ctx, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		coreCheck(t, c.manager.Shutdown(ctx))
	})
	return c
}
func (c *coreAcceptance) startWorker() {
	t := c.t
	cfg, err := c.runtime.ProcessingConfig()
	coreCheck(t, err)
	if !cfg.LocalWorker.Enabled || c.runtime.WorkerProtocol() == nil {
		t.Fatal("local Processing worker unavailable")
	}
	socket := filepath.Join(c.root, "socket", "worker.sock")
	if cfg.LocalWorker.Socket != socket {
		t.Fatal("unexpected worker socket")
	}
	listener, err := processing.ListenLocalWorker(processing.LocalTransportConfig{SocketPath: socket})
	coreCheck(t, err)
	handler, err := NewWorkerRouter(c.runtime.WorkerProtocol(), WorkerRouterConfig{JSONMaxBytes: cfg.ProtocolJSONMaxBytes, ArtifactMaxBytes: cfg.Sink.ArtifactMaxBytes})
	coreCheck(t, err)
	server := &http.Server{Handler: handler, ConnContext: WorkerConnContext, ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-done; err != http.ErrServerClosed {
			t.Error(err)
		}
	})
	name := "xr-core-" + strings.TrimPrefix(filepath.Base(c.root), "core8.")
	uid, gid := os.Geteuid(), os.Getegid()
	args := []string{"create", "--name=" + name, "--label=io.xirang.acceptance=" + name, "--network=none", "--read-only", "--pull=never", "--cap-drop=ALL", "--security-opt=no-new-privileges=true", "--security-opt=seccomp=" + filepath.Join(c.root, "seccomp.json"), "--user", fmt.Sprintf("%d:%d", uid, gid), "--memory=1g", "--pids-limit=256", "--env=XIRANG_ACCEPTANCE_WORKER=1", "--env=XIRANG_QUEUE_WORKER=1", "--env=XIRANG_QUEUE_ID=" + coreID()}
	// The image's updater directory is private to a different UID. Mount a
	// disposable parent so the local socket peer never needs its privileges.
	for _, p := range []string{"/source", "/backup", "/target", "/tmp", "/run/xirang/asset-jobs", "/var/lib/xirang/asset-worker-bundles", "/var/lib/xirang/asset-worker-bundles/active/clamav"} {
		args = append(args, "--tmpfs", fmt.Sprintf("%s:rw,noexec,nosuid,nodev,size=1g,mode=0700,uid=%d,gid=%d", p, uid, gid))
	}
	for src, dst := range map[string]string{socket: "/worker.sock", filepath.Join(c.root, "worker.test"): "/worker.test", filepath.Join(c.root, "sandbox"): "/usr/local/bin/asset-tool-sandbox"} {
		args = append(args, "--mount", "type=bind,source="+src+",target="+dst+",readonly")
	}
	id := c.docker("", append(args, "--entrypoint=/worker.test", os.Getenv("XR_CORE_IMAGE"), "-test.run=^TestRecoveryApplicationAcceptanceWorker$", "-test.timeout=2h", "-test.v")...)
	if len(id) != 64 {
		t.Fatal("worker creation receipt missing")
	}
	c.docker("", "start", id)
	t.Cleanup(func() { c.docker("", "stop", "--time=8", id) })
	c.wait("local worker registered", func() bool {
		var n int64
		coreCheck(t, c.db.Model(&model.BackupAssetWorkerCapability{}).Where("capability = ?", "malware.scan").Count(&n).Error)
		if n == 1 {
			return true
		}
		if c.docker("", "inspect", "--format={{.State.Running}}", id) != "true" {
			t.Fatalf("worker registration failed: %s", c.docker("", "logs", "--tail=8", id))
		}
		return false
	})
}

func (c *coreAcceptance) record(kind, name string) {
	file, err := os.OpenFile(filepath.Join(c.root, "owned"), os.O_WRONLY|os.O_APPEND, 0)
	coreCheck(c.t, err)
	_, err = fmt.Fprintln(file, kind, name)
	closeErr := file.Close()
	coreCheck(c.t, err)
	coreCheck(c.t, closeErr)
}

func (c *coreAcceptance) ownProject(name string) {
	t := c.t
	filter := "--filter=label=com.docker.compose.project=" + name
	if c.docker("", "ps", "-aq", filter) != "" || c.docker("", "network", "ls", "-q", filter) != "" {
		t.Fatal("occupied project")
	}
	c.record("project", name)
}

func (c *coreAcceptance) newNode() model.Node {
	node := model.Node{Name: "app-" + coreID(), BackupDir: coreID()}
	coreCheck(c.t, c.db.Create(&node).Error)
	return node
}

func (c *coreAcceptance) publish(node model.Node, sources []backupsource.Source) (model.Task, model.RecoveryPoint, string) {
	t, ctx := c.t, c.t.Context()
	svc := task.NewTaskApiService(gormrepo.NewTaskRepository(c.db), gormrepo.NewNodeRepository(c.db), gormrepo.NewPolicyRepository(c.db), c.manager)
	input := task.CreateTaskInput{Name: "task-" + coreID(), NodeID: node.ID, CronSpec: "@every 1h", RsyncTarget: filepath.Join("/backup", coreID()), Enabled: new(false)}
	if c.split != nil {
		input.CronSpec = "@every 3h"
	}
	if len(sources) == 1 && sources[0].Kind == "rsync" {
		input.ExecutorType = "rsync"
		input.RsyncSource = sources[0].Path + "/"
		coreCheck(t, os.Mkdir(input.RsyncTarget, 0700))
	} else {
		raw, err := backupsource.Encode(backupsource.Config{Version: 2, Sources: sources})
		coreCheck(t, err)
		input.ExecutorType = backupsource.ExecutorType
		input.BackupSourcesJSON = raw
	}
	cfg, err := svc.CreateTask(ctx, input)
	coreCheck(t, err)
	repo := c.runtime.RepositoryService()
	if cfg.ExecutorType == "rsync" {
		_, err = repo.Connect(ctx, repository.ConnectRequest{TaskID: cfg.ID}, repository.RequestContext{})
		coreCheck(t, err)
		coreCheck(t, c.db.First(&cfg, cfg.ID).Error)
		rev := uint64(cfg.UpdatedAt.UnixNano())
		mode := backupasset.PublicationVersionedFullCopy
		if os.Getenv("XR_CORE_MODE") == "directory-hardlink" {
			mode = backupasset.PublicationVersionedHardlink
		}
		pf, err := repo.CreateRsyncVersioningPreflight(ctx, backupasset.RsyncVersioningPreflightRequest{TaskID: cfg.ID, ExpectedTaskRevision: rev, RequestedMode: mode})
		coreCheck(t, err)
		_, err = repo.ActivateRsyncVersioning(ctx, backupasset.RsyncVersioningActivationRequest{TaskID: cfg.ID, ExpectedTaskRevision: rev, PreflightID: pf.PreflightID, MigrationChoice: backupasset.RsyncVersioningFirstNewPoint})
		coreCheck(t, err)
	} else {
		coreCheck(t, repo.ActivateComposedBackup(ctx, cfg.ID, task.TaskRevision(cfg), repository.RequestContext{}))
	}
	coreCheck(t, c.manager.Resume(cfg.ID))
	point, gen := c.capturePoint(cfg)
	coreCheck(t, c.db.First(&cfg, cfg.ID).Error)
	return cfg, point, gen
}

func (c *coreAcceptance) capturePoint(cfg model.Task) (model.RecoveryPoint, string) {
	t, ctx := c.t, c.t.Context()
	run, err := c.manager.TriggerManualBackup(ctx, cfg.ID, c.admin.ID, "admin")
	coreCheck(t, err)
	c.wait("manual task complete", func() bool {
		var row model.TaskRun
		coreCheck(t, c.db.First(&row, run).Error)
		if row.FinishedAt == nil {
			return false
		}
		if row.Status != model.TaskRunStatusSuccess {
			t.Fatalf("backup failed: %s", row.LastError)
		}
		return true
	})
	var point model.RecoveryPoint
	coreCheck(t, c.db.Where("producing_task_run_id = ?", run).First(&point).Error)
	if c.running {
		// Runtime owns the reconciliation lease after startup.
		c.wait("successor publication committed", func() bool {
			var current model.RecoveryPoint
			coreCheck(t, c.db.First(&current, "id=?", point.ID).Error)
			switch backupasset.RecoveryPointState(current.State) {
			case backupasset.RecoveryPointPreparing, backupasset.RecoveryPointVerifying:
				return false
			case backupasset.RecoveryPointCommitted:
				return true
			default:
				t.Fatalf("successor publication state=%s", current.State)
				return false
			}
		})
	} else if point.State != "committed" {
		_, err = c.runtime.PublicationReconciler().ProcessPoint(ctx, point.ID)
		coreCheck(t, err)
	}
	coreCheck(t, c.db.First(&point, "id = ?", point.ID).Error)
	if point.State != "committed" || point.ComposedSource != (cfg.ExecutorType == backupsource.ExecutorType) || (point.ComposedSource && point.EncryptedSourceNamespace == "") || (!point.ComposedSource && (point.EncryptedRsyncNamespace == nil || *point.EncryptedRsyncNamespace == "")) {
		t.Fatal("missing committed point or namespace")
	}
	if c.running {
		var generation model.CatalogGeneration
		c.wait("production catalog ready", func() bool {
			result := c.db.Where("recovery_point_id=? AND state=? AND is_active=?", point.ID, "complete", true).Limit(1).Find(&generation)
			coreCheck(t, result.Error)
			return result.RowsAffected == 1
		})
		return point, generation.ID
	}
	keys := backupasset.NewKeyring(c.db, time.Now)
	lease, err := backupasset.NewLeaseService(c.db, time.Now, backupasset.LeaseConfig{Duration: 5 * time.Minute, Heartbeat: time.Minute, AbsoluteDeadline: time.Hour})
	coreCheck(t, err)
	indexer, err := catalog.NewIndexer(catalog.IndexerDependencies{DB: c.db, Factory: c.runtime.RepositoryService(), Lease: lease, IdentityKeys: keys, Now: time.Now, Config: catalog.IndexerConfig{BatchSize: 100, BuildTimeout: time.Minute, MaxEntries: 100, HeartbeatInterval: time.Second}})
	coreCheck(t, err)
	gen, err := indexer.Build(ctx, catalog.BuildRequest{RepositoryID: point.RepositoryID, RecoveryPointID: point.ID})
	coreCheck(t, err)
	return point, gen.ID
}

func (c *coreAcceptance) target(name string) model.Node {
	n := testutil.StartRsyncSSHServer(c.t, "/usr/bin/sshd")
	conn, err := executor.DialSSHForNodePurpose(c.t.Context(), n, "task_backup")
	coreCheck(c.t, err)
	coreCheck(c.t, conn.Close())
	n.Name = name
	n.BackupDir = name
	coreCheck(c.t, c.db.Create(&n).Error)
	return n
}

func TestRecoveryApplicationAcceptanceCore(t *testing.T) {
	image := os.Getenv("XR_CORE_IMAGE")
	if image == "" {
		t.Skip("use recovery_application_acceptance_core.sh")
	}
	root := os.TempDir()
	a, err := os.Stat(filepath.Join(root, "backup"))
	coreCheck(t, err)
	b, err := os.Stat("/backup")
	coreCheck(t, err)
	nets, err := os.ReadFile("/proc/net/dev")
	coreCheck(t, err)
	if !os.SameFile(a, b) || os.Geteuid() == 0 || strings.Count(string(nets), ":") != 1 || !strings.Contains(string(nets), "lo:") || !strings.HasPrefix(image, "sha256:") {
		t.Fatal("private Core sandbox required")
	}
	mode := os.Getenv("XR_CORE_MODE")
	if mode == "expiry" {
		t.Setenv("BACKUP_ASSETS_RECOVERY_PREFLIGHT_TTL", "1m")
	}
	c := newAcceptanceCore(t, root)
	c.startWorker()
	first, second := c.target("first"), c.target("second")
	c.next = c.target("successor")
	if strings.HasPrefix(mode, "split") {
		c.prepareSplit(mode)
	}
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	if os.Getenv("XR_SCAN_CONTROL") == "1" {
		c.scanControl(first)
		return
	}
	var items []coreSelection
	if c.split != nil {
		item := c.captureApplications(c.split.source)
		c.startSplitPair(false)
		item.node = c.split.x
		items = append(items, item)
	} else if !slices.Contains([]string{"directory", "directory-hardlink", "limited", "expiry"}, mode) {
		items = append(items, c.captureApplications(first))
	}
	if c.split == nil && mode != "app" && mode != "capture" {
		extra := filepath.Join(root, "extra")
		coreCheck(t, os.Mkdir(extra, 0700))
		coreCheck(t, os.WriteFile(filepath.Join(extra, "note.txt"), []byte("history"), 0600))
		for _, path := range []string{"uploads", "empty/nested", "populated"} {
			coreCheck(t, os.MkdirAll(filepath.Join(extra, path), 0700))
		}
		coreCheck(t, os.WriteFile(filepath.Join(extra, "populated/file.txt"), []byte("child"), 0600))
		if mode == "limited" {
			for _, name := range []string{"sticky-empty", "shared"} {
				path := filepath.Join(extra, name)
				coreCheck(t, os.Mkdir(path, 0700))
				coreCheck(t, os.Chmod(path, os.ModeSticky|0700))
				info, err := os.Stat(path)
				coreCheck(t, err)
				if info.Mode()&os.ModeSticky == 0 {
					t.Fatal("missing source sticky bit")
				}
			}
			coreCheck(t, os.WriteFile(filepath.Join(extra, "shared", "probe"), []byte("ok"), 0600))
		}
		n := c.newNode()
		other, p2, g2 := c.publish(n, []backupsource.Source{{Kind: "rsync", Path: extra, NodeID: n.ID}})
		coreCheck(t, os.Rename(extra, extra+"-offline"))
		coreCheck(t, os.Mkdir("/second/site", 0700))
		items = append(items, coreSelection{other, p2, g2, second, "/second/site", "peer", false})
	}
	if mode == "capture" {
		return
	}
	runCtx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	c.running = true
	go func() { defer close(done); c.runtime.Run(runCtx) }()
	t.Cleanup(func() { stop(); <-done })
	c.recover(items, false)
}

func (c *coreAcceptance) captureApplications(first model.Node) coreSelection {
	t := c.t
	appID := coreID()
	tag := "xr-http-" + appID + ":test"
	label := "io.xirang.acceptance=" + appID
	docker := c.docker
	root := c.root
	if c.split != nil {
		docker = c.split.engine(c, "source")
		root = "/restore"
	}
	if docker("", "image", "ls", "-aq", "--filter=reference="+tag) != "" {
		t.Fatal("occupied image")
	}
	if c.split == nil {
		c.record("image", appID)
	}
	importClient := func(variant string) string {
		return docker("", "image", "import", "--change", "LABEL "+label, "--change", "LABEL io.xirang.variant="+variant, "--change", `ENTRYPOINT ["/client"]`, "--change", "USER 65534:65534", filepath.Join(root, "client.tar"), tag)
	}
	c.appImage = importClient("source")
	const pgTag = "postgres:17"
	c.pgImage = docker("", "image", "inspect", "--format={{.Id}}", pgTag)
	dir := filepath.Join(root, "source")
	node := first
	if c.split == nil {
		node = c.newNode()
	}
	writeConfig := func(path string, data []byte) {
		if c.split != nil {
			c.splitCommand("source", string(data), "umask 077; cat >"+path)
			return
		}
		coreCheck(t, os.WriteFile(path, data, 0600))
	}
	c.backups = map[string][]byte{}
	var sources []backupsource.Source
	var containers []string
	for i, databaseName := range []string{"app", "postgres"} {
		letter := string(rune('a' + i))
		project := "project-" + letter
		directory := filepath.Join(dir, project)
		name := "xr-store-" + coreID()
		if c.split != nil {
			c.splitCommand("source", "", "umask 077; mkdir -p "+directory)
		} else {
			coreCheck(t, os.MkdirAll(directory, 0700))
			c.ownProject(name)
		}
		volume, top := "pgdata", "volumes:\n  pgdata: {}\n"
		if i == 1 {
			volume, top = "./data", ""
			if c.split != nil {
				c.splitCommand("source", "", "mkdir -m 700 "+directory+"/data")
			} else {
				coreCheck(t, os.Mkdir(filepath.Join(directory, "data"), 0700))
				var st syscall.Stat_t
				coreCheck(t, syscall.Lstat(filepath.Join(directory, "data"), &st))
				c.record("bind", fmt.Sprintf("%d:%d", st.Dev, st.Ino))
			}
		} else if docker("", "volume", "ls", "-q", "--filter=name=^"+name+"_pgdata$") != "" {
			t.Fatal("source volume occupied")
		}
		pw := rand.Text()
		config := fmt.Sprintf("services:\n  db:\n    image: %s\n    restart: on-failure\n    volumes: ['%s:/var/lib/postgresql/data']\n    environment:\n      POSTGRES_PASSWORD: %s\n  web:\n    image: %s\n    env_file: [client.env]\n    environment:\n      ACCOUNT_STORE: postgres\n      PGHOST: db\n      PGUSER: writer\n      PGDATABASE: ${APP_DATABASE}\n%s", pgTag, volume, rand.Text(), tag, top)
		if c.split != nil {
			config = strings.Replace(config, "  web:\n", fmt.Sprintf("  web:\n    ports: ['127.0.0.1:%d:9090']\n", 19081+i), 1)
			config = strings.Replace(config, "      ACCOUNT_STORE:", "      XR_GUEST_HTTP: '1'\n      ACCOUNT_STORE:", 1)
		}
		for file, data := range map[string]string{"compose.yaml": config, "client.env": "PGPASSWORD=" + pw + "\n", ".env": "APP_DATABASE=" + databaseName + "\n"} {
			writeConfig(filepath.Join(directory, file), []byte(data))
			c.backups[project+"/"+file] = []byte(data)
		}
		docker("", "compose", "-p", name, "--env-file", filepath.Join(directory, ".env"), "-f", filepath.Join(directory, "compose.yaml"), "create", "--pull", "never", "--no-build")
		id := func(service string) string {
			v := docker("", "ps", "-aq", "--no-trunc", "--filter=label=com.docker.compose.project="+name, "--filter=label=com.docker.compose.service="+service)
			if len(v) != 64 {
				t.Fatal("missing source service")
			}
			return v
		}
		pg, web := id("db"), id("web")
		containers = append(containers, web, pg)
		docker("", "start", pg)
		docker("", "exec", pg, "sh", "-ec", `until [ "$(cat /proc/1/comm)" = postgres ] && pg_isready -q -U postgres; do sleep 0.1; done; test "$PGDATA" = /var/lib/postgresql/data; test -s "$PGDATA/PG_VERSION"`)
		mount := docker("", "inspect", "--format", `{{range .Mounts}}{{if eq .Destination "/var/lib/postgresql/data"}}{{.Type}} {{.RW}}{{end}}{{end}}`, pg)
		if mount != []string{"volume true", "bind true"}[i] {
			t.Fatalf("wrong default PGDATA mount %s", mount)
		}
		query := func(database, sql string) string {
			return docker(sql, "exec", "-i", pg, "psql", "-XqAt", "-U", "postgres", "-d", database, "-v", "ON_ERROR_STOP=1")
		}
		query("postgres", `CREATE ROLE writer LOGIN PASSWORD '`+pw+`'; CREATE ROLE editors; GRANT editors TO writer; CREATE ROLE appowner; CREATE DATABASE app OWNER appowner; ALTER DATABASE postgres OWNER TO appowner;`)
		query(databaseName, `REVOKE CONNECT ON DATABASE `+databaseName+` FROM PUBLIC; GRANT CONNECT ON DATABASE `+databaseName+` TO editors; ALTER DATABASE `+databaseName+` SET statement_timeout='57s'; SET ROLE appowner; CREATE TABLE notes(id serial PRIMARY KEY,body text); INSERT INTO notes(body) VALUES('history-`+letter+`'); CREATE TABLE accounts(id integer PRIMARY KEY,name text,pass text,writes integer); INSERT INTO accounts VALUES(1,'author','fixture',0); GRANT SELECT,INSERT,UPDATE ON notes,accounts TO editors; GRANT SELECT,USAGE ON SEQUENCE notes_id_seq TO editors;`)
		other := []string{"postgres", "app"}[i]
		query(other, `CREATE TABLE other_data(value text); INSERT INTO other_data VALUES ('unselected-`+letter+`')`)
		docker("", "start", web)
		if docker("", "exec", web, "/client", "GET", "history") != "200 writer/"+databaseName+" 0 history-"+letter {
			t.Fatal("source login failed")
		}
		cred := model.AppCredential{Name: "source-" + letter, Type: "docker-postgres", Config: fmt.Sprintf(`{"container_name":"%s","user":"postgres"}`, pg)}
		coreCheck(t, c.db.Create(&cred).Error)
		sources = append(sources, backupsource.Source{ID: project, Kind: "files", NodeID: node.ID, Path: directory, Output: project}, backupsource.Source{ID: "pg-" + letter, Kind: "postgres", NodeID: node.ID, Database: databaseName, CredentialID: cred.ID, Output: letter + ".dump"})
	}
	probe := func(what string, selection []backupsource.Source, want bool) {
		var result struct {
			Ready   bool                           `json:"ready"`
			Sources []executor.ComposedSourceProbe `json:"sources"`
		}
		c.post("tasks/composed/preflight", "", "", map[string]any{"node_id": selection[0].NodeID, "backup_sources": backupsource.Config{Version: 2, Sources: selection}}, &result)
		if result.Ready != want || len(result.Sources) != len(selection) {
			for _, s := range result.Sources {
				t.Logf("%s %s %s", s.ID, s.Status, s.Code)
				if s.Compose != nil {
					t.Logf("%s missing=%v", s.ID, s.Compose.Missing)
				}
			}
			t.Fatalf("%s preflight: ready=%t", what, result.Ready)
		}
	}
	probe("named volume baseline", sources[:2], true)
	probe("unbound PGDATA", sources[:1], false)
	wrong := slices.Clone(sources[:2])
	wrong[1].CredentialID = sources[3].CredentialID
	probe("different instance with same database", wrong, false)
	for file, changed := range map[string]string{"client.env": "PGPASSWORD=" + rand.Text() + "\n", ".env": "APP_DATABASE=postgres\n", "compose.yaml": strings.Replace(string(c.backups["project-a/compose.yaml"]), "/data']", "/data:ro']", 1)} {
		path := filepath.Join(dir, "project-a", file)
		writeConfig(path, []byte(changed))
		probe("stale "+file, sources[:2], false)
		writeConfig(path, c.backups["project-a/"+file])
	}
	probe("verified PGDATA", sources, true)
	remote := slices.Clone(sources)
	for i := range remote {
		remote[i].NodeID = first.ID
	}
	probe("SSH files first", remote, true)
	probe("SSH database first", []backupsource.Source{remote[3], remote[1], remote[0], remote[2]}, true)
	probe("SSH undeclared bind", remote[2:3], false)
	wrong = slices.Clone(remote[2:])
	wrong[1].CredentialID = remote[1].CredentialID
	probe("SSH bind wrong instance", wrong, false)
	t.Log("SSH PGDATA verified in both orders, undeclared and wrong-instance bind rejected")
	// One complete project is enough to test unavailable connectivity.
	// Keep both live instances for the preceding wrong-instance checks.
	if c.split != nil && c.split.mode == "split-failure" {
		sources = sources[:2]
	}
	mainTask, point, gen := c.publish(node, sources)
	c.verifyManagedPoint(mainTask, point, gen)
	if c.split != nil {
		c.split.stop()
		t.Log("source guest stopped before recovery")
		return coreSelection{mainTask, point, gen, first, "/restore", "service", true}
	}
	for _, id := range containers {
		c.docker("", "stop", "--time=10", id)
		c.docker("", "rm", "-fv", id)
	}
	coreCheck(t, os.Rename(dir, dir+"-offline"))
	c.docker("", "image", "rm", "--no-prune", c.appImage)
	if importClient("other") == c.appImage {
		t.Fatal("image mismatch control not established")
	}
	return coreSelection{mainTask, point, gen, first, "/restore", "service", true}
}

func (c *coreAcceptance) verifyManagedPoint(cfg model.Task, point model.RecoveryPoint, gen string) {
	t := c.t
	tree := filepath.Join(cfg.RsyncTarget, "points", point.ID, "tree")
	var entries []model.CatalogEntry
	coreCheck(t, c.db.Where("generation_id=?", gen).Find(&entries).Error)
	for _, entry := range entries {
		if filepath.Base(entry.NormalizedPath) == "PG_VERSION" || strings.HasSuffix(entry.NormalizedPath, "/global/pg_control") {
			t.Fatal("physical PGDATA leaked into point")
		}
	}
	files := map[string]string{}
	for _, e := range entries {
		if e.EntryType == "file" {
			files[e.NormalizedPath] = e.EntryID
		}
	}
	projects := []string{"project-a", "project-b"}
	if c.split != nil && c.split.mode == "split-failure" {
		projects = projects[:1]
	}
	required := []string{".xirang-sources.json"}
	for _, project := range projects {
		required = append(required, strings.TrimPrefix(project, "project-")+".dump", project+"/.xirang-images/index.json")
	}
	for _, name := range required {
		if files[name] == "" {
			t.Fatalf("missing catalog file %s", name)
		}
	}
	checkLaunch := func(omit string) {
		payload := map[string]any{"schema_version": 1, "repository_id": point.RepositoryID, "recovery_point_id": point.ID, "catalog_generation_id": gen}
		if omit != "" {
			var ids []string
			for path, id := range files {
				if !strings.Contains(path, "/.xirang-images/") {
					ids = append(ids, id)
				}
			}
			payload["entry_ids"] = ids
		}
		var result struct{ Status string }
		c.post("recovery-plans/guided/launch-options", "", "", payload, &result)
		if result.Status == "" || (result.Status == "supported") != (omit == "") {
			t.Fatalf("launch omission=%q status=%s", omit, result.Status)
		}
	}
	checkLaunch("")
	checkLaunch("images")
	// HTTP expands selected directories recursively. To omit exactly one
	// child, pair compiler inputs from the real Catalog, retaining all parents.
	compile := func(omit string) {
		inventory := make([]recoverylaunch.Entry, 0, len(entries))
		for _, entry := range entries {
			if entry.NormalizedPath == omit {
				continue
			}
			kind := recoverylaunch.RegularFile
			if entry.EntryType == "directory" {
				kind = recoverylaunch.Directory
			} else if entry.EntryType != "file" {
				t.Fatal("unexpected project entry type")
			}
			inventory = append(inventory, recoverylaunch.Entry{Path: entry.NormalizedPath, Type: kind})
		}
		result, _, err := recoverylaunch.CompileProjects(inventory, func(name string) ([]byte, error) {
			if files[name] == "" || name == omit {
				return nil, os.ErrNotExist
			}
			data, err := os.ReadFile(filepath.Join(tree, name))
			if err != nil {
				return nil, err
			}
			return backupsource.OpenConfig(name, data)
		})
		coreCheck(t, err)
		if (result.Status == recoverylaunch.Supported) != (omit == "") {
			t.Fatalf("compiler omission=%q status=%s", omit, result.Status)
		}
	}
	compile("")
	for _, s := range projects {
		dir := filepath.Join(tree, s, ".xirang-images")
		raw, err := os.ReadFile(filepath.Join(dir, "pg-import.json"))
		coreCheck(t, err)
		var services []string
		if json.Unmarshal(raw, &services) != nil || !slices.Equal(services, []string{"db"}) {
			t.Fatal("missing exact PG marker")
		}
		if c.split != nil && files[s+"/.xirang-images/bridge.json"] == "" {
			t.Fatalf("%s has no authenticated source bridge evidence", s)
		}
		for _, id := range []string{c.appImage, c.pgImage} {
			name := s + "/.xirang-images/" + strings.TrimPrefix(id, "sha256:") + ".tar"
			if files[name] == "" {
				t.Fatal("archive missing from catalog")
			}
			compile(name)
			f, err := os.Stat(filepath.Join(tree, name))
			if err != nil || f.Size() == 0 {
				t.Fatal("missing image archive")
			}
		}
	}
	t.Logf("verified %d managed projects with image archives and PG markers; %d entries", len(projects), len(entries))
}

func (c *coreAcceptance) verifyApplication(item coreSelection, d backupruntime.GuidedRecoveryDeliveryView, project string, successor bool) {
	t := c.t
	if d.DatabaseStatus != "imported" || d.AppStarted == nil || !*d.AppStarted || d.BusinessStatus != "unverified" || d.ProjectName != project || (c.split == nil && len(d.Services) != 4) {
		t.Fatal("missing PG or Compose receipts")
	}
	for name, want := range c.backups {
		path := filepath.Join(d.AbsoluteDestination, name)
		if c.split != nil {
			if !strings.HasPrefix(c.splitCommand("x", "", "sha256sum "+path), fmt.Sprintf("%x  ", sha256.Sum256(want))) {
				t.Fatal("X configuration drift")
			}
			continue
		}
		data, err := os.ReadFile(path)
		coreCheck(t, err)
		if !bytes.Equal(data, want) {
			t.Fatal("configuration changed")
		}
	}
	ids := map[string]string{}
	for _, svc := range d.Services {
		ids[svc.Name] = svc.ContainerID
	}
	webDocker, pgDocker := c.docker, c.docker
	if c.split != nil {
		webDocker = c.split.engine(c, "x")
		pgDocker = c.split.engine(c, "y")
		c.verifySplitPlacement(d, project, ids)
	}
	for i, db := range []string{"app", "postgres"} {
		prefix := fmt.Sprintf("p%d-", i+1)
		history := "history-" + string(rune('a'+i))
		web, pg := ids[prefix+"web"], ids[prefix+"db"]
		for service, id := range map[string]string{"web": web, "db": pg} {
			docker := webDocker
			if service == "db" {
				docker = pgDocker
			}
			if len(id) != 64 || docker("", "ps", "-q", "--no-trunc", "--filter=label=com.docker.compose.project="+project, "--filter=label=com.docker.compose.service="+prefix+service) != id {
				t.Fatalf("service receipt missing %s%s", prefix, service)
			}
			want := c.appImage
			if service == "db" {
				want = c.pgImage
			}
			if docker("", "inspect", "--format={{.Image}}", id) != want {
				t.Fatal("wrong image identity")
			}
		}
		if pgDocker("", "inspect", "--format={{.HostConfig.RestartPolicy.Name}}", pg) != "on-failure" {
			t.Fatal("PG restart policy not preserved")
		}
		query := `SELECT pg_get_userbyid(datdba),pg_has_role(current_user,'editors','USAGE'),has_table_privilege('notes','DELETE'),current_setting('statement_timeout'),EXISTS(SELECT FROM aclexplode(datacl) WHERE grantee=0 AND privilege_type='CONNECT'),to_regclass('other_data') IS NULL FROM pg_database WHERE datname=current_database()`
		if pgDocker(query, "exec", "-i", pg, "psql", "-XqAt", "-U", "writer", "-d", db, "-v", "ON_ERROR_STOP=1") != "appowner|t|f|57s|f|t" {
			t.Fatal("database owner, grants or settings drifted")
		}
		probe := func(method, note, want string) {
			if c.split != nil {
				c.guestHTTP(i, method, note, want)
				return
			}
			if webDocker("", "exec", web, "/client", method, note) != want {
				t.Fatalf("%s client %s failed", prefix, note)
			}
		}
		start := "200 writer/" + db + " "
		if successor {
			probe("GET", "history", start+"3 "+history+",updated,successor")
		} else {
			probe("GET", "history", start+"0 "+history)
			probe("POST", "denied", "401")
			probe("POST", "new", start+"1 "+history+",new")
		}
		pgDocker("", "restart", pg)
		webDocker("", "restart", "--time=1", web)
		if successor {
			probe("GET", "history", start+"3 "+history+",updated,successor")
			probe("POST", "final", start+"4 "+history+",updated,successor,final")
		} else {
			probe("GET", "history", start+"1 "+history+",new")
			probe("PUT", "updated", start+"2 "+history+",updated")
		}
	}
	t.Logf("two project bindings, actual image IDs and restart writes verified; successor=%t", successor)
}

// Compare identical, harmless input in a normal file and a Compose env_file.
// Never request a write grant or launch when checking the scan decision.
func (c *coreAcceptance) scanControl(node model.Node) {
	t := c.t
	dir := filepath.Join(c.root, "scan-compare")
	coreCheck(t, os.Mkdir(dir, 0700))
	content := []byte("FIXTURE=XIRANG_CLAM_SMOKE_MARKER_20260722\n")
	for _, file := range []string{"plain.txt", "settings.env"} {
		coreCheck(t, os.WriteFile(filepath.Join(dir, file), content, 0600))
	}
	manifest := filepath.Join(dir, "compose.yaml")
	coreCheck(t, os.WriteFile(manifest, []byte("services:\n  probe:\n    image: alpine:3.22\n    env_file: [settings.env]\n"), 0600))
	name := "xr-control-" + coreID()
	c.ownProject(name)
	c.docker("", "compose", "-p", name, "--env-file", "/dev/null", "-f", manifest, "create", "--no-build", "--pull", "never")
	n := c.newNode()
	cfg, point, gen := c.publish(n, []backupsource.Source{{ID: "project", Kind: "files", NodeID: n.ID, Path: dir, Output: "project"}})
	coreCheck(t, os.Rename(dir, dir+"-offline"))
	for _, file := range []string{"plain.txt", "settings.env"} {
		var entry model.CatalogEntry
		coreCheck(t, c.db.Where("generation_id=? AND normalized_path=?", gen, "project/"+file).First(&entry).Error)
		data, err := os.ReadFile(filepath.Join(cfg.RsyncTarget, "points", point.ID, "tree", entry.NormalizedPath))
		coreCheck(t, err)
		if fmt.Sprintf("%x", sha256.Sum256(data)) != entry.Fingerprint {
			t.Fatal("catalog fingerprint mismatch")
		}
		sealed := file == "settings.env"
		if sealed {
			plain, err := backupsource.OpenSealedConfig(entry.NormalizedPath, data)
			if err != nil || !bytes.Equal(plain, content) || bytes.Equal(data, plain) {
				t.Fatal("sealed control is not an authenticated copy")
			}
		} else if !bytes.Equal(content, data) {
			t.Fatal("plain control changed")
		}
		payload := map[string]any{"schema_version": 1, "repository_id": point.RepositoryID, "recovery_point_id": point.ID, "catalog_generation_id": gen, "target_node_id": node.ID, "absolute_destination": "/restore/" + file, "entry_ids": []string{entry.EntryID}}
		key := coreID()
		var plan recovery.RecoveryPlanView
		if c.post("recovery-plans/guided", key, "", payload, &plan) != 202 {
			t.Fatal("scan not queued")
		}
		var job model.BackupAssetProcessingJob
		c.wait("control scan persisted", func() bool {
			coreCheck(t, c.db.Where("recovery_point_id=? AND entry_id=? AND capability='malware.scan'", point.ID, entry.EntryID).First(&job).Error)
			if job.State == "failed" {
				t.Fatalf("control scan failed: %s", job.ErrorCode)
			}
			return job.State == "succeeded" && job.CurrentArtifactSetID != nil
		})
		desc, err := processing.DecodeWorkDescriptorV1(job.DescriptorCanonical)
		coreCheck(t, err)
		if job.EntryFingerprint != entry.Fingerprint || desc.EntryFingerprint != entry.Fingerprint || (sealed && (desc.FinalSHA256V1 != fmt.Sprintf("%x", sha256.Sum256(content)) || desc.FinalSizeV1 != int64(len(content)))) || (!sealed && desc.FinalSHA256V1 != "") {
			t.Fatal("stored and operative scan identities do not match the control")
		}
		if c.post("recovery-plans/guided", key, "", payload, &plan) != 201 {
			t.Fatal("missing plan")
		}
		var pf recovery.RecoveryPreflightView
		c.post("recovery-plans/"+plan.ID+"/preflights", "", "", map[string]any{"schema_version": 1, "expected_revision": plan.Revision}, &pf)
		t.Logf("sealed=%t stored=%d plain=%d scan_matches_storage=%t decision=%s eligible=%t", sealed, len(data), len(content), job.EntryFingerprint == entry.Fingerprint, plan.Security, pf.Eligible)
		if pf.Eligible || plan.Security != recovery.SecurityDecisionBlock || !slices.Contains(pf.Reasons, recovery.TargetPreflightSecurityBlocked) {
			t.Errorf("expected unavailable for identical signature-bearing content, sealed=%t", sealed)
		}
	}
}

type coreSelection struct {
	task       model.Task
	point      model.RecoveryPoint
	gen        string
	node       model.Node
	root, name string
	launch     bool
}

func (c *coreAcceptance) rejectLimitedMigration(id uint, job string) {
	t := c.t
	var before, after model.Task
	coreCheck(t, c.db.First(&before, id).Error)
	if !before.Enabled || !c.cron.HasTask(id) {
		t.Fatal("original schedule missing")
	}
	payload, err := json.Marshal(map[string]any{"schema_version": 1, "action": "migrate", "expected_task_revision": task.TaskRevision(before)})
	coreCheck(t, err)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/recovery-jobs/"+job+"/followup", bytes.NewReader(payload))
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c.router.ServeHTTP(w, r)
	var response struct {
		Data struct{ Reason struct{ Code string } }
	}
	coreCheck(t, json.Unmarshal(w.Body.Bytes(), &response))
	coreCheck(t, c.db.First(&after, id).Error)
	var count int64
	coreCheck(t, c.db.Model(&model.Task{}).Count(&count).Error)
	if w.Code != 409 || response.Data.Reason.Code != "followup_scope_unverified" || count != 1 || !after.Enabled || after.CronSpec != before.CronSpec || task.TaskRevision(after) != task.TaskRevision(before) || !c.cron.HasTask(id) {
		t.Fatalf("limited migration HTTP %d code=%s tasks=%d", w.Code, response.Data.Reason.Code, count)
	}
	t.Log("limited migration rejected, original schedule unchanged")
}
func (c *coreAcceptance) recoverSuccessor(item coreSelection) {
	if c.split != nil {
		c.startSplitPair(true)
		item.node = c.split.x
		c.recover([]coreSelection{item}, true)
		return
	}
	item.node = c.next
	item.root, item.name = "/third", "restored-app"
	if !item.launch {
		item.root, item.name = "/fourth", "restored-dir"
	}
	c.recover([]coreSelection{item}, true)
}

func (c *coreAcceptance) recover(items []coreSelection, successor bool) {
	t := c.t
	plans := make([]recovery.RecoveryPlanView, len(items))
	preflights := make([]recovery.RecoveryPreflightView, len(items))
	batch := backupruntime.RecoveryBatchRequest{SchemaVersion: 1}
	for i, item := range items {
		key := coreID()
		payload := map[string]any{"schema_version": 1, "repository_id": item.point.RepositoryID, "recovery_point_id": item.point.ID, "catalog_generation_id": item.gen, "target_node_id": item.node.ID, "absolute_destination": filepath.Join(item.root, item.name)}
		if c.split != nil {
			payload["database_target"] = c.split.target()
		}
		status := c.post("recovery-plans/guided", key, "", payload, &plans[i])
		if status != 202 {
			t.Fatalf("expected first scan admission, HTTP %d", status)
		}
		var entries []model.CatalogEntry
		coreCheck(t, c.db.Where("generation_id = ? AND entry_type = ?", item.gen, "file").Find(&entries).Error)
		c.wait("scan receipts persisted", func() bool {
			var jobs []model.BackupAssetProcessingJob
			coreCheck(t, c.db.Where("recovery_point_id = ? AND capability = ?", item.point.ID, "malware.scan").Find(&jobs).Error)
			if len(jobs) != len(entries) {
				t.Fatalf("scan jobs=%d files=%d", len(jobs), len(entries))
			}
			for _, job := range jobs {
				if job.State == "failed" || job.State == "retry_wait" {
					for _, entry := range entries {
						if entry.EntryID == job.EntryID {
							t.Logf("scan file=%s bytes=%d", entry.NormalizedPath, entry.Size)
						}
					}
					t.Fatalf("scan %s code=%s", job.State, job.ErrorCode)
				}
				if job.State != "succeeded" {
					return false
				}
			}
			for _, entry := range entries {
				var n int64
				coreCheck(t, c.db.Table("backup_asset_processing_jobs j").Joins("JOIN backup_asset_derived_artifact_sets a ON a.id=j.current_artifact_set_id AND a.job_id=j.id AND a.attempt_id=j.current_attempt_id").Where("j.recovery_point_id=? AND j.entry_id=? AND j.entry_fingerprint=? AND j.catalog_generation_id=? AND a.state='active' AND a.completeness='complete'", item.point.ID, entry.EntryID, entry.Fingerprint, item.gen).Count(&n).Error)
				if n != 1 {
					t.Fatal("missing digest-bound scan")
				}
			}
			return true
		})
		t.Logf("verified %d scans against catalog fingerprints", len(entries))
		if c.split != nil && c.split.mode == "split-drift" {
			c.checkSplitRejections(payload)
		}
		if c.post("recovery-plans/guided", key, "", payload, &plans[i]) != 201 {
			t.Fatal("persistent scan authorization not accepted")
		}
		plan := plans[i]
		if c.split != nil {
			c.checkSplitPlan(plan.ID, item)
		}
		c.post("recovery-plans/"+plan.ID+"/preflights", "", "", map[string]any{"schema_version": 1, "expected_revision": plan.Revision}, &preflights[i])
		pf := preflights[i]
		if !pf.Eligible || !pf.Persisted {
			t.Fatalf("preflight rejected: %v", pf.Reasons)
		}
		if c.split != nil {
			var preview recovery.GuidedLaunchPreview
			status := c.post("recovery-plans/"+plan.ID+"/launch-preview", "", "", struct{}{}, &preview)
			t.Logf("split preview HTTP %d compose=%t bundled=%t compatible=%t cold=%t", status, preview.ComposeAvailable, preview.ImagesBundled != nil && *preview.ImagesBundled, preview.PlatformCompatible != nil && *preview.PlatformCompatible, preview.ImagesCached != nil && !*preview.ImagesCached)
			ports := 2
			if c.split.mode == "split-failure" {
				ports = 1
			}
			if preview.ApplicationPorts == nil || len(*preview.ApplicationPorts) != ports {
				t.Fatal("all X port mappings must be previewed")
			}
			if status != 200 || !preview.ComposeAvailable || preview.ImagesBundled == nil || !*preview.ImagesBundled || preview.PlatformCompatible == nil || !*preview.PlatformCompatible || preview.ImagesCached == nil || *preview.ImagesCached {
				t.Fatal("incomplete cold launch preview")
			}
		}
		row := backupruntime.RecoveryBatchItem{TaskID: item.task.ID, RecoveryPointID: item.point.ID, PlanID: plan.ID, PreflightID: pf.PreflightID, Destination: item.name, StartAfterRestore: &item.launch}
		if item.launch {
			row.DatabaseScope = "database"
			row.Management = "compose"
		}
		batch.Items = append(batch.Items, row)
	}
	var view backupruntime.RecoveryBatchView
	c.post("recovery-batches/preflight", "", "", batch, &view)
	if len(view.Items) != len(items) {
		t.Fatal("missing batch items")
	}
	for i, r := range view.Items {
		if c.split != nil {
			t.Logf("batch application bound=%t database bound=%t", r.TargetNodeID == c.split.x.ID, r.DatabaseTargetNodeID == c.split.y.ID)
		}
		if r.Blocked || r.TargetNodeID != items[i].node.ID || r.PlanID != plans[i].ID || (c.split != nil && r.DatabaseTargetNodeID != c.split.y.ID) {
			if c.split != nil {
				row := batch.Items[i]
				var plan model.BackupAssetRecoveryPlan
				coreCheck(t, c.db.First(&plan, "id=?", row.PlanID).Error)
				v, err := recovery.LoadGuidedSplit(t.Context(), c.db, plan, "")
				t.Logf("split recheck error=%T management=%s scope=%s launch=%t distinct=%t", err, row.Management, row.DatabaseScope, *row.StartAfterRestore, plan.TargetNodeID != plan.DatabaseTargetNodeID)
				if v != nil {
					t.Logf("verified=%t xBytes=%t yBytes=%t network=%t FS=%t", v.Verified, v.ApplicationBytes > 0, v.DatabaseBytes > 0, v.DatabaseNetwork.ID != "", v.ApplicationFilesystem != "" && v.DatabaseFilesystem != "")
				}
			}
			t.Fatalf("batch placement %d blocked: %v", i, r.Issues)
		}
	}
	if len(items) == 2 {
		t.Log("joint preflight accepted two targets")
		// Replace only the second bound parent after a successful joint check.
		// A new batch observation must keep the independent first item usable.
		parent := items[1].root
		coreCheck(t, os.Rename(parent, parent+"-old"))
		coreCheck(t, os.Mkdir(parent, 0700))
		var changed backupruntime.RecoveryBatchView
		c.post("recovery-batches/preflight", "", "", batch, &changed)
		if len(changed.Items) != 2 || changed.Items[0].Blocked || !changed.Items[1].Blocked || changed.Items[0].PlanID != plans[0].ID || changed.Items[1].PlanID != plans[1].ID {
			t.Fatal("batch did not isolate replaced target")
		}
		if changed.Items[1].TargetNodeID != view.Items[1].TargetNodeID || changed.Items[1].TaskRevision != view.Items[1].TaskRevision || !slices.Contains(changed.Items[1].Issues, backupruntime.RecoveryBatchIssue{Code: "unavailable"}) {
			t.Fatal("second item failed outside target revalidation")
		}
		coreCheck(t, os.Remove(parent))
		coreCheck(t, os.Rename(parent+"-old", parent))
		var restored backupruntime.RecoveryBatchView
		c.post("recovery-batches/preflight", "", "", batch, &restored)
		if len(restored.Items) != 2 || restored.Items[0].Blocked || restored.Items[1].Blocked {
			t.Fatal("restored parent did not clear block")
		}
		t.Log("only changed destination blocked")
	}
	// Deliver the small directory first. Both initial plans must be used
	// within their own validity window, before any successor capture.
	var followups []func()
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		base := "recovery-plans/" + plans[i].ID
		key := coreID()
		payload := map[string]any{"schema_version": 1, "expected_plan_revision": preflights[i].PlanRevision, "preflight_id": preflights[i].PreflightID, "destination": item.name, "start_after_restore": item.launch}
		if item.launch {
			payload["management"] = "compose"
			payload["database_scope"] = "database"
		}
		if os.Getenv("XR_CORE_MODE") == "expiry" && !successor {
			if preflights[i].ExpiresAt == nil {
				t.Fatal("missing preflight expiry")
			}
			c.wait("preflight expired", func() bool { return time.Now().After(*preflights[i].ExpiresAt) })
			data, err := json.Marshal(payload)
			coreCheck(t, err)
			r := httptest.NewRequest(http.MethodPost, "/api/v1/"+base+"/guided-intent", bytes.NewReader(data))
			r.Header.Set("Authorization", "Bearer "+c.token)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Idempotency-Key", key)
			w := httptest.NewRecorder()
			c.router.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Fatalf("expired intent HTTP %d", w.Code)
			}
			var fresh recovery.RecoveryPlanView
			if c.post("recovery-plans/guided", coreID(), "", map[string]any{"schema_version": 1, "repository_id": item.point.RepositoryID, "recovery_point_id": item.point.ID, "catalog_generation_id": item.gen, "target_node_id": item.node.ID, "absolute_destination": filepath.Join(item.root, item.name)}, &fresh) != 201 || fresh.ID == plans[i].ID {
				t.Fatal("fresh plan missing")
			}
			base = "recovery-plans/" + fresh.ID
			var pf recovery.RecoveryPreflightView
			c.post(base+"/preflights", "", "", map[string]any{"schema_version": 1, "expected_revision": fresh.Revision}, &pf)
			if !pf.Persisted || !pf.Eligible || pf.PreflightID == preflights[i].PreflightID {
				t.Fatal("fresh preflight required")
			}
			plans[i] = fresh
			key = coreID()
			payload["expected_plan_revision"] = pf.PlanRevision
			payload["preflight_id"] = pf.PreflightID
			batch.Items[i].PlanID = fresh.ID
			batch.Items[i].PreflightID = pf.PreflightID
			var refreshed backupruntime.RecoveryBatchView
			c.post("recovery-batches/preflight", "", "", batch, &refreshed)
			if len(refreshed.Items) != 1 || refreshed.Items[0].Blocked {
				t.Fatal("fresh batch blocked")
			}
		}
		var intent struct {
			Digest string `json:"intent_digest"`
		}
		c.post(base+"/guided-intent", key, "", payload, &intent)
		code, err := totp.GenerateCode(c.factor, time.Now())
		coreCheck(t, err)
		var proof struct {
			Proof string `json:"proof"`
		}
		c.post("auth/step-up", "", "", map[string]any{"code": code, "step_up_action": auth.StepUpActionAssetGuidedRecover, "intent_digest": intent.Digest}, &proof)
		var job struct {
			ID string `json:"job_id"`
		}
		if c.split == nil {
			c.record("plan", plans[i].ID)
		} else if c.split.mode == "split-drift" {
			c.rejectSplitDrift(base, key, proof.Proof, payload)
			return
		}
		if c.post(base+"/guided-start", key, proof.Proof, payload, &job) != 202 || len(job.ID) != 32 {
			t.Fatal("start receipt missing")
		}
		project := "xirang-" + job.ID
		var delivery backupruntime.GuidedRecoveryDeliveryView
		checkedInventory := false
		var stages splitStageLog
		c.wait("guided delivery terminal", func() bool {
			var err error
			delivery, err = c.runtime.GetGuidedDelivery(t.Context(), c.admin.ID, job.ID)
			coreCheck(t, err)
			terminal := delivery.FinishedAt != nil || delivery.Phase == "failed" || delivery.Phase == "unknown" || delivery.Phase == "succeeded"
			if c.split != nil && stages.observe(c, delivery, terminal) && !terminal && !checkedInventory {
				c.checkSplitItems(job.ID, false)
				checkedInventory = true
			}
			return terminal
		})
		if c.split != nil && !checkedInventory {
			t.Log("no intermediate inventory window observed")
		}
		t.Logf("delivery phase=%s published=%t database=%s business=%s", delivery.Phase, delivery.FilesPublished, delivery.DatabaseStatus, delivery.BusinessStatus)
		if c.split != nil {
			if delivery.Phase != "succeeded" {
				c.splitFailureDetails(job.ID)
			}
			failed := c.verifySplitReceipt(delivery, project)
			c.checkSplitItems(job.ID, true)
			if failed {
				return
			}
		}
		if delivery.Phase != "succeeded" || !delivery.FilesPublished {
			t.Fatalf("delivery phase=%s code=%s stage=%s db=%s", delivery.Phase, delivery.FailureCode, delivery.StoppedStage, delivery.DatabaseStatus)
		}
		if delivery.Destination != item.name || delivery.AbsoluteDestination != filepath.Join(item.root, item.name) || delivery.StartRequested != item.launch {
			t.Fatal("target receipt mismatch")
		}
		var durable model.BackupAssetRecoveryDelivery
		coreCheck(t, c.db.First(&durable, "job_id=?", job.ID).Error)
		if os.Getenv("XR_CORE_MODE") == "limited" {
			if !delivery.FidelityLimited || recovery.GuidedFidelityConfirmed(durable) {
				for _, name := range []string{"sticky-empty", "shared"} {
					var entry model.CatalogEntry
					coreCheck(t, c.db.Where("generation_id=? AND normalized_path=?", item.gen, name).First(&entry).Error)
					info, err := os.Stat(filepath.Join(delivery.AbsoluteDestination, name))
					coreCheck(t, err)
					t.Logf("%s catalog=%s destination=%s", name, entry.Mode, info.Mode())
				}
				t.Fatalf("special mode lost without a limited receipt: limited=%t confirmed=%t", delivery.FidelityLimited, recovery.GuidedFidelityConfirmed(durable))
			}
			c.rejectLimitedMigration(item.task.ID, job.ID)
			continue
		}
		if delivery.FidelityLimited || !recovery.GuidedFidelityConfirmed(durable) {
			t.Fatal("full point has no confirmed complete fidelity receipt")
		}
		if !item.launch {
			if delivery.DatabaseStatus != "not_requested" || len(delivery.Services) != 0 || delivery.AppStarted != nil {
				t.Fatal("unexpected file-only launch")
			}
			data, err := os.ReadFile(filepath.Join(delivery.AbsoluteDestination, "note.txt"))
			coreCheck(t, err)
			want := "history"
			if successor {
				want = "successor"
			}
			for _, path := range []string{"uploads", "empty/nested"} {
				children, err := os.ReadDir(filepath.Join(delivery.AbsoluteDestination, path))
				coreCheck(t, err)
				if len(children) != 0 {
					t.Fatal("empty directory changed")
				}
			}
			child, err := os.ReadFile(filepath.Join(delivery.AbsoluteDestination, "populated/file.txt"))
			coreCheck(t, err)
			if string(child) != "child" {
				t.Fatal("nested file changed")
			}
			if string(data) != want {
				t.Fatal("wrong directory contents")
			}
		} else {
			c.verifyApplication(item, delivery, project, successor)
			if c.split != nil {
				c.recheckSplit(delivery)
			}
		}
		if c.split != nil && !successor {
			verifySplitFollowup(t, c, item, job.ID, delivery)
		} else if !successor && os.Getenv("XR_CORE_MODE") != "restore" {
			followups = append(followups, func() { verifyRecoveryFollowup(t, c, item, job.ID, delivery) })
		}
	}
	for _, followup := range followups {
		followup()
	}
}
