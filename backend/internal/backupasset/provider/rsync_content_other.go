//go:build !linux

package provider

import (
	"context"
	"xirang/backend/internal/backupasset"
)

type RsyncContentSession struct{}

func OpenRsyncContentSession(context.Context, RsyncCommittedPointReadRequest, EntryLocator) (*RsyncContentSession, error) {
	return nil, newCapabilityError(backupasset.CapabilityProviderUnavailable)
}
func (*RsyncContentSession) Revalidate(context.Context) error { return errRsyncManagedTreeUnsupported }
func (*RsyncContentSession) Entry() (Entry, string)           { return Entry{}, "" }
func (*RsyncContentSession) Open(int64, int64, bool) (ReadHandle, ContentStat, error) {
	return nil, ContentStat{}, errRsyncManagedTreeUnsupported
}
func (*RsyncContentSession) Verify(context.Context) error { return errRsyncManagedTreeUnsupported }
func (*RsyncContentSession) Close() error                 { return nil }
