package executor

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strings"

	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/rsyncconfinement"
)

func configureManagedLocalCapture(ctx context.Context, input *provider.RsyncTreePublicationInput, request PublicationExecutionRequest, sourcePath string) {
	if request.RecordRsyncNamespace == nil {
		return
	}
	capture := newComposedNamespaceCapture(request.Task)
	source := backupsource.Source{Kind: backupsource.KindFiles, Path: filepath.Clean(strings.TrimSpace(sourcePath))}
	var probe composedNamespaceProbe
	var writer *composedRsyncProofWriter
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return
	}
	if policy.Configured() {
		nonce := composedProofNonce()
		if nonce != "" && localHelperProofCapability(ctx) {
			input.NamespaceProof = &provider.RsyncTreeNamespaceProof{Nonce: nonce, Filter: func(diagnostic io.Writer) io.Writer {
				writer = &composedRsyncProofWriter{diagnostic: diagnostic, nonce: nonce}
				return writer
			}}
		}
	}
	input.BeforeTransfer = func(ctx context.Context) error { probe = capture.before(ctx, source); return nil }
	input.BeforeCommit = func(ctx context.Context) error {
		if writer != nil {
			if err := writer.finish(); err != nil {
				return err
			}
			if writer.proof.valid {
				capture.acceptRemote(&probe, writer.proof.operands)
			}
		}
		capture.after(ctx, probe)
		result := &ComposedBackupCapture{namespace: capture}
		if evidence, ok := result.NamespaceEvidence(); ok && len(evidence.Operands) == 1 && evidence.Operands[0].Kind == backupsource.KindFiles {
			return request.RecordRsyncNamespace(ctx, evidence)
		}
		return nil
	}
}

func configureManagedRemoteCapture(input *provider.RsyncTreePublicationInput, request PublicationExecutionRequest, expected *provider.RsyncTreeSenderIdentity, fsid uint64) error {
	nonce := composedProofNonce()
	if nonce == "" {
		return fmt.Errorf("managed remote sender nonce unavailable")
	}
	var writer *managedRsyncProofWriter
	input.NamespaceProof = &provider.RsyncTreeNamespaceProof{Nonce: nonce, ForbiddenFilesystemID: fsid, Expected: expected, MaxEntries: input.ManifestLimits.MaxEntries, Filter: func(diagnostic io.Writer) io.Writer {
		writer = &managedRsyncProofWriter{diagnostic: diagnostic, nonce: nonce}
		return writer
	}}
	checkRoot := func(context.Context) error {
		current, err := managedRsyncRootFilesystem(input.ManagedRoot)
		if err != nil || current != fsid {
			return fmt.Errorf("managed root filesystem identity changed")
		}
		return nil
	}
	input.BeforeTransfer = checkRoot
	input.BeforeCommit = func(ctx context.Context) error {
		if err := checkRoot(ctx); err != nil {
			return err
		}
		if writer == nil {
			return fmt.Errorf("managed sender proof unavailable")
		}
		if err := writer.finish(); err != nil {
			return err
		}
		if writer.identity == nil || !reflect.DeepEqual(writer.identity, expected) {
			return fmt.Errorf("managed sender identity changed")
		}
		if request.RecordRsyncNamespace != nil {
			return request.RecordRsyncNamespace(ctx, backupsource.NamespaceEvidence{Operands: writer.identity.Operands})
		}
		return nil
	}
	return nil
}
