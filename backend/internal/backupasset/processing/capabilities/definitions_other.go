//go:build !linux

package capabilities

import (
	"os"
	"time"
)

func verifyDefinitionSignature(string) error { return ErrSecureWorkspaceUnavailable }

type definitionHeader struct {
	Version, BuiltAt int64
	SHA256           string
}

func parseDefinitionHeader(string) (definitionHeader, error) {
	return definitionHeader{}, ErrSecureWorkspaceUnavailable
}
func verifyDefinitionInfo(string, string, definitionHeader) error {
	return ErrSecureWorkspaceUnavailable
}

var definitionNames = []string{"bytecode.cvd", "daily.cvd", "main.cvd"}

func rootGroup(os.FileInfo) bool                       { return false }
func trustedDefinitionPath(string, bool, uint32) error { return ErrSecureWorkspaceUnavailable }
func ImageSeedFingerprint() (string, error)            { return "", ErrSecureWorkspaceUnavailable }
func DefinitionDirectory(string) (string, error)       { return "", ErrSecureWorkspaceUnavailable }
func VerifyDefinitionSet(DefinitionSet, string) error  { return ErrSecureWorkspaceUnavailable }
func ReadDefinitionStatus() (DefinitionStatus, error) {
	return DefinitionStatus{}, ErrSecureWorkspaceUnavailable
}
func InitializeDefinitions(string, func(DefinitionSet) error) (DefinitionStatus, error) {
	return DefinitionStatus{}, ErrSecureWorkspaceUnavailable
}
func StageDefinitions(string, string, func(DefinitionSet) error) (DefinitionStatus, error) {
	return DefinitionStatus{}, ErrSecureWorkspaceUnavailable
}
func ConfirmDefinitions(string) (DefinitionStatus, error) {
	return DefinitionStatus{}, ErrSecureWorkspaceUnavailable
}
func DiscardDefinitionCandidate(string) (DefinitionStatus, error) {
	return DefinitionStatus{}, ErrSecureWorkspaceUnavailable
}
func RollbackDefinitions(string, func(DefinitionSet) error) (DefinitionStatus, error) {
	return DefinitionStatus{}, ErrSecureWorkspaceUnavailable
}
func RecordDefinitionCheck(time.Time, time.Time, string) (DefinitionStatus, error) {
	return DefinitionStatus{}, ErrSecureWorkspaceUnavailable
}
