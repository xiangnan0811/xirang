package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/sshutil"
)

// ProbeComposedSources performs read-only checks without staging source data.
func ProbeComposedSources(ctx context.Context, task model.Task, resolve func(context.Context, uint) (model.AppCredential, error)) []ComposedSourceProbe {
	return ProbeComposedSourcesWithNodes(ctx, task, resolve, nil)
}

func ProbeComposedSourcesWithNodes(ctx context.Context, task model.Task, resolve composedResolver, nodes ComposedNodeResolver) []ComposedSourceProbe {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := composedConfig(task)
	if err != nil {
		return []ComposedSourceProbe{{Status: "blocked", Code: "invalid_config"}}
	}
	if err := validateRecoverySources(ctx, task, cfg); err != nil {
		return []ComposedSourceProbe{{Status: "blocked", Code: "application_incomplete"}}
	}
	if err := verifySplitDatabase(ctx, nodes); err != nil {
		return []ComposedSourceProbe{{Status: "blocked", Code: "application_incomplete"}}
	}
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	results := make([]ComposedSourceProbe, len(cfg.Sources))
	projects := make(map[string]*ComposeDiscovery)
	checkRead := requiresWriterPause(cfg.Sources)
	// Resolve the application before probing its logical database, preserving
	// the caller's result order even when the database was listed first.
	for _, files := range []bool{true, false} {
		if !files {
			ctx = withComposePGProof(ctx, projects)
		}
		for i, source := range cfg.Sources {
			if (source.Kind == backupsource.KindFiles) != files {
				continue
			}
			result := &results[i]
			result.ID, result.Status, result.Code = source.ID, "blocked", "source_unavailable"
			if err != nil || ctx.Err() != nil {
				continue
			}
			reader, nodeErr := composedReader(ctx, task, source, nodes)
			if nodeErr != nil {
				continue
			}
			if files && cfg.Version == 2 {
				app, appErr := inspectComposedApplication(ctx, reader.Node, source, cfg.Sources, policy, resolve)
				result.Compose = app
				if app != nil {
					if source.PauseWriters || appErr != nil {
						app.PauseCandidates = nil
					}
					if appErr != nil {
						app.Ready = false
					} else {
						projects[source.ID] = app
					}
				}
				if appErr != nil {
					result.Code = "application_incomplete"
					continue
				}
			}
			// PGDATA can only be omitted after the mount, running instance and
			// declared logical source have been bound by discovery.
			if code, _ := checkComposedSource(ctx, reader, policy, source, cfg.Sources, result.Compose, checkRead, resolve); code != "" {
				result.Code = code
				if result.Compose != nil {
					result.Compose.Ready = false
					result.Compose.PauseCandidates = nil
				}
				continue
			}
			result.Status, result.Code = "ready", ""
		}
	}
	if composeSealBudgetExceeded(projects) {
		for i := range results {
			if app := results[i].Compose; app != nil {
				app.Ready = false
				app.PauseCandidates = nil
				app.ConfigStatus = "unavailable"
				results[i].Status, results[i].Code = "blocked", "application_incomplete"
			}
		}
	}
	if _, ok := ctx.Value(recoverySourceKey{}).(RecoverySourceEvidence); ok {
		if matchRecoveryServices(ctx, projects) != nil || !matchesSplitPGProof(ctx, cfg, projects) {
			for i := range results {
				if results[i].Status == "ready" {
					results[i].Status, results[i].Code = "blocked", "application_incomplete"
				}
			}
		}
	}
	return results
}

func requiresWriterPause(sources []backupsource.Source) bool {
	return slices.ContainsFunc(sources, func(s backupsource.Source) bool { return s.PauseWriters })
}

func checkComposedSource(ctx context.Context, reader model.Task, policy rsyncconfinement.Policy, source backupsource.Source, sources []backupsource.Source, app *ComposeDiscovery, checkRead bool, resolve composedResolver) (string, error) {
	if source.Kind == backupsource.KindFiles {
		_, recovered := ctx.Value(recoverySourceKey{}).(RecoverySourceEvidence)
		selected := composedFileSelection(source, sources, app, recovered)
		if err := probeComposedFiles(ctx, reader, policy, selected, checkRead); err != nil {
			return "source_unavailable", err
		}
		if checkRead && app != nil {
			for _, project := range app.projects {
				for _, root := range project.Volumes {
					if err := probeComposedFiles(ctx, reader, policy, backupsource.Source{Path: root + "/", Kind: backupsource.KindFiles}, true); err != nil {
						return "source_unavailable", err
					}
				}
			}
		}
		return "", nil
	}
	if len(policy.SourceRoots) != 0 {
		return "unsupported", errors.New("confined database probe unavailable")
	}
	req, err := composedProbeRequest(ctx, reader, source, resolve)
	if err != nil {
		return "credential_unavailable", errors.New("database credential unavailable")
	}
	if err := runComposedDatabaseAction(ctx, reader, req, io.Discard); err != nil {
		return "source_unavailable", err
	}
	return "", nil
}

// Only a split successor is about to replace a working schedule using a new
// remote database identity. Verify the actual archive on Y, never a login only.
func composedProbeRequest(ctx context.Context, reader model.Task, src backupsource.Source, resolve composedResolver) (composedDatabaseRequest, error) {
	req, err := composedDatabaseRequestFor(ctx, src, resolve)
	if err != nil {
		return composedDatabaseRequest{}, err
	}
	req.Probe = true
	evidence, _ := ctx.Value(recoverySourceKey{}).(RecoverySourceEvidence)
	if src.Kind == backupsource.KindPostgres && evidence.DatabaseNodeID != 0 {
		name := evidence.DatabaseSources[src.ID]
		if src.NodeID != evidence.DatabaseNodeID || reader.Node.ID != src.NodeID || req.Container == "" || req.Container != evidence.DatabaseServiceIDs[name] || req.Database != src.Database || req.Type != "docker-postgres" {
			return composedDatabaseRequest{}, errRecoverySourceDrift
		}
		req.VerifyExport = true
	}
	return req, nil
}

func probeComposedFiles(ctx context.Context, task model.Task, policy rsyncconfinement.Policy, selected backupsource.Source, checkRead bool) (result error) {
	source := selected.Path
	if err := policy.ValidateSource(filepath.Clean(source), "composed source"); err != nil {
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
		file, err := os.Open(source)
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil || kind == "file" || !checkRead {
			return err
		}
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
	if checkRead {
		args = append(args, "--8-bit-output", "--out-format=%i %n")
	}
	args = appendRsyncExcludeArgs(args, selected.Excludes)
	args = append(args, transport...)
	args = append(args, "--", composedRsyncOperand(operand, source, strings.TrimSpace(task.Node.Host) != ""), tmp+string(filepath.Separator))
	stdout := &rsyncCaptureOutputBuffer{limit: backupsource.MaxInventoryBytes}
	if err := runComposedRsyncCommand(ctx, task, args, local, tmp, runtime, stdout, io.Discard); err != nil || !checkRead {
		return err
	}
	entries, err := parseRsyncCaptureEntries(stdout.buf.String())
	if err != nil {
		return err
	}
	return checkSelectedFiles(ctx, task.Node, source, entries)
}

// A dry run lists unreadable files too. Open exactly the regular files selected
// by the sender, including zero-length files, without transferring file data.
func checkSelectedFiles(ctx context.Context, node model.Node, source string, entries []rsyncCaptureListEntry) error {
	root := filepath.Clean(source)
	contents := strings.HasSuffix(source, "/")
	prefix := filepath.Base(root) + "/"
	var paths []string
	for _, entry := range entries {
		if entry.kind != "file" {
			continue
		}
		rel := entry.path
		if !contents {
			if rel == filepath.Base(root) {
				rel = "."
			} else if !strings.HasPrefix(rel, prefix) {
				return errors.New("unexpected source selection")
			} else {
				rel = strings.TrimPrefix(rel, prefix)
			}
		}
		if !filepath.IsLocal(rel) || filepath.Clean(rel) != rel {
			return errors.New("invalid source selection")
		}
		paths = append(paths, rel)
	}
	if len(paths) == 0 {
		return nil
	}
	if strings.TrimSpace(node.Host) != "" {
		data, err := json.Marshal([]any{root, paths})
		if err != nil {
			return err
		}
		ack := composeBuffer{limit: 3}
		if err := composeNodeInput(ctx, node, &ack, data, "python3", "-I", "-c", composedReadProbe); err != nil || ack.String() != "ok\n" {
			return errors.New("source file unavailable")
		}
		return nil
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer closeComposeInput(dir)
	for _, name := range paths {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		info, err := file.Stat()
		closeErr := file.Close()
		if err != nil || closeErr != nil || !info.Mode().IsRegular() {
			return errors.New("source file unavailable")
		}
	}
	return nil
}

const composedReadProbe = `import os,sys,stat,json
root,paths=json.load(sys.stdin)
flags=os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK
for name in paths:
    fd=os.open(root,flags)
    try:
        if name!='.':
            for part in name.split('/'):
                if part in ('','.','..'): raise ValueError()
                child=os.open(part,flags,dir_fd=fd)
                os.close(fd)
                fd=child
        if not stat.S_ISREG(os.fstat(fd).st_mode): raise ValueError()
    finally:os.close(fd)
print('ok')`
