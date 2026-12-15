package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverytarget"
)

type guidedTestHelper struct {
	requests    []recoverytarget.Request
	invalidated bool
	run         func(context.Context, recoverytarget.Request) (recoverytarget.Response, error)
	closed      bool
}

func (helper *guidedTestHelper) Run(ctx context.Context, _ recoveryhelpertransport.Frame, req recoverytarget.Request, beforeStart func(context.Context) error) ([]byte, error) {
	if err := beforeStart(ctx); err != nil {
		return nil, recoveryhelpertransport.ErrNotStarted
	}
	helper.requests = append(helper.requests, req)
	response, err := helper.run(ctx, req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(response)
}
func (helper *guidedTestHelper) Invalidate()           { helper.invalidated = true }
func (helper *guidedTestHelper) Close(context.Context) { helper.closed = true }

func guidedTestValues() (GuidedDeliveryRequest, GuidedDeliveryPermit, GuidedDeliveryInspection, GuidedPayloadReceipt, []recoverytarget.Item) {
	digest := strings.Repeat("a", 64)
	request := GuidedDeliveryRequest{JobID: strings.Repeat("1", 32), RootLocator: "/srv/restore", Parent: "projects", Name: "example", LaunchManifestDigest: digest, IntentDigest: digest}
	permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error { return nil }}
	ids := recoverytarget.IdentitySet{Root: recoverytarget.Identity{Device: 1, Inode: 2, MountID: 3}, Parent: recoverytarget.Identity{Device: 1, Inode: 4, MountID: 3}}
	inspection := GuidedDeliveryInspection{Identity: ids, AvailableBytes: 999}
	payload := GuidedPayloadReceipt{Identity: recoverytarget.Identity{Device: 1, Inode: 5, MountID: 3}, MarkerSHA256: digest}
	items := []recoverytarget.Item{{Path: "", Type: "directory"}, {Path: "compose.yml", Type: "regular", Size: 4, SHA256: digest}}
	return request, permit, inspection, payload, items
}
func guidedTestTransport(helper *guidedTestHelper) *guidedTransport {
	return &guidedTransport{open: func(context.Context, GuidedDeliveryPermit, GuidedDeliveryRequest, recoveryhelpertransport.Frame, string) (guidedHelper, error) {
		return helper, nil
	}}
}
func guidedTestResponse(outcome recoverytarget.Outcome) recoverytarget.Response {
	return recoverytarget.Response{Version: recoverytarget.SchemaVersion, Outcome: outcome}
}

func TestGuidedTransportFramesAndReceipts(t *testing.T) {
	request, permit, inspection, payload, items := guidedTestValues()
	helper := &guidedTestHelper{}
	helper.run = func(_ context.Context, req recoverytarget.Request) (recoverytarget.Response, error) {
		switch req.Operation {
		case "inspect":
			response := guidedTestResponse(recoverytarget.Ready)
			response.Identity, response.AvailableBytes = &inspection.Identity, &inspection.AvailableBytes
			return response, nil
		case "prepare":
			if req.Expected == nil || *req.Expected != inspection.Identity || req.ExpectedWorkspaceMarkerSHA256 != payload.MarkerSHA256 || req.ExpectedPayloadIdentity == nil || *req.ExpectedPayloadIdentity != payload.Identity {
				t.Fatal("prepare lost its authenticated binding")
			}
			response := guidedTestResponse(recoverytarget.Prepared)
			response.PayloadIdentity = &payload.Identity
			return response, nil
		case "publish":
			if req.ExpectedPayloadIdentity == nil || *req.ExpectedPayloadIdentity != payload.Identity || req.ExpectedWorkspaceMarkerSHA256 != payload.MarkerSHA256 || !reflect.DeepEqual(req.Items, items) {
				t.Fatal("publication lost its prepared identity or inventory")
			}
			response := guidedTestResponse(recoverytarget.Published)
			response.PublishedIdentity, response.ItemCount, response.LogicalBytes = &payload.Identity, 2, 4
			return response, nil
		default:
			t.Fatal("unexpected operation")
			return recoverytarget.Response{}, nil
		}
	}
	transport := guidedTestTransport(helper)
	observed, err := transport.Inspect(context.Background(), permit, request)
	if err != nil || observed != inspection {
		t.Fatalf("inspect: %v", err)
	}
	prepared, err := transport.Prepare(context.Background(), permit, request, observed, payload.MarkerSHA256, &payload)
	if err != nil || prepared != payload {
		t.Fatalf("prepare: %v", err)
	}
	published, err := transport.Publish(context.Background(), permit, request, observed, prepared, items)
	if err != nil || published.Identity != payload.Identity || published.ItemCount != 2 || published.LogicalBytes != 4 {
		t.Fatalf("publish: %v", err)
	}
	if !helper.closed {
		t.Fatal("helper was not closed")
	}
}

func TestGuidedTransportBindsDirectIdentity(t *testing.T) {
	request, _, inspection, _, _ := guidedTestValues()
	request.Direct, request.Parent = true, ""
	request.ExpectedParent = inspection.Identity.Root
	inspection.Identity.Parent = request.ExpectedParent
	permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error { return nil }}
	helper := &guidedTestHelper{}
	helper.run = func(_ context.Context, req recoverytarget.Request) (recoverytarget.Response, error) {
		if req.DirectParent == nil || *req.DirectParent != request.ExpectedParent {
			t.Fatal("direct identity omitted from helper request")
		}
		response := guidedTestResponse(recoverytarget.Ready)
		response.Identity, response.AvailableBytes = &inspection.Identity, &inspection.AvailableBytes
		return response, nil
	}
	transport := guidedTestTransport(helper)
	if _, err := transport.Inspect(context.Background(), permit, request); err != nil {
		t.Fatalf("direct inspect: %v", err)
	}
	inspection.Identity.Parent.Inode++
	if _, err := transport.Inspect(context.Background(), permit, request); !errors.Is(err, ErrGuidedDeliveryUnknown) {
		t.Fatalf("accepted mismatched parent identity: %v", err)
	}
	request.Direct = false
	if wire := guidedFrame(request, "inspect"); wire.DirectParent != nil {
		t.Fatal("registered request acquired direct binding")
	}
}

func TestGuidedTransportLaunchReceiptsAndOrdering(t *testing.T) {
	request, permit, inspection, payload, items := guidedTestValues()
	publication := GuidedPublicationReceipt{Identity: payload.Identity, ItemCount: 2, LogicalBytes: 4}
	image := "sha256:" + strings.Repeat("a", 64)
	network, first, second := strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)
	binds := map[string][]recoverytarget.Identity{"alpha": {{Device: 1, Inode: 5, MountID: 3}}, "beta": {}}
	var events []string
	helper := &guidedTestHelper{run: func(_ context.Context, req recoverytarget.Request) (recoverytarget.Response, error) {
		if req.Expected == nil || *req.Expected != inspection.Identity || req.ExpectedPublishedIdentity == nil || *req.ExpectedPublishedIdentity != payload.Identity || req.Launch.ManifestSHA256 != request.LaunchManifestDigest {
			t.Fatal("launch binding changed")
		}
		if req.Launch.Action == "recheck" {
			if req.Operation != "recheck" || req.Items != nil {
				t.Fatal("recheck included inventory")
			}
		} else if req.Operation != "launch" || !reflect.DeepEqual(req.Items, items) {
			t.Fatal("launch inventory binding changed")
		}
		command := req.Launch
		events = append(events, "run:"+command.Action+":"+command.Service)
		result := &recoverytarget.LaunchResult{Status: recoverydocker.OK}
		switch command.Action {
		case "describe":
			result.Services = []string{"alpha", "beta"}
		case "resolve_image":
			result.ObjectID = image
		case "create_network":
			result.ObjectID = network
		case "create_container":
			if command.ImageID != image || command.NetworkID != network {
				t.Fatal("creation used unrecorded dependencies")
			}
			identities := binds[command.Service]
			result.BindIdentities = &identities
			result.ObjectID = first
			if command.Service == "beta" {
				result.ObjectID = second
			}
		case "start":
			if command.BindIdentities == nil || !reflect.DeepEqual(*command.BindIdentities, binds[command.Service]) {
				t.Fatal("start lost its recorded bind identities")
			}
			result.Status, result.ObjectID = recoverydocker.Running, command.ContainerID
		case "recheck":
			if command.ImageID != image || command.NetworkID != network {
				t.Fatal("check used unrecorded dependencies")
			}
			result.Status, result.ObjectID, result.Ready = recoverydocker.Running, command.ContainerID, true
		default:
			t.Fatal("unexpected action")
		}
		response := guidedTestResponse(recoverytarget.Ready)
		response.Launch = result
		return response, nil
	}}
	var pending *GuidedLaunchEffect
	ids := map[string]bool{}
	callbacks := GuidedLaunchCallbacks{
		BeginEffect: func(_ context.Context, e GuidedLaunchEffect) error {
			if pending != nil || ids[e.EffectID] {
				t.Fatal("effect started before receipt or reused lane")
			}
			switch e.Kind {
			case GuidedLaunchCreateContainer:
				if e.ImageID != image || e.NetworkID != network || e.ContainerID != "" {
					t.Fatal("container effect lost recorded dependencies")
				}
			case GuidedLaunchStart:
				id := first
				if e.Service == "beta" {
					id = second
				}
				if e.ContainerID != id || e.ImageID != "" || e.NetworkID != "" {
					t.Fatal("start effect lost its recorded container")
				}
				if !reflect.DeepEqual(e.BindIdentities, binds[e.Service]) {
					t.Fatal("start effect lost bind identities")
				}
			default:
				if e.ImageID != "" || e.NetworkID != "" || e.ContainerID != "" {
					t.Fatal("unexpected effect dependency")
				}
			}
			ids[e.EffectID] = true
			pending = &e
			events = append(events, "begin:"+string(e.Kind)+":"+e.Service)
			return nil
		},
		RecordReceipt: func(_ context.Context, r GuidedLaunchEffectReceipt) error {
			if pending == nil || !reflect.DeepEqual(*pending, r.Effect) || r.ResourceID == "" {
				t.Fatal("invalid receipt")
			}
			if r.Effect.Kind == GuidedLaunchCreateContainer && !reflect.DeepEqual(r.BindIdentities, binds[r.Effect.Service]) {
				t.Fatal("create receipt lost bind identities")
			}
			pending = nil
			events = append(events, "receipt:"+string(r.Effect.Kind)+":"+r.Effect.Service)
			return nil
		},
		BeginChecking: func(context.Context) (time.Time, error) {
			if pending != nil {
				t.Fatal("checking before receipt")
			}
			events = append(events, "checking")
			return time.Now().Add(guidedReadinessTimeout), nil
		},
		CompleteReady: func(_ context.Context, outcome GuidedLaunchOutcome) error {
			if helper.closed || len(outcome.Services) != 2 || !outcome.Services[0].Ready || !outcome.Services[1].Ready {
				t.Fatal("ready was not committed before helper close")
			}
			events = append(events, "complete")
			return nil
		},
	}
	outcome, err := guidedTestTransport(helper).Launch(context.Background(), permit, request, inspection, publication, items, callbacks)
	if err != nil || len(outcome.Services) != 2 || outcome.Services[0].ContainerID != first || outcome.Services[1].ContainerID != second {
		t.Fatalf("launch: %v", err)
	}
	want := []string{"run:describe:", "begin:resolve_image:alpha", "run:resolve_image:alpha", "receipt:resolve_image:alpha", "begin:resolve_image:beta", "run:resolve_image:beta", "receipt:resolve_image:beta", "begin:create_network:network", "run:create_network:", "receipt:create_network:network", "begin:create_container:alpha", "run:create_container:alpha", "receipt:create_container:alpha", "begin:create_container:beta", "run:create_container:beta", "receipt:create_container:beta", "begin:start:alpha", "run:start:alpha", "receipt:start:alpha", "begin:start:beta", "run:start:beta", "receipt:start:beta", "checking", "run:recheck:alpha", "run:recheck:beta", "complete"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("unexpected order: %v", events)
	}
}

func TestGuidedTransportStopsAfterReceiptFailure(t *testing.T) {
	request, permit, inspection, payload, items := guidedTestValues()
	publication := GuidedPublicationReceipt{Identity: payload.Identity, ItemCount: 2, LogicalBytes: 4}
	helper := &guidedTestHelper{run: func(_ context.Context, req recoverytarget.Request) (recoverytarget.Response, error) {
		response := guidedTestResponse(recoverytarget.Ready)
		response.Launch = &recoverytarget.LaunchResult{Status: recoverydocker.OK}
		if req.Launch.Action == "describe" {
			response.Launch.Services = []string{"alpha"}
		} else {
			response.Launch.ObjectID = "sha256:" + strings.Repeat("a", 64)
		}
		return response, nil
	}}
	callbacks := GuidedLaunchCallbacks{
		BeginEffect:   func(context.Context, GuidedLaunchEffect) error { return nil },
		RecordReceipt: func(context.Context, GuidedLaunchEffectReceipt) error { return errors.New("storage failed") },
		BeginChecking: func(context.Context) (time.Time, error) {
			t.Fatal("checking after failed receipt")
			return time.Time{}, nil
		},
	}
	_, err := guidedTestTransport(helper).Launch(context.Background(), permit, request, inspection, publication, items, callbacks)
	if !errors.Is(err, ErrGuidedDeliveryUnknown) || len(helper.requests) != 2 || !helper.invalidated || !helper.closed {
		t.Fatalf("receipt failure did not stop launch: %v", err)
	}
}

func TestGuidedTransportAmbiguityAndPermit(t *testing.T) {
	request, permit, inspection, payload, items := guidedTestValues()
	for _, tc := range []struct {
		name    string
		result  error
		unknown bool
	}{
		{"not_started", recoveryhelpertransport.ErrNotStarted, false},
		{"lost_response", recoveryhelpertransport.ErrUnknown, true},
		{"canceled", context.Canceled, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helper := &guidedTestHelper{run: func(context.Context, recoverytarget.Request) (recoverytarget.Response, error) {
				return recoverytarget.Response{}, tc.result
			}}
			_, err := guidedTestTransport(helper).Publish(context.Background(), permit, request, inspection, payload, items)
			if errors.Is(err, ErrGuidedDeliveryUnknown) != tc.unknown {
				t.Fatalf("unexpected classification: %v", err)
			}
			if helper.invalidated != tc.unknown || !helper.closed {
				t.Fatal("incorrect helper cleanup after uncertain result")
			}
		})
	}
	t.Run("mismatched publication receipt", func(t *testing.T) {
		helper := &guidedTestHelper{run: func(context.Context, recoverytarget.Request) (recoverytarget.Response, error) {
			response := guidedTestResponse(recoverytarget.Published)
			wrong := payload.Identity
			wrong.Inode++
			response.PublishedIdentity, response.ItemCount, response.LogicalBytes = &wrong, 2, 4
			return response, nil
		}}
		_, err := guidedTestTransport(helper).Publish(context.Background(), permit, request, inspection, payload, items)
		if !errors.Is(err, ErrGuidedDeliveryUnknown) || !helper.invalidated || !helper.closed {
			t.Fatalf("incorrect receipt classification: %v", err)
		}
	})
	t.Run("cancellation during dispatch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		helper := &guidedTestHelper{run: func(ctx context.Context, _ recoverytarget.Request) (recoverytarget.Response, error) {
			cancel()
			<-ctx.Done()
			return recoverytarget.Response{}, ctx.Err()
		}}
		_, err := guidedTestTransport(helper).Publish(ctx, permit, request, inspection, payload, items)
		if !errors.Is(err, ErrGuidedDeliveryUnknown) || !helper.invalidated || !helper.closed {
			t.Fatalf("cancellation lost ambiguity: %v", err)
		}
	})
	t.Run("fence before dispatch", func(t *testing.T) {
		checks := 0
		permit.validate = func(context.Context) error {
			checks++
			if checks > 1 {
				return ErrRecoveryWorkerFenceLost
			}
			return nil
		}
		helper := &guidedTestHelper{run: func(context.Context, recoverytarget.Request) (recoverytarget.Response, error) {
			t.Fatal("dispatched after fence loss")
			return recoverytarget.Response{}, nil
		}}
		_, err := guidedTestTransport(helper).Publish(context.Background(), permit, request, inspection, payload, items)
		if err == nil || len(helper.requests) != 0 || !helper.closed {
			t.Fatalf("fence did not stop dispatch: %v", err)
		}
	})
}

func TestGuidedReadinessRetriesOnlyTransientChecks(t *testing.T) {
	for _, tc := range []struct {
		name             string
		statuses         []recoverydocker.Status
		timeout          time.Duration
		wantCode         string
		wantChecks       int
		revokeAfterCheck bool
		omitBinds        bool
	}{
		{"eventually ready", []recoverydocker.Status{recoverydocker.NotReady, recoverydocker.Unavailable, recoverydocker.Running}, 3 * time.Second, "", 3, false, false},
		{"unavailable at deadline", []recoverydocker.Status{recoverydocker.Unavailable}, 50 * time.Millisecond, "parent_deadline", 1, false, false},
		{"rejected immediately", []recoverydocker.Status{recoverydocker.Rejected}, 3 * time.Second, "readiness_failed", 1, false, false},
		{"revoked between checks", []recoverydocker.Status{recoverydocker.NotReady}, 3 * time.Second, "unavailable", 1, true, false},
		{"missing bind receipt", nil, 3 * time.Second, "dispatch_unknown", 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, permit, inspection, payload, items := guidedTestValues()
			publication := GuidedPublicationReceipt{Identity: payload.Identity, ItemCount: 2, LogicalBytes: 4}
			image := "sha256:" + strings.Repeat("a", 64)
			network, container := strings.Repeat("b", 64), strings.Repeat("c", 64)
			checks, starts := 0, 0
			revoked := false
			permit.validate = func(context.Context) error {
				if revoked {
					return ErrRecoveryWorkerFenceLost
				}
				return nil
			}
			helper := &guidedTestHelper{run: func(_ context.Context, req recoverytarget.Request) (recoverytarget.Response, error) {
				result := &recoverytarget.LaunchResult{Status: recoverydocker.OK}
				switch req.Launch.Action {
				case "describe":
					result.Services = []string{"alpha"}
				case "resolve_image":
					result.ObjectID = image
				case "create_network":
					result.ObjectID = network
				case "create_container":
					result.ObjectID = container
					if !tc.omitBinds {
						identities := []recoverytarget.Identity{}
						result.BindIdentities = &identities
					}
				case "start":
					starts++
					result.Status, result.ObjectID = recoverydocker.Running, container
				case "recheck":
					index := checks
					checks++
					if tc.revokeAfterCheck {
						revoked = true
					}
					if index >= len(tc.statuses) {
						index = len(tc.statuses) - 1
					}
					result.Status = tc.statuses[index]
					if result.Status == recoverydocker.Running {
						result.ObjectID, result.Ready = container, true
					}
				}
				response := guidedTestResponse(recoverytarget.Ready)
				response.Launch = result
				return response, nil
			}}
			callbacks := GuidedLaunchCallbacks{
				BeginEffect:   func(context.Context, GuidedLaunchEffect) error { return nil },
				RecordReceipt: func(context.Context, GuidedLaunchEffectReceipt) error { return nil },
				BeginChecking: func(context.Context) (time.Time, error) { return time.Now().Add(guidedReadinessTimeout), nil },
			}
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()
			_, err := guidedTestTransport(helper).Launch(ctx, permit, request, inspection, publication, items, callbacks)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("launch: %v", err)
				}
			} else if tc.wantCode == "parent_deadline" {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("parent deadline was not preserved: %v", err)
				}
			} else if code, _ := guidedFailureCode(err); code != tc.wantCode {
				t.Fatalf("failure = %v, code %q; want %q", err, code, tc.wantCode)
			}
			wantStarts := 1
			if tc.omitBinds {
				wantStarts = 0
			}
			if checks != tc.wantChecks || starts != wantStarts {
				t.Fatalf("checks = %d, starts = %d", checks, starts)
			}
		})
	}
}

func TestGuidedReadinessUsesPersistedBudgetAndRejectsLateResponses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		remaining  time.Duration
		late       bool
		cancel     bool
		stale      bool
		wantCode   string
		wantChecks int
	}{
		{name: "ready after forty five seconds", remaining: 75 * time.Second, wantChecks: 1},
		{name: "stale predispatch observation is refreshed", remaining: time.Minute, stale: true, wantChecks: 1},
		{name: "budget exhausted at 120 seconds", remaining: 0, wantCode: "readiness_timeout"},
		{name: "budget exhausted before check", remaining: -time.Second, wantCode: "readiness_timeout"},
		{name: "late ready response", remaining: 20 * time.Millisecond, late: true, wantCode: "readiness_timeout", wantChecks: 1},
		{name: "cancelled during check", remaining: time.Minute, cancel: true, wantCode: "canceled", wantChecks: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, permit, inspection, payload, items := guidedTestValues()
			request.Management = "compose"
			permit.request = request
			publication := GuidedPublicationReceipt{Identity: payload.Identity, ItemCount: 2, LogicalBytes: 4}
			container := strings.Repeat("c", 64)
			started := true
			evidence := recoverytarget.LaunchServiceEvidence{Service: "app", ContainerID: container, ImageID: "sha256:" + strings.Repeat("a", 64), NetworkID: strings.Repeat("b", 64), Started: &started}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var deadline time.Time
			starts, checks, checkingValidations, completions := 0, 0, 0, 0
			checking := false
			permit.validate = func(context.Context) error {
				if checking {
					checkingValidations++
					if tc.stale && checkingValidations == 1 {
						return errRecoveryTargetObservationExpired
					}
				}
				return nil
			}
			helper := &guidedTestHelper{run: func(checkCtx context.Context, wire recoverytarget.Request) (recoverytarget.Response, error) {
				response := guidedTestResponse(recoverytarget.Ready)
				response.Launch = &recoverytarget.LaunchResult{Status: recoverydocker.OK}
				switch wire.Launch.Action {
				case "describe":
					response.Launch.Services = []string{"app"}
				case "compose_up":
					starts++
					response.Launch.ProjectName = "xirang-" + request.JobID
					response.Launch.ServicesEvidence = []recoverytarget.LaunchServiceEvidence{evidence}
				case "recheck":
					checks++
					observedDeadline, ok := checkCtx.Deadline()
					if !ok || !observedDeadline.Equal(deadline) {
						t.Fatalf("check deadline=%s, want persisted deadline=%s", observedDeadline, deadline)
					}
					if tc.cancel {
						cancel()
					}
					if tc.late || tc.cancel {
						<-checkCtx.Done()
					}
					response.Launch.Status, response.Launch.ObjectID, response.Launch.Ready = recoverydocker.Running, container, true
				default:
					t.Fatalf("unexpected action %s", wire.Launch.Action)
				}
				return response, nil
			}}
			callbacks := GuidedLaunchCallbacks{
				BeginEffect:   func(context.Context, GuidedLaunchEffect) error { return nil },
				RecordReceipt: func(context.Context, GuidedLaunchEffectReceipt) error { return nil },
				BeginChecking: func(context.Context) (time.Time, error) {
					checking = true
					deadline = time.Now().Add(tc.remaining)
					return deadline, nil
				},
				CompleteReady: func(context.Context, GuidedLaunchOutcome) error {
					completions++
					return nil
				},
			}
			outcome, err := guidedTestTransport(helper).Launch(ctx, permit, request, inspection, publication, items, callbacks)
			if tc.wantCode == "canceled" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation: %v", err)
				}
			} else if tc.wantCode != "" {
				if code, _ := guidedFailureCode(err); code != tc.wantCode {
					t.Fatalf("result=%v code=%s", err, code)
				}
			} else if err != nil || len(outcome.Services) != 1 || !outcome.Services[0].Ready {
				t.Fatalf("ready outcome=%+v err=%v", outcome, err)
			}
			if starts != 1 || checks != tc.wantChecks {
				t.Fatalf("starts=%d checks=%d", starts, checks)
			}
			if tc.stale && (checkingValidations != 2 || helper.invalidated) {
				t.Fatalf("refresh validations=%d invalidated=%v", checkingValidations, helper.invalidated)
			}
			wantCompletions := 0
			if tc.wantCode == "" {
				wantCompletions = 1
			}
			if completions != wantCompletions {
				t.Fatalf("completions=%d want=%d", completions, wantCompletions)
			}
		})
	}
}
