package sshutil

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

type leaseTestWriter struct {
	initialErr   error
	heartbeatErr error
	closeErr     error
	initialDone  chan struct{}
	closed       chan struct{}
	writes       int
}

func (writer *leaseTestWriter) Write(value []byte) (int, error) {
	writer.writes++
	if writer.writes == 1 {
		close(writer.initialDone)
		if writer.initialErr != nil {
			return 0, writer.initialErr
		}
		return len(value), nil
	}
	return 0, writer.heartbeatErr
}

func (writer *leaseTestWriter) Close() error {
	close(writer.closed)
	return writer.closeErr
}

type leaseTestSession struct {
	*fakeCommandSession
	writer      *leaseTestWriter
	waitRelease chan struct{}
	waitErr     error
}

func (session *leaseTestSession) StdinPipe() (io.WriteCloser, error) { return session.writer, nil }
func (session *leaseTestSession) Wait() error {
	<-session.waitRelease
	return session.waitErr
}

func TestCommandRunnerLeaseHeartbeatExitOrdering(t *testing.T) {
	otherErr := errors.New("lease transport error")
	tests := []struct {
		name         string
		waitFirst    bool
		initialErr   error
		heartbeatErr error
		closeErr     error
		waitErr      error
		wantFailure  bool
		wantKnown    bool
		wantCode     int
	}{
		{name: "heartbeat EOF before zero exit", heartbeatErr: io.EOF, wantKnown: true},
		{name: "heartbeat and close EOF before zero exit", heartbeatErr: io.EOF, closeErr: io.EOF, wantKnown: true},
		{name: "zero exit before lease close", waitFirst: true, closeErr: io.EOF, wantKnown: true},
		{name: "heartbeat EOF before unknown exit", heartbeatErr: io.EOF, waitErr: otherErr, wantFailure: true},
		{name: "unknown exit before lease close", waitFirst: true, closeErr: io.EOF, waitErr: otherErr, wantFailure: true},
		{name: "heartbeat EOF before nonzero exit", heartbeatErr: io.EOF, waitErr: fakeExitStatusError(7), wantFailure: true, wantKnown: true, wantCode: 7},
		{name: "initial write EOF remains fatal", initialErr: io.EOF, wantFailure: true, wantKnown: true},
		{name: "other heartbeat error remains fatal", heartbeatErr: otherErr, wantFailure: true, wantKnown: true},
		{name: "other close error remains fatal after heartbeat EOF", heartbeatErr: io.EOF, closeErr: otherErr, wantFailure: true, wantKnown: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			writer := &leaseTestWriter{
				initialErr: test.initialErr, heartbeatErr: test.heartbeatErr, closeErr: test.closeErr,
				initialDone: make(chan struct{}), closed: make(chan struct{}),
			}
			session := &leaseTestSession{
				fakeCommandSession: newFakeCommandSession(), writer: writer,
				waitRelease: make(chan struct{}), waitErr: test.waitErr,
			}
			session.stdout = []byte("complete frame\n")
			var releaseOnce sync.Once
			releaseWait := func() { releaseOnce.Do(func() { close(session.waitRelease) }) }
			defer releaseWait()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			runner := NewCommandRunner(func(context.Context) (CommandSession, error) { return session, nil }, 1)
			runner.joinOwnedTransport = true
			runner.gracefulJoinedTransport = true
			runner.transportClose = func() {}
			interval := time.Millisecond
			if test.waitFirst {
				interval = time.Hour
			}
			stream, err := runner.OpenExecution(ctx, CommandSpec{
				Binary: "restic", MaxStdoutBytes: 64,
				SecretStdin: &SecretStdin{Value: []byte("request"), HoldOpen: true, LeaseInterval: interval},
			})
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			output, err := io.ReadAll(stream)
			if err != nil || string(output) != "complete frame\n" {
				t.Fatalf("output=%q err=%v", output, err)
			}
			await := func(event <-chan struct{}, name string) {
				t.Helper()
				select {
				case <-event:
				case <-ctx.Done():
					t.Fatalf("waiting for %s: %v", name, ctx.Err())
				}
			}
			await(writer.initialDone, "initial write")
			if test.waitFirst {
				releaseWait()
				await(stream.(*commandExecution).waitDone, "remote wait")
				await(writer.closed, "lease close")
			} else {
				await(writer.closed, "lease close")
				if test.heartbeatErr == io.EOF && (test.closeErr == nil || test.closeErr == io.EOF) {
					// Reconciliation must not terminate the command before Wait can report its exit.
					await(stream.(*commandExecution).stdinDone, "heartbeat owner")
				}
				releaseWait()
			}
			completion, joinErr := stream.Join()
			if errors.Is(joinErr, ErrCommandFailed) != test.wantFailure || (!test.wantFailure && joinErr != nil) {
				t.Fatalf("completion=%+v join=%v wantFailure=%v", completion, joinErr, test.wantFailure)
			}
			if completion.ExitCodeKnown != test.wantKnown || (test.wantKnown && completion.ExitCode != test.wantCode) {
				t.Fatalf("completion=%+v wantKnown=%v wantCode=%d", completion, test.wantKnown, test.wantCode)
			}
		})
	}
}
