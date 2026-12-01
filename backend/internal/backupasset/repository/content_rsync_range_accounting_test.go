package repository

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/model"
)

// The Processing attempt broker closes the source before settling its grant.
// Exercise that path against a real committed tree and Catalog projection.
func TestManagedRsyncRangeAttemptReportsBytesAfterClose(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("strict local provider access is Linux-only")
	}
	ctx := context.Background()
	fixture := newManagedRsyncCatalogFixture(t)
	if _, err := fixture.keyring.Ensure(ctx, backupasset.KeyDomainEntryIdentity); err != nil {
		t.Fatal(err)
	}
	indexer, err := catalog.NewIndexer(catalog.IndexerDependencies{
		DB: fixture.db, Factory: fixture.factory, Lease: fixture.lease, IdentityKeys: fixture.keyring,
		Now:    func() time.Time { return fixture.now },
		Config: catalog.IndexerConfig{BatchSize: 100, BuildTimeout: time.Minute, MaxEntries: 100, HeartbeatInterval: time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	generation, err := indexer.Build(ctx, catalog.BuildRequest{RepositoryID: fixture.repository.ID, RecoveryPointID: fixture.point.ID})
	if err != nil {
		t.Fatal(err)
	}
	var entry model.CatalogEntry
	if err := fixture.db.Where("generation_id = ?", generation.ID).First(&entry).Error; err != nil {
		t.Fatal(err)
	}
	service := fixture.factory.(*Service)
	ref := backupasset.AssetRef{RecoveryPointID: fixture.point.ID, EntryID: entry.EntryID}
	request := content.SourceRequest{
		Ref: ref, CatalogGenerationID: generation.ID, ExpectedSource: fixture.point.SourceFingerprint,
		ExpectedEntry: entry.Fingerprint, Mode: content.SourceModeRange, MaxBytes: 7,
		Range: &content.ResolvedRange{Offset: 8, Length: 7},
	}
	source, err := service.OpenContentSource(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	reader := source.Reader()
	payload, readErr := io.ReadAll(reader)
	closeErr := source.Close()
	if readErr != nil || closeErr != nil || string(payload) != "Catalog" || reader.ProviderBytes() != 7 {
		t.Fatalf("range=%q read=%v close=%v provider bytes=%d", payload, readErr, closeErr, reader.ProviderBytes())
	}
	partial, err := service.OpenContentSource(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	partialReader := partial.Reader()
	buffer := make([]byte, 3)
	_, readErr = io.ReadFull(partialReader, buffer)
	closeErr = partial.Close()
	if readErr != nil || closeErr != nil || string(buffer) != "Cat" || partialReader.ProviderBytes() != 3 {
		t.Fatalf("partial range=%q read=%v close=%v provider bytes=%d", buffer, readErr, closeErr, partialReader.ProviderBytes())
	}

	budget := &rsyncRangeAttemptBudget{}
	broker, err := content.NewAttemptBroker(service, budget, func() time.Time { return fixture.now })
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := broker.OpenSession(ctx, content.AttemptSourceBinding{
		SessionID: strings.Repeat("a", 32), Ref: ref, CatalogGenerationID: generation.ID,
		SourceFingerprint: fixture.point.SourceFingerprint, EntryFingerprint: entry.Fingerprint,
		AllowedModes:      []content.SourceMode{content.SourceModeStat, content.SourceModeRange},
		Limits:            content.AttemptReadLimits{MaxBytesPerRequest: 16, MaxCumulativeBytes: 32, MaxRequests: 4, MaxInFlight: 1},
		AbsoluteExpiresAt: fixture.now.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	read, err := session.OpenRange(ctx, 8, 7)
	if err != nil {
		t.Fatal(err)
	}
	payload, readErr = io.ReadAll(read)
	closeErr = read.Close()
	if readErr != nil || closeErr != nil || string(payload) != "Catalog" {
		t.Fatalf("attempt range=%q read=%v close=%v", payload, readErr, closeErr)
	}
	if len(budget.results) != 2 || budget.results[1].ReservedBytes != 7 || budget.results[1].ProviderBytes != 7 ||
		!budget.results[1].EvidenceKnown || !budget.results[1].Succeeded {
		t.Fatalf("range grant finalization=%+v", budget.results)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
}

type rsyncRangeAttemptBudget struct {
	requests int
	results  []content.AttemptReadFinalization
}

func (budget *rsyncRangeAttemptBudget) ReserveAttemptRead(_ context.Context, intent content.AttemptReadIntent) (content.AttemptReadReservation, error) {
	budget.requests++
	return content.AttemptReadReservation{ID: fmt.Sprintf("%032x", budget.requests), ReservedBytes: intent.Bytes}, nil
}

func (budget *rsyncRangeAttemptBudget) FinalizeAttemptRead(_ context.Context, result content.AttemptReadFinalization) error {
	budget.results = append(budget.results, result)
	return nil
}
