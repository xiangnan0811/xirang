package recovery

import (
	"context"
	"errors"
	"strings"
	"testing"

	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
)

func TestComposeAuthorizationIsBoundAndPersistsManagement(t *testing.T) {
	fixture, request := guidedStartFixture(t)
	ctx := context.Background()
	engineIntent, err := fixture.service.GuidedStartIntentDigest(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Management = "engine"
	explicitEngine, err := fixture.service.GuidedStartIntentDigest(ctx, request)
	if err != nil || explicitEngine != engineIntent {
		t.Fatal("explicit engine changed the legacy intent")
	}
	request.Management = "compose"
	intent, err := fixture.service.GuidedStartIntentDigest(ctx, request)
	if err != nil || intent == engineIntent {
		t.Fatal("compose was not bound to the intent")
	}
	changed := request
	changed.LaunchManifestDigest = strings.Repeat("7", 64)
	for _, mode := range []string{"engine", "compose"} {
		changed.Management = mode
		changedIntent, err := fixture.service.GuidedStartIntentDigest(ctx, changed)
		if err != nil || changedIntent == engineIntent || changedIntent == intent {
			t.Fatalf("%s accepted changed managed inputs with existing authorization", mode)
		}
	}
	var user model.User
	if err := fixture.db.Where("id = ?", request.RequesterID).Take(&user).Error; err != nil {
		t.Fatal(err)
	}
	request.Proof, _, err = request.JWTManager.GenerateBoundStepUpToken(user, request.Session.JTI, intent)
	if err != nil {
		t.Fatal(err)
	}
	changed.Proof = request.Proof
	if _, err := fixture.service.StartGuidedRecovery(ctx, changed); err == nil {
		t.Fatal("authorization survived managed manifest drift")
	}
	result, err := fixture.service.StartGuidedRecovery(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	var delivery model.BackupAssetRecoveryDelivery
	if err := fixture.db.Where("job_id = ?", result.JobID).Take(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	receipts, err := readGuidedReceipts(delivery)
	if err != nil || receipts.Management != "compose" {
		t.Fatal("compose management was not retained")
	}
	var raw struct{ EncryptedExecutionReceipts string }
	if err := fixture.db.Table(delivery.TableName()).Select("encrypted_execution_receipts").Where("job_id = ?", result.JobID).Take(&raw).Error; err != nil {
		t.Fatal(err)
	}
	if !secure.IsEncrypted(raw.EncryptedExecutionReceipts) {
		t.Fatal("management receipt was not encrypted")
	}
	lookup := request
	lookup.LaunchManifestDigest = ""
	if got, found, err := fixture.service.LookupGuidedStartReplay(ctx, lookup, true); err != nil || !found || !got.Replay {
		t.Fatal("compose replay was not retained")
	}
	lookup.Management = "engine"
	if _, found, err := fixture.service.LookupGuidedStartReplay(ctx, lookup, true); !found || !errors.Is(err, ErrAuthorizationIdempotencyConflict) {
		t.Fatal("changed management replay was accepted")
	}
}
