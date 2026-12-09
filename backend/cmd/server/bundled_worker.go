package main

import (
	"context"
	"os"
	"sync"
	"syscall"

	"xirang/backend/internal/api"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/processing"
	backupruntime "xirang/backend/internal/backupasset/runtime"
	"xirang/backend/internal/logger"
)

func legacyProcessingSelected(config backupasset.ProcessingConfig) bool {
	return config.LocalWorker.Enabled || config.RemoteWorker.Enabled || config.Updater.Enabled
}

// selectProcessing preserves the ordinary Core path and resolves the legacy
// configuration whenever the supervisor requested bundled mode, even if its
// endpoint or fingerprint could not be verified.
func (startup *bundledWorkerStartup) selectProcessing(load func() (backupasset.ProcessingConfig, error)) error {
	if !startup.enabled {
		return nil
	}
	config, err := load()
	if err != nil {
		return err
	}
	if legacyProcessingSelected(config) {
		startup.close()
		startup.enabled = false
		startup.fingerprint = ""
	}
	return nil
}

const bundledWorkerFingerprintEnv = "XIRANG_BUNDLED_PROCESSING_FINGERPRINT"

type bundledWorkerStartup struct {
	enabled     bool
	fingerprint string
	file        *os.File
	cancel      context.CancelFunc
	done        chan struct{}
	mu          sync.Mutex
	stopped     bool
}

// The launcher is the only source of this descriptor. Its root-created socket
// is checked before the supplied image fingerprint is used by the runtime.
func newBundledWorkerStartup(args []string) *bundledWorkerStartup {
	startup := &bundledWorkerStartup{enabled: len(args) == 1 && args[0] == "--bundled-worker"}
	fingerprint := os.Getenv(bundledWorkerFingerprintEnv)
	_ = os.Unsetenv(bundledWorkerFingerprintEnv)
	if !startup.enabled {
		return startup
	}
	duplicate, err := syscall.Dup(3)
	if err != nil {
		return startup
	}
	conn, err := processing.AcceptBundledWorkerConn(os.NewFile(uintptr(duplicate), "bundled-worker-check"))
	if err != nil {
		return startup
	}
	_ = conn.Close()
	file := os.NewFile(3, "bundled-worker-core")
	if !validBundledFingerprint(fingerprint) {
		_ = file.Close()
		return startup
	}
	// ExtraFiles intentionally clears close-on-exec in the launched Core. Keep
	// the verified endpoint private to Core while it waits to serve the Worker.
	syscall.CloseOnExec(3)
	startup.file, startup.fingerprint = file, fingerprint
	return startup
}

func validBundledFingerprint(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, digit := range value {
		if (digit < '0' || digit > '9') && (digit < 'a' || digit > 'f') {
			return false
		}
	}
	return true
}

func (startup *bundledWorkerStartup) start(parent context.Context, runtime *backupruntime.Runtime, config backupasset.ProcessingConfig, protocol *processing.WorkerProtocolService) {
	startup.mu.Lock()
	defer startup.mu.Unlock()
	if startup.stopped || startup.file == nil || protocol == nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	startup.cancel = cancel
	file := startup.file
	startup.file = nil
	startup.done = make(chan struct{})
	go func() {
		defer close(startup.done)
		if err := api.ServeBundledWorker(ctx, protocol, api.WorkerRouterConfig{
			JSONMaxBytes: config.ProtocolJSONMaxBytes, ArtifactMaxBytes: config.Sink.ArtifactMaxBytes,
		}, file, api.BundledWorkerSessionHooks{
			CanPull:    runtime.BundledWorkerCanPull,
			Registered: runtime.BundledWorkerRegistered,
			Closed:     runtime.BundledWorkerClosed,
		}); err != nil && ctx.Err() == nil {
			logger.Module("backup_asset_processing").Warn().Str("stage", "bundled_worker_serve").Msg("备份资产 Worker 连接已停止")
		}
	}()
}

func (startup *bundledWorkerStartup) stop() {
	startup.mu.Lock()
	defer startup.mu.Unlock()
	startup.stopped = true
	if startup.cancel != nil {
		startup.cancel()
	}
}

func (startup *bundledWorkerStartup) join(ctx context.Context) error {
	startup.mu.Lock()
	done := startup.done
	startup.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (startup *bundledWorkerStartup) close() {
	startup.stop()
	startup.mu.Lock()
	defer startup.mu.Unlock()
	if startup.file != nil {
		_ = startup.file.Close()
		startup.file = nil
	}
}
