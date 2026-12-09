//go:build linux

package api

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/processing"
)

func TestBundledWorkerRootSupervisorEndToEnd(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root is required to create the production supervisor channel")
	}
	core, worker, err := processing.NewBundledWorkerSocketpair()
	if err != nil {
		t.Fatal(err)
	}
	service := &workerProtocolAPIFake{pullResult: processing.WorkerJobEnvelope{
		SchemaVersion: 1, ProtocolVersion: processing.WorkerProtocolVersion,
		JobID: strings.Repeat("1", 32), AttemptID: strings.Repeat("2", 32),
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- ServeBundledWorker(ctx, service, WorkerRouterConfig{JSONMaxBytes: 65536, ArtifactMaxBytes: 1024}, core, BundledWorkerSessionHooks{})
	}()
	client, err := processing.NewBundledWorkerClient(processing.WorkerClientConfig{RequestTimeout: time.Second}, worker)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	job, err := client.Pull(ctx, processing.WorkerPullRequest{
		SchemaVersion: 1, WorkerID: strings.Repeat("b", 32), InstanceID: strings.Repeat("c", 32),
	})
	if err != nil || job.JobID != strings.Repeat("1", 32) || service.identity.Kind != processing.WorkerTransportLocal || service.identity.PeerUID != 0 {
		t.Fatalf("pull=%+v identity=%+v err=%v", job, service.identity, err)
	}
	client.CloseIdleConnections()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("server remained active after Worker closed the channel")
	}
}
