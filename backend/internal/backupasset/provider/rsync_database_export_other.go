//go:build !linux

package provider

import "context"

func writeRsyncTreeDatabaseExport(context.Context, RsyncTreeAttemptV1, string, RsyncDatabaseExport) (rsyncTreeDatabaseExportEvidence, error) {
	return rsyncTreeDatabaseExportEvidence{}, errRsyncManagedTreeUnsupported
}
