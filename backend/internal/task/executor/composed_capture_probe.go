package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/sshutil"
)

// ProbeComposedSources performs read-only checks without staging source data.
func ProbeComposedSources(ctx context.Context, task model.Task, resolve func(context.Context, uint) (model.AppCredential, error)) []ComposedSourceProbe {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := composedConfig(task)
	if err != nil {
		return []ComposedSourceProbe{{Status: "blocked", Code: "invalid_config"}}
	}
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	results := make([]ComposedSourceProbe, 0, len(cfg.Sources))
	for _, source := range cfg.Sources {
		result := ComposedSourceProbe{ID: source.ID, Status: "ready"}
		if err != nil || ctx.Err() != nil {
			result.Status, result.Code = "blocked", "source_unavailable"
			results = append(results, result)
			continue
		}
		switch source.Kind {
		case "files":
			if probeComposedFiles(ctx, task, policy, source.Path) != nil {
				result.Status, result.Code = "blocked", "source_unavailable"
			}
		case "sqlite", "postgres":
			if len(policy.SourceRoots) != 0 {
				result.Status, result.Code = "blocked", "unsupported"
				break
			}
			req, requestErr := composedDatabaseRequestFor(ctx, source, resolve)
			if requestErr != nil {
				result.Status, result.Code = "blocked", "credential_unavailable"
				break
			}
			req.Probe = true
			if runComposedDatabaseAction(ctx, task, req, io.Discard) != nil {
				result.Status, result.Code = "blocked", "source_unavailable"
			}
		}
		results = append(results, result)
	}
	return results
}

func probeComposedFiles(ctx context.Context, task model.Task, policy rsyncconfinement.Policy, source string) (result error) {
	if err := policy.ValidateSource(source, "composed source"); err != nil {
		return err
	}
	if strings.TrimSpace(task.Node.Host) == "" {
		kind, err := rsyncCaptureLocalPathKind(source, policy.SourceRoots, "composed source")
		if err != nil {
			return err
		}
		if kind != "file" && kind != "directory" {
			return fmt.Errorf("unsupported composed source type")
		}
		return nil
	}
	if source == "/" {
		source = "//"
	}
	operand, local, transport, runtime, cleanup, err := prepareRsyncCaptureSourceForPurpose(ctx, task, source, policy, RsyncCaptureSourceRole, sshutil.PurposeTaskBackup)
	if err != nil {
		return err
	}
	defer cleanup()
	tmp, err := os.MkdirTemp("", "xirang-composed-probe-*")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(tmp); err != nil {
			result = errors.Join(result, fmt.Errorf("remove composed probe directory: %w", err))
		}
	}()
	args := []string{"-a", "--dry-run"}
	args = append(args, transport...)
	args = append(args, "--", composedRsyncOperand(operand, source, strings.TrimSpace(task.Node.Host) != ""), tmp+string(filepath.Separator))
	stdout := &rsyncCaptureOutputBuffer{limit: maxRsyncCaptureCommandBytes}
	stderr := &rsyncCaptureOutputBuffer{limit: maxRsyncCaptureCommandBytes}
	return runComposedRsyncCommand(ctx, task, args, local, tmp, runtime, stdout, stderr)
}
