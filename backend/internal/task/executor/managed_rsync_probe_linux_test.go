//go:build linux

package executor

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
)

func TestManagedRsyncRootFilesystemSurvivesBootstrap(t *testing.T) {
	root := filepath.Join(t.TempDir(), "new", "managed")
	before, err := managedRsyncRootFilesystem(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	after, err := managedRsyncRootFilesystem(root)
	if err != nil {
		t.Fatal(err)
	}
	if before == 0 || before != after {
		t.Fatalf("root filesystem changed across bootstrap")
	}
}

func TestManagedRsyncProofRejectsDuplicateAndWrongNonce(t *testing.T) {
	nonce := strings.Repeat("a", 64)
	identity := provider.RsyncTreeSenderIdentity{Device: 1, Inode: 2, Operands: []backupsource.NamespaceOperand{{Kind: backupsource.KindFiles, Path: "/private", FilesystemIDs: []uint64{3}}}}
	data, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	frame := func(value string) string {
		return "XIRANG-MANAGED-NAMESPACE-1 " + value + " " + base64.StdEncoding.EncodeToString(data) + "\n"
	}
	for _, test := range []struct {
		name, content string
		valid         bool
	}{
		{"valid", frame(nonce), true},
		{"wrong nonce", frame(strings.Repeat("b", 64)), false},
		{"duplicate", frame(nonce) + frame(nonce), false},
		{"unterminated", strings.TrimSuffix(frame(nonce), "\n"), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var diagnostics bytes.Buffer
			writer := &managedRsyncProofWriter{diagnostic: &diagnostics, nonce: nonce}
			if _, err := writer.Write([]byte(test.content)); err != nil {
				t.Fatal(err)
			}
			if err := writer.finish(); err != nil {
				t.Fatal(err)
			}
			if (writer.identity != nil) != test.valid {
				t.Fatalf("proof validity mismatch")
			}
			if strings.Contains(diagnostics.String(), "/private") || strings.Contains(diagnostics.String(), "XIRANG-MANAGED") {
				t.Fatal("private proof entered diagnostics")
			}
		})
	}
}
