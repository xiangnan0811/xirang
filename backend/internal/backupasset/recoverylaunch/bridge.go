package recoverylaunch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// BridgeProof is stored only under the authenticated source inventory. It is
// scoped to the original project-relative service, never the image alone.
func BridgeProof(service string, imageID string, ports []PortBinding) string {
	data, _ := json.Marshal(struct {
		Service, ImageID string
		Ports            []PortBinding
	}{service, imageID, ports})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func bindBridgeProof(project *ComposeSpec, raw []byte) bool {
	var proofs map[string]string
	if json.Unmarshal(raw, &proofs) != nil || len(proofs) == 0 {
		return false
	}
	for i := range project.Services {
		s := &project.Services[i]
		proof, ok := proofs[s.Name]
		if !ok {
			continue
		}
		if s.Copy == nil || len(s.Ports) == 0 || IsPostgres(s.Image) || proof != BridgeProof(s.Name, s.Copy.ID, s.Ports) {
			return false
		}
		s.DefaultBridge = true
		delete(proofs, s.Name)
	}
	return len(proofs) == 0
}

// Never use the standard PG target port to expose a database through X.
func canBridge(s ComposeService) bool {
	if !s.DefaultBridge || s.RequiresPGImport || IsPostgres(s.Image) {
		return false
	}
	for _, p := range s.Ports {
		if p.ContainerPort == 5432 {
			return false
		}
	}
	return true
}
