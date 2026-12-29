//go:build linux

package main

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestReplacementRequiresRetirementAndWait(t *testing.T) {
	for _, tc := range []struct {
		name string
		ack  byte
		want bool
	}{{"retired", 1, true}, {"wrong generation", 2, false}, {"stale", 0, false}} {
		t.Run(tc.name, func(t *testing.T) {
			control, core := net.Pipe()
			defer func() { _ = core.Close(); _ = control.Close() }()
			slots := workerSlots{lifecycle: control}
			worker := exec.Command("sh", "-c", "exit 23")
			worker.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := worker.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan bool, 1)
			go func() { done <- slots.wait(context.Background(), worker, 0) }()
			if _, err := core.Write([]byte{tc.ack}); err != nil {
				t.Fatal(err)
			}
			if got := <-done; got != tc.want || worker.ProcessState == nil || worker.ProcessState.ExitCode() != 23 {
				t.Fatalf("restart=%t state=%v", got, worker.ProcessState)
			}
		})
	}
}

func TestWorkerToolInSeparateGroupPreventsReplacement(t *testing.T) {
	proc := t.TempDir()
	if err := os.Mkdir(proc+"/123", 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status string
		gone   bool
	}{
		{"Name:\tscanner\nUid:\t10003 10003 10003 10003\n", false},
		{"Name:\tunknown\n", false},
		{"Name:\tcore\nUid:\t10000 10000 10000 10000\n", true},
	} {
		if err := os.WriteFile(proc+"/123/status", []byte(tc.status), 0o600); err != nil {
			t.Fatal(err)
		}
		if workerToolsGone(proc) != tc.gone {
			t.Fatalf("unsafe replacement decision for %q", tc.status)
		}
	}
}

func TestWorkerExitDiagnostics(t *testing.T) {
	for script, want := range map[string]string{"exit 20": "sandbox_20", "exit 22": "channel_22", "exit 23": "protocol_23", "kill -KILL $$": "signal_9", "exit 0": "session_ended"} {
		cmd := exec.Command("sh", "-c", "echo sensitive >&2; "+script)
		_, err := cmd.Output()
		if got := workerExitReason(err); got != want {
			t.Fatalf("reason=%q want %q", got, want)
		}
	}
}

func TestWorkerSlotsBoundedAndCancelBackoff(t *testing.T) {
	for _, stop := range []bool{false, true} {
		control, core := net.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		slots := workerSlots{lifecycle: control}
		for i := range slots.workers {
			f, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			slots.workers[i] = f
			defer func() { _ = f.Close() }()
		}
		delays := [len(workerDelays)]time.Duration{}
		if stop {
			delays[1] = time.Hour
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			slots.run(ctx, "/nonexistent-worker-launcher", delays)
		}()
		_ = core.SetDeadline(time.Now().Add(3 * time.Second))
		for i := 0; i <= len(delays); i++ {
			if _, err := core.Write([]byte{byte(i)}); err != nil {
				t.Fatal(err)
			}
			if stop && i == 1 {
				cancel()
				break
			}
			if i < len(delays) {
				var b [1]byte
				if _, err := io.ReadFull(core, b[:]); err != nil || int(b[0]) != i {
					t.Fatalf("slot %d: %v %v", i, b, err)
				}
			}
		}
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("worker restart loop did not stop")
		}
		cancel()
		_ = core.Close()
		if stop != (slots.workers[1] != nil) {
			t.Fatal("incorrect slot consumption after cancellation")
		}
	}
}
