package executor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"xirang/backend/internal/model"
	"xirang/backend/internal/profile"
	"xirang/backend/internal/sshutil"
)

const profileTestSecret = "FAKE_PROFILE_SECRET_FOR_TEST_ONLY"

type profileFailWriter struct{}

func (profileFailWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return 1, errors.New(profileTestSecret)
}

type profileShortWriter struct{}

func (profileShortWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return len(p) - 1, nil
}

func TestStreamProfileExportSuccessAndSudo(t *testing.T) {
	for _, sudo := range []bool{false, true} {
		t.Run(map[bool]string{false: "user", true: "sudo"}[sudo], func(t *testing.T) {
			type invocation struct{ command, stdin string }
			seen := make(chan invocation, 1)
			server := startCommandExecutorSSHTestServer(t, false, func(command string, channel ssh.Channel, _ func()) {
				input, _ := io.ReadAll(channel)
				seen <- invocation{command, string(input)}
				_, _ = channel.Write([]byte(profile.ExportStart + "dump contents\n" + profile.ExportEnd))
				_, _ = channel.Stderr().Write([]byte(profileTestSecret))
				sendCommandExecutorExitStatus(channel, 0)
			})
			node := server.taskNode()
			node.UseSudo = sudo
			var output bytes.Buffer
			if err := StreamProfileExport(context.Background(), model.Task{Node: node}, profileTestSecret, &output); err != nil {
				t.Fatalf("export failed: %v", err)
			}
			got := <-seen
			wantCommand := "sh -s"
			if sudo {
				wantCommand = "sudo sh -s"
			}
			if got.command != wantCommand || got.stdin != profileTestSecret {
				t.Fatal("incorrect command or stdin")
			}
			if output.String() != "dump contents\n" {
				t.Fatal("stdout did not match the complete dump")
			}
		})
	}
}

func TestStreamProfileExportFailureDoesNotExposeSecrets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status *uint32
		writer io.Writer
	}{
		{name: "nonzero exit", status: new(uint32(1)), writer: &bytes.Buffer{}},
		{name: "missing exit status", writer: &bytes.Buffer{}},
		{name: "writer error", status: new(uint32(0)), writer: profileFailWriter{}},
		{name: "short write", status: new(uint32(0)), writer: profileShortWriter{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := startCommandExecutorSSHTestServer(t, false, func(_ string, channel ssh.Channel, _ func()) {
				_, _ = io.Copy(io.Discard, channel)
				_, _ = channel.Stderr().Write([]byte(profileTestSecret))
				_, _ = channel.Write([]byte(profile.ExportStart + "partial dump" + profile.ExportEnd))
				if tc.status != nil {
					sendCommandExecutorExitStatus(channel, *tc.status)
				}
			})
			err := StreamProfileExport(context.Background(), model.Task{Node: server.taskNode()}, profileTestSecret, tc.writer)
			if err == nil {
				t.Fatal("partial or failed export was accepted")
			}
			if strings.Contains(err.Error(), profileTestSecret) {
				t.Fatal("error exposed secret material")
			}
			if tc.status == nil {
				var unknown *RemoteExecutionUnknownError
				if !errors.As(err, &unknown) {
					t.Fatal("missing exit status must have unknown completion")
				}
			}
		})
	}
}

func TestStreamProfileExportRejectsShellOutput(t *testing.T) {
	valid := profile.ExportStart + "database" + profile.ExportEnd
	for _, raw := range []string{"welcome\n" + valid, valid + "logout\n", profile.ExportStart + "partial"} {
		server := startCommandExecutorSSHTestServer(t, false, func(_ string, ch ssh.Channel, _ func()) {
			_, _ = io.Copy(io.Discard, ch)
			_, _ = io.WriteString(ch, raw)
			sendCommandExecutorExitStatus(ch, 0)
		})
		if err := StreamProfileExport(context.Background(), model.Task{Node: server.taskNode()}, profileTestSecret, io.Discard); err == nil {
			t.Fatal("accepted contaminated or truncated stdout")
		}
	}
}

func TestStreamProfileExportRedisDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     uint32
		want       error
	}{
		{"denied", profile.RedisDenied, 1, ErrRedisDenied},
		{"save", profile.RedisSaveFailed, 1, ErrRedisSaveFailed},
		{"success exit with failure marker", profile.RedisDenied, 0, ErrRedisExport},
		{"different exit", profile.RedisSaveFailed, 2, ErrRedisExport},
		{"partial RDB then marker", strings.Repeat("x", 64) + profile.RedisDenied, 1, ErrRedisExport},
		{"untrusted reply", profileTestSecret + " NOPERM err", 1, ErrRedisExport},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := startCommandExecutorSSHTestServer(t, false, func(_ string, ch ssh.Channel, _ func()) {
				_, _ = io.Copy(io.Discard, ch)
				_, _ = io.WriteString(ch.Stderr(), profileTestSecret)
				_, _ = io.WriteString(ch, profile.ExportStart+tc.body)
				sendCommandExecutorExitStatus(ch, tc.status)
			})
			task := model.Task{Node: server.taskNode(), Policy: &model.Policy{AppProfile: "redis"}}
			if err := StreamProfileExport(context.Background(), task, profileTestSecret, io.Discard); err != tc.want {
				t.Fatalf("unexpected diagnostic %v", err)
			}
		})
	}
}

func TestStreamProfileExportCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	server := startCommandExecutorSSHTestServer(t, false, func(_ string, channel ssh.Channel, _ func()) {
		_, _ = io.Copy(io.Discard, channel)
		_, _ = channel.Write([]byte(profile.ExportStart + "partial dump"))
		close(started)
		<-release
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- StreamProfileExport(ctx, model.Task{Node: server.taskNode()}, profileTestSecret, io.Discard)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("export did not start")
	}
	cancel()
	select {
	case err := <-done:
		var unknown *RemoteExecutionUnknownError
		if !errors.Is(err, context.Canceled) || !errors.As(err, &unknown) {
			t.Fatalf("cancellation did not retain unknown completion: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled export did not return")
	}
}

func TestProfileBandwidthReaderCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	reader := &profileBandwidthReader{
		ctx: ctx, source: strings.NewReader(strings.Repeat("x", 32000)), bytesPerSecond: 125000,
	}
	buffer := make([]byte, 32000)
	n, err := reader.Read(buffer)
	if n != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bandwidth wait returned n=%d, err=%v", n, err)
	}
}

func TestStreamProfileExportRejectsMissingHostAndOversizedScript(t *testing.T) {
	if err := StreamProfileExport(context.Background(), model.Task{}, profileTestSecret, io.Discard); err == nil {
		t.Fatal("empty host accepted")
	}
	if err := StreamProfileExport(context.Background(), model.Task{Node: model.Node{Host: "example.invalid"}}, strings.Repeat("x", sshutil.MaximumSecretStdinBytes+1), io.Discard); err == nil {
		t.Fatal("oversized secret script accepted")
	}
}
