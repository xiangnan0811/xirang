package recoverytarget

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"xirang/backend/internal/backupsource"
)

// ConfigPublication is carried only over the authorized private helper channel.
// Content is the original configuration, encoded as base64 in the JSON frame.
type ConfigPublication struct {
	Path          string `json:"path"`
	Content       []byte `json:"content"`
	HardlinkGroup string `json:"hardlink_group,omitempty"`
}

func configContent(item Item) ([]byte, error) {
	if item.Type != "regular" || !validRelative(item.Path, false) {
		return nil, errors.New("invalid sealed configuration")
	}
	return item.SealedConfig.OpenVerified(item.Path, item.Size, item.SHA256)
}

// PrepareConfigPublication verifies the authenticated inventory before
// supplying plaintext solely to the target's private publication request.
func PrepareConfigPublication(req *Request) error {
	if req == nil || req.Operation != "publish" || len(req.Configs) != 0 {
		return errors.New("invalid configuration publication")
	}
	var configs []ConfigPublication
	seen := make(map[string]bool)
	total := 0
	for _, item := range req.Items {
		if item.SealedConfig == nil {
			continue
		}
		if seen[item.Path] || len(item.SealedConfig.Ciphertext) > backupsource.MaxSealedTotalBytes-total {
			return errors.New("invalid configuration publication")
		}
		seen[item.Path] = true
		total += len(item.SealedConfig.Ciphertext)
		content, err := configContent(item)
		if err != nil {
			return errors.New("invalid configuration publication")
		}
		if content == nil {
			content = []byte{}
		}
		configs = append(configs, ConfigPublication{Path: item.Path, Content: content, HardlinkGroup: item.SealedConfig.HardlinkGroup})
	}
	req.Configs = configs
	return nil
}

// PrepareConfigLaunch returns a separate inventory describing the plaintext
// published by PrepareConfigPublication, preserving all other item evidence.
func PrepareConfigLaunch(items []Item) ([]Item, error) {
	result := items
	var seen map[string]bool
	total := 0
	for i, item := range items {
		if item.SealedConfig == nil {
			continue
		}
		if seen == nil {
			seen = make(map[string]bool)
			result = append([]Item(nil), items...)
		}
		if seen[item.Path] || len(item.SealedConfig.Ciphertext) > backupsource.MaxSealedTotalBytes-total {
			return nil, errors.New("invalid sealed configuration")
		}
		seen[item.Path] = true
		total += len(item.SealedConfig.Ciphertext)
		content, err := configContent(item)
		if err != nil {
			return nil, errors.New("invalid sealed configuration")
		}
		digest := sha256.Sum256(content)
		result[i].Size = uint64(len(content))
		result[i].SHA256 = hex.EncodeToString(digest[:])
		result[i].HardlinkGroup = item.SealedConfig.HardlinkGroup
		result[i].SealedConfig = nil
		clear(content)
	}
	return result, nil
}

// validConfigsFrame enforces exact nested member names and rejects nulls.
// A missing configs field is valid; other request validation applies separately.
func validConfigsFrame(raw json.RawMessage, req Request) bool {
	if len(raw) == 0 {
		return true
	}
	if req.Operation != "publish" || string(raw) == "null" {
		return false
	}
	var values []map[string]json.RawMessage
	if json.Unmarshal(raw, &values) != nil || values == nil || len(values) != len(req.Configs) {
		return false
	}
	for _, value := range values {
		if !members(value, []string{"path", "content"}, []string{"hardlink_group"}) {
			return false
		}
	}
	return true
}

func validConfigs(req Request) bool {
	if len(req.Configs) == 0 {
		return true
	}
	if req.Operation != "publish" {
		return false
	}
	items := make(map[string]Item, len(req.Items))
	for _, item := range req.Items {
		items[item.Path] = item
	}
	seen := make(map[string]bool, len(req.Configs))
	total := 0
	for _, config := range req.Configs {
		item, ok := items[config.Path]
		if !ok || item.Type != "regular" || !validRelative(config.Path, false) || seen[config.Path] || config.Content == nil || len(config.Content) > 1<<20 || len(config.Content) > backupsource.MaxSealedTotalBytes-total {
			return false
		}
		if item.HardlinkGroup != "" || config.HardlinkGroup != "" && (item.Mode == nil || !lowerHex(config.HardlinkGroup, 64)) {
			return false
		}
		seen[config.Path] = true
		total += len(config.Content)
	}
	return true
}
