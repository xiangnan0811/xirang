package recoverylaunch

import (
	"crypto/sha256"
	"encoding/hex"
)

// ComposeSourceKey identifies the same source service before and after the
// full launch compiler disambiguates duplicate service names.
func ComposeSourceKey(service ComposeService) string {
	sum := sha256.Sum256([]byte(service.ProjectDir + "\x00" + service.SourceName))
	return hex.EncodeToString(sum[:])
}

// PGImportBinding binds the isolated server to its original image reference
// and the ordered, individually verified database archives for this service.
func PGImportBinding(project, service, image string, digests []string) string {
	h := sha256.New()
	h.Write([]byte(project + "\x00" + service + "\x00" + image + "\x00"))
	for _, digest := range digests {
		h.Write([]byte(digest))
	}
	return hex.EncodeToString(h.Sum(nil))
}
