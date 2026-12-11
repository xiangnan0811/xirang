package runtime

import (
	"path/filepath"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/settings"
)

func TestProcessingRetryScheduleReadsLiveSettings(t *testing.T) {
	db := openProcessingRuntimeTestDB(t)
	processingRuntimeFoundation(t, db, filepath.Join(t.TempDir(), "derived"), true, true)
	settingsService := settings.NewService(db)
	runtime := &managedProcessingRuntime{foundation: backupasset.NewFoundationService(settingsService)}
	for _, setting := range []struct{ key, value string }{
		{"backup_assets.processing_retry_base", "2s"},
		{"backup_assets.processing_retry_max_delay", "2s"},
	} {
		if err := settingsService.Update(setting.key, setting.value); err != nil {
			t.Fatal(err)
		}
	}
	base, max, err := runtime.processingRetrySchedule()
	if err != nil || base != 2*time.Second || max != 2*time.Second {
		t.Fatalf("initial schedule: %s %s %v", base, max, err)
	}
	for _, setting := range []struct{ key, value string }{
		{"backup_assets.processing_retry_max_delay", "4s"},
		{"backup_assets.processing_retry_base", "3s"},
	} {
		if err := settingsService.Update(setting.key, setting.value); err != nil {
			t.Fatal(err)
		}
	}
	base, max, err = runtime.processingRetrySchedule()
	if err != nil || base != 3*time.Second || max != 4*time.Second {
		t.Fatalf("updated schedule: %s %s %v", base, max, err)
	}
}
