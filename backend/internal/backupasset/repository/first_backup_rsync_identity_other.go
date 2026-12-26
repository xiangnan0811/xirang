//go:build !linux

package repository

import (
	"os"

	"xirang/backend/internal/backupasset"
)

func isolatedRsyncIdentitySupported() bool { return false }

func openIsolatedRsyncTarget(string) (*os.File, error) {
	return nil, backupasset.ErrCapabilityUnavailable
}

func isolatedRsyncDirectoryIdentity(*os.File) (string, error) {
	return "", backupasset.ErrCapabilityUnavailable
}

func publishIsolatedRsyncDirectory(string, string) error {
	return backupasset.ErrCapabilityUnavailable
}
