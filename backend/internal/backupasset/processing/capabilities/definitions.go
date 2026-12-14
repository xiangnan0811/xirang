package capabilities

import "time"

// DefinitionSet identifies the exact immutable database generation.
type DefinitionSet struct {
	Fingerprint  string    `json:"fingerprint"`
	DailyVersion int64     `json:"daily_version"`
	BuiltAt      time.Time `json:"built_at"`
}

// Fresh uses the signed daily database build time, never a download timestamp.
func (s DefinitionSet) Fresh(now time.Time) bool {
	return lowerHexToolchain(s.Fingerprint, 64) && s.DailyVersion > 0 && !s.BuiltAt.IsZero() && !now.Before(s.BuiltAt) && now.Sub(s.BuiltAt) < 7*24*time.Hour
}

type DefinitionStatus struct {
	Active        DefinitionSet `json:"active"`
	Previous      DefinitionSet `json:"previous"`
	Candidate     DefinitionSet `json:"candidate"`
	ActiveInvalid bool          `json:"active_invalid"`
	CheckedAt     time.Time     `json:"checked_at"`
	NextCheck     time.Time     `json:"next_check"`
	Failure       string        `json:"failure"`
}

func (s DefinitionStatus) Desired() DefinitionSet {
	if s.Candidate.Fingerprint != "" {
		return s.Candidate
	}
	return s.Active
}
