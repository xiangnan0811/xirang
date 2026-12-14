package runtime

import (
	"time"

	"xirang/backend/internal/backupasset/processing/capabilities"
)

// BundledDefinitionsStatus is the administrator-facing, non-sensitive view of
// the confirmed built-in daily database and its update schedule.
type BundledDefinitionsStatus struct {
	State            string     `json:"state"`
	DailyVersion     int64      `json:"daily_version,omitempty"`
	BuiltAt          *time.Time `json:"built_at,omitempty"`
	CheckedAt        *time.Time `json:"checked_at,omitempty"`
	NextCheck        *time.Time `json:"next_check,omitempty"`
	LastUpdateFailed bool       `json:"last_update_failed"`
}

func (runtime *managedProcessingRuntime) bundledDefinitionsStatus() *BundledDefinitionsStatus {
	status, err := capabilities.ReadDefinitionStatus()
	now := time.Now().UTC()
	if runtime.now != nil {
		now = runtime.now().UTC()
	}
	fingerprint := ""
	if snapshot, ok := runtime.bundledMalwareIdentity(); ok {
		fingerprint = snapshot.set.Fingerprint
	}
	return projectBundledDefinitionsStatus(status, err, now, fingerprint)
}

func projectBundledDefinitionsStatus(status capabilities.DefinitionStatus, readErr error, now time.Time, registeredFingerprint string) *BundledDefinitionsStatus {
	result := &BundledDefinitionsStatus{State: "unavailable"}
	if readErr != nil {
		return result
	}
	result.LastUpdateFailed = status.Failure != ""
	if !status.CheckedAt.IsZero() {
		checkedAt := status.CheckedAt.UTC()
		result.CheckedAt = &checkedAt
	}
	if !status.NextCheck.IsZero() {
		nextCheck := status.NextCheck.UTC()
		result.NextCheck = &nextCheck
	}
	active := status.Active
	if status.ActiveInvalid || active.Fingerprint == "" || active.DailyVersion <= 0 || active.BuiltAt.IsZero() || active.BuiltAt.After(now) {
		return result
	}
	// A persisted active generation can predate this process. Never report a
	// fresh generation as active until its matching handshake has completed.
	if active.Fresh(now) && registeredFingerprint != active.Fingerprint {
		return result
	}
	builtAt := active.BuiltAt.UTC()
	result.DailyVersion = active.DailyVersion
	result.BuiltAt = &builtAt
	switch {
	case !active.Fresh(now):
		result.State = "expired"
	case !now.Before(active.BuiltAt.Add(5 * 24 * time.Hour)):
		result.State = "expiring"
	case status.Candidate.Fingerprint != "" && status.Candidate.Fingerprint != active.Fingerprint:
		result.State = "updating"
	default:
		result.State = "current"
	}
	return result
}
