package backupsource

import (
	"encoding/json"
	"errors"
	"io"
	"path"
	"strings"
	"unicode/utf8"
)

// NamespaceEvidence is private capture-time evidence. It must never be put in
// the public inventory or returned to clients.
type NamespaceEvidence struct {
	Operands []NamespaceOperand `json:"operands"`
}

func (NamespaceEvidence) String() string   { return "NamespaceEvidence{redacted}" }
func (NamespaceEvidence) GoString() string { return "NamespaceEvidence{redacted}" }

type NamespaceOperand struct {
	SourceID      string   `json:"source_id,omitempty"`
	NodeID        uint     `json:"node_id,omitempty"`
	Kind          string   `json:"kind"`
	Path          string   `json:"path"`
	FilesystemIDs []uint64 `json:"filesystem_ids"`
}

func (NamespaceOperand) String() string   { return "NamespaceOperand{redacted}" }
func (NamespaceOperand) GoString() string { return "NamespaceOperand{redacted}" }

// NamespaceEnvelope binds evidence to the exact fenced publication attempt.
type NamespaceEnvelope struct {
	Version         int               `json:"version"`
	RepositoryID    string            `json:"repository_id"`
	RecoveryPointID string            `json:"recovery_point_id"`
	TaskID          uint              `json:"task_id"`
	TaskRunID       uint              `json:"task_run_id"`
	TaggedAttempt   string            `json:"tagged_attempt"`
	FenceDigest     string            `json:"fence_digest"`
	Evidence        NamespaceEvidence `json:"evidence"`
}

func (NamespaceEnvelope) String() string   { return "NamespaceEnvelope{redacted}" }
func (NamespaceEnvelope) GoString() string { return "NamespaceEnvelope{redacted}" }

const MaxNamespaceEnvelopeBytes = 1 << 20

func (e NamespaceEvidence) Valid() bool {
	if e.Operands == nil || len(e.Operands) > 512 {
		return false
	}
	for i, operand := range e.Operands {
		if (operand.SourceID == "") != (operand.NodeID == 0) || operand.SourceID != "" && !sourceID.MatchString(operand.SourceID) || i > 0 && (operand.NodeID == 0) != (e.Operands[0].NodeID == 0) {
			return false
		}
		if (operand.Kind != KindFiles && operand.Kind != KindSQLite) || !utf8.ValidString(operand.Path) || len(operand.Path) > 4096 || !strings.HasPrefix(operand.Path, "/") || path.Clean(operand.Path) != operand.Path || strings.ContainsAny(operand.Path, "\x00\r\n") || len(operand.FilesystemIDs) == 0 || len(operand.FilesystemIDs) > 4096 {
			return false
		}
		for i, id := range operand.FilesystemIDs {
			if id == 0 || (i > 0 && operand.FilesystemIDs[i-1] >= id) {
				return false
			}
		}
	}
	return true
}

func (e NamespaceEnvelope) Valid() bool {
	if e.Version != 1 || e.RepositoryID == "" || e.RecoveryPointID == "" || e.TaskID == 0 || e.TaskRunID == 0 || e.TaggedAttempt == "" || len(e.FenceDigest) != 64 || !e.Evidence.Valid() {
		return false
	}
	for _, c := range e.FenceDigest {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func EncodeNamespaceEnvelope(e NamespaceEnvelope) (string, error) {
	if !e.Valid() {
		return "", errors.New("invalid source namespace evidence")
	}
	b, err := json.Marshal(e)
	if err != nil || len(b) > MaxNamespaceEnvelopeBytes {
		return "", errors.New("invalid source namespace evidence")
	}
	return string(b), nil
}

func DecodeNamespaceEnvelope(payload string) (NamespaceEnvelope, error) {
	var e NamespaceEnvelope
	if len(payload) == 0 || len(payload) > MaxNamespaceEnvelopeBytes {
		return e, errors.New("invalid source namespace evidence")
	}
	dec := json.NewDecoder(strings.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return NamespaceEnvelope{}, errors.New("invalid source namespace evidence")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF || !e.Valid() {
		return NamespaceEnvelope{}, errors.New("invalid source namespace evidence")
	}
	return e, nil
}
