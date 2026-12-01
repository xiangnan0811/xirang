package backupsource

import (
	"fmt"
	"strings"
	"testing"
)

func TestNamespaceEnvelopeValidation(t *testing.T) {
	good := NamespaceEnvelope{Version: 1, RepositoryID: "repository", RecoveryPointID: "point", TaskID: 1, TaskRunID: 2, TaggedAttempt: "attempt", FenceDigest: strings.Repeat("a", 64), Evidence: NamespaceEvidence{Operands: []NamespaceOperand{{Kind: KindFiles, Path: "/source", FilesystemIDs: []uint64{1, 2}}}}}
	encoded, err := EncodeNamespaceEnvelope(good)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeNamespaceEnvelope(encoded)
	if err != nil || !decoded.Valid() {
		t.Fatalf("decode: %v", err)
	}
	if strings.Contains(fmt.Sprintf("%v %#v", good, good.Evidence.Operands[0]), "/source") {
		t.Fatal("namespace path leaked through formatting")
	}
	for _, evidence := range []NamespaceEvidence{
		{},
		{Operands: []NamespaceOperand{{Kind: KindFiles, Path: "/source", FilesystemIDs: []uint64{0}}}},
		{Operands: []NamespaceOperand{{Kind: KindFiles, Path: "/source", FilesystemIDs: []uint64{2, 1}}}},
		{Operands: []NamespaceOperand{{Kind: KindFiles, Path: "/source/../other", FilesystemIDs: []uint64{1}}}},
	} {
		if evidence.Valid() {
			t.Fatal("invalid evidence accepted")
		}
	}
	if _, err := DecodeNamespaceEnvelope(encoded + ` {}`); err == nil {
		t.Fatal("trailing data accepted")
	}
}
