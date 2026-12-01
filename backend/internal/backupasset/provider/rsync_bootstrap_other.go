//go:build !linux

package provider

import "context"

func bootstrapRsyncManagedRoot(context.Context, RsyncManagedRootBootstrapRequest) (RsyncManagedRootBootstrapEvidence, error) {
	return RsyncManagedRootBootstrapEvidence{}, errRsyncManagedTreeUnsupported
}

func revalidateRsyncManagedRoot(context.Context, RsyncManagedRootBootstrapRequest) (RsyncManagedRootBootstrapEvidence, error) {
	return RsyncManagedRootBootstrapEvidence{}, errRsyncManagedTreeUnsupported
}

func validateRsyncManagedRootBootstrapSeparation(context.Context, string, string) error {
	return errRsyncManagedTreeUnsupported
}

func validateRsyncManagedRootBootstrapSourceSeparation(context.Context, string, string) error {
	return errRsyncManagedTreeUnsupported
}

func validateRsyncManagedRootSeparation(context.Context, string, string) error {
	return errRsyncManagedTreeUnsupported
}
