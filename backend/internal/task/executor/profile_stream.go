package executor

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/profile"
	"xirang/backend/internal/sshutil"
)

var (
	ErrRedisDenied     = errors.New("[XR-REDIS-001] Redis 备份账号权限不足。请核对 INFO、CONFIG GET 和 BGSAVE 权限。本次备份未发布。")
	ErrRedisSaveFailed = errors.New("[XR-REDIS-002] Redis 后台保存失败。请查看 Redis 日志，检查可用磁盘空间和快照目录的写入权限。本次备份未发布。")
	ErrRedisExport     = errors.New("[XR-REDIS-003] Redis 快照导出失败，无法确认原因。请查看 Redis 日志。本次备份未发布。")
)

// StreamProfileExport runs a profile export on the node and streams its stdout
// to dst. The caller must discard any partial output when an error is returned.
func StreamProfileExport(ctx context.Context, task model.Task, script string, dst io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(task.Node.Host) == "" {
		return errors.New("profile export requires a remote node")
	}
	if len(script) > sshutil.MaximumSecretStdinBytes {
		return errors.New("profile export script exceeds the supported size")
	}
	client, err := DialSSHForNodePurpose(ctx, task.Node, sshutil.PurposeTaskHook)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("profile export SSH connection failed")
	}
	defer func() { _ = client.Close() }()

	command := "sh -s"
	if NeedsSudo(task.Node) {
		command = "sudo sh -s"
	}
	runner := sshutil.NewSSHCommandRunnerWithJoinedTransportClose(client, 1)
	stream, err := runner.OpenRawExecution(ctx, sshutil.RawCommandSpec{
		Command:     command,
		SecretStdin: &sshutil.SecretStdin{Value: []byte(script)},
	})
	if err != nil {
		cause := error(errors.New("profile export could not start"))
		if ctx.Err() != nil {
			cause = ctx.Err()
		}
		if !errors.Is(err, sshutil.ErrCommandNotStarted) {
			return markRemoteExecutionUnknown(cause)
		}
		return cause
	}

	var source io.Reader = stream
	if limit := resolveBwLimit(task); limit > 0 {
		source = &profileBandwidthReader{ctx: ctx, source: stream, bytesPerSecond: float64(limit) * 125000}
	}
	copyErr := copyProfilePayload(dst, source)
	diagnostic := copyErr == ErrRedisDenied || copyErr == ErrRedisSaveFailed
	if copyErr != nil && !diagnostic {
		_ = stream.Cancel()
	}
	completion, joinErr := stream.Join()
	if ctx.Err() != nil {
		if !completion.RemoteExited {
			return markRemoteExecutionUnknown(ctx.Err())
		}
		return ctx.Err()
	}
	if copyErr != nil || joinErr != nil || !completion.ExitCodeKnown || completion.ExitCode != 0 || !completion.RemoteExited {
		cause := errors.New("profile export failed")
		if task.Policy != nil && (task.Policy.AppProfile == "redis" || task.Policy.AppProfile == "docker-redis") {
			if diagnostic && completion.RemoteExited && completion.ExitCodeKnown && completion.ExitCode == 1 {
				return copyErr
			}
			cause = ErrRedisExport
		}
		if !completion.RemoteExited {
			return markRemoteExecutionUnknown(cause)
		}
		return cause
	}
	return nil
}

// Keep only the trailer across reads. Only natural EOF immediately following
// the closing marker is valid, even if a login shell exits successfully.
func copyProfilePayload(dst io.Writer, source io.Reader) error {
	const trailer = len(profile.ExportEnd)
	var header [len(profile.ExportStart)]byte
	if _, err := io.ReadFull(source, header[:]); err != nil || string(header[:]) != profile.ExportStart {
		return errors.New("invalid database export header")
	}
	buf := make([]byte, 32*1024+trailer)
	pending := 0
	wrotePayload := false
	for {
		n, err := source.Read(buf[pending:])
		pending += n
		if payload := pending - trailer; payload > 0 {
			written, writeErr := dst.Write(buf[:payload])
			if writeErr != nil {
				return writeErr
			}
			if written != payload {
				return io.ErrShortWrite
			}
			wrotePayload = true
			pending = copy(buf, buf[payload:pending])
		}
		if err == io.EOF {
			if !wrotePayload {
				switch string(buf[:pending]) {
				case profile.RedisDenied:
					return ErrRedisDenied
				case profile.RedisSaveFailed:
					return ErrRedisSaveFailed
				}
			}
			if string(buf[:pending]) != profile.ExportEnd {
				return errors.New("invalid database export trailer")
			}
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// profileBandwidthReader paces bytes received from the remote source; waiting
// is interruptible so cancellation also tears down the owned SSH transport.
type profileBandwidthReader struct {
	ctx            context.Context
	source         io.Reader
	bytesPerSecond float64
	next           time.Time
}

func (r *profileBandwidthReader) Read(p []byte) (int, error) {
	n, err := r.source.Read(p)
	if n == 0 {
		return n, err
	}
	now := time.Now()
	if r.next.Before(now) {
		r.next = now
	}
	r.next = r.next.Add(time.Duration(float64(n) / r.bytesPerSecond * float64(time.Second)))
	if delay := time.Until(r.next); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		}
	}
	return n, err
}
