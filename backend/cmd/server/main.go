package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/anomaly"
	"xirang/backend/internal/api"
	"xirang/backend/internal/api/handlers"
	"xirang/backend/internal/auth"
	"xirang/backend/internal/automation"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/processing"
	processingupdater "xirang/backend/internal/backupasset/processing/updater"
	"xirang/backend/internal/backupasset/provider"
	backupruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/backuphealth"
	"xirang/backend/internal/bootstrap"
	"xirang/backend/internal/config"
	"xirang/backend/internal/cronbackup"
	"xirang/backend/internal/database"
	"xirang/backend/internal/escalation"
	"xirang/backend/internal/lifecycle"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/reporting"
	"xirang/backend/internal/settings"
	"xirang/backend/internal/slo"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/scheduler"
	"xirang/backend/internal/util"
	"xirang/backend/internal/version"
	"xirang/backend/internal/ws"
)

// configureGinMode keeps Gin's explicit mode and development defaults while
// avoiding debug mode for an otherwise hardened production startup.
func configureGinMode() {
	if os.Getenv("GIN_MODE") == "" && util.IsProductionEnv() {
		gin.SetMode(gin.ReleaseMode)
	}
}

// @title           Xirang API
// @version         1.0
// @description     息壤 — 服务器运维管理平台 API
// @host            localhost:8080
// @BasePath        /api/v1
// @securityDefinitions.apikey Bearer
// @in header
// @name Authorization
// @description JWT Bearer token (格式: Bearer <token>)
func main() {
	started := time.Now()
	configureGinMode()
	bundled := newBundledWorkerStartup(os.Args[1:])
	defer bundled.close()
	logger.Init(os.Getenv("LOG_LEVEL"))
	log := logger.Module("main")
	last := started
	stage := func(name string) {
		now := time.Now()
		log.Info().Str("stage", name).Int64("elapsed_ms", now.Sub(last).Milliseconds()).
			Int64("total_ms", now.Sub(started).Milliseconds()).Msg("Core 启动阶段完成")
		last = now
	}
	stage("channel_and_logger")
	log.Info().
		Str("version", version.Version).
		Str("commit", version.GitCommit).
		Str("built", version.BuildTime).
		Msg("Xirang 启动")

	// Two-tier configuration model:
	//   - config.Config (below): startup-critical env vars, immutable after Load().
	//     These are the "hard" boot defaults (DB, JWT, listen addr, SSH policy).
	//   - settings.Service: runtime-configurable DB-backed values, mutable via API.
	//     Resolution: DB value > env var > code default.
	//     See internal/settings/service.go for the full registry and precedence.
	cfg, err := config.Load()
	if err != nil {
		log.Fatal().Err(err).Msg("加载配置失败")
	}

	db, err := database.Open(cfg)
	if err != nil {
		log.Fatal().Err(err).Msg("连接数据库失败")
	}

	stage("config_and_database")
	if err := bootstrap.AutoMigrate(db, cfg.DBType); err != nil {
		log.Fatal().Err(err).Msg("执行数据库迁移失败")
	}
	stage("migrations")
	if err := backuphealth.RegisterBackupCompletionCollector(db); err != nil {
		log.Fatal().Err(err).Msg("注册备份完成指标失败")
	}
	if err := bootstrap.SeedUsers(db); err != nil {
		log.Fatal().Err(err).Msg("初始化管理员账号失败")
	}
	bootstrap.SeedPolicyTemplates(db)

	if err := alerting.ValidateConfig(); err != nil {
		log.Fatal().Err(err).Msg("alerting 配置校验失败")
	}

	// 自动将 v1（SHA-256 KDF）加密数据迁移到 v2（Argon2id KDF）
	if bootstrap.HasV1EncryptedData(db) {
		if err := bootstrap.MigrateEncryptionV1ToV2(db); err != nil {
			log.Error().Err(err).Msg("加密数据迁移失败，v1 数据仍可正常解密")
		}
	}
	// Drill verify scripts were plain at rest before model hooks; always encrypt
	// residual plaintext (idempotent). Failure must abort startup — otherwise
	// scripts may remain readable at rest with no health signal.
	if err := bootstrap.EncryptPlaintextPolicyDrillScripts(db); err != nil {
		log.Fatal().Err(err).Msg("策略演练脚本明文加密失败，拒绝启动")
	}
	if err := bootstrap.MigrateLegacyResticTaskConfigs(db); err != nil {
		log.Fatal().Err(err).Msg("Restic 历史任务配置迁移失败，拒绝启动")
	}
	if err := bootstrap.EncryptPlaintextTaskExecutorConfigs(db); err != nil {
		log.Fatal().Err(err).Msg("任务配置明文加密失败，拒绝启动")
	}

	hub := ws.NewHub(db, cfg.AllowedOrigins, cfg.WSAllowEmptyOrigin)
	hubCtx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()
	go hub.Run(hubCtx)

	cronScheduler := scheduler.NewCronScheduler()
	cronScheduler.Start()
	defer cronScheduler.Stop()

	settingsSvc := settings.NewService(db)
	if configErr := bundled.selectProcessing(backupasset.NewFoundationService(settingsSvc).ProcessingConfig); configErr != nil {
		log.Fatal().Err(configErr).Msg("解析备份资产 Worker 配置失败")
	}
	sshutil.SetAutoAcceptNewHostsSource(func() string {
		return settingsSvc.GetEffective(sshutil.AutoAcceptNewHostsSettingKey)
	})
	jwtManager := auth.NewJWTManager(cfg.JWTSecret, cfg.JWTTTL)
	jwtManager.SetDB(db)
	escSvc := escalation.NewService(db)

	// alertDispatcher is the canonical Dispatcher. Recovery reconciliation also
	// uses it, so construct it before the backup runtime composition root.
	alertDispatcher := alerting.NewDispatcher(db, settingsSvc, func(alert model.Alert) (*alerting.EscalationPolicySummary, error) {
		policy, err := escSvc.ResolvePolicyForAlert(hubCtx, alert)
		if err != nil {
			return nil, err
		}
		if policy == nil {
			return nil, nil
		}
		return &alerting.EscalationPolicySummary{Enabled: policy.Enabled, MinSeverity: policy.MinSeverity}, nil
	})
	alerting.SetDispatcher(alertDispatcher)
	log.Info().Int("backup_asset_slo_rules", len(alertDispatcher.BackupAssetSLORules())).
		Msg("备份资产 SLO 规则已按 backup_assets.enabled 解析")
	assetRuntime, err := backupruntime.New(backupruntime.Dependencies{
		DB: db, Settings: settingsSvc, SessionRevocations: jwtManager, AlertDispatcher: alertDispatcher,
		BundledProcessingFingerprint: bundled.fingerprint,
		ToolBinaries: provider.ToolBinaries{
			Restic: util.GetEnvOrDefault("RESTIC_BINARY", "restic"),
			Rclone: util.GetEnvOrDefault("RCLONE_BINARY", "rclone"),
		},
	})
	if err != nil {
		log.Fatal().Err(err).Msg("构建备份资产运行时失败")
	}
	definitionMode := bundledDefinitionsActive
	if !bundled.enabled {
		definitionMode = bundledDefinitionsIndependent
	} else if bundled.file == nil {
		definitionMode = bundledDefinitionsUnavailable
	}
	bundled.observeDefinitions(hubCtx, alertDispatcher, assetRuntime.ProcessingConfig, definitionMode)
	if bundled.enabled && bundled.file != nil {
		assetRuntime.SetBundledDefinitionsEnabledHook(func(enabled bool) {
			bundled.setEnabled(enabled)
			if enabled {
				bundled.ack(assetRuntime.BundledDefinitionFingerprint())
			}
		})
		assetRuntime.SetBundledWorkerStarter(func(config backupasset.ProcessingConfig, protocol *processing.WorkerProtocolService) {
			bundled.start(hubCtx, assetRuntime, config, protocol)
		})
	}
	raiser := alerting.DefaultRaiser{DB: db}

	// 自动化规则引擎 —— 在任务/异常事件发生时匹配规则并执行动作
	autoDispatcher := automation.NewDispatcher(db)

	// Engine
	escEngine := escalation.NewEngine(
		db, escSvc,
		// Silence check is gated by the delay-elapsed guard in engine.evaluate, so
		// ActiveSilences is only queried when a level is actually ready to fire, not
		// per tick per alert. The N+1 is therefore bounded to firing events only.
		func(alert model.Alert) *model.Silence {
			sils, err := alerting.ActiveSilences(db, time.Now())
			if err != nil {
				return nil
			}
			var node model.Node
			if alert.NodeID > 0 {
				if err := db.First(&node, alert.NodeID).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					logger.Module("alerting").Warn().Err(err).Uint("node_id", alert.NodeID).Msg("静默检查时查询节点失败")
				}
			}
			return alerting.MatchSilence(alert, node, sils, time.Now())
		},
		// dispatcher - fires the level's integration list via DefaultRaiser
		raiser,
	)

	// Snapshot-diff anomaly sink and event retention.
	anomalySink := anomaly.NewSink(db, settingsSvc, func(_ *gorm.DB, nodeID uint, severity, errorCode, message string) (uint, bool, error) {
		return raiser.RaiseAnomalyAlert(alerting.AnomalyAlertInput{
			NodeID: nodeID, Severity: severity, ErrorCode: errorCode, Message: message,
		})
	}, autoDispatcher)
	anomalyRetention := anomaly.NewRetentionWorker(db, settingsSvc)

	executorFactory := executor.NewFactoryWithPublicationStrategies(
		cfg.RsyncBinary,
		assetRuntime.ResticPublicationStrategy(),
		assetRuntime.RsyncTreePublicationStrategy(),
		assetRuntime.RclonePublicationStrategy(),
	)
	legacyRestic, ok := executorFactory.Resolve("restic").(*executor.ResticExecutor)
	if !ok {
		log.Fatal().Msg("Restic legacy adapter type mismatch")
	}
	taskManager := task.NewManager(db, executorFactory, hub, cronScheduler, settingsSvc, alertDispatcher, cfg.TaskTrafficRetentionDays, cfg.TaskRunRetentionDays)
	taskManager.SetReservedRuntimeSourceValidator(assetRuntime.ValidateReservedRuntimeOperand)
	taskManager.SetPublicationCoordinator(assetRuntime.PublicationCoordinator())
	taskManager.SetLineageGuard(assetRuntime.LineageGuard())
	taskManager.SetBackupSourceCompletionObserver(assetRuntime.RepositoryService())
	taskManager.SetNodeWriteAdmission(assetRuntime.NodeWriteCoordinator())
	taskManager.SetLegacyBlockRecorder(assetRuntime.LegacyBlockRecorder())
	taskManager.SetAnomalySink(anomalySink)
	taskManager.SetExactAnomalyAnalyzer(func(ctx context.Context, taskEntity model.Task, runID uint, currentID, previousID string) ([]anomaly.Finding, error) {
		return anomaly.AnalyzeSnapshotDiffExact(ctx, db, taskEntity, runID, currentID, previousID, assetRuntime.LineageGuard(), legacyRestic)
	})
	taskManager.SetAutomationDispatcher(autoDispatcher)
	autoDispatcher.SetTaskTriggerer(taskManager)
	autoDispatcher.SetPolicyController(taskManager)
	if err := assetRuntime.SetCommitObserver(taskManager); err != nil {
		log.Fatal().Err(err).Msg("配置备份资产提交观察器失败")
	}
	if err := assetRuntime.SetInterruptedRunReporter(taskManager); err != nil {
		log.Fatal().Err(err).Msg("配置备份资产中断对账失败")
	}
	if err := assetRuntime.SetInterruptedRunReadiness(taskManager); err != nil {
		log.Fatal().Err(err).Msg("配置备份资产中断就绪检查失败")
	}
	stage("services")
	if err := assetRuntime.StartupPass(context.Background()); err != nil {
		log.Fatal().Err(err).Msg("备份资产启动对账失败")
	}
	stage("asset_runtime")
	var workerServers *workerHTTPServerSet
	var updaterServer *updaterHTTPServer
	if !bundled.enabled {
		var workerServerErr error
		workerServers, workerServerErr = startWorkerHTTPServers(assetRuntime)
		if workerServerErr != nil {
			log.Warn().Str("stage", "worker_listener_startup").Msg("备份资产 Worker 监听器未完全启动，核心服务继续运行")
		}
		var updaterServerErr error
		updaterServer, updaterServerErr = startUpdaterHTTPServer(assetRuntime)
		if updaterServerErr != nil {
			log.Warn().Str("stage", "updater_listener_startup").Msg("备份资产 updater 监听器未启动，核心服务继续运行")
		}
	}
	if err := taskManager.LoadSchedules(context.Background()); err != nil {
		log.Fatal().Err(err).Msg("加载定时任务失败")
	}
	if taskManager.DrillAvailable() {
		taskManager.StartDrillLoop()
	} else {
		log.Info().Msg("恢复演练调度循环未启动：安全传输尚未配置")
	}

	taskRetention := task.NewRetentionWorker(settingsSvc, taskManager)

	reportScheduler := reporting.NewScheduler(db)

	retryWorker := alerting.NewRetryWorker(db)
	guidedRecoveryNotifications := alerting.NewGuidedRecoveryNotificationWorker(db)
	if err := guidedRecoveryNotifications.Initialize(context.Background()); err != nil {
		log.Warn().Msg("恢复通知基线暂不可用，后台将重试")
	}

	cronBackupConfig, cronBackupConfigErr := cronbackup.LoadConfig(db.Name())
	if cronBackupConfigErr != nil {
		log.Warn().Msg("cron backup health disabled: invalid configuration")
	}
	cronBackupWorker := alerting.NewCronBackupWorker(db, alertDispatcher, cronBackupConfig)

	silenceRetention := alerting.NewSilenceRetentionWorker(db, settingsSvc)

	sloEvaluator := slo.NewEvaluator(db, raiser)

	stopWorkers := startWorkers(hubCtx, []lifecycle.Worker{
		assetRuntime,
		taskManager,
	}, []lifecycle.Worker{
		taskRetention,
		reportScheduler,
		retryWorker,
		guidedRecoveryNotifications,
		cronBackupWorker,
		silenceRetention,
		sloEvaluator,
		anomalyRetention,
		escEngine,
	})

	authService := auth.NewService(db, jwtManager, settingsSvc, auth.LoginSecurityConfig{
		FailLockThreshold:       cfg.LoginFailLockThreshold,
		FailLockDuration:        cfg.LoginFailLockDuration,
		GlobalFailLockThreshold: cfg.LoginGlobalFailLockThreshold,
		GlobalFailLockDuration:  cfg.LoginGlobalFailLockDuration,
	})

	router := api.NewRouter(api.Dependencies{
		AppContext:        hubCtx,
		DB:                db,
		AuthService:       authService,
		JWTManager:        jwtManager,
		TaskManager:       taskManager,
		Hub:               hub,
		SettingsService:   settingsSvc,
		AllowedOrigins:    cfg.AllowedOrigins,
		LoginRateLimit:    cfg.LoginRateLimit,
		LoginRateWindow:   cfg.LoginRateWindow,
		RetryWorker:       retryWorker,
		AlertDispatcher:   alertDispatcher,
		MetricsToken:      cfg.MetricsToken,
		MetricsRateLimit:  cfg.MetricsRateLimit,
		TrustedProxies:    cfg.TrustedProxies,
		MetricsRateWindow: cfg.MetricsRateWindow,
		BackupAssets:      assetRuntime,
		BackupContent:     assetRuntime.ContentService(),
		BackupContentConfig: func(context.Context) (handlers.BackupContentHandlerConfig, error) {
			contentConfig, contentConfigErr := assetRuntime.ContentConfig()
			if contentConfigErr != nil {
				return handlers.BackupContentHandlerConfig{}, contentConfigErr
			}
			return handlers.BackupContentHandlerConfig{
				TicketTimeout: contentConfig.TicketTimeout, AllowInsecureLoopback: contentConfig.AllowInsecureLoopback,
				AllowInsecurePrivateNetwork: contentConfig.AllowInsecurePrivateNetwork,
			}, nil
		},
		LegacyResticSnapshots: legacyRestic,
		SnapshotDiffRunner:    legacyRestic,
	})

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		stage("http_setup")
		log.Info().Str("addr", cfg.ListenAddr).Msg("后端服务启动")
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal().Err(err).Msg("服务异常退出")
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Info().Msg("收到退出信号，开始优雅关闭")

	cronScheduler.Stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bundled.stop()
	if err := bundled.join(shutdownCtx); err != nil {
		log.Warn().Str("stage", "bundled_worker_shutdown").Msg("内置 Worker 会话未在宽限期内结束")
	}
	taskManager.StopAccepting()
	if err := workerServers.StopAccepting(); err != nil {
		log.Warn().Str("stage", "worker_listener_close").Msg("备份资产 Worker 监听器关闭不完整")
	}
	if err := updaterServer.StopAccepting(); err != nil {
		log.Warn().Str("stage", "updater_listener_close").Msg("备份资产 updater 监听器关闭不完整")
	}
	assetRuntime.StopAccepting()

	if err := workerServers.Shutdown(shutdownCtx); err != nil {
		log.Warn().Str("stage", "worker_http_shutdown").Msg("备份资产 Worker 请求未在宽限期内完成")
	}
	if err := updaterServer.Shutdown(shutdownCtx); err != nil {
		log.Warn().Str("stage", "updater_http_shutdown").Msg("备份资产 updater 请求未在宽限期内完成")
	}
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Error().Err(err).Msg("优雅关闭失败，强制退出")
	}

	stopWorkers(shutdownCtx)
	if err := alertDispatcher.DrainDeliveries(shutdownCtx); err != nil {
		log.Warn().Err(err).Msg("告警投递未在宽限期内结束")
	}
	// Temporary keys remain available through the bounded task/provider drain.
	executor.CleanupTempKeyDir()
	hubCancel()
}

// Background loops need cancellation before Shutdown can join them. The task
// and asset owners drive their own shutdown and still need the live hub and
// recovery graph while draining admitted work.
func startWorkers(parent context.Context, owners, loops []lifecycle.Worker) func(context.Context) {
	for _, owner := range owners {
		go owner.Run(parent)
	}
	ctx, cancel := context.WithCancel(parent)
	for _, loop := range loops {
		go loop.Run(ctx)
	}
	return func(deadline context.Context) {
		cancel()
		log := logger.Module("main")
		for _, group := range [][]lifecycle.Worker{loops, owners} {
			for i := len(group) - 1; i >= 0; i-- {
				if err := group[i].Shutdown(deadline); err != nil {
					log.Warn().Err(err).Str("worker", fmt.Sprintf("%T", group[i])).Msg("shutdown worker failed")
				}
			}
		}
	}
}

type workerHTTPServerSet struct {
	mu        sync.Mutex
	servers   []*http.Server
	listeners []net.Listener
}

const (
	assetWorkerUpdaterSocket = "/run/xirang/asset-worker-updater.sock"
	assetWorkerUpdaterUID    = uint32(10002)
	assetWorkerUpdaterGID    = uint32(10002)
)

type updaterHTTPServer struct {
	mu       sync.Mutex
	server   *http.Server
	listener net.Listener
}

func startUpdaterHTTPServer(runtime *backupruntime.Runtime) (*updaterHTTPServer, error) {
	result := &updaterHTTPServer{}
	if runtime == nil {
		return result, nil
	}
	config, err := runtime.ProcessingConfig()
	if err != nil {
		return result, err
	}
	if !config.Enabled || !config.Updater.Enabled {
		return result, nil
	}
	handler, err := api.NewWorkerUpdaterRouter(runtime, api.WorkerUpdaterRouterConfig{
		JSONMaxBytes: config.ProtocolJSONMaxBytes,
	})
	if err != nil {
		return result, err
	}
	listener, err := processingupdater.ListenLocalUpdater(processingupdater.LocalUpdaterTransportConfig{
		SocketPath: assetWorkerUpdaterSocket, ExpectedPeerUID: assetWorkerUpdaterUID, ExpectedPeerGID: assetWorkerUpdaterGID,
	})
	if err != nil {
		return result, err
	}
	server := newUpdaterHTTPServer(handler)
	result.server = server
	result.listener = listener
	go func() {
		if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) &&
			!errors.Is(serveErr, net.ErrClosed) {
			logger.Module("backup_asset_processing").Warn().Str("transport", "updater_uds").
				Str("stage", "serve").Msg("备份资产 updater 监听器停止")
		}
	}()
	return result, nil
}

func newUpdaterHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ConnContext:       api.UpdaterConnContext,
		ErrorLog:          stdlog.New(io.Discard, "", 0),
	}
}

func (server *updaterHTTPServer) StopAccepting() error {
	if server == nil {
		return nil
	}
	server.mu.Lock()
	listener := server.listener
	server.listener = nil
	server.mu.Unlock()
	if listener == nil {
		return nil
	}
	if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}

func (server *updaterHTTPServer) Shutdown(ctx context.Context) error {
	if server == nil || server.server == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return server.server.Shutdown(ctx)
}

func startWorkerHTTPServers(runtime *backupruntime.Runtime) (*workerHTTPServerSet, error) {
	servers := &workerHTTPServerSet{}
	if runtime == nil {
		return servers, nil
	}
	config, err := runtime.ProcessingConfig()
	if err != nil {
		return servers, err
	}
	if !config.Enabled || (!config.LocalWorker.Enabled && !config.RemoteWorker.Enabled) {
		return servers, nil
	}
	protocol := runtime.WorkerProtocol()
	if protocol == nil {
		return servers, nil
	}
	handler, err := api.NewWorkerRouter(protocol, api.WorkerRouterConfig{
		JSONMaxBytes: config.ProtocolJSONMaxBytes, ArtifactMaxBytes: config.Sink.ArtifactMaxBytes,
	})
	if err != nil {
		return servers, err
	}
	var startupErrors []error
	if config.LocalWorker.Enabled {
		listener, listenErr := processing.ListenLocalWorker(processing.LocalTransportConfig{SocketPath: config.LocalWorker.Socket})
		if listenErr != nil {
			startupErrors = append(startupErrors, listenErr)
		} else {
			servers.serve("local", listener, handler)
		}
	}
	if config.RemoteWorker.Enabled {
		listener, listenErr := processing.ListenRemoteWorker(processing.RemoteTransportConfig{
			Enabled: true, ListenAddress: config.RemoteWorker.ListenAddress,
			ServerCertFile: config.RemoteWorker.ServerCertFile, ServerKeyFile: config.RemoteWorker.ServerKeyFile,
			ClientCAFile: config.RemoteWorker.ClientCAFile, TrustDomain: config.RemoteWorker.TrustDomain,
		})
		if listenErr != nil {
			startupErrors = append(startupErrors, listenErr)
		} else {
			servers.serve("mtls", listener, handler)
		}
	}
	return servers, errors.Join(startupErrors...)
}

func newWorkerHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Minute,
		WriteTimeout:      30 * time.Minute,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ConnContext:       api.WorkerConnContext,
		ErrorLog:          stdlog.New(io.Discard, "", 0),
	}
}

func (servers *workerHTTPServerSet) serve(kind string, listener net.Listener, handler http.Handler) {
	server := newWorkerHTTPServer(handler)
	servers.mu.Lock()
	servers.servers = append(servers.servers, server)
	servers.listeners = append(servers.listeners, listener)
	servers.mu.Unlock()
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			logger.Module("backup_asset_processing").Warn().Str("transport", kind).Str("stage", "serve").Msg("备份资产 Worker 监听器停止")
		}
	}()
}

func (servers *workerHTTPServerSet) StopAccepting() error {
	if servers == nil {
		return nil
	}
	servers.mu.Lock()
	listeners := append([]net.Listener(nil), servers.listeners...)
	servers.listeners = nil
	servers.mu.Unlock()
	var closeErrors []error
	for _, listener := range listeners {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			closeErrors = append(closeErrors, err)
		}
	}
	return errors.Join(closeErrors...)
}

func (servers *workerHTTPServerSet) Shutdown(ctx context.Context) error {
	if servers == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	servers.mu.Lock()
	values := append([]*http.Server(nil), servers.servers...)
	servers.mu.Unlock()
	var shutdownErrors []error
	for _, server := range values {
		if err := server.Shutdown(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	return errors.Join(shutdownErrors...)
}
