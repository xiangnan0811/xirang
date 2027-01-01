package backupsource

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"xirang/backend/internal/secure"
)

// configEnvelopePrefix separates configuration envelopes from other encrypted
// values which use the same Core key.
const configEnvelopePrefix = "xirang-config:v1:"

// MaxSealedConfigBytes and MaxSealedTotalBytes bound capture and publication.
const MaxSealedConfigBytes = 2 << 20
const MaxSealedTotalBytes = 32 << 20
const maxConfigBytes = 1 << 20

// SealedConfig keeps the original link identity separate from the unrelated
// digests of independently encrypted paths until the content is restored.
type SealedConfig struct {
	Ciphertext    string `json:"-"`
	HardlinkGroup string `json:"-"`
}

func (SealedConfig) String() string     { return "SealedConfig{redacted}" }
func (v SealedConfig) GoString() string { return v.String() }

// OpenVerified authenticates the stored representation before exposing the
// exact configuration bytes used for recovery scanning and publication.
func (v SealedConfig) OpenVerified(name string, size uint64, fingerprint string) ([]byte, error) {
	if uint64(len(v.Ciphertext)) != size || size > MaxSealedConfigBytes {
		return nil, errors.New("invalid sealed configuration")
	}
	sealed := []byte(v.Ciphertext)
	sum := sha256.Sum256(sealed)
	if hex.EncodeToString(sum[:]) != fingerprint {
		return nil, errors.New("invalid sealed configuration")
	}
	return OpenSealedConfig(name, sealed)
}

type configEnvelope struct {
	Domain  string `json:"domain"`
	Path    string `json:"path"`
	Content []byte `json:"content"`
}

// SealConfig binds configuration bytes to their full recovery-point path.
func SealConfig(relativePath string, raw []byte) ([]byte, error) {
	if !safeRelative(relativePath) || len(raw) > maxConfigBytes {
		return nil, errors.New("invalid configuration")
	}
	payload, err := json.Marshal(configEnvelope{Domain: configEnvelopePrefix, Path: relativePath, Content: raw})
	if err != nil {
		return nil, err
	}
	sealed, err := secure.EncryptString(string(payload))
	if err != nil {
		return nil, err
	}
	return []byte(configEnvelopePrefix + sealed), nil
}

// OpenConfig accepts historical plaintext and authenticates sealed values.
func OpenConfig(relativePath string, raw []byte) ([]byte, error) {
	if !safeRelative(relativePath) || len(raw) > MaxSealedConfigBytes {
		return nil, errors.New("invalid configuration")
	}
	value := string(raw)
	if !strings.HasPrefix(value, configEnvelopePrefix) {
		if secure.IsEncrypted(value) {
			return nil, errors.New("invalid configuration envelope")
		}
		if len(raw) > maxConfigBytes {
			return nil, errors.New("invalid configuration")
		}
		return raw, nil
	}
	return openSealedConfig(relativePath, value)
}

// OpenSealedConfig never permits the historical plaintext fallback for a file
// explicitly identified as sealed by the authenticated inventory.
func OpenSealedConfig(relativePath string, raw []byte) ([]byte, error) {
	if !safeRelative(relativePath) || len(raw) > MaxSealedConfigBytes {
		return nil, errors.New("invalid configuration")
	}
	return openSealedConfig(relativePath, string(raw))
}

func openSealedConfig(relativePath, value string) ([]byte, error) {
	sealed, found := strings.CutPrefix(value, configEnvelopePrefix)
	if !found {
		return nil, errors.New("invalid configuration envelope")
	}
	if !secure.IsEncrypted(sealed) {
		return nil, errors.New("invalid configuration envelope")
	}
	payload, err := secure.DecryptString(sealed)
	if err != nil {
		return nil, errors.New("invalid configuration envelope")
	}
	var envelope configEnvelope
	if json.Unmarshal([]byte(payload), &envelope) != nil || envelope.Domain != configEnvelopePrefix || envelope.Path != relativePath || len(envelope.Content) > maxConfigBytes {
		return nil, errors.New("invalid configuration envelope")
	}
	return envelope.Content, nil
}
