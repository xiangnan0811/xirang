package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilities"
	"xirang/backend/internal/model"
)

func TestBundledSlotRetirementBarrier(t *testing.T) {
	for _, failed := range []bool{true, false} {
		core, supervisor := net.Pipe()
		startup := &bundledWorkerStartup{lifecycle: core}
		files := make([]*os.File, 2)
		for i := range files {
			file, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			files[i] = file
		}
		done := make(chan int, 1)
		go func() {
			calls := 0
			startup.serveSlots(context.Background(), files, func(file *os.File, index int) error {
				_ = file.Close()
				calls++
				startup.connectionClosed()
				if failed {
					return errors.New("retirement not confirmed")
				}
				return nil
			})
			done <- calls
		}()
		_ = supervisor.SetDeadline(time.Now().Add(time.Second))
		want := 2
		if failed {
			want = 1
		}
		for i := range want {
			var index [1]byte
			if _, err := io.ReadFull(supervisor, index[:]); err != nil || int(index[0]) != i {
				t.Fatalf("bad slot %v: %v", index, err)
			}
			if _, err := supervisor.Write(index[:]); err != nil {
				t.Fatal(err)
			}
		}
		rest, err := io.ReadAll(supervisor)
		_ = supervisor.Close()
		if err != nil || (failed && len(rest) != 0) || (!failed && string(rest) != "\x02") || <-done != want {
			t.Fatalf("unexpected retirement acknowledgement %v: %v", rest, err)
		}
	}
}

// With no inherited socket, Core can already have an unrelated file at fd 3
// (for example its log). A failed Worker startup must not close that file.
func TestBundledWorkerUnavailableKeepsOtherFDs(t *testing.T) {
	if os.Getenv("XIRANG_TEST_BUNDLED_FD_CHILD") == "1" {
		startup := newBundledWorkerStartup([]string{"--bundled-worker"})
		startup.close()
		if _, err := syscall.Write(3, []byte("open")); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	command := exec.Command(os.Args[0], "-test.run=^TestBundledWorkerUnavailableKeepsOtherFDs$")
	command.Env = append(os.Environ(), "XIRANG_TEST_BUNDLED_FD_CHILD=1")
	command.ExtraFiles = []*os.File{writer}
	if err := command.Start(); err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	payload, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err != nil {
		t.Fatal(err)
	}
	if string(payload) != "open" {
		t.Fatalf("fd 3 unavailable after Worker startup: %q", payload)
	}
}

func TestBundledDefinitionAlertsSurviveCoreRestartAndDisconnect(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "alerts.db")+"?_busy_timeout=5000&_txlock=immediate&_loc=UTC"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()
	if err := db.AutoMigrate(&model.Alert{}, &model.AlertDelivery{}, &model.Integration{}, &model.Node{}, &model.Silence{}, &model.AlertEscalationEvent{}); err != nil {
		t.Fatal(err)
	}
	dispatcher := alerting.NewDispatcher(db, nil, nil)
	now := time.Now()
	expired := capabilities.DefinitionStatus{Active: capabilities.DefinitionSet{Fingerprint: strings.Repeat("a", 64), DailyVersion: 1, BuiltAt: now.Add(-8 * 24 * time.Hour)}}
	loadEnabled := func() (backupasset.ProcessingConfig, error) { return backupasset.ProcessingConfig{Enabled: true}, nil }
	readExpired := func() (capabilities.DefinitionStatus, error) { return expired, nil }
	reconcileBundledDefinitionAlerts(context.Background(), dispatcher, loadEnabled, readExpired, bundledDefinitionsActive)
	var original model.Alert
	if err := db.Where("error_code = ?", "XR-CLAMAV-DEFINITIONS-STALE").First(&original).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&original).Update("status", "acked").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.AlertDelivery{AlertID: original.ID, IntegrationID: 1, Status: model.AlertDeliveryStatusSent, SentAt: &now}).Error; err != nil {
		t.Fatal(err)
	}
	assertPreserved := func() {
		t.Helper()
		var rows []model.Alert
		if err := db.Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		var deliveries []model.AlertDelivery
		if err := db.Find(&deliveries).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].ID != original.ID || rows[0].Status != "acked" || len(deliveries) != 1 || deliveries[0].Status != model.AlertDeliveryStatusSent {
			t.Fatalf("alert or delivery changed: alerts=%+v deliveries=%+v", rows, deliveries)
		}
	}
	for range 2 {
		dispatcher = alerting.NewDispatcher(db, nil, nil)
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		startup := &bundledWorkerStartup{connected: true, readDefinitions: func() (capabilities.DefinitionStatus, error) {
			once.Do(func() { close(entered) })
			<-release
			return expired, nil
		}}
		startup.observeDefinitions(context.Background(), dispatcher, loadEnabled, bundledDefinitionsActive)
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("definition observer did not start")
		}
		startup.setEnabled(true)
		startup.connectionClosed()
		assertPreserved()
		startup.stop()
		close(release)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := startup.join(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		// The next Core observes the same offline, expired generation.
		reconcileBundledDefinitionAlerts(context.Background(), dispatcher, loadEnabled, readExpired, bundledDefinitionsActive)
		assertPreserved()
	}
	loadUnavailable := func() (backupasset.ProcessingConfig, error) {
		return backupasset.ProcessingConfig{}, errors.New("config unavailable")
	}
	reconcileBundledDefinitionAlerts(context.Background(), dispatcher, loadUnavailable, readExpired, bundledDefinitionsActive)
	assertPreserved()
	loadFutureIndependent := func() (backupasset.ProcessingConfig, error) {
		return backupasset.ProcessingConfig{Enabled: true, Updater: backupasset.ProcessingUpdaterConfig{Enabled: true}}, nil
	}
	// This setting takes effect only on the next startup, so the current
	// bundled process and a degraded bundled process keep the same alert.
	reconcileBundledDefinitionAlerts(context.Background(), dispatcher, loadFutureIndependent, readExpired, bundledDefinitionsActive)
	assertPreserved()
	reconcileBundledDefinitionAlerts(context.Background(), dispatcher, loadFutureIndependent, readExpired, bundledDefinitionsUnavailable)
	assertPreserved()
	loadDisabled := func() (backupasset.ProcessingConfig, error) { return backupasset.ProcessingConfig{}, nil }
	reconcileBundledDefinitionAlerts(context.Background(), dispatcher, loadDisabled, readExpired, bundledDefinitionsUnavailable)
	var resolved model.Alert
	if err := db.First(&resolved, original.ID).Error; err != nil || resolved.Status != "resolved" {
		t.Fatalf("confirmed disable: alert=%+v err=%v", resolved, err)
	}
	reconcileBundledDefinitionAlerts(context.Background(), dispatcher, loadEnabled, readExpired, bundledDefinitionsActive)
	// Once a new process actually selects the independent profile, its
	// observer resolves the old bundled alert even with the feature enabled.
	reconcileBundledDefinitionAlerts(context.Background(), dispatcher, loadFutureIndependent, readExpired, bundledDefinitionsIndependent)
	var openAfterSwitch int64
	if err := db.Model(&model.Alert{}).Where("status IN ?", []string{"open", "acked"}).Count(&openAfterSwitch).Error; err != nil || openAfterSwitch != 0 {
		t.Fatalf("confirmed independent mode: open=%d err=%v", openAfterSwitch, err)
	}
	reconcileBundledDefinitionAlerts(context.Background(), dispatcher, loadEnabled, readExpired, bundledDefinitionsActive)
	fresh := expired
	fresh.Active.BuiltAt = now
	reconcileBundledDefinitionAlerts(context.Background(), dispatcher, loadEnabled, func() (capabilities.DefinitionStatus, error) { return fresh, nil }, bundledDefinitionsActive)
	var open int64
	if err := db.Model(&model.Alert{}).Where("status IN ?", []string{"open", "acked"}).Count(&open).Error; err != nil || open != 0 {
		t.Fatalf("fresh recovery: open=%d err=%v", open, err)
	}
}

func TestLegacyProcessingSelection(t *testing.T) {
	for _, test := range []struct {
		name   string
		config backupasset.ProcessingConfig
		want   bool
	}{
		{name: "stock"},
		{name: "local", config: backupasset.ProcessingConfig{LocalWorker: backupasset.ProcessingLocalWorkerConfig{Enabled: true}}, want: true},
		{name: "remote", config: backupasset.ProcessingConfig{RemoteWorker: backupasset.ProcessingRemoteWorkerConfig{Enabled: true}}, want: true},
		{name: "updater", config: backupasset.ProcessingConfig{Updater: backupasset.ProcessingUpdaterConfig{Enabled: true}}, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := legacyProcessingSelected(test.config); got != test.want {
				t.Fatalf("legacy selected = %t, want %t", got, test.want)
			}
		})
	}
}

func TestBundledStartupSelectsLegacyWithoutEndpoint(t *testing.T) {
	if os.Getenv("XIRANG_TEST_BUNDLED_SELECTION_CHILD") != "1" {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reader.Close() }()
		defer func() { _ = writer.Close() }()
		command := exec.Command(os.Args[0], "-test.run=^TestBundledStartupSelectsLegacyWithoutEndpoint$")
		command.Env = append(os.Environ(), "XIRANG_TEST_BUNDLED_SELECTION_CHILD=1")
		command.ExtraFiles = []*os.File{writer}
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("child: %v\n%s", err, output)
		}
		return
	}
	for _, tc := range []struct {
		name        string
		config      backupasset.ProcessingConfig
		wantBundled bool
	}{
		{name: "stock", wantBundled: true},
		{name: "local", config: backupasset.ProcessingConfig{LocalWorker: backupasset.ProcessingLocalWorkerConfig{Enabled: true}}},
		{name: "remote", config: backupasset.ProcessingConfig{RemoteWorker: backupasset.ProcessingRemoteWorkerConfig{Enabled: true}}},
		{name: "updater", config: backupasset.ProcessingConfig{Updater: backupasset.ProcessingUpdaterConfig{Enabled: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(bundledWorkerFingerprintEnv, strings.Repeat("a", 64))
			startup := newBundledWorkerStartup([]string{"--bundled-worker"})
			defer startup.close()
			if !startup.enabled || startup.file != nil || startup.fingerprint != "" {
				t.Fatalf("unavailable endpoint startup=%+v", startup)
			}
			called := false
			err := startup.selectProcessing(func() (backupasset.ProcessingConfig, error) { called = true; return tc.config, nil })
			if err != nil || !called || startup.enabled != tc.wantBundled {
				t.Fatalf("select: called=%t bundled=%t err=%v", called, startup.enabled, err)
			}
		})
	}
	startup := newBundledWorkerStartup(nil)
	if err := startup.selectProcessing(func() (backupasset.ProcessingConfig, error) {
		return backupasset.ProcessingConfig{}, errors.New("plain Core must not load processing config here")
	}); err != nil || startup.enabled {
		t.Fatalf("plain Core selection: enabled=%t err=%v", startup.enabled, err)
	}
}

func TestBundledStartupDescriptorCloseOnExec(t *testing.T) {
	switch os.Getenv("XIRANG_TEST_BUNDLED_EXEC_STAGE") {
	case "grandchild":
		var stat syscall.Stat_t
		if err := syscall.Fstat(3, &stat); err == nil && fmt.Sprintf("%d:%d", stat.Dev, stat.Ino) == os.Getenv("XIRANG_TEST_BUNDLED_SOCKET_ID") {
			t.Fatal("bundled Worker socket survived exec")
		}
		return
	case "child":
		t.Setenv(bundledWorkerFingerprintEnv, strings.Repeat("a", 64))
		startup := newBundledWorkerStartup([]string{"--bundled-worker"})
		defer startup.close()
		if startup.file == nil || startup.fingerprint == "" {
			t.Fatal("verified bundled socket was not retained")
		}
		flags, err := unix.FcntlInt(3, unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Fatalf("fd flags=%d err=%v", flags, err)
		}
		var stat syscall.Stat_t
		if err := syscall.Fstat(3, &stat); err != nil {
			t.Fatal(err)
		}
		command := exec.Command(os.Args[0], "-test.run=^TestBundledStartupDescriptorCloseOnExec$")
		command.Env = append(os.Environ(), "XIRANG_TEST_BUNDLED_EXEC_STAGE=grandchild", fmt.Sprintf("XIRANG_TEST_BUNDLED_SOCKET_ID=%d:%d", stat.Dev, stat.Ino))
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("grandchild: %v\n%s", err, output)
		}
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("root is required to create the supervisor socket")
	}
	core, worker, err := processing.NewBundledWorkerSocketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = core.Close() }()
	defer func() { _ = worker.Close() }()
	command := exec.Command(os.Args[0], "-test.run=^TestBundledStartupDescriptorCloseOnExec$")
	command.Env = append(os.Environ(), "XIRANG_TEST_BUNDLED_EXEC_STAGE=child")
	command.ExtraFiles = []*os.File{core}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, output)
	}
}
