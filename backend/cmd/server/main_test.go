package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xirang/backend/internal/escalation"
	"xirang/backend/internal/lifecycle"
)

func TestConfigureGinMode(t *testing.T) {
	originalMode := gin.Mode()
	t.Cleanup(func() { gin.SetMode(originalMode) })

	for _, tc := range []struct {
		name, appEnv, environment, ginEnv, initialMode, want string
	}{
		{"production default", "production", "", "", gin.DebugMode, gin.ReleaseMode},
		{"undeclared environment", "", "", "", gin.DebugMode, gin.ReleaseMode},
		{"development default", "development", "", "", gin.DebugMode, gin.DebugMode},
		{"development alias", "", "development", "", gin.DebugMode, gin.DebugMode},
		{"app environment precedence", "production", "development", "", gin.DebugMode, gin.ReleaseMode},
		{"explicit production debug", "production", "", "debug", gin.DebugMode, gin.DebugMode},
		{"explicit development release", "development", "", "release", gin.ReleaseMode, gin.ReleaseMode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_ENV", tc.appEnv)
			t.Setenv("ENVIRONMENT", tc.environment)
			t.Setenv("GIN_MODE", tc.ginEnv)
			// Gin reads GIN_MODE during package initialization, before main.
			gin.SetMode(tc.initialMode)
			configureGinMode()
			if got := gin.Mode(); got != tc.want {
				t.Errorf("Gin mode = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRecoveryRuntimeMainDefersRecoveryAuthorizationRoutingToTaskNine(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	if strings.Contains(string(sourceBytes), "RecoveryAuthorization: assetRuntime.RecoveryAuthorization()") {
		t.Fatal("Task 8 main wires the Task 9 Recovery authorization route dependency")
	}
}

func TestMainConstructsCanonicalAlertDispatcherBeforeRecoveryRuntime(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	source := string(sourceBytes)
	if count := strings.Count(source, "alerting.NewDispatcher("); count != 1 {
		t.Fatalf("main.go constructs %d canonical alert dispatchers, want one", count)
	}
	requiredInOrder := []string{
		"alertDispatcher := alerting.NewDispatcher(",
		"alerting.SetDispatcher(alertDispatcher)",
		"assetRuntime, err := backupruntime.New(",
		"AlertDispatcher: alertDispatcher",
	}
	previous := -1
	for _, required := range requiredInOrder {
		index := strings.Index(source, required)
		if index < 0 {
			t.Fatalf("main.go is missing canonical Recovery alert wiring %q", required)
		}
		if index <= previous {
			t.Fatalf("main.go wires %q out of startup order", required)
		}
		previous = index
	}
	if strings.Contains(source, "RecoveryTargetRoots()") {
		t.Fatal("main.go exposes the Task 9 target-root facade before its handlers exist")
	}
}

func TestMainConstructsOneJWTManagerBeforeContentRuntimeAndReusesIt(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	source := string(sourceBytes)
	if count := strings.Count(source, "auth.NewJWTManager("); count != 1 {
		t.Fatalf("main.go constructs %d JWT managers, want exactly one", count)
	}
	requiredInOrder := []string{
		"settingsSvc := settings.NewService(db)",
		"jwtManager := auth.NewJWTManager(cfg.JWTSecret, cfg.JWTTTL)",
		"jwtManager.SetDB(db)",
		"alertDispatcher.BackupAssetSLORules()",
		"assetRuntime, err := backupruntime.New(",
		"SessionRevocations: jwtManager",
		"authService := auth.NewService(db, jwtManager, settingsSvc",
		"JWTManager:            jwtManager",
		"BackupContent:         assetRuntime.ContentService()",
		"BackupContentConfig:",
	}
	previous := -1
	for _, required := range requiredInOrder {
		index := mainSourceIndexIgnoringHorizontalWhitespace(source, required)
		if index < 0 {
			t.Fatalf("main.go is missing shared JWT/Content wiring %q", required)
		}
		if index <= previous {
			t.Fatalf("main.go wires %q out of startup order", required)
		}
		previous = index
	}
	for _, timeout := range []string{
		"ReadHeaderTimeout: 10 * time.Second",
		"ReadTimeout:       30 * time.Second",
		"WriteTimeout:      30 * time.Second",
		"IdleTimeout:       60 * time.Second",
	} {
		if !strings.Contains(source, timeout) {
			t.Fatalf("main.go changed the global HTTP timeout contract %q", timeout)
		}
	}
}

func mainSourceIndexIgnoringHorizontalWhitespace(source, fragment string) int {
	compact := strings.NewReplacer(" ", "", "\t", "").Replace
	return strings.Index(compact(source), compact(fragment))
}

func TestMainShutdownStopsResticAdmissionBeforeHTTPAndCleansUpAfterWorkers(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	source := string(sourceBytes)
	requiredInOrder := []string{
		"cronScheduler.Stop()",
		"taskManager.StopAccepting()",
		"workerServers.StopAccepting()",
		"assetRuntime.StopAccepting()",
		"workerServers.Shutdown(shutdownCtx)",
		"server.Shutdown(shutdownCtx)",
		"stopWorkers(shutdownCtx)",
		"executor.CleanupTempKeyDir()",
	}
	previous := -1
	for _, required := range requiredInOrder {
		index := strings.Index(source, required)
		if index < 0 {
			t.Fatalf("main.go is missing shutdown operation %q", required)
		}
		if index <= previous {
			t.Fatalf("main.go runs shutdown operation %q out of order", required)
		}
		previous = index
	}
	workerRuntime := strings.Index(source, "\t\tassetRuntime,")
	workerManager := strings.Index(source, "\t\ttaskManager,")
	if workerRuntime < 0 || workerManager < 0 || workerRuntime >= workerManager {
		t.Fatal("asset runtime must start before Task Manager so reverse shutdown drains consumers first")
	}
}

type drainOwner struct {
	started chan context.Context
	drain   func(context.Context, context.Context) error
}

func (o drainOwner) Run(ctx context.Context) { o.started <- ctx }

func (o drainOwner) Shutdown(stop context.Context) error { return o.drain(<-o.started, stop) }

func TestShutdownCancelsIdleLoopsBeforeDrainingLiveOwners(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	engine := escalation.NewEngine(nil, nil, nil, nil)
	engine.SetTickInterval(time.Hour)
	taskDrained := false
	assetDrained := false
	assets := drainOwner{make(chan context.Context, 1), func(run, deadline context.Context) error {
		if !taskDrained || run.Err() != nil {
			t.Error("asset owner must stay live through task drain")
		}
		assetDrained = true
		return nil
	}}
	tasks := drainOwner{make(chan context.Context, 1), func(run, deadline context.Context) error {
		if run.Err() != nil || deadline.Err() != nil || engine.Shutdown(deadline) != nil {
			t.Error("idle loop consumed the drain budget or cancelled task ownership")
		}
		taskDrained = true
		return nil
	}}
	shutdown := startWorkers(parent, []lifecycle.Worker{assets, tasks}, []lifecycle.Worker{engine})
	shutdown(stop)
	if !assetDrained || stop.Err() != nil || parent.Err() != nil {
		t.Fatal("shutdown did not finish with a live hub and remaining drain budget")
	}
}

func TestMainUsesDedicatedAuthenticatedWorkerServers(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	source := string(sourceBytes)
	required := []string{
		"startWorkerHTTPServers(assetRuntime)",
		"api.NewWorkerRouter(",
		"processing.ListenLocalWorker(",
		"processing.ListenRemoteWorker(",
		"ConnContext:       api.WorkerConnContext",
	}
	for _, value := range required {
		if !strings.Contains(source, value) {
			t.Fatalf("main.go omitted dedicated Worker server boundary %q", value)
		}
	}
	startup := strings.Index(source, "assetRuntime.StartupPass(context.Background())")
	worker := strings.Index(source, "startWorkerHTTPServers(assetRuntime)")
	public := strings.Index(source, "router := api.NewRouter(")
	if startup < 0 || worker <= startup || public <= worker {
		t.Fatalf("Worker listener startup order invalid: runtime=%d worker=%d public=%d", startup, worker, public)
	}
}

func TestNewWorkerHTTPServerHasDedicatedBoundsAndConnContext(t *testing.T) {
	server := newWorkerHTTPServer(http.NotFoundHandler())
	if server == nil || server.Handler == nil || server.ConnContext == nil {
		t.Fatal("dedicated Worker HTTP server omitted handler or authenticated ConnContext")
	}
	for name, value := range map[string]time.Duration{
		"read header": server.ReadHeaderTimeout,
		"read":        server.ReadTimeout,
		"write":       server.WriteTimeout,
		"idle":        server.IdleTimeout,
	} {
		if value <= 0 || value > 30*time.Minute {
			t.Fatalf("Worker %s timeout=%s is unbounded", name, value)
		}
	}
}

func TestMainUsesDedicatedAuthenticatedUpdaterServerBeforePublicServing(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	source := string(sourceBytes)
	for _, required := range []string{
		"startUpdaterHTTPServer(assetRuntime)",
		"api.NewWorkerUpdaterRouter(",
		"processingupdater.ListenLocalUpdater(",
		"ConnContext:       api.UpdaterConnContext",
		"updaterServer.StopAccepting()",
		"updaterServer.Shutdown(shutdownCtx)",
	} {
		if !strings.Contains(source, required) {
			t.Fatalf("main.go omitted dedicated updater server boundary %q", required)
		}
	}
	startup := strings.Index(source, "assetRuntime.StartupPass(context.Background())")
	updater := strings.Index(source, "startUpdaterHTTPServer(assetRuntime)")
	public := strings.Index(source, "router := api.NewRouter(")
	if startup < 0 || updater <= startup || public <= updater {
		t.Fatalf("updater listener startup order invalid: runtime=%d updater=%d public=%d", startup, updater, public)
	}
}

func TestNewUpdaterHTTPServerHasIndependentBoundsAndConnContext(t *testing.T) {
	server := newUpdaterHTTPServer(http.NotFoundHandler())
	if server == nil || server.Handler == nil || server.ConnContext == nil {
		t.Fatal("dedicated updater HTTP server omitted handler or authenticated ConnContext")
	}
	for name, value := range map[string]time.Duration{
		"read header": server.ReadHeaderTimeout,
		"read":        server.ReadTimeout,
		"write":       server.WriteTimeout,
		"idle":        server.IdleTimeout,
	} {
		if value <= 0 || value > 15*time.Minute {
			t.Fatalf("updater %s timeout=%s is unbounded", name, value)
		}
	}
}

func TestMainGatesDrillSchedulerOnTransportAvailability(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	source := string(sourceBytes)
	availability := strings.Index(source, "if taskManager.DrillAvailable()")
	start := strings.Index(source, "taskManager.StartDrillLoop()")
	if availability < 0 || start < 0 {
		t.Fatal("main.go must check drill transport availability before starting the drill scheduler")
	}
	if start <= availability {
		t.Fatal("main.go starts the drill scheduler before checking transport availability")
	}
	if strings.Count(source, "taskManager.StartDrillLoop()") != 1 {
		t.Fatal("main.go must have exactly one availability-gated drill scheduler start")
	}
	gatedBlock := source[availability:]
	blockEnd := strings.Index(gatedBlock, "\n\t}\n")
	if blockEnd < 0 || !strings.Contains(gatedBlock[:blockEnd], "taskManager.StartDrillLoop()") {
		t.Fatal("main.go drill scheduler start is not inside the availability guard")
	}
	if !strings.Contains(gatedBlock[:blockEnd], "taskManager.DrillAvailable()") {
		t.Fatal("main.go drill scheduler guard does not use Manager.DrillAvailable")
	}
}
