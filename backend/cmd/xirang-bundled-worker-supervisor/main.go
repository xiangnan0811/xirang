//go:build linux

// The supervisor starts Core even when the packaged processing bundle cannot
// be used, and launches the confined Worker on a root-created socketpair.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"xirang/backend/internal/backupasset/processing"
	"xirang/backend/internal/backupasset/processing/capabilities"
)

const (
	workerLauncher  = "/usr/local/libexec/xirang/bundled-worker-launcher"
	workspaceRoot   = "/dev/shm/xirang-asset-jobs"
	fingerprintPath = "/usr/local/share/xirang/bundled-processing-fingerprint"
	coreBinary      = "/usr/local/bin/xirang"
	bundleRoot      = "/var/lib/xirang/asset-worker-bundles"
	fingerprintEnv  = "XIRANG_BUNDLED_PROCESSING_FINGERPRINT"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--freshclam-child" {
		if !runFreshclamChild() {
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: core stopped")
		os.Exit(1)
	}
}
func run() error {
	// Linux parent-death signals are tied to the spawning thread. Keep that
	// thread alive until both children have exited.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if os.Geteuid() != 0 {
		return errors.New("bundled supervisor requires root")
	}
	var coreFD, workerFD *os.File
	fingerprint, bundleErr := verifiedBundleFingerprint()
	if bundleErr == nil && trustedLauncher() == nil && prepareWorkspace() == nil {
		coreFD, workerFD, _ = processing.NewBundledWorkerSocketpair()
	}
	if coreFD == nil {
		_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: processing unavailable")
	}
	var controlRead, controlWrite *os.File
	if coreFD != nil {
		var err error
		controlRead, controlWrite, err = os.Pipe()
		if err != nil {
			_ = coreFD.Close()
			_ = workerFD.Close()
			return err
		}
	}
	command := exec.Command(coreBinary, "--bundled-worker")
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	command.Env = withoutFingerprint(os.Environ())
	if coreFD != nil {
		command.ExtraFiles = []*os.File{coreFD, controlWrite}
		command.Env = append(command.Env, fingerprintEnv+"="+fingerprint)
	}
	command.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: 10000, Gid: 10000}, Pdeathsig: syscall.SIGTERM,
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	if err := command.Start(); err != nil {
		if coreFD != nil {
			_ = coreFD.Close()
			_ = workerFD.Close()
			_ = controlRead.Close()
			_ = controlWrite.Close()
		}
		return err
	}
	definitionCtx, cancelDefinitions := context.WithCancel(context.Background())
	defer cancelDefinitions()
	var definitionsDone chan struct{}
	var verified <-chan bool
	if controlRead != nil {
		_ = controlWrite.Close()
		definitionsDone = make(chan struct{})
		ready := make(chan bool, 1)
		verified = ready
		go func() {
			defer close(definitionsDone)
			runDefinitions(definitionCtx, controlRead, fingerprint, ready)
		}()
	}
	var worker *exec.Cmd
	var workerDone chan error
	if coreFD != nil {
		_ = coreFD.Close()
	}
	startWorker := func() {
		worker = exec.Command(workerLauncher)
		worker.Env = []string{}
		worker.ExtraFiles = []*os.File{workerFD}
		worker.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: 10003, Gid: 10003}, Pdeathsig: syscall.SIGTERM,
		}
		if err := worker.Start(); err == nil {
			workerDone = make(chan error, 1)
			go func() {
				err := worker.Wait()
				if err != nil {
					_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: worker stopped")
				}
				workerDone <- err
			}()
		} else {
			_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: worker unavailable")
		}
		_ = workerFD.Close()
		workerFD = nil
	}
	shutdown := func() {
		cancelDefinitions()
		if controlRead != nil {
			_ = controlRead.Close()
		}
	}
	result := superviseCore(command, signals, verified, startWorker, shutdown)
	if workerFD != nil {
		_ = workerFD.Close()
	}
	if definitionsDone != nil {
		select {
		case <-definitionsDone:
		case <-time.After(5 * time.Second):
			_, _ = fmt.Fprintln(os.Stderr, "bundled supervisor: definition shutdown incomplete")
		}
	}
	if workerDone != nil {
		_ = worker.Process.Signal(syscall.SIGTERM)
		select {
		case <-workerDone:
		case <-time.After(35 * time.Second):
			_ = worker.Process.Kill()
			<-workerDone
		}
	}
	return result
}

// superviseCore monitors Core immediately, even while candidate verification is running.
func superviseCore(command *exec.Cmd, signals <-chan os.Signal, verified <-chan bool, startWorker, shutdown func()) error {
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	defer shutdown()
	for {
		select {
		case result := <-done:
			return result
		case sig := <-signals:
			_ = command.Process.Signal(sig)
			shutdown()
			return <-done
		case ready := <-verified:
			verified = nil
			if ready {
				startWorker()
			}
		}
	}
}

func withoutFingerprint(env []string) []string {
	result := make([]string, 0, len(env))
	for _, value := range env {
		if !strings.HasPrefix(value, fingerprintEnv+"=") {
			result = append(result, value)
		}
	}
	return result
}

// verifiedBundleFingerprint checks both the image-owned activation and the
// runtime closure. The bundle name is content addressed, not a trust anchor
// by itself: every path component and bundle member must be root controlled.
func verifiedBundleFingerprint() (string, error) {
	for _, path := range []string{"/", "/var", "/var/lib", "/var/lib/xirang", bundleRoot, filepath.Join(bundleRoot, "bundles")} {
		if err := rootOwnedNonwritable(path, true); err != nil {
			return "", err
		}
	}
	active := filepath.Join(bundleRoot, "active")
	info, err := os.Lstat(active)
	if err != nil || info.Mode()&os.ModeSymlink == 0 || !rootOwned(info) {
		return "", errors.New("invalid activation")
	}
	target, err := os.Readlink(active)
	if err != nil || !strings.HasPrefix(target, "bundles/") {
		return "", errors.New("invalid activation")
	}
	fingerprint := strings.TrimPrefix(target, "bundles/")
	if !lowerHex(fingerprint) || target != "bundles/"+fingerprint {
		return "", errors.New("invalid activation")
	}
	for _, path := range []string{"/usr", "/usr/local", "/usr/local/share", "/usr/local/share/xirang"} {
		if err := rootOwnedNonwritable(path, true); err != nil {
			return "", err
		}
	}
	if err := rootOwnedNonwritable(fingerprintPath, false); err != nil {
		return "", err
	}
	pin, err := os.ReadFile(fingerprintPath)
	if err != nil || !bytes.Equal(pin, []byte(fingerprint+"\n")) {
		return "", errors.New("packaged fingerprint mismatch")
	}
	root := filepath.Join(bundleRoot, target)
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.Type()&os.ModeSymlink != 0 {
			return errors.New("invalid bundle ownership")
		}
		return rootOwnedNonwritable(path, entry.IsDir())
	}); err != nil {
		return "", err
	}
	evidence, err := capabilities.InspectStoredBundleTree(root, fingerprint)
	if err != nil {
		return "", err
	}
	if err := capabilities.VerifyBundledRuntimeClosure(capabilities.ProductionRuntimeClosureManifestPath, root,
		runtime.GOOS, runtime.GOARCH, evidence.ToolchainAttestationSHA256); err != nil {
		return "", errors.New("invalid packaged tool closure")
	}
	return fingerprint, nil
}

func trustedLauncher() error {
	for _, path := range []string{"/usr", "/usr/local", "/usr/local/bin", "/usr/local/libexec", "/usr/local/libexec/xirang"} {
		if err := rootOwnedNonwritable(path, true); err != nil {
			return err
		}
	}
	for _, path := range []string{workerLauncher, "/usr/local/bin/asset-worker"} {
		if err := rootOwnedNonwritable(path, false); err != nil {
			return err
		}
	}
	return nil
}

func prepareWorkspace() error {
	var fs unix.Statfs_t
	if err := unix.Statfs("/dev/shm", &fs); err != nil || fs.Type != unix.TMPFS_MAGIC ||
		fs.Flags&(unix.ST_NOEXEC|unix.ST_NOSUID|unix.ST_NODEV) != (unix.ST_NOEXEC|unix.ST_NOSUID|unix.ST_NODEV) {
		return errors.New("unsafe workspace filesystem")
	}
	if err := os.Mkdir(workspaceRoot, 0o700); err == nil {
		if err := os.Chown(workspaceRoot, 10003, 10003); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(workspaceRoot)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o700 {
		return errors.New("unsafe workspace")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 10003 || stat.Gid != 10003 {
		return errors.New("unsafe workspace owner")
	}
	return nil
}

func rootOwnedNonwritable(path string, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil || !rootOwned(info) || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o022 != 0 ||
		(directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
		return errors.New("path is not root controlled")
	}
	return nil
}

func rootOwned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0
}

func lowerHex(value string) bool {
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
