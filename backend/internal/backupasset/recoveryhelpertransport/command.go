package recoveryhelpertransport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"

	"golang.org/x/crypto/ssh"
)

// commandResult contains only local lifecycle evidence. Remote diagnostics are
// deliberately not exposed to the caller.
type commandResult struct {
	output    []byte
	attempted bool
	exited    bool
	status    int
	err       error
	streamErr bool
}

var errOutputLimit = errors.New("output limit exceeded")

// boundedBuffer refuses excess output rather than retaining it or waiting for
// an unbounded producer. The command owner closes the connection and joins all
// stream owners on this error.
type boundedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.buffer.Len()
	if len(p) > remaining {
		if remaining > 0 {
			_, _ = b.buffer.Write(p[:remaining])
		}
		return remaining, errOutputLimit
	}
	return b.buffer.Write(p)
}

func (b *boundedBuffer) Bytes() []byte { return b.buffer.Bytes() }

// runFixed is private to this package: its callers construct only the fixed
// probes, private-directory creation, and absolute helper invocation. It owns
// each session and, on cancellation or stream failure, closes the supplied SSH
// client to unblock and join every goroutine. The SSH client must therefore be
// dedicated to this transport.
func runFixed(ctx context.Context, client *ssh.Client, command string, input []byte, maxOutput, maxStderr int) (result commandResult) {
	return runFixedGuarded(ctx, client, command, input, maxOutput, maxStderr, nil)
}

func writeCommandInput(stdin io.WriteCloser, input []byte) error {
	_, writeErr := io.Copy(stdin, bytes.NewReader(input))
	closeErr := stdin.Close()
	// A fast remote command may close the channel before our EOF arrives.
	// Match ssh.Session's stdin handling when the complete write succeeded.
	if writeErr == nil && closeErr == io.EOF {
		closeErr = nil
	}
	return errors.Join(writeErr, closeErr)
}

func runFixedGuarded(ctx context.Context, client *ssh.Client, command string, input []byte, maxOutput, maxStderr int, beforeStart func(context.Context) error) (result commandResult) {
	if ctx == nil || client == nil || ctx.Err() != nil {
		result.err = errors.New("command unavailable")
		return
	}

	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	var closeOnce sync.Once
	interrupt := func() { closeOnce.Do(func() { _ = client.Close() }) }
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			interrupt()
		case <-stopWatch:
		}
	}()
	defer func() {
		close(stopWatch)
		<-watchDone
		if ctx.Err() != nil {
			result.err = errors.New("command canceled")
		}
	}()

	session, err := client.NewSession()
	if err != nil {
		result.err = err
		return
	}
	defer func() { _ = session.Close() }()
	stdin, err := session.StdinPipe()
	if err != nil {
		result.err = err
		return
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		result.err = err
		return
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		result.err = err
		return
	}
	if beforeStart != nil {
		if err := beforeStart(ctx); err != nil {
			result.err = err
			return
		}
	}
	if ctx.Err() != nil {
		result.err = ctx.Err()
		return
	}
	// A failed Start is ambiguous: the exec request may have reached the
	// server even when its reply was lost. Never infer non-execution from it.
	result.attempted = true
	if err = session.Start(command); err != nil {
		result.err = err
		return
	}

	var out, diagnostic boundedBuffer
	out.limit, diagnostic.limit = maxOutput, maxStderr
	type event struct {
		kind int
		err  error
	}
	events := make(chan event, 4)
	go func() {
		events <- event{0, writeCommandInput(stdin, input)}
	}()
	go func() {
		_, readErr := io.Copy(&out, stdout)
		events <- event{1, readErr}
	}()
	go func() {
		_, readErr := io.Copy(&diagnostic, stderr)
		events <- event{2, readErr}
	}()
	go func() { events <- event{3, session.Wait()} }()

	for range 4 {
		e := <-events
		if e.kind == 3 {
			var exit *ssh.ExitError
			switch {
			case e.err == nil:
				result.exited, result.status = true, 0
			case errors.As(e.err, &exit):
				result.exited, result.status = true, exit.ExitStatus()
			}
		}
		if e.err != nil {
			result.err = errors.Join(result.err, e.err)
			// A nonzero exit is a known remote exit, not a stream failure.
			var exit *ssh.ExitError
			if e.kind != 3 || !errors.As(e.err, &exit) {
				result.streamErr = true
				interrupt()
			}
		}
	}
	result.output = out.Bytes()
	return
}
