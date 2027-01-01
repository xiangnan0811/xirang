package backupsource

import (
	"bytes"
	"testing"

	"xirang/backend/internal/secure"
)

func TestSealedConfigPathBindingAndCompatibility(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	plain := []byte{0, 1, 2, 255, '\n'}
	sealed, err := SealConfig("app/compose.yaml", plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, plain) {
		t.Fatal("plaintext visible in envelope")
	}
	opened, err := OpenConfig("app/compose.yaml", sealed)
	if err != nil || !bytes.Equal(opened, plain) {
		t.Fatalf("round trip failed: %v", err)
	}
	if _, err := OpenConfig("other/compose.yaml", sealed); err == nil {
		t.Fatal("accepted envelope for another path")
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := OpenConfig("app/compose.yaml", sealed); err == nil {
		t.Fatal("accepted modified envelope")
	}
	legacy := []byte("services: {}\n")
	opened, err = OpenConfig("app/compose.yaml", legacy)
	if err != nil || !bytes.Equal(opened, legacy) {
		t.Fatalf("legacy plaintext failed: %v", err)
	}
	other, err := secure.EncryptString("other private material")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenConfig("app/compose.yaml", []byte(other)); err == nil {
		t.Fatal("accepted unrelated ciphertext")
	}
	if _, err := SealConfig("../compose.yaml", plain); err == nil {
		t.Fatal("accepted unsafe path")
	}
	if _, err := SealConfig("app/config", make([]byte, maxConfigBytes+1)); err == nil {
		t.Fatal("accepted oversized configuration")
	}
}
