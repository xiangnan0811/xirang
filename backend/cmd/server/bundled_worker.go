package main

import (
	"context"
	"fmt"
	"io"
	"net"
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
	lifecycle       net.Conn
	spares          []*os.File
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
	slots := len(args) == 2 && args[1] == processing.BundledSlotsArgument
	startup := &bundledWorkerStartup{enabled: (len(args) == 1 || slots) && args[0] == "--bundled-worker"}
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
	if slots {
		for i := 1; i < processing.BundledWorkerSlots; i++ {
			fd := 5 + i
			syscall.CloseOnExec(fd)
			startup.spares = append(startup.spares, os.NewFile(uintptr(fd), "bundled-worker-spare"))
		}
		startup.lifecycle, err = processing.AcceptBundledWorkerConn(os.NewFile(5, "bundled-lifecycle"))
		if err != nil {
			startup.close()
			startup.fingerprint = ""
		}
	}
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
	files := append([]*os.File{startup.file}, startup.spares...)
	startup.file, startup.spares = nil, nil
	startup.done = make(chan struct{})
	go func() {
		defer close(startup.done)
		startup.serveSlots(ctx, files, func(file *os.File, index int) error {
			registered := false
			return api.ServeBundledWorker(ctx, protocol, api.WorkerRouterConfig{
				JSONMaxBytes: config.ProtocolJSONMaxBytes, ArtifactMaxBytes: config.Sink.ArtifactMaxBytes,
			}, file, api.BundledWorkerSessionHooks{
				Handshake: runtime.BundledWorkerHandshake,
				Confirmed: func() error {
					if err := runtime.BundledWorkerConfirmed(); err != nil {
						return err
					}
					if !registered {
						registered = true
						logger.Module("backup_asset_processing").Info().Int("slot", index).Msg("内置 Worker 注册已确认")
					}
					return nil
				},
				CanPull: runtime.BundledWorkerCanPull,
				Registered: func(request processing.HandshakeRequest, result processing.HandshakeResult) {
					runtime.BundledWorkerRegistered(request, result)
					startup.ack(runtime.BundledDefinitionFingerprint())
				},
				Closed: func() {
					runtime.BundledWorkerClosed()
					startup.connectionClosed()
				},
			})
		})
	}()
}

// An index is never reused. Asking for the next one acknowledges successful
// retirement, including when the previous process died before registering.
func (startup *bundledWorkerStartup) serveSlots(ctx context.Context, files []*os.File, serve func(*os.File, int) error) {
	defer func() {
		for _, file := range files {
			if file != nil {
				_ = file.Close()
			}
		}
		if startup.lifecycle != nil {
			_ = startup.lifecycle.Close()
		}
	}()
	log := logger.Module("backup_asset_processing")
	for index, file := range files {
		if ctx.Err() != nil {
			return
		}
		if startup.lifecycle != nil {
			var reply [1]byte
			_, err := startup.lifecycle.Write([]byte{byte(index)})
			if err == nil {
				_, err = io.ReadFull(startup.lifecycle, reply[:])
			}
			if err != nil || int(reply[0]) != index {
				if ctx.Err() == nil {
					log.Warn().Int("slot", index).Str("stage", "worker_launch").Msg("内置 Worker 启动通道不可用")
				}
				return
			}
		}
		startup.mu.Lock()
		if startup.stopped {
			startup.mu.Unlock()
			return
		}
		startup.connected = true
		if startup.active && startup.control != nil {
			_, _ = startup.control.WriteString("enable\n")
		}
		startup.mu.Unlock()
		files[index] = nil // ServeBundledWorker takes ownership even on failure.
		err := serve(file, index)
		if ctx.Err() != nil {
			return
		}
		log.Warn().Int("slot", index).Bool("retired", err == nil).Str("stage", "bundled_worker_serve").Msg("备份资产 Worker 连接已停止")
		if err != nil {
			return
		}
	}
	if startup.lifecycle != nil {
		_, _ = startup.lifecycle.Write([]byte{byte(len(files))})
	}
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
	if startup.lifecycle != nil {
		_ = startup.lifecycle.Close()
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
	for _, file := range startup.spares {
		_ = file.Close()
	}
	startup.spares = nil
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
