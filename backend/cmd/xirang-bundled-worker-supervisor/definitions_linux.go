//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"xirang/backend/internal/backupasset/processing/capabilities"
)

const (
	freshclamWork      = bundleRoot + "/freshclam-work"
	freshclamConfig    = bundleRoot + "/freshclam.conf"
	definitionInterval = 6 * time.Hour
	definitionTimeout  = 15 * time.Minute
)

var definitionFiles = []string{"main.cvd", "daily.cvd", "bytecode.cvd"}
var errDefinitionScanTimeout = fmt.Errorf("definition scan timeout: %w", context.DeadlineExceeded)

type definitionResult struct{ failure string }

type boundedScanOutput struct {
	buffer   bytes.Buffer
	overflow bool
}

func (output *boundedScanOutput) Write(data []byte) (int, error) {
	size := len(data)
	remaining := 4096 - output.buffer.Len()
	if len(data) > remaining {
		output.overflow = true
		data = data[:remaining]
	}
	_, _ = output.buffer.Write(data)
	return size, nil
}

// The pipe has a single Core writer. All store mutations are serialized here;
// downloads run separately so disabling the feature can cancel them promptly.
func runDefinitions(ctx context.Context, control *os.File, seed string, verified chan<- bool) {
	defer func() { _ = control.Close() }()
	scan := func(set capabilities.DefinitionSet) error { return scanDefinitions(ctx, set) }
	started := time.Now()
	status, err := capabilities.InitializeDefinitions(seed, scan)
	logStage("definitions", started)
	verified <- err == nil
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: definition state unavailable")
		return
	}
	messages := make(chan string, 16)
	go func() {
		defer close(messages)
		scanner := bufio.NewScanner(control)
		scanner.Buffer(make([]byte, 128), 128)
		for scanner.Scan() {
			select {
			case messages <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	var enabled bool
	var cancel context.CancelFunc
	var result <-chan definitionResult
	var timer *time.Timer
	var tick <-chan time.Time
	var candidateTimer *time.Timer
	var candidateTick <-chan time.Time
	watchCandidate := func() {
		if candidateTimer != nil {
			candidateTimer.Stop()
			candidateTimer = nil
			candidateTick = nil
		}
		if !enabled || status.Candidate.Fingerprint == "" {
			return
		}
		delay := 2 * time.Hour
		if untilExpiry := time.Until(status.Candidate.BuiltAt.Add(7 * 24 * time.Hour)); untilExpiry < delay {
			delay = untilExpiry
		}
		if delay < 0 {
			delay = 0
		}
		candidateTimer = time.NewTimer(delay)
		candidateTick = candidateTimer.C
	}
	watchCandidate()
	failures := 0
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
			timer = nil
			tick = nil
		}
	}
	schedule := func(delay time.Duration) { stopTimer(); timer = time.NewTimer(delay); tick = timer.C }
	defer func() {
		stopTimer()
		if candidateTimer != nil {
			candidateTimer.Stop()
		}
		if cancel != nil {
			cancel()
			<-result
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case message, ok := <-messages:
			if !ok {
				return
			}
			switch {
			case message == "enable":
				if !enabled {
					enabled = true
					watchCandidate()
					if result == nil {
						delay := time.Until(status.NextCheck)
						if delay < 0 {
							delay = 0
						}
						schedule(delay)
					}
				}
			case message == "disable":
				enabled = false
				stopTimer()
				watchCandidate()
				if cancel != nil {
					cancel()
				}
			case strings.HasPrefix(message, "ack "):
				fingerprint := strings.TrimPrefix(message, "ack ")
				if enabled && lowerHex(fingerprint) && status.Candidate.Fingerprint == fingerprint {
					if next, err := capabilities.ConfirmDefinitions(fingerprint); err == nil {
						status = next
						watchCandidate()
						if result == nil {
							schedule(time.Until(status.NextCheck))
						}
					} else {
						_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: definition confirmation failed")
					}
				}
			}
		case <-candidateTick:
			candidateTick = nil
			if fingerprint := status.Candidate.Fingerprint; fingerprint != "" {
				if next, err := capabilities.DiscardDefinitionCandidate(fingerprint); err == nil {
					status = next
					_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: definition handshake timeout or expiry")
					if enabled && result == nil {
						schedule(0)
					}
				} else {
					candidateTimer = time.NewTimer(time.Minute)
					candidateTick = candidateTimer.C
				}
			}
		case <-tick:
			stopTimer()
			if !enabled || result != nil {
				continue
			}
			var source capabilities.DefinitionSet
			var checkErr error
			status, source, checkErr = checkedDefinitionSource(ctx, status, seed,
				capabilities.VerifyDefinitionSet,
				func() (capabilities.DefinitionStatus, error) { return capabilities.RollbackDefinitions(seed, scan) },
				func() error {
					pin, err := verifiedBundleFingerprint()
					if err != nil {
						return err
					}
					if pin != seed {
						return errors.New("seed mismatch")
					}
					return nil
				})
			if ctx.Err() != nil {
				return
			}
			if checkErr != nil {
				_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: active definition verification failed")
				schedule(retryDelay(1))
				continue
			}
			if status.Candidate.Fingerprint != "" {
				watchCandidate()
				continue
			}
			downloadCtx, stop := context.WithCancel(ctx)
			cancel = stop
			done := make(chan definitionResult, 1)
			result = done
			go func() { done <- downloadDefinitions(downloadCtx, source) }()
		case outcome := <-result:
			result = nil
			cancel = nil
			if !enabled {
				continue
			}
			now := time.Now().UTC()
			failure := outcome.failure
			if failure == "canceled" {
				schedule(0)
				continue
			}
			if failure == "" {
				var stageErr error
				status, stageErr = capabilities.StageDefinitions(freshclamWork, seed, scan)
				if ctx.Err() != nil {
					return
				}
				if stageErr != nil {
					failure = "verification"
					if errors.Is(stageErr, errDefinitionScanTimeout) {
						failure = "scan_timeout"
					}
					status, _ = capabilities.ReadDefinitionStatus()
				}
				watchCandidate()
			}
			delay := definitionInterval
			if failure != "" {
				failures++
				delay = retryDelay(failures)
				_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: definition update failed ("+failure+")")
			} else {
				failures = 0
			}
			if next, err := capabilities.RecordDefinitionCheck(now, now.Add(delay), failure); err == nil {
				status = next
			}
			schedule(delay)
		}
	}
}

// checkedDefinitionSource never passes a damaged active directory to FreshClam.
func checkedDefinitionSource(ctx context.Context, status capabilities.DefinitionStatus, seed string,
	verify func(capabilities.DefinitionSet, string) error,
	rollback func() (capabilities.DefinitionStatus, error), verifySeed func() error,
) (capabilities.DefinitionStatus, capabilities.DefinitionSet, error) {
	if !status.ActiveInvalid {
		if err := verify(status.Active, seed); err != nil {
			if ctx.Err() != nil {
				return status, capabilities.DefinitionSet{}, ctx.Err()
			}
			next, rollbackErr := rollback()
			if rollbackErr != nil {
				return status, capabilities.DefinitionSet{}, rollbackErr
			}
			status = next
		}
	}
	if status.Candidate.Fingerprint != "" {
		return status, capabilities.DefinitionSet{}, nil
	}
	if status.ActiveInvalid {
		if err := verifySeed(); err != nil {
			return status, capabilities.DefinitionSet{}, err
		}
		return status, capabilities.DefinitionSet{Fingerprint: seed}, nil
	}
	return status, status.Active, nil
}

func retryDelay(failures int) time.Duration {
	if failures > 6 {
		failures = 6
	}
	if failures < 1 {
		failures = 1
	}
	delay := time.Duration(1<<uint(failures-1)) * 15 * time.Minute
	if delay > definitionInterval {
		return definitionInterval
	}
	return delay
}

func clamavIdentity() (uint32, uint32, error) {
	account, err := user.Lookup("clamav")
	if err != nil {
		return 0, 0, err
	}
	uid, e1 := strconv.ParseUint(account.Uid, 10, 32)
	gid, e2 := strconv.ParseUint(account.Gid, 10, 32)
	if e1 != nil || e2 != nil || uid == 0 || uid == 10000 || uid == 10003 {
		return 0, 0, errors.New("invalid clamav identity")
	}
	return uint32(uid), uint32(gid), nil
}

func downloadDefinitions(ctx context.Context, active capabilities.DefinitionSet) definitionResult {
	uid, gid, err := clamavIdentity()
	if err != nil {
		return definitionResult{"identity"}
	}
	if err := prepareFreshclamWork(active, uid, gid); err != nil {
		return definitionResult{"storage"}
	}
	ctx, cancel := context.WithTimeout(ctx, definitionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/local/bin/xirang-bundled-worker-supervisor", "--freshclam-child")
	cmd.Env = []string{}
	cmd.Dir = freshclamWork
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, NoSetGroups: false}, Setpgid: true, Pdeathsig: syscall.SIGTERM}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return definitionResult{"timeout"}
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return definitionResult{"canceled"}
		}
		return definitionResult{"download"}
	}
	return definitionResult{}
}

func prepareFreshclamWork(active capabilities.DefinitionSet, uid, gid uint32) error {
	if err := os.Mkdir(freshclamWork, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(freshclamWork)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid work directory")
	}
	if err := os.Chown(freshclamWork, int(uid), int(gid)); err != nil {
		return err
	}
	if err := os.Chmod(freshclamWork, 0o700); err != nil {
		return err
	}
	config := "DatabaseDirectory " + freshclamWork + "\nDatabaseMirror database.clamav.net\nScriptedUpdates no\nTestDatabases yes\nConnectTimeout 30\nReceiveTimeout 120\nMaxAttempts 1\n"
	if err := os.WriteFile(freshclamConfig, []byte(config), 0o444); err != nil {
		return err
	}
	if err := os.Chmod(freshclamConfig, 0o444); err != nil {
		return err
	}
	directory, err := capabilities.DefinitionDirectory(active.Fingerprint)
	if err != nil {
		return err
	}
	return resetFreshclamFiles(directory, freshclamWork, uid, gid)
}

func resetFreshclamFiles(directory, work string, uid, gid uint32) error {
	for _, name := range definitionFiles {
		destination := filepath.Join(work, name)
		for _, obsolete := range []string{destination, strings.TrimSuffix(destination, ".cvd") + ".cld"} {
			if err := os.Remove(obsolete); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		in, err := os.Open(filepath.Join(directory, name))
		if err != nil {
			return err
		}
		out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			_ = in.Close()
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		_ = in.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if err := os.Chown(destination, int(uid), int(gid)); err != nil {
			return err
		}
	}
	return nil
}

func runDefinitionScanner(cmd *exec.Cmd) error {
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
}

func scanDefinitions(parent context.Context, set capabilities.DefinitionSet) error {
	if !set.Fresh(time.Now()) {
		return errors.New("stale definitions")
	}
	directory, err := capabilities.DefinitionDirectory(set.Fingerprint)
	if err != nil {
		return err
	}
	uid, gid, err := clamavIdentity()
	if err != nil {
		return err
	}
	for _, test := range []struct {
		input  string
		exit   int
		output string
	}{
		{"harmless file", 0, ""},
		{"X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*", 1, "/proc/self/fd/3: Eicar-Test-Signature FOUND\n"},
	} {
		fd, err := unix.MemfdCreate("definition-test", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
		if err != nil {
			return err
		}
		file := os.NewFile(uintptr(fd), "definition-test")
		_, err = file.WriteString(test.input)
		if err == nil {
			err = file.Chmod(0o444)
		}
		if err == nil {
			_, err = unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_WRITE|unix.F_SEAL_GROW|unix.F_SEAL_SHRINK|unix.F_SEAL_SEAL)
		}
		if err == nil {
			_, err = file.Seek(0, io.SeekStart)
		}
		if err != nil {
			_ = file.Close()
			return err
		}
		ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
		cmd := exec.CommandContext(ctx, "/usr/bin/clamscan", "--no-summary", "--stdout", "--infected", "--max-filesize=1073741824", "--max-scansize=1073741824", "--max-files=100000", "--max-recursion=16", "--alert-exceeds-max=yes", "--database="+directory, "/proc/self/fd/3")
		cmd.Env = []string{}
		cmd.ExtraFiles = []*os.File{file}
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid}, Setpgid: true, Pdeathsig: syscall.SIGTERM}
		var stdout, stderr boundedScanOutput
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err = runDefinitionScanner(cmd)
		contextErr := ctx.Err()
		cancel()
		_ = file.Close()
		if errors.Is(contextErr, context.Canceled) {
			return context.Canceled
		}
		if errors.Is(contextErr, context.DeadlineExceeded) {
			return errDefinitionScanTimeout
		}
		code := 0
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				return errors.New("scanner unavailable")
			}
			code = exit.ExitCode()
		}
		if code != test.exit || stdout.overflow || stderr.overflow || stdout.buffer.String() != test.output || stderr.buffer.Len() != 0 {
			return errors.New("scanner verification failed")
		}
	}
	return nil
}
