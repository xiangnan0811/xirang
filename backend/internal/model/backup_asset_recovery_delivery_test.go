package model

import (
	"encoding/json"
	"testing"
	"time"
)

func TestRecoveryDeliveryJSONIsPrivate(t *testing.T) {
	now := time.Now().UTC()
	delivery := BackupAssetRecoveryDelivery{
		JobID: "job", IntentDigest: "intent", EncryptedDestination: "private/path",
		RequesterID: 1, StartIdempotencyKeyDigest: "key", StartIntentDigest: "start intent",
		StartProofDigest: "start proof", StartSessionDigest: "session",
		LaunchManifestDigest: "launch", Phase: "failed", PublicationEvidenceDigest: "proof",
		PublishedAt: &now, EncryptedExecutionReceipts: "private receipt", FailureCode: "private failure",
		Revision: 2, CreatedAt: now, UpdatedAt: now,
	}
	encoded, err := json.Marshal(delivery)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != "{}" {
		t.Fatalf("delivery leaked private fields: %s", encoded)
	}
}
