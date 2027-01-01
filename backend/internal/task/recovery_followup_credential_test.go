package task

import (
	"errors"
	"testing"
	"xirang/backend/internal/model"
	"xirang/backend/internal/task/executor"
)

func TestRecoveryFollowupCredentialRebinding(t *testing.T) {
	db := openManagerTestDB(t)
	ctx := t.Context()
	m := &Manager{db: db}
	if err := db.AutoMigrate(&model.AppCredential{}); err != nil {
		t.Fatal(err)
	}
	cred := model.AppCredential{Name: "fixture", Type: "docker-postgres", Config: `{"container_name":"verified-instance","user":"app"}`}
	if err := db.Create(&cred).Error; err != nil {
		t.Fatal(err)
	}
	snap := followupEvidence{Application: executor.RecoverySourceEvidence{JobID: "job", PGCredentials: map[uint]string{cred.ID: "verified-instance"}}, Config: `{"version":2,"sources":[{"id":"pg","kind":"postgres","database":"orders","node_id":1,"output":"orders.dump","credential_id":1}]}`}
	loader := m.recoveryCredentialLoader(snap.Application)
	check := func(ok bool) {
		t.Helper()
		if (verifyRecoveryCredentials(ctx, db, snap) == nil) != ok {
			t.Fatal("unexpected pre/post-capture credential status")
		}
		v, err := loader(ctx, cred.ID)
		if ok && (err != nil || v.ID != cred.ID) || !ok && (!errors.Is(err, ErrFollowupScope) || v.ID != 0) {
			t.Fatal("incorrect actual capture credential", err)
		}
	}
	update := func(kind, config string) {
		t.Helper()
		cred.Type = kind
		cred.Config = config
		if err := db.Save(&cred).Error; err != nil {
			t.Fatal(err)
		}
	}
	check(true)
	update("docker-postgres", `{"container_name":"other-instance","user":"app"}`)
	check(false)
	update("postgres", `{"host":"network.invalid","database":"orders"}`)
	check(false)
	update("docker-postgres", `{"container_name":"verified-instance","user":"app","password":"rotated-fixture"}`)
	check(true)
	if _, err := m.recoveryCredentialLoader(executor.RecoverySourceEvidence{})(ctx, cred.ID); err != nil {
		t.Fatal(err)
	}
}
