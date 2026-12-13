package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGuidedObservationDoesNotPublishLateSuccess(t *testing.T) {
	id := strings.Repeat("a", 32)
	for _, path := range []string{"/api/v1/recovery-jobs/" + id + "/recheck", "/api/v1/recovery-plans/" + id + "/launch-preview"} {
		t.Run(path, func(t *testing.T) {
			service := &guidedDeadlineService{guidedHandlerFake: &guidedHandlerFake{}, run: func(ctx context.Context) error {
				<-ctx.Done()
				return nil
			}}
			server := httptest.NewServer(guidedDeadlineRouter(service, 30*time.Millisecond, time.Second, nil))
			defer server.Close()
			response, err := server.Client().Do(guidedDeadlineRequest(context.Background(), server.URL, path))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			var envelope Response
			if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil || response.StatusCode != http.StatusServiceUnavailable || envelope.Code != http.StatusServiceUnavailable {
				t.Fatalf("status=%d response=%+v err=%v", response.StatusCode, envelope, err)
			}
		})
	}
}
