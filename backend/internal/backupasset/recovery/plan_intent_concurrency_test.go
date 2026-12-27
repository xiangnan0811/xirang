package recovery

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"xirang/backend/internal/backupasset"
)

func planIntentFixture(t *testing.T, file bool) planServiceTestFixture {
	t.Helper()
	const options = "&_journal_mode=WAL&_busy_timeout=5000&_synchronous=NORMAL&_txlock=immediate"
	var dsn string
	wantJournal := "memory"
	if file {
		dsn = filepath.Join(t.TempDir(), "plan.db") + "?_loc=UTC&_foreign_keys=1" + options
		wantJournal = "wal"
	}
	fixture := newPlanServiceTestFixtureWithSQLiteDSN(t, false, backupasset.PointNativeSnapshot, dsn, options)
	pool, err := fixture.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(10)
	var journal string
	if err := fixture.db.Raw("PRAGMA journal_mode").Scan(&journal).Error; err != nil {
		t.Fatal(err)
	}
	if journal != wantJournal || pool.Stats().MaxOpenConnections != 10 {
		t.Fatalf("journal=%s pool=%d", journal, pool.Stats().MaxOpenConnections)
	}
	return fixture
}

type planIntentOutcome struct {
	result CreatePlanResult
	err    error
}

type planIntentWaitContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (ctx *planIntentWaitContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.entered) })
	return ctx.Context.Done()
}

type planIntentDeadlineContext struct {
	context.Context
	cancel context.CancelCauseFunc
}

func newPlanIntentDeadlineContext(parent context.Context) *planIntentDeadlineContext {
	ctx, cancel := context.WithCancelCause(parent)
	return &planIntentDeadlineContext{Context: ctx, cancel: cancel}
}

func (ctx *planIntentDeadlineContext) Err() error {
	if errors.Is(context.Cause(ctx.Context), context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return ctx.Context.Err()
}

func (ctx *planIntentDeadlineContext) Cancel() { ctx.cancel(context.Canceled) }
func (ctx *planIntentDeadlineContext) Expire() { ctx.cancel(context.DeadlineExceeded) }

// Pause the waiter immediately after its first owner finishes, so a second
// owner can acquire the key before the waiter resumes its competition.
type planIntentWakeContext struct {
	context.Context
	calls  int
	woken  chan struct{}
	resume chan struct{}
}

func (ctx *planIntentWakeContext) Err() error {
	ctx.calls++
	if ctx.calls == 2 {
		close(ctx.woken)
		<-ctx.resume
	}
	return ctx.Context.Err()
}

func assertPlanIntentReleased(t *testing.T, fixture planServiceTestFixture) {
	t.Helper()
	pool, err := fixture.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	key := planCreateSQLiteKey{pool: pool, digest: planIdempotencyKeyDigest(fixture.request.RequesterID, fixture.request.Endpoint, fixture.request.IdempotencyKey)}
	planCreateSQLiteFlights.Lock()
	_, present := planCreateSQLiteFlights.entries[key]
	planCreateSQLiteFlights.Unlock()
	if present {
		t.Fatal("plan flight remained after callers completed")
	}
}

func TestPlanCreateHeldCommitSameIntent(t *testing.T) {
	for _, fixtureType := range []struct {
		name string
		file bool
	}{{"shared", false}, {"wal", true}} {
		t.Run(fixtureType.name, func(t *testing.T) {
			fixture := planIntentFixture(t, fixtureType.file)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			var workers sync.WaitGroup
			t.Cleanup(func() { cancel(); once.Do(func() { close(release) }); workers.Wait() })
			winner := newPlanServiceWithResolverForTest(t, fixture, fixture.resolver, func(stage planCreateStage, _ int) error {
				if stage == planCreateBeforeCommit {
					close(entered)
					<-release
				}
				return nil
			})
			out := make(chan planIntentOutcome, 12)
			workers.Add(1)
			go func() {
				defer workers.Done()
				r, e := winner.CreatePlan(ctx, cloneCreatePlanRequest(fixture.request))
				out <- planIntentOutcome{r, e}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("winner did not reach commit")
			}
			var enteredWait []<-chan struct{}
			for range 11 {
				waitCtx := &planIntentWaitContext{Context: ctx, entered: make(chan struct{})}
				enteredWait = append(enteredWait, waitCtx.entered)
				workers.Add(1)
				go func() {
					defer workers.Done()
					r, e := fixture.service.CreatePlan(waitCtx, cloneCreatePlanRequest(fixture.request))
					out <- planIntentOutcome{r, e}
				}()
			}
			for _, waiting := range enteredWait {
				select {
				case <-waiting:
				case <-ctx.Done():
					t.Fatal("caller did not reach wait")
				}
			}
			timer := time.NewTimer(250 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				t.Fatal("hold canceled")
			}
			once.Do(func() { close(release) })
			created, replayed := 0, 0
			var id string
			for range 12 {
				select {
				case got := <-out:
					if got.err != nil {
						t.Errorf("CreatePlan: %v", got.err)
						continue
					}
					if id == "" {
						id = got.result.PlanID
					}
					if got.result.PlanID == "" || got.result.PlanID != id {
						t.Errorf("divergent plan ID: %+v", got.result)
					}
					if got.result.Replay {
						replayed++
					} else {
						created++
					}
				case <-ctx.Done():
					t.Fatal("callers did not finish")
				}
			}
			workers.Wait()
			if created != 1 || replayed != 11 {
				t.Fatalf("created=%d replayed=%d", created, replayed)
			}
			assertPlanIntentReleased(t, fixture)
			assertPlanCreationRows(t, fixture.db, len(fixture.request.Selection.AssetRefs))
		})
	}
}

func TestPlanCreateHeldCommitOutcomes(t *testing.T) {
	for _, fixtureType := range []struct {
		name string
		file bool
	}{{"shared", false}, {"wal", true}} {
		for _, scenario := range []string{"conflict", "rollback", "cancel", "deadline"} {
			t.Run(fixtureType.name+"/"+scenario, func(t *testing.T) {
				fixture := planIntentFixture(t, fixtureType.file)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				entered, release := make(chan struct{}), make(chan struct{})
				var once sync.Once
				var workers sync.WaitGroup
				t.Cleanup(func() { cancel(); once.Do(func() { close(release) }); workers.Wait() })
				holder := newPlanServiceWithResolverForTest(t, fixture, fixture.resolver, func(stage planCreateStage, _ int) error {
					if stage == planCreateBeforeCommit {
						close(entered)
						<-release
						if scenario == "rollback" {
							return errors.New("injected precommit failure")
						}
					}
					return nil
				})
				winner := make(chan planIntentOutcome, 1)
				workers.Add(1)
				go func() {
					defer workers.Done()
					r, e := holder.CreatePlan(ctx, cloneCreatePlanRequest(fixture.request))
					winner <- planIntentOutcome{r, e}
				}()
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal("winner did not reach commit")
				}
				request := cloneCreatePlanRequest(fixture.request)
				if scenario == "conflict" {
					request.Plan.Binding.CapabilityRevision = "different-capability-revision"
				}
				waitBase := ctx
				var stop context.CancelFunc
				var deadline *planIntentDeadlineContext
				if scenario == "cancel" {
					waitBase, stop = context.WithCancel(ctx)
				}
				if scenario == "deadline" {
					deadline = newPlanIntentDeadlineContext(ctx)
					waitBase, stop = deadline, deadline.Cancel
				}
				if stop != nil {
					defer stop()
				}
				waitCtx := &planIntentWaitContext{Context: waitBase, entered: make(chan struct{})}
				waiter := make(chan planIntentOutcome, 1)
				workers.Add(1)
				go func() {
					defer workers.Done()
					r, e := fixture.service.CreatePlan(waitCtx, request)
					waiter <- planIntentOutcome{r, e}
				}()
				select {
				case <-waitCtx.entered:
				case <-ctx.Done():
					t.Fatal("waiter did not reach wait")
				}
				var waiting planIntentOutcome
				if scenario == "cancel" || scenario == "deadline" {
					if scenario == "cancel" {
						stop()
					} else {
						deadline.Expire()
					}
					select {
					case waiting = <-waiter:
					case <-ctx.Done():
						t.Fatal("waiter did not stop")
					}
					want := context.Canceled
					if scenario == "deadline" {
						want = context.DeadlineExceeded
					}
					if !errors.Is(waiting.err, want) {
						t.Fatalf("waiting error=%v want %v", waiting.err, want)
					}
				}
				once.Do(func() { close(release) })
				var first planIntentOutcome
				select {
				case first = <-winner:
				case <-ctx.Done():
					t.Fatal("winner did not finish")
				}
				if scenario == "rollback" {
					if first.err == nil {
						t.Fatal("expected rollback failure")
					}
				} else if first.err != nil || first.result.Replay || first.result.PlanID == "" {
					t.Fatalf("winner=%+v err=%v", first.result, first.err)
				}
				if scenario == "conflict" || scenario == "rollback" {
					select {
					case waiting = <-waiter:
					case <-ctx.Done():
						t.Fatal("waiter did not finish")
					}
					if scenario == "conflict" && !errors.Is(waiting.err, ErrPlanIdempotencyConflict) {
						t.Fatalf("conflict error=%v", waiting.err)
					}
					if scenario == "rollback" && (waiting.err != nil || waiting.result.Replay || waiting.result.PlanID == "") {
						t.Fatalf("successor=%+v err=%v", waiting.result, waiting.err)
					}
				}
				workers.Wait()
				assertPlanIntentReleased(t, fixture)
				assertPlanCreationRows(t, fixture.db, len(fixture.request.Selection.AssetRefs))
			})
		}
	}
}

func TestPlanCreateSQLiteCoordinationScope(t *testing.T) {
	t.Run("different key", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pool := new(sql.DB)
			release, waited, err := acquirePlanCreateSQLite(context.Background(), pool, "first-digest")
			if err != nil || waited {
				t.Fatalf("first acquisition waited=%v error=%v", waited, err)
			}
			defer release()
			started := time.Now()
			otherRelease, otherWaited, err := acquirePlanCreateSQLite(context.Background(), pool, "second-digest")
			if err != nil || otherWaited || !time.Now().Equal(started) {
				if otherRelease != nil {
					otherRelease()
				}
				t.Fatalf("different key acquisition waited=%v error=%v elapsed=%s", otherWaited, err, time.Since(started))
			}
			otherRelease()
		})
	})

	t.Run("different pool", func(t *testing.T) {
		first := planIntentFixture(t, false)
		second := planIntentFixture(t, false)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		var workers sync.WaitGroup
		t.Cleanup(func() { cancel(); once.Do(func() { close(release) }); workers.Wait() })
		holder := newPlanServiceWithResolverForTest(t, first, first.resolver, func(stage planCreateStage, _ int) error {
			if stage == planCreateBeforeCommit {
				close(entered)
				<-release
			}
			return nil
		})
		winner := make(chan planIntentOutcome, 1)
		workers.Add(1)
		go func() {
			defer workers.Done()
			r, e := holder.CreatePlan(ctx, cloneCreatePlanRequest(first.request))
			winner <- planIntentOutcome{r, e}
		}()
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("winner did not reach commit")
		}
		other := make(chan planIntentOutcome, 1)
		workers.Add(1)
		go func() {
			defer workers.Done()
			r, e := second.service.CreatePlan(ctx, cloneCreatePlanRequest(second.request))
			other <- planIntentOutcome{r, e}
		}()
		select {
		case result := <-other:
			if result.err != nil || result.result.Replay || result.result.PlanID == "" {
				t.Fatalf("independent pool result=%+v err=%v", result.result, result.err)
			}
		case <-ctx.Done():
			t.Fatal("different pool waited for held flight")
		}
		once.Do(func() { close(release) })
		select {
		case result := <-winner:
			if result.err != nil {
				t.Fatal(result.err)
			}
		case <-ctx.Done():
			t.Fatal("winner did not finish")
		}
		workers.Wait()
		assertPlanIntentReleased(t, first)
		assertPlanIntentReleased(t, second)
		assertPlanCreationRows(t, first.db, len(first.request.Selection.AssetRefs))
		assertPlanCreationRows(t, second.db, len(second.request.Selection.AssetRefs))
	})
}

func TestPlanCreateHeldCommitWaitBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := new(sql.DB)
		release, waited, err := acquirePlanCreateSQLite(context.Background(), pool, "same-digest")
		if err != nil || waited {
			t.Fatalf("first acquisition waited=%v error=%v", waited, err)
		}
		type outcome struct {
			release func()
			waited  bool
			err     error
		}
		results := make(chan outcome, 1)
		base, cancel := context.WithCancel(context.Background())
		ctx := &planIntentWakeContext{Context: base, woken: make(chan struct{}), resume: make(chan struct{})}
		var resumeOnce sync.Once
		var secondRelease func()
		defer func() {
			cancel()
			resumeOnce.Do(func() { close(ctx.resume) })
			synctest.Wait()
			select {
			case result := <-results:
				if result.release != nil {
					result.release()
				}
			default:
			}
			if secondRelease != nil {
				secondRelease()
			}
			if release != nil {
				release()
			}
		}()
		go func() {
			finish, waited, err := acquirePlanCreateSQLite(ctx, pool, "same-digest")
			results <- outcome{finish, waited, err}
		}()
		synctest.Wait()
		time.Sleep(2 * time.Second)
		release()
		release = nil
		<-ctx.woken
		secondRelease, waited, err = acquirePlanCreateSQLite(context.Background(), pool, "same-digest")
		if err != nil || waited {
			t.Fatalf("second acquisition waited=%v error=%v", waited, err)
		}
		resumeOnce.Do(func() { close(ctx.resume) })
		synctest.Wait()
		time.Sleep(3*time.Second - time.Nanosecond)
		synctest.Wait()
		select {
		case result := <-results:
			if result.release != nil {
				result.release()
			}
			t.Fatalf("wait ended before budget: waited=%v error=%v", result.waited, result.err)
		default:
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		select {
		case result := <-results:
			if result.release != nil {
				result.release()
			}
			if !result.waited || !errors.Is(result.err, ErrRecoveryPlanUnavailable) {
				t.Fatalf("budget result waited=%v error=%v", result.waited, result.err)
			}
		default:
			t.Fatal("wait did not end at five seconds")
		}
	})
}
