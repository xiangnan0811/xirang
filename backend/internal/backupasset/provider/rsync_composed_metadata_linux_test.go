//go:build linux

package provider

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/fileaccess"

	"golang.org/x/sys/unix"
)

func TestAuthenticatedComposedMetadataRejectsFIFOWithinDeadline(t *testing.T) {
	for _, test := range []struct {
		name string
		path func(string) string
		want error
	}{
		{"manifest", func(point string) string { return filepath.Join(point, "manifest.jsonl") }, errRsyncManagedTreeUnsafe},
		{"inventory", func(point string) string { return filepath.Join(point, "tree", backupsource.InventoryPath) }, fileaccess.ErrNotRegular},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPublishedRsyncTreeReconcileFixture(t)
			inventory := []byte(`{"sources":[]}`)
			if err := os.WriteFile(filepath.Join(fixture.input.Source.LocalPath, backupsource.InventoryPath), inventory, 0o600); err != nil {
				t.Fatal(err)
			}
			fixture.attempt.RecoveryPointID = strings.Repeat("8", 32)
			fixture.attempt.AttemptID = strings.Repeat("9", 32)
			fixture.attempt.FinalComponent = fixture.attempt.RecoveryPointID
			fixture.attempt.StagingComponent = fixture.attempt.RecoveryPointID + "." + fixture.attempt.AttemptID
			fixture.commit = runRsyncTreePublicationForTest(t, fixture.strategy, fixture.attempt, fixture.input)
			request := rsyncCommittedPointRequestForTest(fixture)
			request.ManifestLimits.Timeout = 5 * time.Second
			_, body, err := AuthenticatedComposedManifestMetadata(context.Background(), request)
			if err != nil || !bytes.Equal(body, inventory) {
				t.Fatalf("valid metadata body=%q error=%v", body, err)
			}
			point := filepath.Join(fixture.root, "points", fixture.attempt.FinalComponent)
			fifo := test.path(point)
			if err := os.WriteFile(fifo, []byte("tampered"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := AuthenticatedComposedManifestMetadata(context.Background(), request); !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("tampered metadata error=%v, want conflict", err)
			}
			if err := os.Remove(fifo); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(fifo, 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), request.ManifestLimits.Timeout)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, _, err := AuthenticatedComposedManifestMetadata(ctx, request)
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, test.want) {
					t.Fatalf("FIFO metadata error=%v, want %v", err, test.want)
				}
			case <-time.After(2 * time.Second):
				// Release a regressed blocking FIFO open before failing the test.
				fd, err := unix.Open(fifo, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
				if err == nil {
					defer func() { _ = unix.Close(fd) }()
					select {
					case <-done:
					case <-time.After(time.Second):
					}
				}
				cancel()
				t.Fatal("FIFO metadata read blocked before the read deadline")
			}
		})
	}
}

func TestAuthenticatedComposedManifestRequestAndLimits(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	inventory := []byte(`{"sources":[]}`)
	if err := os.WriteFile(filepath.Join(fixture.input.Source.LocalPath, backupsource.InventoryPath), inventory, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.attempt.RecoveryPointID = strings.Repeat("8", 32)
	fixture.attempt.AttemptID = strings.Repeat("9", 32)
	fixture.attempt.FinalComponent = fixture.attempt.RecoveryPointID
	fixture.attempt.StagingComponent = fixture.attempt.RecoveryPointID + "." + fixture.attempt.AttemptID
	fixture.commit = runRsyncTreePublicationForTest(t, fixture.strategy, fixture.attempt, fixture.input)
	request := rsyncCommittedPointRequestForTest(fixture)
	entries, body, err := AuthenticatedComposedManifest(context.Background(), request)
	if err != nil || !bytes.Equal(body, inventory) || len(entries) != 2 {
		t.Fatalf("authenticated manifest entries=%d body=%q error=%v", len(entries), body, err)
	}
	invalid := request
	invalid.MarkerKey = nil
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := AuthenticatedComposedManifest(canceled, invalid); !errors.Is(err, backupasset.ErrInvalidState) {
		t.Fatalf("invalid request error=%v, want invalid state", err)
	}
	if _, _, err := AuthenticatedComposedManifest(canceled, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request error=%v, want context canceled", err)
	}
	limited := request
	limited.ManifestLimits.MaxEntries = 1
	if _, _, err := AuthenticatedComposedManifest(context.Background(), limited); err == nil {
		t.Fatal("accepted manifest exceeding entry limit")
	}
}
