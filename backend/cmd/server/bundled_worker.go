package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/api"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilities"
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

type bundledDefinitionMode uint8

const (
	bundledDefinitionsActive bundledDefinitionMode = iota
	bundledDefinitionsUnavailable
	bundledDefinitionsIndependent
)

type bundledWorkerStartup struct {
	enabled         bool
	fingerprint     string
	file            *os.File
	control         *os.File
	active          bool
	connected       bool
	readDefinitions func() (capabilities.DefinitionStatus, error)
	observeWake     chan struct{}
	observeCancel   context.CancelFunc
	observeDone     chan struct{}
	cancel          context.CancelFunc
	done            chan struct{}
	mu              sync.Mutex
	stopped         bool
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
	// The supervisor supplies this pipe only alongside a verified channel.
	startup.control = bundledDefinitionsControl()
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
	startup.connected = true
	if startup.active && startup.control != nil {
		_, _ = startup.control.WriteString("enable\n")
	}
	file := startup.file
	startup.file = nil
	startup.done = make(chan struct{})
	go func() {
		defer close(startup.done)
		if err := api.ServeBundledWorker(ctx, protocol, api.WorkerRouterConfig{
			JSONMaxBytes: config.ProtocolJSONMaxBytes, ArtifactMaxBytes: config.Sink.ArtifactMaxBytes,
		}, file, api.BundledWorkerSessionHooks{
			Handshake: runtime.BundledWorkerHandshake,
			Confirmed: runtime.BundledWorkerConfirmed,
			CanPull:   runtime.BundledWorkerCanPull,
			Registered: func(request processing.HandshakeRequest, result processing.HandshakeResult) {
				runtime.BundledWorkerRegistered(request, result)
				startup.ack(runtime.BundledDefinitionFingerprint())
			},
			Closed: func() {
				runtime.BundledWorkerClosed()
				startup.connectionClosed()
			},
		}); err != nil && ctx.Err() == nil {
			logger.Module("backup_asset_processing").Warn().Str("stage", "bundled_worker_serve").Msg("备份资产 Worker 连接已停止")
		}
	}()
}

func (startup *bundledWorkerStartup) stop() {
	startup.mu.Lock()
	defer startup.mu.Unlock()
	startup.stopped = true
	if startup.observeCancel != nil {
		startup.observeCancel()
	}
	if startup.active && startup.connected && startup.control != nil {
		_, _ = startup.control.WriteString("disable\n")
	}
	startup.active = false
	if startup.cancel != nil {
		startup.cancel()
	}
}

func (startup *bundledWorkerStartup) join(ctx context.Context) error {
	startup.mu.Lock()
	done, observeDone := startup.done, startup.observeDone
	startup.mu.Unlock()
	for _, ch := range []<-chan struct{}{done, observeDone} {
		if ch == nil {
			continue
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (startup *bundledWorkerStartup) close() {
	startup.stop()
	startup.mu.Lock()
	defer startup.mu.Unlock()
	if startup.file != nil {
		_ = startup.file.Close()
		startup.file = nil
	}
	if startup.control != nil {
		_ = startup.control.Close()
		startup.control = nil
	}
}

func (startup *bundledWorkerStartup) setEnabled(enabled bool) {
	startup.mu.Lock()
	defer startup.mu.Unlock()
	if !startup.stopped {
		startup.setEnabledLocked(enabled)
	}
}

func (startup *bundledWorkerStartup) setEnabledLocked(enabled bool) {
	if startup.active == enabled {
		return
	}
	startup.active = enabled
	if startup.control != nil && startup.connected {
		message := "disable\n"
		if enabled {
			message = "enable\n"
		}
		_, _ = startup.control.WriteString(message)
	}
	if startup.observeWake != nil {
		select {
		case startup.observeWake <- struct{}{}:
		default:
		}
	}
}

func (startup *bundledWorkerStartup) connectionClosed() {
	startup.mu.Lock()
	defer startup.mu.Unlock()
	if startup.connected {
		startup.connected = false
		if startup.control != nil && startup.active {
			_, _ = startup.control.WriteString("disable\n")
		}
	}
}

func (startup *bundledWorkerStartup) ack(fingerprint string) {
	startup.mu.Lock()
	defer startup.mu.Unlock()
	if startup.active && startup.connected && startup.control != nil && validBundledFingerprint(fingerprint) {
		_, _ = fmt.Fprintf(startup.control, "ack %s\n", fingerprint)
	}
}

func (startup *bundledWorkerStartup) observeDefinitions(parent context.Context, dispatcher *alerting.Dispatcher, loadConfig func() (backupasset.ProcessingConfig, error), mode bundledDefinitionMode) {
	startup.mu.Lock()
	if startup.stopped {
		startup.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	done := make(chan struct{})
	startup.observeWake, startup.observeCancel, startup.observeDone = wake, cancel, done
	read := startup.readDefinitions
	if read == nil {
		read = capabilities.ReadDefinitionStatus
	}
	startup.mu.Unlock()
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-ticker.C:
			}
			reconcileBundledDefinitionAlerts(ctx, dispatcher, loadConfig, read, mode)
		}
	}()
}

func reconcileBundledDefinitionAlerts(parent context.Context, dispatcher *alerting.Dispatcher, loadConfig func() (backupasset.ProcessingConfig, error), read func() (capabilities.DefinitionStatus, error), mode bundledDefinitionMode) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	config, err := loadConfig()
	if err != nil {
		if ctx.Err() == nil {
			logger.Module("backup_asset_processing").Warn().Msg("病毒库状态告警协调失败")
		}
		return
	}
	if !config.Enabled || mode == bundledDefinitionsIndependent {
		err = dispatcher.ReconcileBundledDefinitions(ctx, false, time.Time{}, false, time.Now())
	} else if mode == bundledDefinitionsUnavailable {
		// The configured feature remains enabled, but this process has no
		// inherited Worker channel. Preserve any existing alert until a
		// confirmed disable or a later startup can observe the definitions.
		return
	} else {
		status, readErr := read()
		valid := readErr == nil && status.Active.Fingerprint != "" && !status.ActiveInvalid
		err = dispatcher.ReconcileBundledDefinitions(ctx, true, status.Active.BuiltAt, valid, time.Now())
	}
	if err != nil && ctx.Err() == nil {
		logger.Module("backup_asset_processing").Warn().Msg("病毒库状态告警协调失败")
	}
}
