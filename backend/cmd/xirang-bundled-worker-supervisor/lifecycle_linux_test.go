//go:build linux

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/processing/capabilities"
)

func TestSupervisorStopsDuringCandidateScan(t *testing.T) {
	switch os.Getenv("XIRANG_TEST_SUPERVISOR_CHILD") {
	case "scanner":
		_, _ = os.NewFile(3, "ready").Write([]byte("r"))
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	case "core", "exit":
		role := os.Getenv("XIRANG_TEST_SUPERVISOR_CHILD")
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		file := os.NewFile(3, "ready")
		_, _ = file.Write([]byte("r"))
		if role == "core" {
			<-term
			_, _ = file.Write([]byte("s"))
		}
		return
	}
	for _, role := range []string{"core", "exit"} {
		t.Run(role, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			scanReady, scanWriter, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = scanReady.Close() }()
			scanInput, scanHold, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = scanInput.Close() }()
			defer func() { _ = scanHold.Close() }()
			scanner := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSupervisorStopsDuringCandidateScan$")
			scanner.Env = append(os.Environ(), "XIRANG_TEST_SUPERVISOR_CHILD=scanner")
			scanner.ExtraFiles = []*os.File{scanWriter}
			scanner.Stdin = scanInput
			scanner.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			scanDone := make(chan error, 1)
			go func() {
				err := runDefinitionScanner(scanner)
				_ = scanWriter.Close()
				scanDone <- err
			}()
			if _, err := io.ReadFull(scanReady, make([]byte, 1)); err != nil {
				t.Fatal(err)
			}

			coreReady, coreWriter, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = coreReady.Close() }()
			core := exec.Command(os.Args[0], "-test.run=^TestSupervisorStopsDuringCandidateScan$")
			core.Env = append(os.Environ(), "XIRANG_TEST_SUPERVISOR_CHILD="+role)
			core.ExtraFiles = []*os.File{coreWriter}
			if err := core.Start(); err != nil {
				t.Fatal(err)
			}
			_ = coreWriter.Close()
			if _, err := io.ReadFull(coreReady, make([]byte, 1)); err != nil {
				t.Fatal(err)
			}
			signals := make(chan os.Signal, 1)
			verified := make(chan bool)
			result := make(chan error, 1)
			workerStarted := make(chan struct{}, 1)
			go func() {
				result <- superviseCore(core, signals, verified, func() { workerStarted <- struct{}{} }, cancel)
			}()
			if role == "core" {
				signals <- syscall.SIGTERM
			}
			select {
			case err := <-result:
				if err != nil {
					t.Fatalf("core: %v", err)
				}
			case <-time.After(5 * time.Second):
				_ = core.Process.Kill()
				t.Fatal("supervisor failed to stop during verification")
			}
			if role == "core" {
				var ack [1]byte
				if _, err := io.ReadFull(coreReady, ack[:]); err != nil || ack[0] != 's' {
					t.Fatalf("signal not forwarded: %q, %v", ack, err)
				}
			}
			select {
			case err := <-scanDone:
				if err == nil {
					t.Fatal("candidate scan survived cancellation")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("candidate scan did not stop")
			}
			select {
			case <-workerStarted:
				t.Fatal("worker started before verification")
			default:
			}
		})
	}
}

func TestDamagedActiveUsesVerifiedSeedForNextDownload(t *testing.T) {
	activeDir, seedDir, work := t.TempDir(), t.TempDir(), t.TempDir()
	for _, name := range definitionFiles {
		if err := os.WriteFile(filepath.Join(activeDir, name), []byte("damaged"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(seedDir, name), []byte("seed-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	status := capabilities.DefinitionStatus{Active: capabilities.DefinitionSet{Fingerprint: "active"}}
	rolledBack, seedChecked := false, false
	status, source, err := checkedDefinitionSource(context.Background(), status, "seed",
		func(_ capabilities.DefinitionSet, _ string) error {
			data, err := os.ReadFile(filepath.Join(activeDir, "daily.cvd"))
			if err != nil {
				return err
			}
			if string(data) != "expected" {
				return errors.New("corrupt")
			}
			return nil
		},
		func() (capabilities.DefinitionStatus, error) {
			rolledBack = true
			status.ActiveInvalid = true
			return status, nil
		},
		func() error { seedChecked = true; _, err := os.Stat(filepath.Join(seedDir, "daily.cvd")); return err },
	)
	if err != nil || !rolledBack || !seedChecked || !status.ActiveInvalid || source.Fingerprint != "seed" {
		t.Fatalf("source=%+v status=%+v rollback=%t seed=%t err=%v", source, status, rolledBack, seedChecked, err)
	}
	if err := resetFreshclamFiles(seedDir, work, uint32(os.Getuid()), uint32(os.Getgid())); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(work, "daily.cvd")); err != nil || string(data) != "seed-daily.cvd" {
		t.Fatalf("download baseline=%q err=%v", data, err)
	}
}
