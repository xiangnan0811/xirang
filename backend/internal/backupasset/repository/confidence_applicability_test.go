package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

func TestConfidenceManagedRsyncPointApplicable(t *testing.T) {
	fixture := newRsyncPublicationFixture(t)
	lineage, err := backupasset.EncodePublicationLineage(backupasset.PublicationLineageV1{
		Version: 1, TaskRepositoryLinkID: fixture.link.ID, TaskID: fixture.task.ID, TaskRunID: fixture.taskRun.ID,
		Trigger: "manual", PublicationMode: fixture.link.PublicationMode, PointCodecVersion: 1,
		StartedAt: fixture.now.Add(-time.Second), PreparedAt: fixture.now, PointDeadlineAt: fixture.now.Add(time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	proof, err := backupasset.EncodePublicationConsistency(backupasset.PublicationConsistencyV1{
		Version: 1, Provider: backupasset.ProviderRsync, RepositoryIdentityDigest: fixture.binding.ManagedRootIdentityDigest,
		ProviderCommitDigest: strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	point := model.RecoveryPoint{RepositoryID: fixture.repository.ID, ProducingTaskID: &fixture.task.ID, ProducingTaskRunID: &fixture.taskRun.ID, LineageJSON: lineage, ConsistencyJSON: proof}
	check := func(want bool) {
		t.Helper()
		binding, ok, err := LoadConfidenceManagedRsyncBinding(context.Background(), fixture.db, fixture.task.ID)
		got := ok && binding.Applicable(point)
		if err != nil || got != want {
			t.Fatalf("applicable=%v want=%v err=%v", got, want, err)
		}
	}
	check(true)
	point.ConsistencyJSON = strings.Replace(proof, fixture.binding.ManagedRootIdentityDigest, strings.Repeat("d", 64), 1)
	check(false)
	point.ConsistencyJSON = proof
	if err := fixture.db.Model(&model.RepositoryAccessBinding{}).Where("repository_id = ?", fixture.repository.ID).Update("revoked_at", fixture.now).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
}
