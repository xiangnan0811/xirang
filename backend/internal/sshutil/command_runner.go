package sshutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

var (
	ErrUnsafeCommandSpec  = errors.New("unsafe command specification")
	ErrCommandOutputLimit = errors.New("command output limit exceeded")
	ErrCommandTimeout     = errors.New("command timed out")
	ErrCommandFailed      = errors.New("command failed")
	// ErrCommandNotStarted is emitted only before the SSH Start call.
	ErrCommandNotStarted = errors.New("command was not started")
	// ErrCommandStart marks an SSH command request that was rejected or whose
	// transport failed while starting. Callers must not treat it as proof that
	// the remote command never ran.
	ErrCommandStart = errors.New("command start failed")
)

const (
	defaultCommandTimeout     = 2 * time.Minute
	defaultCommandStderrLimit = int64(64 << 10)
	// MaximumSecretStdinBytes is the shared hard ceiling for in-memory secret
	// stdin payloads. Settings that bound provider configs must never exceed it.
	MaximumSecretStdinBytes = 64 << 10
	defaultTerminationGrace = 100 * time.Millisecond
)

var safeBinaryPattern = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

type SecretStdin struct {
	Value         []byte `json:"-"`
	AppendNewline bool   `json:"-"`
	// HoldOpen keeps stdin as a lease until cancellation or remote exit.
	// It is supported only by the owned execution streams.
	HoldOpen bool `json:"-"`
	// LeaseInterval writes a newline heartbeat while the owned lease is open.
	LeaseInterval time.Duration `json:"-"`
}

type CommandSpec struct {
	Binary         string
	Args           []string
	Timeout        time.Duration
	MaxStdoutBytes int64
	MaxStderrBytes int64
	MaxRecordBytes int
	SecretStdin    *SecretStdin `json:"-"`
}

// RawCommandSpec describes a command string that must be interpreted by the
// remote shell. It is intentionally separate from CommandSpec: callers that
// need argv-safe construction should use CommandSpec instead. Raw commands are
// retained for compatibility paths whose command already contains shell
// redirection or a server-side sudo wrapper.
type RawCommandSpec struct {
	Command string
	// Timeout zero means the caller context controls lifetime.
	Timeout time.Duration
	// MaxStdoutBytes zero means no cumulative cap; MaxRecordBytes still applies.
	MaxStdoutBytes int64
	MaxStderrBytes int64
	MaxRecordBytes int
	SecretStdin    *SecretStdin `json:"-"`
}

type CommandResult struct {
	Stdout []byte
	Stderr []byte
}

// CommandCompletion records the joined remote-command outcome. Stderr and
// remote exit evidence are excluded from JSON because they are transport data.
type CommandCompletion struct {
	ExitCode        int
	ExitCodeKnown   bool
	Stderr          []byte `json:"-"`
	StderrTruncated bool
	// RemoteExited is true only when Wait observed an SSH exit status or signal.
	RemoteExited bool `json:"-"`
}

type CommandReadHandle interface {
	io.Reader
	Close() error
}

// CommandExecutionStream exposes the raw stdout stream until natural EOF, then
// joins the full SSH lifecycle to report a trustworthy exit status. It is for
// protocol parsers that must distinguish a valid non-zero exit from an
// indeterminate transport lifecycle.
type CommandExecutionStream interface {
	io.Reader
	Join() (CommandCompletion, error)
	Cancel() error
}

// CommandPrefixExecutionStream permits intentional termination after the
// caller has consumed its complete requested prefix. A successful prefix join
// requires a confirmed remote exit and retains all other lifecycle failures.
type CommandPrefixExecutionStream interface {
	CommandExecutionStream
	JoinPrefix() (CommandCompletion, error)
}

type CommandSession interface {
	StdinPipe() (io.WriteCloser, error)
	StdoutPipe() (io.Reader, error)
	StderrPipe() (io.Reader, error)
	Start(string) error
	Wait() error
	Signal(ssh.Signal) error
	Close() error
}

type CommandSessionFactory func(context.Context) (CommandSession, error)

type CommandRunner struct {
	factory                 CommandSessionFactory
	semaphore               chan struct{}
	terminationGrace        time.Duration
	transportClose          func()
	joinOwnedTransport      bool
	gracefulJoinedTransport bool
}

func NewCommandRunner(factory CommandSessionFactory, maxConcurrency int) *CommandRunner {
	if maxConcurrency <= 0 {
		maxConcurrency = 1
	}
	return &CommandRunner{factory: factory, semaphore: make(chan struct{}, maxConcurrency), terminationGrace: defaultTerminationGrace}
}

func NewSSHCommandRunner(client *ssh.Client, maxConcurrency int) *CommandRunner {
	return newSSHCommandRunner(client, maxConcurrency, nil)
}

// NewSSHCommandRunnerWithTransportClose is for compatibility streams that
// must force-close the local SSH transport when a remote command ignores its
// signal and leaves the session wait blocked. Callers should use it only when
// they own the client connection.
func NewSSHCommandRunnerWithTransportClose(client *ssh.Client, maxConcurrency int) *CommandRunner {
	return newSSHCommandRunner(client, maxConcurrency, func() {
		if client != nil {
			_ = client.Close()
		}
	})
}

// NewSSHCommandRunnerWithJoinedTransportClose owns a dedicated SSH client.
// Cancellation closes its transport immediately and joins all command owners.
// Unlike compatibility streams, it never returns with unfinished cleanup.
// This contract applies to OpenExecution/OpenRawExecution only; Run/Open retain
// their historical behavior. The caller must not share this client elsewhere.
func NewSSHCommandRunnerWithJoinedTransportClose(client *ssh.Client, maxConcurrency int) *CommandRunner {
	runner := NewSSHCommandRunnerWithTransportClose(client, maxConcurrency)
	runner.joinOwnedTransport = true
	return runner
}

// NewSSHCommandRunnerWithGracefulJoinedTransportClose owns a dedicated client.
// Once a command starts, it requests TERM and allows the termination grace for
// a real remote exit before closing the transport and joining all local owners.
// Its ownership contract applies to OpenExecution/OpenRawExecution only.
func NewSSHCommandRunnerWithGracefulJoinedTransportClose(client *ssh.Client, maxConcurrency int) *CommandRunner {
	runner := NewSSHCommandRunnerWithJoinedTransportClose(client, maxConcurrency)
	runner.gracefulJoinedTransport = true
	return runner
}

// NewSSHCommandRunnerWithGracefulLease owns the client and allows a leased
// command enough time to stop its remote workers before transport closure.
func NewSSHCommandRunnerWithGracefulLease(client *ssh.Client, maxConcurrency int, grace time.Duration) *CommandRunner {
	runner := NewSSHCommandRunnerWithGracefulJoinedTransportClose(client, maxConcurrency)
	if grace > 0 {
		runner.terminationGrace = grace
	}
	return runner
}

func newSSHCommandRunner(client *ssh.Client, maxConcurrency int, transportClose func()) *CommandRunner {
	runner := NewCommandRunner(func(context.Context) (CommandSession, error) {
		if client == nil {
			return nil, fmt.Errorf("SSH client unavailable")
		}
		session, err := client.NewSession()
		if err != nil {
			return nil, fmt.Errorf("create SSH command session")
		}
		return sshCommandSession{Session: session}, nil
	}, maxConcurrency)
	runner.transportClose = transportClose
	return runner
}

func (runner *CommandRunner) Run(ctx context.Context, specification CommandSpec) (CommandResult, error) {
	specification, command, err := normalizeCommandSpec(specification)
	if err != nil {
		return CommandResult{}, err
	}
	if runner == nil || runner.factory == nil || runner.semaphore == nil {
		return CommandResult{}, fmt.Errorf("%w: runner unavailable", ErrCommandFailed)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case runner.semaphore <- struct{}{}:
		defer func() { <-runner.semaphore }()
	case <-ctx.Done():
		return CommandResult{}, fmt.Errorf("command canceled: %w", ctx.Err())
	}

	runContext, cancel := context.WithTimeout(ctx, specification.Timeout)
	defer cancel()
	session, err := runner.factory(runContext)
	if err != nil {
		return CommandResult{}, fmt.Errorf("%w: create session", ErrCommandFailed)
	}
	if session == nil {
		return CommandResult{}, fmt.Errorf("%w: nil session", ErrCommandFailed)
	}
	defer session.Close() //nolint:errcheck

	stdout, err := session.StdoutPipe()
	if err != nil {
		return CommandResult{}, fmt.Errorf("%w: stdout pipe", ErrCommandFailed)
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		return CommandResult{}, fmt.Errorf("%w: stderr pipe", ErrCommandFailed)
	}
	var stdin io.WriteCloser
	if specification.SecretStdin != nil {
		stdin, err = session.StdinPipe()
		if err != nil {
			return CommandResult{}, fmt.Errorf("%w: secret stdin unavailable", ErrCommandFailed)
		}
	}
	if err := session.Start(command); err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		return CommandResult{}, fmt.Errorf("%w: start", ErrCommandFailed)
	}

	type readResult struct {
		value []byte
		err   error
	}
	stdoutResult := make(chan readResult, 1)
	stderrResult := make(chan readResult, 1)
	go func() {
		value, readErr := readCommandOutput(stdout, specification.MaxStdoutBytes, specification.MaxRecordBytes)
		stdoutResult <- readResult{value: value, err: readErr}
	}()
	go func() {
		value, readErr := readCommandOutput(stderr, specification.MaxStderrBytes, specification.MaxRecordBytes)
		stderrResult <- readResult{value: value, err: readErr}
	}()
	stdinResult := make(chan error, 1)
	if stdin != nil {
		go func() { stdinResult <- writeSecretStdin(stdin, specification.SecretStdin) }()
	} else {
		stdinResult <- nil
	}

	waitResult := make(chan error, 1)
	go func() { waitResult <- session.Wait() }()
	terminated := make(chan struct{})
	go func() {
		select {
		case <-runContext.Done():
			_ = session.Signal(ssh.SIGTERM)
			timer := time.NewTimer(runner.terminationGrace)
			select {
			case <-terminated:
				if !timer.Stop() {
					<-timer.C
				}
			case <-timer.C:
				_ = session.Close()
			}
		case <-terminated:
		}
	}()

	var (
		stdoutValue readResult
		stderrValue readResult
		stdoutDone  bool
		stderrDone  bool
		stdinDone   bool
		waitDone    bool
		stdinErr    error
		waitErr     error
	)
	for !stdoutDone || !stderrDone || !stdinDone || !waitDone {
		select {
		case result := <-stdoutResult:
			if !stdoutDone {
				stdoutValue = result
				stdoutDone = true
				if result.err != nil {
					cancel()
				}
			}
		case result := <-stderrResult:
			if !stderrDone {
				stderrValue = result
				stderrDone = true
				if result.err != nil {
					cancel()
				}
			}
		case result := <-stdinResult:
			if !stdinDone {
				stdinErr = result
				stdinDone = true
				if result != nil {
					cancel()
				}
			}
		case result := <-waitResult:
			if !waitDone {
				waitErr = result
				waitDone = true
			}
		}
	}
	close(terminated)
	if ctx.Err() != nil {
		return CommandResult{}, fmt.Errorf("command canceled: %w", ctx.Err())
	}
	if runContext.Err() == context.DeadlineExceeded {
		return CommandResult{}, fmt.Errorf("%w", ErrCommandTimeout)
	}
	if errors.Is(stdoutValue.err, ErrCommandOutputLimit) || errors.Is(stderrValue.err, ErrCommandOutputLimit) {
		return CommandResult{}, fmt.Errorf("%w", ErrCommandOutputLimit)
	}
	if stdoutValue.err != nil || stderrValue.err != nil || stdinErr != nil || waitErr != nil {
		return CommandResult{}, fmt.Errorf("%w", ErrCommandFailed)
	}
	return CommandResult{Stdout: stdoutValue.value, Stderr: stderrValue.value}, nil
}

func (runner *CommandRunner) Open(ctx context.Context, specification CommandSpec) (CommandReadHandle, error) {
	specification, command, err := normalizeCommandSpec(specification)
	if err != nil {
		return nil, err
	}
	if runner == nil || runner.factory == nil || runner.semaphore == nil {
		return nil, fmt.Errorf("%w: runner unavailable", ErrCommandFailed)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case runner.semaphore <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("command canceled: %w", ctx.Err())
	}
	release := func() { <-runner.semaphore }
	runContext, cancel := context.WithTimeout(ctx, specification.Timeout)
	session, err := runner.factory(runContext)
	if err != nil {
		cancel()
		release()
		return nil, fmt.Errorf("%w: create session", ErrCommandFailed)
	}
	if session == nil {
		cancel()
		release()
		return nil, fmt.Errorf("%w: nil session", ErrCommandFailed)
	}
	fail := func(err error) (CommandReadHandle, error) {
		cancel()
		_ = session.Close()
		release()
		return nil, err
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		return fail(fmt.Errorf("%w: stdout pipe", ErrCommandFailed))
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		return fail(fmt.Errorf("%w: stderr pipe", ErrCommandFailed))
	}
	var stdin io.WriteCloser
	if specification.SecretStdin != nil {
		stdin, err = session.StdinPipe()
		if err != nil {
			return fail(fmt.Errorf("%w: secret stdin unavailable", ErrCommandFailed))
		}
	}
	if err := session.Start(command); err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		return fail(fmt.Errorf("%w: start", ErrCommandFailed))
	}

	handle := &commandStream{
		session: session, stdout: stdout, parentContext: ctx, runContext: runContext, cancel: cancel,
		remaining: specification.MaxStdoutBytes, release: release, terminationGrace: runner.terminationGrace,
		stderrDone: make(chan struct{}), stdinDone: make(chan struct{}), waitDone: make(chan struct{}), lifecycleDone: make(chan struct{}),
	}
	go func() {
		_, readErr := readCommandOutput(stderr, specification.MaxStderrBytes, specification.MaxRecordBytes)
		handle.setBackgroundError(readErr)
		close(handle.stderrDone)
	}()
	go func() {
		var writeErr error
		if stdin != nil {
			writeErr = writeSecretStdin(stdin, specification.SecretStdin)
		}
		handle.setBackgroundError(writeErr)
		close(handle.stdinDone)
	}()
	go func() {
		handle.setWaitError(session.Wait())
		close(handle.waitDone)
	}()
	go func() {
		select {
		case <-runContext.Done():
			_ = session.Signal(ssh.SIGTERM)
			timer := time.NewTimer(runner.terminationGrace)
			select {
			case <-handle.lifecycleDone:
				if !timer.Stop() {
					<-timer.C
				}
			case <-timer.C:
				_ = session.Close()
			}
		case <-handle.lifecycleDone:
		}
	}()
	return handle, nil
}

// OpenExecution opens a command stream whose exit status is available only
// after stdout reaches natural EOF and the complete SSH lifecycle is joined.
// Existing callers retain their established contracts.
func (runner *CommandRunner) OpenExecution(ctx context.Context, specification CommandSpec) (CommandExecutionStream, error) {
	specification, command, err := normalizeCommandSpec(specification)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCommandNotStarted, err)
	}
	return runner.openExecution(ctx, specification, command)
}

// OpenRawExecution opens a compatibility command string while retaining the
// same bounded cancellation, stream cleanup, and exit classification as
// OpenExecution. The caller owns shell quoting and must keep the command
// limited to its intended compatibility operation. A zero timeout binds the
// execution lifetime to ctx; a zero stdout limit leaves cumulative output
// uncapped while MaxRecordBytes still bounds each parsed record.
func (runner *CommandRunner) OpenRawExecution(ctx context.Context, specification RawCommandSpec) (CommandExecutionStream, error) {
	command := strings.TrimSpace(specification.Command)
	if command == "" || strings.ContainsRune(command, '\x00') || len(command) > 64<<10 {
		return nil, fmt.Errorf("%w: invalid raw command", ErrUnsafeCommandSpec)
	}
	if specification.MaxStdoutBytes < 0 {
		return nil, fmt.Errorf("%w: invalid stdout limit", ErrUnsafeCommandSpec)
	}
	if specification.MaxStderrBytes <= 0 {
		specification.MaxStderrBytes = defaultCommandStderrLimit
	}
	if specification.SecretStdin != nil && len(specification.SecretStdin.Value) > MaximumSecretStdinBytes {
		return nil, fmt.Errorf("%w: invalid secret stdin", ErrUnsafeCommandSpec)
	}
	maxStdoutBytes := specification.MaxStdoutBytes
	if maxStdoutBytes == 0 {
		maxStdoutBytes = -1
	}
	return runner.openExecution(ctx, CommandSpec{
		Timeout:        specification.Timeout,
		MaxStdoutBytes: maxStdoutBytes,
		MaxStderrBytes: specification.MaxStderrBytes,
		MaxRecordBytes: specification.MaxRecordBytes,
		SecretStdin:    specification.SecretStdin,
	}, command)
}
func (runner *CommandRunner) openExecution(ctx context.Context, specification CommandSpec, command string) (result CommandExecutionStream, resultErr error) {
	startAttempted := false
	defer func() {
		if resultErr != nil && !startAttempted {
			resultErr = fmt.Errorf("%w: %w", ErrCommandNotStarted, resultErr)
		}
	}()
	if runner == nil || runner.factory == nil || runner.semaphore == nil {
		return nil, fmt.Errorf("%w: runner unavailable", ErrCommandFailed)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case runner.semaphore <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("command canceled: %w", ctx.Err())
	}
	release := func() { <-runner.semaphore }
	var runContext context.Context
	var cancel context.CancelFunc
	if specification.Timeout > 0 {
		runContext, cancel = context.WithTimeout(ctx, specification.Timeout)
	} else {
		runContext, cancel = context.WithCancel(ctx)
	}
	var transportClose func()
	var setup *setupCancellation
	var stopTransportWatch func()
	if runner.transportClose != nil {
		var transportOnce sync.Once
		transportClose = func() {
			transportOnce.Do(runner.transportClose)
		}
		setup = &setupCancellation{transportClose: transportClose}
		transportWatchDone := make(chan struct{})
		watchExited := make(chan struct{})
		go func() {
			defer close(watchExited)
			select {
			case <-runContext.Done():
				setup.cancelTransport()
			case <-transportWatchDone:
			}
		}()
		var stopOnce sync.Once
		stopTransportWatch = func() {
			stopOnce.Do(func() {
				close(transportWatchDone)
				if runner.joinOwnedTransport {
					<-watchExited
				}
			})
		}
		defer stopTransportWatch()
	}
	// Every setup exit revokes the watchdog before the internal cancel below,
	// so that cancel can never be mistaken for a caller cancellation. A
	// failure then performs its required transport teardown explicitly.
	failBeforeSession := func(cause error) (CommandExecutionStream, error) {
		setup.disarm()
		cancel()
		if transportClose != nil {
			transportClose()
		}
		release()
		return nil, cause
	}
	session, err := runner.factory(runContext)
	if err != nil {
		return failBeforeSession(fmt.Errorf("%w: create session", ErrCommandFailed))
	}
	if session == nil {
		return failBeforeSession(fmt.Errorf("%w: nil session", ErrCommandFailed))
	}
	fail := func(cause error) (CommandExecutionStream, error) {
		setup.disarm()
		cancel()
		if transportClose != nil {
			transportClose()
			if runner.joinOwnedTransport {
				_ = session.Close()
			} else {
				go func() { _ = session.Close() }()
			}
		} else {
			_ = session.Close()
		}
		release()
		return nil, cause
	}
	stdout, err := session.StdoutPipe()
	if err != nil || stdout == nil {
		return fail(fmt.Errorf("%w: stdout pipe", ErrCommandFailed))
	}
	stderr, err := session.StderrPipe()
	if err != nil || stderr == nil {
		return fail(fmt.Errorf("%w: stderr pipe", ErrCommandFailed))
	}
	var stdin io.WriteCloser
	if specification.SecretStdin != nil {
		stdin, err = session.StdinPipe()
		if err != nil || stdin == nil {
			return fail(fmt.Errorf("%w: secret stdin unavailable", ErrCommandFailed))
		}
	}
	startAttempted = true
	if err := session.Start(command); err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		startErr := fmt.Errorf("%w: %w", ErrCommandStart, err)
		return fail(fmt.Errorf("%w: %w", ErrCommandFailed, startErr))
	}
	// Once Start returns, the execution watcher owns cancellation. Revoke the
	// setup watchdog before publishing the stream. If cancellation already
	// claimed it, runContext is canceled and the stream cannot complete
	// successfully, so the transport is never reported as reusable.
	setup.disarm()
	// Graceful mode also joins the setup watchdog so an in-progress claimed
	// close cannot overlap the graceful termination interval.
	if runner.gracefulJoinedTransport && stopTransportWatch != nil {
		stopTransportWatch()
	}

	stream := &commandExecution{
		session:                 session,
		stdout:                  stdout,
		stderr:                  stderr,
		stdin:                   stdin,
		secretStdin:             specification.SecretStdin,
		parentContext:           ctx,
		runContext:              runContext,
		cancel:                  cancel,
		remaining:               specification.MaxStdoutBytes,
		maxRecordBytes:          specification.MaxRecordBytes,
		maxStderrBytes:          specification.MaxStderrBytes,
		release:                 release,
		terminationGrace:        runner.terminationGrace,
		transportClose:          transportClose,
		joinOwnedTransport:      runner.joinOwnedTransport,
		gracefulJoinedTransport: runner.gracefulJoinedTransport,
		setup:                   setup,
		terminationDone:         make(chan struct{}),
		watchDone:               make(chan struct{}),
		stdinDone:               make(chan struct{}),
		stderrDone:              make(chan struct{}),
		waitDone:                make(chan struct{}),
		allDone:                 make(chan struct{}),
		finished:                make(chan struct{}),
	}
	if closer, ok := stdout.(io.Closer); ok {
		stream.stdoutCloser = closer
	}
	if closer, ok := stderr.(io.Closer); ok {
		stream.stderrCloser = closer
	}
	stream.start()
	return stream, nil
}

// setupCancellation arbitrates a watchdog's authority to close a transport
// during SSH handshake or command setup. Handoff (or setup failure) and
// cancellation race for one decision: active becomes either disarmed or
// cancellation-claimed. The lock protects only that decision; the transport
// close always runs outside it.
type setupCancellation struct {
	mu             sync.Mutex
	transportClose func()
	disarmed       bool
	claimed        bool
}

// cancelTransport is the watchdog's reaction to runContext cancellation. It
// closes the transport only when cancellation claims an armed setup, so a
// delayed watchdog observing the internal cleanup cancel has no effect.
func (gate *setupCancellation) cancelTransport() {
	if gate == nil {
		return
	}
	gate.mu.Lock()
	claimed := !gate.disarmed && !gate.claimed
	if claimed {
		gate.claimed = true
	}
	gate.mu.Unlock()
	if claimed {
		gate.transportClose()
	}
}

// disarm revokes the watchdog's authority and reports whether handoff won.
// A false result means cancellation already claimed the transport and its
// close may still be running outside the lock. A nil gate has no watchdog.
func (gate *setupCancellation) disarm() bool {
	if gate == nil {
		return true
	}
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.claimed {
		return false
	}
	gate.disarmed = true
	return true
}

type commandExecution struct {
	session       CommandSession
	stdout        io.Reader
	stderr        io.Reader
	stdin         io.WriteCloser
	secretStdin   *SecretStdin
	stdoutCloser  io.Closer
	stderrCloser  io.Closer
	parentContext context.Context
	runContext    context.Context
	cancel        context.CancelFunc
	release       func()

	remaining               int64
	maxRecordBytes          int
	maxStderrBytes          int64
	terminationGrace        time.Duration
	transportClose          func()
	joinOwnedTransport      bool
	gracefulJoinedTransport bool
	watchDone               chan struct{}
	// setup is the revoked setup-watchdog authority for this command.
	setup *setupCancellation
	// terminationDone closes when the claimed termination action returns.
	terminationDone chan struct{}

	stdinDone  chan struct{}
	stderrDone chan struct{}
	waitDone   chan struct{}
	allDone    chan struct{}
	finished   chan struct{}

	connectionCloseOnce sync.Once
	transportCloseOnce  sync.Once
	finalizeOnce        sync.Once
	releaseOnce         sync.Once

	mu sync.Mutex

	stdoutLineBytes    int
	stdoutEOF          bool
	abandoned          bool
	prefixRequested    bool
	prefixInterruption bool
	// terminationStarted and completionClaimed are the single, mutually
	// exclusive lifecycle decision guarded by mu: either termination claims the
	// command, or natural completion claims it and every later termination
	// request (including a delayed watcher) becomes a no-op.
	terminationStarted bool
	completionClaimed  bool
	signalSent         bool
	waitCompleted      bool
	remainingLimit     error
	stdoutReadErr      error
	stderrReadErr      error
	stdinWriteErr      error
	stdinHeartbeatEOF  bool
	stdinCloseErr      error
	stdoutCloseErr     error
	stderrCloseErr     error
	connectionErr      error
	signalErr          error
	cleanupErr         error
	waitErr            error
	stderrBytes        []byte
	stderrTruncated    bool

	completion CommandCompletion
	resultErr  error
}

func (stream *commandExecution) start() {
	go func() {
		stream.drainStderr()
		close(stream.stderrDone)
	}()
	go func() {
		stream.writeStdin()
		close(stream.stdinDone)
	}()
	go func() {
		stream.setWaitError(stream.session.Wait())
		close(stream.waitDone)
	}()
	go func() {
		<-stream.stdinDone
		<-stream.stderrDone
		<-stream.waitDone
		close(stream.allDone)
	}()
	go func() {
		defer close(stream.watchDone)
		select {
		case <-stream.runContext.Done():
			stream.terminate()
		case <-stream.finished:
		}
	}()
}

func (stream *commandExecution) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	stream.mu.Lock()
	if stream.remainingLimit != nil {
		err := stream.remainingLimit
		stream.mu.Unlock()
		return 0, err
	}
	if stream.stdoutReadErr != nil {
		stream.mu.Unlock()
		return 0, ErrCommandFailed
	}
	remaining := stream.remaining
	stream.mu.Unlock()
	if stream.parentContext.Err() != nil {
		stream.requestTermination()
		return 0, fmt.Errorf("command canceled: %w", stream.parentContext.Err())
	}
	if remaining == 0 {
		var probe [1]byte
		count, err := stream.stdout.Read(probe[:])
		if count > 0 {
			stream.setOutputLimit()
			return 0, ErrCommandOutputLimit
		}
		if errors.Is(err, io.EOF) {
			stream.setStdoutEOF()
			return 0, io.EOF
		}
		if err != nil {
			stream.setStdoutReadError(err)
			return 0, ErrCommandFailed
		}
		return 0, nil
	}
	if remaining > 0 && int64(len(buffer)) > remaining {
		buffer = buffer[:remaining]
	}
	count, err := stream.stdout.Read(buffer)
	if count > 0 {
		if stream.advanceStdout(count, buffer[:count]) {
			stream.setOutputLimit()
			return count, ErrCommandOutputLimit
		}
	}
	if errors.Is(err, io.EOF) {
		stream.setStdoutEOF()
		return count, io.EOF
	}
	if err != nil {
		stream.setStdoutReadError(err)
		return count, ErrCommandFailed
	}
	return count, nil
}

func (stream *commandExecution) Join() (CommandCompletion, error) {
	stream.finalize(false, false)
	stream.mu.Lock()
	defer stream.mu.Unlock()
	return copyCommandCompletion(stream.completion), stream.resultErr
}

func (stream *commandExecution) JoinPrefix() (CommandCompletion, error) {
	stream.finalize(false, true)
	stream.mu.Lock()
	defer stream.mu.Unlock()
	completion := copyCommandCompletion(stream.completion)
	if stream.resultErr == nil && completion.ExitCodeKnown && completion.ExitCode != 0 {
		return CommandCompletion{RemoteExited: completion.RemoteExited}, ErrCommandFailed
	}
	return completion, stream.resultErr
}

func (stream *commandExecution) Cancel() error {
	stream.finalize(true, false)
	stream.mu.Lock()
	defer stream.mu.Unlock()
	return stream.resultErr
}

func (stream *commandExecution) finalize(cancelRequested, prefixRequested bool) {
	stream.finalizeOnce.Do(func() {
		stream.mu.Lock()
		naturalEOF := stream.stdoutEOF
		stream.prefixRequested = prefixRequested
		stream.prefixInterruption = prefixRequested && !naturalEOF && !stream.waitCompleted && !stream.terminationStarted
		if cancelRequested || !naturalEOF {
			stream.abandoned = true
		}
		abandoned := stream.abandoned
		stream.mu.Unlock()

		if abandoned {
			stream.terminate()
			stream.waitAfterTermination()
		} else {
			stream.waitForNaturalCompletion()
		}
		stream.closeStreams()
		if stream.joinOwnedTransport {
			stream.closeTransport()
		}
		stream.closeConnection()
		close(stream.finished)
		if stream.joinOwnedTransport {
			<-stream.watchDone
		}
		stream.cancel()
		stream.releaseOnce.Do(stream.release)
		stream.mu.Lock()
		stream.completion, stream.resultErr = stream.classifyLocked()
		stream.mu.Unlock()
	})
}

func (stream *commandExecution) waitForNaturalCompletion() {
	select {
	case <-stream.allDone:
		if stream.claimCompletion() {
			return
		}
		// Termination claimed the command first; follow its wait policy.
		stream.terminate()
		stream.waitAfterTermination()
	case <-stream.runContext.Done():
		stream.terminate()
		stream.waitAfterTermination()
	}
}

func (stream *commandExecution) waitAfterTermination() {
	if stream.joinOwnedTransport {
		<-stream.allDone
		return
	}
	timer := time.NewTimer(CommandExecutionJoinTimeout)
	defer timer.Stop()
	select {
	case <-stream.allDone:
	case <-timer.C:
		stream.mu.Lock()
		if stream.cleanupErr == nil {
			stream.cleanupErr = ErrCommandFailed
		}
		stream.mu.Unlock()
	}
}

// claimCompletion records natural completion after stdout EOF and all
// command owners finished. It fails when termination already claimed the
// command. The decision precedes every cleanup step and internal cancel.
func (stream *commandExecution) claimCompletion() bool {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.terminationStarted {
		return false
	}
	stream.completionClaimed = true
	return true
}

// terminate is the single termination entry. Only the first request made
// before natural completion runs the termination action; the decision is made
// under mu while Signal, Close and waits run outside it. Later requests return
// immediately, except that joined owners wait for the claimed action so the
// strict ownership contract still joins it explicitly.
func (stream *commandExecution) terminate() {
	stream.mu.Lock()
	claimed := !stream.completionClaimed && !stream.terminationStarted
	joinClaimed := !claimed && stream.terminationStarted && stream.joinOwnedTransport
	if claimed {
		stream.terminationStarted = true
	}
	stream.mu.Unlock()
	if !claimed {
		if joinClaimed {
			<-stream.terminationDone
		}
		return
	}
	defer close(stream.terminationDone)
	func() {
		stream.cancel()
		if stream.gracefulJoinedTransport {
			stream.terminateGracefully()
			return
		}
		if stream.joinOwnedTransport {
			stream.closeTransport()
			stream.closeConnection()
			return
		}
		if stream.transportClose != nil {
			go func() {
				stream.setSignalResult(stream.session.Signal(ssh.SIGTERM))
			}()
			grace := stream.terminationGrace
			if grace <= 0 {
				grace = defaultTerminationGrace
			}
			timer := time.NewTimer(grace)
			defer timer.Stop()
			select {
			case <-stream.allDone:
			case <-timer.C:
				stream.closeTransport()
				stream.closeConnection()
			}
			return
		}
		stream.setSignalResult(stream.session.Signal(ssh.SIGTERM))
		grace := stream.terminationGrace
		if grace <= 0 {
			grace = defaultTerminationGrace
		}
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-stream.allDone:
		case <-timer.C:
			stream.closeConnection()
		}
	}()
}

func (stream *commandExecution) terminateGracefully() {
	select {
	case <-stream.waitDone:
		return
	default:
	}
	signalDone := make(chan struct{})
	go func() {
		defer close(signalDone)
		stream.setSignalResult(stream.session.Signal(ssh.SIGTERM))
	}()
	grace := stream.terminationGrace
	if grace <= 0 {
		grace = defaultTerminationGrace
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	// Both the remote Wait and the signal writer get the same grace period.
	// Closing the dedicated transport unblocks a stalled signal writer; join it
	// before finalization can release the command's resources.
	select {
	case <-stream.waitDone:
		select {
		case <-signalDone:
		case <-timer.C:
			stream.closeTransport()
			<-signalDone
		}
	case <-timer.C:
		stream.closeTransport()
		<-signalDone
	}
}

func (stream *commandExecution) setSignalResult(err error) {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	stream.signalSent = err == nil
	if err != nil {
		stream.signalErr = err
	}
}

func (stream *commandExecution) requestTermination() {
	if stream.joinOwnedTransport {
		stream.terminate()
		return
	}
	go stream.terminate()
}

func (stream *commandExecution) drainStderr() {
	buffer := make([]byte, 32<<10)
	for {
		count, err := stream.stderr.Read(buffer)
		if count > 0 {
			stream.appendStderr(buffer[:count])
		}
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			stream.mu.Lock()
			if stream.stderrReadErr == nil {
				stream.stderrReadErr = err
			}
			stream.mu.Unlock()
			stream.requestTermination()
			return
		}
		if count == 0 {
			stream.mu.Lock()
			if stream.stderrReadErr == nil {
				stream.stderrReadErr = io.ErrNoProgress
			}
			stream.mu.Unlock()
			stream.requestTermination()
			return
		}
	}
}

func (stream *commandExecution) appendStderr(value []byte) {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	remaining := stream.maxStderrBytes - int64(len(stream.stderrBytes))
	if remaining <= 0 {
		stream.stderrTruncated = true
		return
	}
	if int64(len(value)) > remaining {
		stream.stderrBytes = append(stream.stderrBytes, value[:remaining]...)
		stream.stderrTruncated = true
		return
	}
	stream.stderrBytes = append(stream.stderrBytes, value...)
}

func (stream *commandExecution) writeStdin() {
	if stream.stdin == nil {
		return
	}
	var writeErr, closeErr error
	heartbeatEOF := false
	if stream.secretStdin.HoldOpen {
		value := append([]byte(nil), stream.secretStdin.Value...)
		if stream.secretStdin.AppendNewline {
			value = append(value, '\n')
		}
		var written int
		written, writeErr = stream.stdin.Write(value)
		if writeErr == nil && written != len(value) {
			writeErr = io.ErrShortWrite
		}
		for index := range value {
			value[index] = 0
		}
		remoteFinished := false
		if writeErr == nil && stream.secretStdin.LeaseInterval > 0 {
			ticker := time.NewTicker(stream.secretStdin.LeaseInterval)
			defer ticker.Stop()
		lease:
			for {
				select {
				case <-stream.runContext.Done():
					break lease
				case <-stream.waitDone:
					remoteFinished = true
					break lease
				case <-ticker.C:
					var n int
					n, writeErr = stream.stdin.Write([]byte{'\n'})
					if writeErr == nil && n != 1 {
						writeErr = io.ErrShortWrite
					}
					if writeErr == io.EOF {
						// The remote channel may have closed just before Wait reports
						// its exit. Join must reconcile this optional write with Wait.
						heartbeatEOF = true
						writeErr = nil
						break lease
					}
					if writeErr != nil {
						break lease
					}
				}
			}
		} else if writeErr == nil {
			select {
			case <-stream.runContext.Done():
			case <-stream.waitDone:
				remoteFinished = true
			}
		}
		closeErr = stream.stdin.Close()
		if remoteFinished {
			// The remote channel is already closed; closing its lease is
			// only local cleanup and cannot invalidate the observed exit.
			closeErr = nil
		}
	} else {
		writeErr, closeErr = writeExecutionSecretStdin(stream.stdin, stream.secretStdin)
	}
	stream.mu.Lock()
	stream.stdinWriteErr = writeErr
	stream.stdinHeartbeatEOF = heartbeatEOF
	stream.stdinCloseErr = closeErr
	stream.mu.Unlock()
	leaseCloseEOF := heartbeatEOF && closeErr == io.EOF
	if writeErr != nil || (closeErr != nil && !leaseCloseEOF) {
		stream.requestTermination()
	}
}

func (stream *commandExecution) closeStreams() {
	if stream.stdoutCloser != nil {
		if err := stream.stdoutCloser.Close(); err != nil && !errors.Is(err, io.EOF) {
			stream.mu.Lock()
			stream.stdoutCloseErr = err
			stream.mu.Unlock()
		}
	}
	if stream.stderrCloser != nil {
		if err := stream.stderrCloser.Close(); err != nil && !errors.Is(err, io.EOF) {
			stream.mu.Lock()
			stream.stderrCloseErr = err
			stream.mu.Unlock()
		}
	}
}

func (stream *commandExecution) closeConnection() {
	stream.connectionCloseOnce.Do(func() {
		if stream.transportClose != nil && !stream.joinOwnedTransport {
			go func() {
				if err := stream.session.Close(); err != nil && !errors.Is(err, io.EOF) {
					stream.mu.Lock()
					stream.connectionErr = err
					stream.mu.Unlock()
				}
			}()
			return
		}
		if err := stream.session.Close(); err != nil && !errors.Is(err, io.EOF) {
			stream.mu.Lock()
			stream.connectionErr = err
			stream.mu.Unlock()
		}
	})
}

func (stream *commandExecution) closeTransport() {
	if stream.transportClose == nil {
		return
	}
	stream.transportCloseOnce.Do(func() {
		stream.transportClose()
	})
}

func (stream *commandExecution) setWaitError(err error) {
	stream.mu.Lock()
	stream.waitErr = err
	stream.waitCompleted = true
	stream.mu.Unlock()
}

func (stream *commandExecution) setOutputLimit() {
	stream.mu.Lock()
	if stream.remainingLimit == nil {
		stream.remainingLimit = ErrCommandOutputLimit
	}
	stream.mu.Unlock()
	stream.requestTermination()
}

func (stream *commandExecution) setStdoutReadError(err error) {
	stream.mu.Lock()
	if stream.stdoutReadErr == nil {
		stream.stdoutReadErr = err
	}
	stream.mu.Unlock()
	stream.requestTermination()
}

func (stream *commandExecution) setStdoutEOF() {
	stream.mu.Lock()
	stream.stdoutEOF = true
	stream.mu.Unlock()
}

func (stream *commandExecution) advanceStdout(count int, value []byte) bool {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.remaining > 0 {
		stream.remaining -= int64(count)
	}
	if stream.maxRecordBytes <= 0 {
		return false
	}
	for _, current := range value {
		if current == '\n' {
			stream.stdoutLineBytes = 0
			continue
		}
		stream.stdoutLineBytes++
		if stream.stdoutLineBytes > stream.maxRecordBytes {
			return true
		}
	}
	return false
}

func (stream *commandExecution) classifyLocked() (CommandCompletion, error) {
	completion := CommandCompletion{RemoteExited: stream.remoteExitedLocked()}
	if stream.secretStdin != nil && stream.secretStdin.HoldOpen && stream.waitCompleted {
		if stream.waitErr == nil {
			completion.ExitCodeKnown = true
		} else {
			var status interface{ ExitStatus() int }
			if errors.As(stream.waitErr, &status) && status.ExitStatus() >= 0 {
				completion.ExitCode, completion.ExitCodeKnown = status.ExitStatus(), true
			}
		}
	}
	// A lease heartbeat can race a normal remote channel close. Only a
	// confirmed zero exit reconciles that EOF; initial writes remain fatal.
	knownSuccessfulExit := completion.RemoteExited && completion.ExitCodeKnown && completion.ExitCode == 0
	heartbeatFailed := stream.stdinHeartbeatEOF && !knownSuccessfulExit
	leaseCloseEOF := knownSuccessfulExit && stream.stdinHeartbeatEOF && stream.stdinCloseErr == io.EOF
	stdinCloseFailed := stream.stdinCloseErr != nil && !leaseCloseEOF
	switch {
	case stream.parentContext.Err() != nil:
		return completion, fmt.Errorf("command canceled: %w", stream.parentContext.Err())
	case stream.runContext.Err() == context.DeadlineExceeded:
		return completion, ErrCommandTimeout
	case stream.remainingLimit != nil:
		return completion, ErrCommandOutputLimit
	case stream.cleanupErr != nil || stream.stdoutReadErr != nil || stream.stderrReadErr != nil ||
		stream.stdinWriteErr != nil || heartbeatFailed || stdinCloseFailed || stream.stdoutCloseErr != nil ||
		stream.stderrCloseErr != nil || stream.connectionErr != nil || stream.signalErr != nil:
		return completion, ErrCommandFailed
	}
	if stream.abandoned {
		if !stream.prefixRequested || !completion.RemoteExited {
			return completion, ErrCommandFailed
		}
		if stream.waitErr == nil {
			completion.ExitCodeKnown = true
			return completion, nil
		}
		var exitErr *ssh.ExitError
		if stream.prefixInterruption && stream.signalSent && errors.As(stream.waitErr, &exitErr) && exitErr.Signal() == string(ssh.SIGTERM) {
			return completion, nil
		}
		return completion, ErrCommandFailed
	}
	completion.Stderr = append([]byte(nil), stream.stderrBytes...)
	completion.StderrTruncated = stream.stderrTruncated
	if stream.waitErr == nil {
		completion.ExitCodeKnown = true
		return completion, nil
	}
	var exitStatusError interface{ ExitStatus() int }
	if errors.As(stream.waitErr, &exitStatusError) {
		completion.ExitCode = exitStatusError.ExitStatus()
		completion.ExitCodeKnown = true
		if stream.prefixRequested && completion.ExitCode != 0 {
			return CommandCompletion{RemoteExited: completion.RemoteExited}, ErrCommandFailed
		}
		return completion, nil
	}
	return CommandCompletion{RemoteExited: completion.RemoteExited}, ErrCommandFailed
}

func (stream *commandExecution) remoteExitedLocked() bool {
	if !stream.waitCompleted {
		return false
	}
	if stream.waitErr == nil {
		return true
	}
	var exitErr *ssh.ExitError
	return errors.As(stream.waitErr, &exitErr) && (exitErr.ExitStatus() >= 0 || exitErr.Signal() != "")
}

func copyCommandCompletion(value CommandCompletion) CommandCompletion {
	value.Stderr = append([]byte(nil), value.Stderr...)
	return value
}

func writeExecutionSecretStdin(writer io.WriteCloser, secret *SecretStdin) (error, error) {
	value := append([]byte(nil), secret.Value...)
	if secret.AppendNewline {
		value = append(value, '\n')
	}
	written, writeErr := writer.Write(value)
	if writeErr == nil && written != len(value) {
		writeErr = io.ErrShortWrite
	}
	closeErr := writer.Close()
	for index := range value {
		value[index] = 0
	}
	return writeErr, closeErr
}

type commandStream struct {
	session          CommandSession
	stdout           io.Reader
	parentContext    context.Context
	runContext       context.Context
	cancel           context.CancelFunc
	remaining        int64
	release          func()
	terminationGrace time.Duration

	stderrDone    chan struct{}
	stdinDone     chan struct{}
	waitDone      chan struct{}
	lifecycleDone chan struct{}

	mu            sync.Mutex
	backgroundErr error
	waitErr       error
	waitCompleted bool
	limitErr      error
	reachedEOF    bool
	closeErr      error
	closeOnce     sync.Once
}

func (stream *commandStream) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	stream.mu.Lock()
	if stream.limitErr != nil {
		err := stream.limitErr
		stream.mu.Unlock()
		return 0, err
	}
	if stream.backgroundErr != nil {
		err := stream.backgroundErr
		stream.mu.Unlock()
		return 0, err
	}
	remaining := stream.remaining
	stream.mu.Unlock()
	if stream.parentContext.Err() != nil {
		stream.cancel()
		return 0, fmt.Errorf("command canceled: %w", stream.parentContext.Err())
	}
	if remaining == 0 {
		var probe [1]byte
		count, err := stream.stdout.Read(probe[:])
		if count > 0 {
			stream.mu.Lock()
			stream.limitErr = ErrCommandOutputLimit
			stream.mu.Unlock()
			stream.cancel()
			return 0, ErrCommandOutputLimit
		}
		if errors.Is(err, io.EOF) {
			stream.mu.Lock()
			stream.reachedEOF = true
			stream.mu.Unlock()
			return 0, io.EOF
		}
		if err != nil {
			stream.setBackgroundError(ErrCommandFailed)
			return 0, ErrCommandFailed
		}
		return 0, nil
	}
	if int64(len(buffer)) > remaining {
		buffer = buffer[:remaining]
	}
	count, err := stream.stdout.Read(buffer)
	stream.mu.Lock()
	stream.remaining -= int64(count)
	if errors.Is(err, io.EOF) {
		stream.reachedEOF = true
	}
	stream.mu.Unlock()
	if err != nil && !errors.Is(err, io.EOF) {
		stream.setBackgroundError(ErrCommandFailed)
		return count, ErrCommandFailed
	}
	return count, err
}

func (stream *commandStream) Close() error {
	return stream.finish(false)
}

// ClosePrefix terminates a command after its caller has consumed the complete
// bounded prefix it requested. Expected remote wait errors caused by that
// intentional termination are not source failures; limit, context, timeout,
// and background stream errors remain authoritative.
func (stream *commandStream) ClosePrefix() error {
	return stream.finish(true)
}

func (stream *commandStream) finish(prefix bool) error {
	stream.closeOnce.Do(func() {
		stream.mu.Lock()
		joinNaturally := stream.reachedEOF && stream.limitErr == nil && stream.backgroundErr == nil
		stream.mu.Unlock()
		joined := false
		var sessionCloseErr error
		if joinNaturally {
			grace := stream.terminationGrace
			if grace <= 0 {
				grace = defaultTerminationGrace
			}
			timer := time.NewTimer(grace)
			select {
			case <-stream.waitDone:
				joined = true
				if !timer.Stop() {
					<-timer.C
				}
			case <-timer.C:
			}
		}
		suppressTerminationWaitErr := false
		if !joined {
			stream.mu.Lock()
			suppressTerminationWaitErr = prefix && !stream.waitCompleted
			stream.mu.Unlock()
			stream.cancel()
			if err := stream.session.Close(); err != nil && !errors.Is(err, io.EOF) {
				sessionCloseErr = err
			}
		}
		<-stream.stderrDone
		<-stream.stdinDone
		<-stream.waitDone
		stream.cancel()
		if joined {
			if err := stream.session.Close(); err != nil && !errors.Is(err, io.EOF) {
				sessionCloseErr = err
			}
		} else {
			_ = stream.session.Close()
		}
		close(stream.lifecycleDone)
		stream.mu.Lock()
		switch {
		case stream.limitErr != nil:
			stream.closeErr = stream.limitErr
		case stream.parentContext.Err() != nil:
			stream.closeErr = fmt.Errorf("command canceled: %w", stream.parentContext.Err())
		case stream.runContext.Err() == context.DeadlineExceeded:
			stream.closeErr = ErrCommandTimeout
		case stream.backgroundErr != nil:
			stream.closeErr = stream.backgroundErr
		case sessionCloseErr != nil:
			stream.closeErr = ErrCommandFailed
		case suppressTerminationWaitErr:
			stream.closeErr = nil
		case stream.waitErr != nil:
			stream.closeErr = ErrCommandFailed
		}
		stream.mu.Unlock()
		stream.release()
	})
	stream.mu.Lock()
	defer stream.mu.Unlock()
	return stream.closeErr
}

func (stream *commandStream) setBackgroundError(err error) {
	if err == nil {
		return
	}
	stream.mu.Lock()
	if stream.backgroundErr == nil {
		if errors.Is(err, ErrCommandOutputLimit) {
			stream.backgroundErr = ErrCommandOutputLimit
		} else {
			stream.backgroundErr = ErrCommandFailed
		}
	}
	stream.mu.Unlock()
	stream.cancel()
}

func (stream *commandStream) setWaitError(err error) {
	stream.mu.Lock()
	stream.waitErr = err
	stream.waitCompleted = true
	stream.mu.Unlock()
}

func normalizeCommandSpec(specification CommandSpec) (CommandSpec, string, error) {
	binary := strings.TrimSpace(specification.Binary)
	base := filepath.Base(binary)
	if binary == "" || binary != specification.Binary || !safeBinaryPattern.MatchString(binary) || filepath.Clean(binary) != binary || base == "." || base == ".." {
		return CommandSpec{}, "", fmt.Errorf("%w: invalid binary", ErrUnsafeCommandSpec)
	}
	switch strings.ToLower(base) {
	case "sh", "bash", "zsh", "dash", "ksh", "cmd", "powershell", "pwsh":
		return CommandSpec{}, "", fmt.Errorf("%w: shell binary denied", ErrUnsafeCommandSpec)
	}
	operands := make([]string, 0, len(specification.Args)+1)
	operands = append(operands, binary)
	for _, argument := range specification.Args {
		if strings.ContainsRune(argument, '\x00') || len(argument) > 16<<10 {
			return CommandSpec{}, "", fmt.Errorf("%w: invalid operand", ErrUnsafeCommandSpec)
		}
		operands = append(operands, argument)
	}
	if specification.MaxStdoutBytes <= 0 {
		return CommandSpec{}, "", fmt.Errorf("%w: stdout limit required", ErrUnsafeCommandSpec)
	}
	if specification.MaxStderrBytes <= 0 {
		specification.MaxStderrBytes = defaultCommandStderrLimit
	}
	if specification.Timeout <= 0 {
		specification.Timeout = defaultCommandTimeout
	}
	if specification.SecretStdin != nil && len(specification.SecretStdin.Value) > MaximumSecretStdinBytes {
		return CommandSpec{}, "", fmt.Errorf("%w: invalid secret stdin", ErrUnsafeCommandSpec)
	}
	quoted := make([]string, len(operands))
	for index, operand := range operands {
		quoted[index] = shellQuoteOperand(operand)
	}
	return specification, strings.Join(quoted, " "), nil
}

func shellQuoteOperand(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func readCommandOutput(reader io.Reader, maximum int64, maxRecord int) ([]byte, error) {
	value, err := io.ReadAll(io.LimitReader(reader, maximum+1))
	if err != nil {
		return nil, fmt.Errorf("read command output")
	}
	if int64(len(value)) > maximum {
		return nil, ErrCommandOutputLimit
	}
	if maxRecord > 0 {
		for _, record := range bytes.Split(value, []byte{'\n'}) {
			if len(record) > maxRecord {
				return nil, ErrCommandOutputLimit
			}
		}
	}
	return value, nil
}

func writeSecretStdin(writer io.WriteCloser, secret *SecretStdin) error {
	value := append([]byte(nil), secret.Value...)
	if secret.AppendNewline {
		value = append(value, '\n')
	}
	written, err := writer.Write(value)
	closeErr := writer.Close()
	for index := range value {
		value[index] = 0
	}
	if err != nil || closeErr != nil || written != len(value) {
		return fmt.Errorf("write secret stdin")
	}
	return nil
}

type sshCommandSession struct{ *ssh.Session }

var _ CommandSession = sshCommandSession{}
