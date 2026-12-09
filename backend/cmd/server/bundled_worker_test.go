package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/processing"
)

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
