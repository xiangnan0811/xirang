//go:build !linux

package provider

import "context"

func validateRsyncRetainedLinks(context.Context, *rsyncManagedTree, RsyncCommittedPointReadRequest, rsyncTreeManifest) error {
	return errRsyncManagedTreeUnsupported
}
