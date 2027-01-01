package recoverytarget

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/secure"
)

func sealedConfigItem(t *testing.T, name string, content []byte) Item {
	t.Helper()
	sealed, err := backupsource.SealConfig(name, content)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(sealed)
	return Item{Path: name, Type: "regular", Size: uint64(len(sealed)), SHA256: hex.EncodeToString(digest[:]), SealedConfig: &backupsource.SealedConfig{Ciphertext: string(sealed)}}
}

func TestConfigPublicationAndLaunchEvidence(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	original := sealedConfigItem(t, "app/compose.yaml", []byte("services: {}\n"))
	req := Request{Operation: "publish", Items: []Item{original}}
	if err := PrepareConfigPublication(&req); err != nil {
		t.Fatal(err)
	}
	if !validConfigs(req) || len(req.Configs) != 1 || !bytes.Equal(req.Configs[0].Content, []byte("services: {}\n")) {
		t.Fatal("incorrect publication")
	}
	raw, err := json.Marshal(req.Configs)
	if err != nil || !validConfigsFrame(raw, req) || !validConfigsFrame(nil, req) {
		t.Fatal("valid frame rejected")
	}
	if validConfigsFrame(json.RawMessage(`[{"path":"app/compose.yaml","content":null}]`), req) || validConfigsFrame(json.RawMessage(`[{"path":"app/compose.yaml","content":"","extra":1}]`), req) {
		t.Fatal("invalid frame accepted")
	}
	launch, err := PrepareConfigLaunch(req.Items)
	if err != nil {
		t.Fatal(err)
	}
	plainHash := sha256.Sum256(req.Configs[0].Content)
	if launch[0].Size != uint64(len(req.Configs[0].Content)) || launch[0].SHA256 != hex.EncodeToString(plainHash[:]) || !reflect.DeepEqual(req.Items[0], original) {
		t.Fatal("launch evidence or original inventory changed")
	}
	changed := original
	changed.Path = "other/compose.yaml"
	if _, err := PrepareConfigLaunch([]Item{changed}); err == nil {
		t.Fatal("accepted envelope bound to another path")
	}
	changed = original
	changed.SHA256 = hex.EncodeToString(make([]byte, 32))
	if err := PrepareConfigPublication(&Request{Operation: "publish", Items: []Item{changed}}); err == nil {
		t.Fatal("accepted mismatched encrypted digest")
	}
	req.Configs = append(req.Configs, req.Configs[0])
	if validConfigs(req) {
		t.Fatal("accepted duplicate configuration")
	}
}
