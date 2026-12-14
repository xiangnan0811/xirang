//go:build linux

package capabilities

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

type zeroInput struct{}

func (zeroInput) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestRunnerAnonymousInputLargerThanDefaultShm(t *testing.T) {
	const size = 66 << 20
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	tool := writeFakeTool(t, root, `sha256sum "$XIRANG_INPUT_PATH"`)
	runner := newRunnerForTest(RunnerConfig{
		WorkspaceRoot: root, StdoutLimit: 1024, StderrLimit: 1024,
		GracePeriod: time.Second, inputStorage: runnerInputAnonymous,
	}, func(ExecutableID) (string, error) { return tool, nil })
	invocation := ToolInvocation{
		ExecutableID: ExecutableBuiltinText, ArgProfile: ArgsBuiltinText, InputMode: ToolInputPath,
		OutputSpec: ClosedOutputSpec{MaximumFiles: 1, AllowedNames: []string{"result.bin"}},
		Limits:     testToolLimits(20*time.Second, size, 1024),
	}
	result, err := runner.RunInput(context.Background(), invocation, io.LimitReader(zeroInput{}, size))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, io.LimitReader(zeroInput{}, size)); err != nil {
		t.Fatal(err)
	}
	if result.Stdout != fmt.Sprintf("%x  /proc/self/fd/3\n", digest.Sum(nil)) {
		t.Fatalf("unexpected tool digest %q", result.Stdout)
	}
	if _, err := runner.RunInput(context.Background(), invocation, io.LimitReader(zeroInput{}, size+1)); !errors.Is(err, ErrInputLimit) {
		t.Fatalf("oversized anonymous input error=%v", err)
	}
}

type sourceFailure struct{ err error }

func (reader sourceFailure) Read([]byte) (int, error) { return 0, reader.err }

func TestRunnerAnonymousInputRejectsTerminalSourceError(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved := false
	runner := newRunnerForTest(RunnerConfig{
		WorkspaceRoot: root, StdoutLimit: 1024, StderrLimit: 1024,
		GracePeriod: time.Second, inputStorage: runnerInputAnonymous,
	}, func(ExecutableID) (string, error) { resolved = true; return "/bin/false", nil })
	runner.definition = DefinitionSet{Fingerprint: strings.Repeat("a", 64), DailyVersion: 1, BuiltAt: time.Now().Add(-time.Hour)}
	invocation := ToolInvocation{
		ExecutableID: ExecutableClamScan, ArgProfile: ArgsClamScan, InputMode: ToolInputPath,
		OutputSpec: ClosedOutputSpec{MaximumFiles: 1, AllowedNames: []string{"metadata.json"}},
		Limits:     testToolLimits(time.Second, 1024, 1024), SuccessExitCodes: []int{0, 1},
	}
	for name, source := range map[string]io.Reader{
		"interrupted": &terminalMaterializeFailure{data: []byte("input")},
		"digest":      io.MultiReader(strings.NewReader("input"), sourceFailure{err: errors.New("digest mismatch")}),
	} {
		_, err := runner.RunInput(context.Background(), invocation, source)
		if err == nil || resolved {
			t.Fatalf("%s source error=%v resolved=%t", name, err, resolved)
		}
	}
}

func TestAnonymousInputRequiresReadOnlySealedMemfd(t *testing.T) {
	input, err := materializeAnonymousInput(strings.NewReader("verified input"), 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if err := validateAnonymousInput(int(input.Fd())); err != nil {
		t.Fatalf("sealed input rejected: %v", err)
	}
	payload, err := io.ReadAll(input)
	if err != nil || !bytes.Equal(payload, []byte("verified input")) {
		t.Fatalf("input=%q err=%v", payload, err)
	}
	if err := validateAnonymousInput(int(input.Fd())); err == nil {
		t.Fatal("advanced input accepted")
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := unix.Write(int(input.Fd()), []byte("x")); err == nil {
		t.Fatal("sealed input was writable")
	}
	if err := unix.Ftruncate(int(input.Fd()), 0); err == nil {
		t.Fatal("sealed input was truncatable")
	}
	regular, err := os.CreateTemp(t.TempDir(), "regular")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = regular.Close() }()
	if err := validateAnonymousInput(int(regular.Fd())); err == nil {
		t.Fatal("regular file accepted")
	}
	unsealed, err := unix.MemfdCreate(anonymousInputName, unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(unsealed) }()
	if err := validateAnonymousInput(unsealed); err == nil {
		t.Fatal("writable unsealed memfd accepted")
	}
	if _, err := unix.FcntlInt(uintptr(unsealed), unix.F_ADD_SEALS, anonymousInputSeals); err != nil {
		t.Fatal(err)
	}
	if err := validateAnonymousInput(unsealed); err == nil {
		t.Fatal("writable sealed descriptor accepted")
	}
	if err := validateAnonymousInput(-1); err == nil {
		t.Fatal("missing descriptor accepted")
	}
}

func TestAnonymousClamFindingKeepsCanonicalVerdict(t *testing.T) {
	result, err := canonicalClamFindingOutput(ToolResult{ExitCode: 1, Stdout: "/proc/self/fd/3: Test.Signature FOUND\n"}, sandboxInputFDPath)
	if err != nil || result != "input.bin: Test.Signature FOUND\n" {
		t.Fatalf("verdict=%q err=%v", result, err)
	}
}

func TestAnonymousInputConfinement(t *testing.T) {
	if os.Getenv("XIRANG_FD_CONFINEMENT_CHILD") == "1" {
		runtime.LockOSThread()
		request := SandboxExecution{
			Executable: "/proc/self/exe", Profile: ArgsPDFText,
			InputPath: sandboxInputFDPath, HomeDir: os.Getenv("XIRANG_TEST_HOME"),
			OutputDir: os.Getenv("XIRANG_TEST_OUTPUT"),
		}
		secret := os.Getenv("XIRANG_TEST_SECRET")
		if err := validateAnonymousInput(3); err != nil {
			fmt.Fprintln(os.Stderr, "input descriptor:", err)
			os.Exit(2)
		}
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			fmt.Fprintln(os.Stderr, "no new privileges:", err)
			os.Exit(2)
		}
		if err := applyLandlock(request); err != nil {
			fmt.Fprintln(os.Stderr, "Landlock:", err)
			os.Exit(2)
		}
		if err := applySeccomp(linuxSandboxPolicy(request.Profile)); err != nil {
			fmt.Fprintln(os.Stderr, "seccomp:", err)
			os.Exit(2)
		}
		if err := closeSandboxDescriptors(request); err != nil {
			fmt.Fprintln(os.Stderr, "closing descriptors:", err)
			os.Exit(2)
		}
		if _, err := unix.FcntlInt(4, unix.F_GETFD, 0); !errors.Is(err, unix.EBADF) {
			os.Exit(3)
		}
		fd, err := unix.Open(sandboxInputFDPath, unix.O_RDONLY, 0)
		if err != nil {
			os.Exit(4)
		}
		var payload [5]byte
		n, err := unix.Read(fd, payload[:])
		if err != nil || n != 5 || string(payload[:]) != "input" {
			os.Exit(5)
		}
		if fd, err := unix.Open(secret, unix.O_RDONLY, 0); err == nil {
			_ = unix.Close(fd)
			os.Exit(6)
		}
		if fd, err := unix.Open("/proc/self/environ", unix.O_RDONLY, 0); err == nil {
			_ = unix.Close(fd)
			os.Exit(8)
		} else if !errors.Is(err, unix.EACCES) {
			os.Exit(9)
		}
		if fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0); err == nil {
			_ = unix.Close(fd)
			os.Exit(7)
		}
		os.Exit(0)
	}
	_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION, 0, 0, 0)
	if errno != 0 {
		t.Skipf("Landlock unavailable: %v", errno)
	}
	root := t.TempDir()
	home, output, secret := filepath.Join(root, "home"), filepath.Join(root, "output"), filepath.Join(root, "secret")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(output, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	input, err := materializeAnonymousInput(strings.NewReader("input"), 5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	other, err := os.Open(secret)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	command := exec.Command(os.Args[0], "-test.run=^TestAnonymousInputConfinement$")
	command.Env = append(os.Environ(), "XIRANG_FD_CONFINEMENT_CHILD=1", "XIRANG_TEST_HOME="+home,
		"XIRANG_TEST_OUTPUT="+output, "XIRANG_TEST_SECRET="+secret)
	command.ExtraFiles = []*os.File{input, other}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("confined input failed: %v: %s", err, output)
	}
}

func TestBundledWorkspaceUsesShmMountIdentity(t *testing.T) {
	if err := validateBundledWorkspaceMount("/tmp/job-invalid"); !errors.Is(err, ErrSecureWorkspaceUnavailable) {
		t.Fatalf("non-bundled path error=%v", err)
	}
	shm, err := unix.Open("/dev/shm", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("shared memory unavailable: %v", err)
	}
	defer func() { _ = unix.Close(shm) }()
	if err := validateSamePrivateTmpfs(shm, shm); err != nil {
		t.Skipf("shared memory does not satisfy sandbox mount flags: %v", err)
	}
	root, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(root) }()
	if err := validateSamePrivateTmpfs(root, shm); !errors.Is(err, ErrSecureWorkspaceUnavailable) {
		t.Fatalf("different mount accepted: %v", err)
	}
}

func TestAnonymousInputUnderLandlockWithoutProcGrant(t *testing.T) {
	if os.Getenv("XIRANG_NO_PROC_CHILD") == "1" {
		runtime.LockOSThread()
		attribute := unix.LandlockRulesetAttr{Handled_access_fs: unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_EXECUTE}
		fd, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attribute)), unsafe.Sizeof(attribute.Handled_access_fs), 0, 0, 0, 0)
		if errno != 0 || unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != nil {
			os.Exit(2)
		}
		_, _, errno = unix.Syscall6(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0, 0, 0, 0)
		if errno != 0 {
			os.Exit(3)
		}
		input, err := materializeAnonymousInput(strings.NewReader("input"), 5)
		if err != nil || validateAnonymousInput(int(input.Fd())) != nil {
			os.Exit(4)
		}
		if fd, err := unix.Open("/proc/self/environ", unix.O_RDONLY, 0); err == nil {
			_ = unix.Close(fd)
			os.Exit(5)
		}
		payload, err := io.ReadAll(input)
		if err != nil || string(payload) != "input" {
			os.Exit(6)
		}
		os.Exit(0)
	}
	_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION, 0, 0, 0)
	if errno != 0 {
		t.Skipf("Landlock unavailable: %v", errno)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestAnonymousInputUnderLandlockWithoutProcGrant$")
	command.Env = append(os.Environ(), "XIRANG_NO_PROC_CHILD=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("memfd under Landlock failed: %v: %s", err, output)
	}
}

func TestBundledPathRunnerAndPreflightWithoutDevNull(t *testing.T) {
	if os.Getenv("XIRANG_BUNDLED_STDIN_CHILD") == "1" {
		runtime.LockOSThread()
		root := os.Getenv("XIRANG_BUNDLED_STDIN_ROOT")
		attribute := unix.LandlockRulesetAttr{Handled_access_fs: unix.LANDLOCK_ACCESS_FS_READ_FILE}
		fd, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attribute)), unsafe.Sizeof(attribute.Handled_access_fs), 0, 0, 0, 0)
		if errno != 0 {
			t.Fatal(errno)
		}
		defer func() { _ = unix.Close(int(fd)) }()
		for _, path := range []string{root, "/bin", "/lib", "/lib64", "/usr", "/etc"} {
			pathFD, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			rule := unix.LandlockPathBeneathAttr{Allowed_access: unix.LANDLOCK_ACCESS_FS_READ_FILE, Parent_fd: int32(pathFD)}
			_, _, ruleErr := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, fd, unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
			_ = unix.Close(pathFD)
			if ruleErr != 0 {
				t.Fatal(ruleErr)
			}
		}
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0, 0, 0, 0); errno != 0 {
			t.Fatal(errno)
		}
		if null, err := os.Open("/dev/null"); err == nil {
			_ = null.Close()
			t.Fatal("/dev/null unexpectedly readable")
		}
		probe := toolchainProbe{Executable: "/bin/sh", Arguments: []string{"-c", "if IFS= read -r x; then exit 2; fi; printf probe-eof"}}
		if output := runToolchainProbe(context.Background(), probe); output != "probe-eof\n" {
			t.Fatalf("preflight output=%q", output)
		}
		runner := newRunnerForTest(RunnerConfig{
			WorkspaceRoot: root, StdoutLimit: 1024, StderrLimit: 1024,
			GracePeriod: time.Second, inputStorage: runnerInputAnonymous,
		}, func(ExecutableID) (string, error) { return filepath.Join(root, "tool"), nil })
		invocation := ToolInvocation{
			ExecutableID: ExecutableBuiltinText, ArgProfile: ArgsBuiltinText, InputMode: ToolInputPath,
			OutputSpec: ClosedOutputSpec{MaximumFiles: 1, AllowedNames: []string{"result.bin"}},
			Limits:     testToolLimits(time.Second, 1024, 1024),
		}
		result, err := runner.RunInput(context.Background(), invocation, strings.NewReader("worker-input\n"))
		if err != nil || result.Stdout != "worker-input" {
			t.Fatalf("bundled path output=%q err=%v", result.Stdout, err)
		}
		return
	}
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION, 0, 0, 0); errno != 0 {
		t.Skipf("Landlock unavailable: %v", errno)
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	tool := "#!/bin/sh\nif IFS= read -r x; then exit 2; fi\nIFS= read -r value < \"$XIRANG_INPUT_PATH\"\nprintf %s \"$value\"\n"
	if err := os.WriteFile(filepath.Join(root, "tool"), []byte(tool), 0o700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestBundledPathRunnerAndPreflightWithoutDevNull$")
	command.Env = append(os.Environ(), "XIRANG_BUNDLED_STDIN_CHILD=1", "XIRANG_BUNDLED_STDIN_ROOT="+root)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("confined worker failed: %v: %s", err, output)
	}
}

func TestRunnerBundledMediaOutputAndAggregateLimit(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	tool := writeFakeTool(t, root, `
printf 'preview!' > /proc/self/fd/4
printf 'poster' > "$XIRANG_OUTPUT_DIR/poster.png"
`)
	runner := newRunnerForTest(RunnerConfig{
		WorkspaceRoot: root, StdoutLimit: 1024, StderrLimit: 1024,
		GracePeriod: time.Second, inputStorage: runnerInputAnonymous,
	}, func(ExecutableID) (string, error) { return tool, nil })
	invocation := ToolInvocation{
		ExecutableID: ExecutableFFmpeg, ArgProfile: ArgsMediaPreview, InputMode: ToolInputPath,
		OutputSpec: ClosedOutputSpec{MaximumFiles: 3, AllowedNames: []string{"preview.mp4", "poster.png", "metadata.json"}},
		Limits:     testToolLimits(time.Second, 1024, 14),
	}
	result, err := runner.RunInput(context.Background(), invocation, strings.NewReader("input"))
	if err != nil || string(result.Outputs["preview.mp4"]) != "preview!" || string(result.Outputs["poster.png"]) != "poster" {
		t.Fatalf("outputs=%v err=%v", result.Outputs, err)
	}
	invocation.Limits = testToolLimits(time.Second, 1024, 13)
	if _, err := runner.RunInput(context.Background(), invocation, strings.NewReader("input")); !errors.Is(err, ErrInvalidToolOutput) {
		t.Fatalf("aggregate output error=%v", err)
	}
}

func TestRunnerBundledOfficeAnonymousPDFAndLimit(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	tool := writeFakeTool(t, root, `printf 'pdf-data' > /proc/self/fd/4`)
	runner := newRunnerForTest(RunnerConfig{
		WorkspaceRoot: root, StdoutLimit: 1024, StderrLimit: 1024,
		GracePeriod: time.Second, inputStorage: runnerInputAnonymous,
	}, func(ExecutableID) (string, error) { return tool, nil })
	invocation := ToolInvocation{
		ExecutableID: ExecutableLibreOffice, ArgProfile: ArgsOfficePDF, InputMode: ToolInputPath,
		OutputSpec: ClosedOutputSpec{MaximumFiles: 1, AllowedNames: []string{"input.pdf"}},
		Limits:     testToolLimits(time.Second, 1024, 8),
	}
	result, err := runner.RunInput(context.Background(), invocation, strings.NewReader("input"))
	if err != nil || string(result.Outputs["input.pdf"]) != "pdf-data" {
		t.Fatalf("outputs=%v err=%v", result.Outputs, err)
	}
	invocation.Limits = testToolLimits(time.Second, 1024, 7)
	if _, err := runner.RunInput(context.Background(), invocation, strings.NewReader("input")); !errors.Is(err, ErrInvalidToolOutput) {
		t.Fatalf("oversize output error=%v", err)
	}
}

func TestAnonymousMediaOutputSealsAndRejectsUnsafeDescriptors(t *testing.T) {
	output, err := newAnonymousOutput()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = output.Close() }()
	if err := validateAnonymousOutput(int(output.Fd()), true); err != nil {
		t.Fatal(err)
	}
	if _, err := output.WriteString("preview"); err != nil {
		t.Fatal(err)
	}
	if err := validateAnonymousOutput(int(output.Fd()), true); err == nil {
		t.Fatal("nonempty output accepted for a new sandbox")
	}
	content, err := readAnonymousOutput(output, 7)
	if err != nil || string(content) != "preview" {
		t.Fatalf("output=%q err=%v", content, err)
	}
	if _, err := output.WriteString("x"); err == nil {
		t.Fatal("sealed output accepted a write")
	}
	if err := output.Truncate(0); err == nil {
		t.Fatal("sealed output accepted truncation")
	}
	if err := validateAnonymousOutput(int(output.Fd()), false); err == nil {
		t.Fatal("sealed output accepted as writable sandbox output")
	}
	regular, err := os.CreateTemp(t.TempDir(), "ordinary")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = regular.Close() }()
	if err := validateAnonymousOutput(int(regular.Fd()), true); err == nil {
		t.Fatal("ordinary file accepted as anonymous output")
	}
	input, err := materializeAnonymousInput(strings.NewReader("input"), 5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if err := validateAnonymousOutput(int(input.Fd()), true); err == nil {
		t.Fatal("input descriptor accepted as output")
	}
}

func TestAnonymousMediaOutputConfinement(t *testing.T) {
	if os.Getenv("XIRANG_MEDIA_FD_CHILD") == "1" {
		runtime.LockOSThread()
		request := SandboxExecution{
			Executable: "/proc/self/exe", Profile: ArgsMediaPreview, BundledWorkspace: true,
			InputPath: sandboxInputFDPath, HomeDir: os.Getenv("XIRANG_TEST_HOME"),
			OutputDir: os.Getenv("XIRANG_TEST_OUTPUT"),
		}
		secret := os.Getenv("XIRANG_TEST_SECRET")
		if err := validateAnonymousInput(3); err != nil {
			fmt.Fprintln(os.Stderr, "input descriptor:", err)
			os.Exit(2)
		}
		if err := validateAnonymousOutput(4, true); err != nil {
			fmt.Fprintln(os.Stderr, "output descriptor:", err)
			os.Exit(2)
		}
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			fmt.Fprintln(os.Stderr, "no new privileges:", err)
			os.Exit(2)
		}
		if err := applyLandlock(request); err != nil {
			fmt.Fprintln(os.Stderr, "Landlock:", err)
			os.Exit(2)
		}
		if err := applySeccomp(linuxSandboxPolicy(request.Profile)); err != nil {
			fmt.Fprintln(os.Stderr, "seccomp:", err)
			os.Exit(2)
		}
		if err := closeSandboxDescriptors(request); err != nil {
			fmt.Fprintln(os.Stderr, "closing descriptors:", err)
			os.Exit(2)
		}
		if _, err := unix.FcntlInt(5, unix.F_GETFD, 0); !errors.Is(err, unix.EBADF) {
			os.Exit(3)
		}
		fd, err := unix.Open("/proc/self/fd/4", unix.O_RDWR|unix.O_TRUNC, 0)
		if err != nil {
			os.Exit(4)
		}
		if _, err := unix.Write(fd, []byte("preview")); err != nil {
			os.Exit(5)
		}
		_ = unix.Close(fd)
		fd, err = unix.Open("/proc/self/fd/4", unix.O_RDONLY, 0)
		if err != nil {
			os.Exit(6)
		}
		var payload [7]byte
		if n, err := unix.Read(fd, payload[:]); err != nil || n != 7 || string(payload[:]) != "preview" {
			os.Exit(7)
		}
		if fd, err := unix.Open(secret, unix.O_RDONLY, 0); err == nil {
			_ = unix.Close(fd)
			os.Exit(8)
		}
		if fd, err := unix.Open("/proc/self/environ", unix.O_RDONLY, 0); err == nil {
			_ = unix.Close(fd)
			os.Exit(10)
		} else if !errors.Is(err, unix.EACCES) {
			os.Exit(11)
		}
		if fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0); err == nil {
			_ = unix.Close(fd)
			os.Exit(9)
		}
		os.Exit(0)
	}
	_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION, 0, 0, 0)
	if errno != 0 {
		t.Skipf("Landlock unavailable: %v", errno)
	}
	root := t.TempDir()
	home, outputDir, secret := filepath.Join(root, "home"), filepath.Join(root, "output"), filepath.Join(root, "secret")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outputDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	input, err := materializeAnonymousInput(strings.NewReader("input"), 5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	output, err := newAnonymousOutput()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = output.Close() }()
	other, err := os.Open(secret)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	command := exec.Command(os.Args[0], "-test.run=^TestAnonymousMediaOutputConfinement$")
	command.Env = append(os.Environ(), "XIRANG_MEDIA_FD_CHILD=1", "XIRANG_TEST_HOME="+home,
		"XIRANG_TEST_OUTPUT="+outputDir, "XIRANG_TEST_SECRET="+secret)
	command.ExtraFiles = []*os.File{input, output, other}
	if result, err := command.CombinedOutput(); err != nil {
		t.Fatalf("confined media output failed: %v: %s", err, result)
	}
	content, err := readAnonymousOutput(output, 7)
	if err != nil || string(content) != "preview" {
		t.Fatalf("confined output=%q err=%v", content, err)
	}
}

func TestRunnerBundledMediaOutputLargerThanDefaultShm(t *testing.T) {
	const size = 65 << 20
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	tool := writeFakeTool(t, root, `dd if=/dev/zero of=/proc/self/fd/4 bs=1048576 count=65 2>/dev/null`)
	runner := newRunnerForTest(RunnerConfig{
		WorkspaceRoot: root, StdoutLimit: 1024, StderrLimit: 1024,
		GracePeriod: time.Second, inputStorage: runnerInputAnonymous,
	}, func(ExecutableID) (string, error) { return tool, nil })
	invocation := ToolInvocation{
		ExecutableID: ExecutableFFmpeg, ArgProfile: ArgsMediaPreview, InputMode: ToolInputPath,
		OutputSpec: ClosedOutputSpec{MaximumFiles: 3, AllowedNames: []string{"preview.mp4", "poster.png", "metadata.json"}},
		Limits:     testToolLimits(20*time.Second, 1024, size),
	}
	result, err := runner.RunInput(context.Background(), invocation, strings.NewReader("input"))
	if err != nil {
		t.Fatal(err)
	}
	content := result.Outputs["preview.mp4"]
	if len(content) != size || content[0] != 0 || content[len(content)-1] != 0 {
		t.Fatalf("unexpected large output length=%d", len(content))
	}
}
