// Package bindingcodec owns the persisted task-derived binding format.
package bindingcodec

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
)

const Version = 1

type Document struct {
	Version            int                         `json:"version"`
	Provider           backupasset.ProviderKind    `json:"provider"`
	IdentityClass      provider.IdentityClass      `json:"identity_class"`
	TaskID             uint                        `json:"task_id"`
	NodeID             uint                        `json:"node_id"`
	IdentitySalt       string                      `json:"identity_salt"`
	Locator            string                      `json:"locator"`
	Secret             string                      `json:"secret,omitempty"`
	EndpointFacts      []string                    `json:"endpoint_facts"`
	Backend            string                      `json:"backend,omitempty"`
	RangeProven        bool                        `json:"range_proven"`
	ConfigSource       provider.RcloneConfigSource `json:"config_source,omitempty"`
	NativeRepositoryID string                      `json:"native_repository_id,omitempty"`
	AdapterRevision    string                      `json:"adapter_revision,omitempty"`
}

func Decode(payload string) (Document, error) {
	var document Document
	if err := RejectDuplicateMembers(payload); err != nil {
		return document, fmt.Errorf("%w: invalid binding document", backupasset.ErrInvalidState)
	}
	decoder := json.NewDecoder(strings.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return Document{}, fmt.Errorf("%w: invalid binding document", backupasset.ErrInvalidState)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Document{}, fmt.Errorf("%w: trailing binding data", backupasset.ErrInvalidState)
	}
	if err := Validate(document); err != nil {
		return Document{}, err
	}
	return document, nil
}

func RejectDuplicateMembers(payload string) error {
	decoder := json.NewDecoder(strings.NewReader(payload))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		if err != nil {
			return err
		}
		return fmt.Errorf("binding document must be a JSON object")
	}
	members := make(map[string]struct{})
	for decoder.More() {
		nameToken, err := decoder.Token()
		if err != nil {
			return err
		}
		name, ok := nameToken.(string)
		if !ok {
			return fmt.Errorf("binding document member is not a string")
		}
		if _, exists := members[name]; exists {
			return fmt.Errorf("duplicate binding document member")
		}
		members[name] = struct{}{}
		var discard json.RawMessage
		if err := decoder.Decode(&discard); err != nil {
			return err
		}
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') {
		if err != nil {
			return err
		}
		return fmt.Errorf("invalid binding document terminator")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("trailing binding document data")
		}
		return err
	}
	return nil
}

func Validate(document Document) error {
	if document.Version != Version || document.TaskID == 0 || document.NodeID == 0 || strings.TrimSpace(document.Locator) == "" || len(document.EndpointFacts) == 0 {
		return fmt.Errorf("%w: incomplete binding document", backupasset.ErrInvalidState)
	}
	salt, err := hex.DecodeString(document.IdentitySalt)
	if err != nil || len(salt) != provider.IdentitySaltBytes {
		return fmt.Errorf("%w: invalid binding identity salt", backupasset.ErrInvalidState)
	}
	switch document.Provider {
	case backupasset.ProviderRestic:
		if document.IdentityClass != provider.IdentityNativeRepository || document.Secret == "" || document.AdapterRevision == "" {
			return fmt.Errorf("%w: invalid Restic binding document", backupasset.ErrInvalidState)
		}
		if _, err := provider.NativeRepositoryIdentity(backupasset.ProviderRestic, document.NativeRepositoryID); err != nil {
			return fmt.Errorf("%w: invalid Restic native repository ID", backupasset.ErrInvalidState)
		}
	case backupasset.ProviderRsync:
		if document.IdentityClass != provider.IdentityTaskScopedEndpoint {
			return fmt.Errorf("%w: invalid scoped binding document", backupasset.ErrInvalidState)
		}
	case backupasset.ProviderRclone:
		if document.IdentityClass != provider.IdentityTaskScopedEndpoint {
			return fmt.Errorf("%w: invalid scoped binding document", backupasset.ErrInvalidState)
		}
		switch document.ConfigSource {
		case provider.RcloneConfigNodeDefault:
			if document.Secret != "" {
				return fmt.Errorf("%w: node-default Rclone binding contains config", backupasset.ErrInvalidState)
			}
		case provider.RcloneConfigBound:
			if document.Secret == "" {
				return fmt.Errorf("%w: bound Rclone config is missing", backupasset.ErrInvalidState)
			}
		default:
			return fmt.Errorf("%w: invalid Rclone config source", backupasset.ErrInvalidState)
		}
	default:
		return fmt.Errorf("%w: unsupported binding provider", backupasset.ErrCapabilityUnavailable)
	}
	return nil
}
