//go:build !linux

package provider

import (
	"context"

	"xirang/backend/internal/backupasset"
)

type RsyncRecoveryTree struct{}

func OpenRsyncRecoveryTree(context.Context, RsyncCommittedPointReadRequest) (*RsyncRecoveryTree, error) {
	return nil, nil
}
func (*RsyncRecoveryTree) Revalidate(context.Context) error            { return backupasset.ErrInvalidState }
func (*RsyncRecoveryTree) Verify(context.Context) error                { return backupasset.ErrInvalidState }
func (*RsyncRecoveryTree) Close() error                                { return nil }
func (*RsyncRecoveryTree) Root() string                                { return "" }
func (*RsyncRecoveryTree) RegularDigest(string, int64) (string, bool)  { return "", false }
func (*RsyncRecoveryTree) Matches(RsyncCommittedPointReadRequest) bool { return false }
func (*RsyncRecoveryTree) committedProof() rsyncCommittedTreeProof     { return rsyncCommittedTreeProof{} }
