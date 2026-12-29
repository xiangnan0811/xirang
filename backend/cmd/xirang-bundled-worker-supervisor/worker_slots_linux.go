//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"xirang/backend/internal/backupasset/processing"
)

var workerDelays = [processing.BundledWorkerSlots]time.Duration{0, 2 * time.Second, 5 * time.Second, 15 * time.Second}

func logStage(stage string, start time.Time) {
	_, _ = fmt.Fprintf(os.Stderr, "bundled supervisor: stage=%s elapsed_ms=%d\n", stage, time.Since(start).Milliseconds())
}

type workerSlots struct {
	coreFiles   []*os.File
	definitions *os.File
	lifecycle   net.Conn
	workers     [processing.BundledWorkerSlots]*os.File
}

func newWorkerSlots() *workerSlots {
	slots := &workerSlots{}
	read, write, err := os.Pipe()
	if err != nil {
		return nil
	}
	slots.definitions = read
	slots.coreFiles = []*os.File{nil, write}
	coreControl, control, err := processing.NewBundledWorkerSocketpair()
	if err == nil {
		slots.coreFiles = append(slots.coreFiles, coreControl)
		slots.lifecycle, err = processing.AcceptBundledWorkerConn(control)
	}
	if err != nil {
		slots.close()
		return nil
	}
	for i := range slots.workers {
		core, worker, err := processing.NewBundledWorkerSocketpair()
		if err != nil {
			slots.close()
			return nil
		}
		slots.workers[i] = worker
		if i == 0 {
			slots.coreFiles[0] = core
		} else {
			slots.coreFiles = append(slots.coreFiles, core)
		}
	}
	return slots
}

func (slots *workerSlots) closeCoreFiles() {
	for _, f := range slots.coreFiles {
		if f != nil {
			_ = f.Close()
		}
	}
	slots.coreFiles = nil
}

func (slots *workerSlots) close() {
	slots.closeCoreFiles()
	_ = slots.definitions.Close()
	if slots.lifecycle != nil {
		_ = slots.lifecycle.Close()
	}
	for _, f := range slots.workers {
		if f != nil {
			_ = f.Close()
		}
	}
}

// Each request is also positive confirmation that Core finished serving and
// retiring the previous slot. A closed channel never authorizes a replacement.
func (slots *workerSlots) request(index int) bool {
	var b [1]byte
	_, err := io.ReadFull(slots.lifecycle, b[:])
	return err == nil && int(b[0]) == index
}

func (slots *workerSlots) run(ctx context.Context, launcher string, delays [processing.BundledWorkerSlots]time.Duration) {
	// Pdeathsig belongs to the thread that forked the launcher.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer func() { _ = slots.lifecycle.Close() }()
	if !slots.request(0) {
		return
	}
	for index, delay := range delays {
		if delay > 0 {
			_, _ = fmt.Fprintf(os.Stderr, "bundled supervisor: worker retry slot=%d delay_ms=%d\n", index, delay.Milliseconds())
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
		}
		// Tools run in their own process groups. A killed Worker can leave a
		// tool holding the private workspace even after its own group is gone.
		if index > 0 && !workerToolsGone("/proc") {
			_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: processing unavailable reason=workspace_busy")
			return
		}
		worker := exec.Command(launcher)
		worker.Env = []string{}
		worker.ExtraFiles = []*os.File{slots.workers[index]}
		worker.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: 10003, Gid: 10003}, Pdeathsig: syscall.SIGTERM, Setpgid: true,
		}
		if ctx.Err() != nil {
			return
		}
		startErr := worker.Start()
		_ = slots.workers[index].Close()
		slots.workers[index] = nil
		// Even a failed exec consumes its socket. Core observes EOF and must
		// acknowledge that empty session before the next attempt.
		_, notifyErr := slots.lifecycle.Write([]byte{byte(index)})
		if startErr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "bundled supervisor: worker unavailable slot=%d reason=spawn\n", index)
			if notifyErr != nil || !slots.request(index+1) {
				return
			}
			continue
		}
		if notifyErr != nil {
			_ = slots.lifecycle.Close()
		}
		if !slots.wait(ctx, worker, index) {
			return
		}
	}
	_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: processing unavailable reason=retries_exhausted")
}

func (slots *workerSlots) wait(ctx context.Context, worker *exec.Cmd, index int) bool {
	retired := make(chan bool, 1)
	go func() { retired <- slots.request(index + 1) }()
	done := make(chan error, 1)
	go func() { done <- worker.Wait() }()
	var ok bool
	var err error
	select {
	case err = <-done:
		// No live process can begin a new operation. Never infer a successful
		// retirement from a timeout, even for a pre-registration failure.
		select {
		case ok = <-retired:
		case <-ctx.Done():
		case <-time.After(35 * time.Second):
		}
	case ok = <-retired:
		err = stopWorker(worker, done)
	case <-ctx.Done():
		_ = stopWorker(worker, done)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	// Never signal a numeric PID after Wait. Any remaining group member or
	// inconclusive wait prevents reuse of the shared sandbox workspace.
	if worker.ProcessState == nil || syscall.Kill(-worker.Process.Pid, 0) != syscall.ESRCH {
		ok = false
	}
	_, _ = fmt.Fprintf(os.Stderr, "bundled supervisor: worker stopped slot=%d reason=%s retired=%t\n", index, workerExitReason(err), ok)
	return ok
}

func stopWorker(worker *exec.Cmd, done <-chan error) error {
	// The socket can close just before process exit. Preserve the original
	// status instead of turning normal exit or a failure into SIGTERM.
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
	}
	_ = worker.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-done:
		return err
	case <-time.After(35 * time.Second):
		_ = worker.Process.Kill()
		return <-done
	}
}

// UID 10003 is reserved for the bundled Worker and its sandbox descendants.
// Do not signal numeric PIDs, delete workspace contents or assume a missing
// permission proves absence. Only processes that disappeared can be skipped.
func workerToolsGone(proc string) bool {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		status, err := os.ReadFile(proc + "/" + entry.Name() + "/status")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false
		}
		_, uids, ok := strings.Cut(string(status), "\nUid:")
		line, _, _ := strings.Cut(uids, "\n")
		fields := strings.Fields(line)
		if !ok || len(fields) != 4 || fields[0] == "10003" {
			return false
		}
	}
	return true
}

func workerExitReason(err error) string {
	if err == nil {
		return "session_ended"
	}
	exit, ok := err.(*exec.ExitError)
	if !ok {
		return "wait_failed"
	}
	status := exit.Sys().(syscall.WaitStatus)
	if status.Signaled() {
		return fmt.Sprintf("signal_%d", status.Signal())
	}
	switch status.ExitStatus() {
	case 20:
		return "sandbox_20"
	case 21:
		return "exec_21"
	case 22:
		return "channel_22"
	case 23:
		return "protocol_23"
	}
	return fmt.Sprintf("exit_%d", status.ExitStatus())
}
