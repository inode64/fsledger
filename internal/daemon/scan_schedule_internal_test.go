package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/grouping"
	"github.com/inode64/fsledger/internal/inbound"
)

func TestScanClockSkipsMissedSlotsAndLeavesIntervalAfterCompletion(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, time.September, 21, 0, 0, 0, 0, time.UTC)

	clock, err := newScanClock(start, 0, "* * * * *", "UTC")
	if err != nil {
		t.Fatal(err)
	}

	if clock.due(start) || !clock.due(start.Add(time.Minute)) || clock.due(start.Add(time.Minute)) {
		t.Fatal("incorrect cron admission")
	}

	clock.advance(start.Add(5*time.Minute), false)

	if clock.skipped != 4 || !clock.next.Equal(start.Add(6*time.Minute)) {
		t.Fatal("queued missed cron slots", clock)
	}

	interval, err := newScanClock(start, time.Minute, "", "UTC")
	if err != nil {
		t.Fatal(err)
	}

	interval.advance(start.Add(5*time.Minute), false)

	if interval.due(start.Add(5*time.Minute)) || !interval.next.Equal(start.Add(6*time.Minute)) {
		t.Fatal("interval polling became continuous")
	}
}

func TestScanClockOnlyMarksTruncatedCountsApproximate(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, time.September, 21, 0, 0, 0, 0, time.UTC)

	for _, test := range []struct {
		elapsed     time.Duration
		counted     uint64
		approximate bool
	}{
		{1024 * time.Minute, 1024, false},
		{1025 * time.Minute, 1025, false},
		{1026 * time.Minute, 1025, true},
	} {
		clock, err := newScanClock(start, 0, "* * * * *", "UTC")
		if err != nil {
			t.Fatal(err)
		}

		finished := start.Add(test.elapsed)
		clock.advance(finished, false)

		if clock.skipped != test.counted || clock.approximate != test.approximate ||
			!clock.next.Equal(finished.Add(time.Minute)) {
			t.Errorf("after %s: skipped %d, approximate %t, next %s",
				test.elapsed, clock.skipped, clock.approximate, clock.next)
		}
	}
}

// A slot computed while the clock was ahead must not hold back the schedule until that date.
func TestScanClockResumesAfterTheClockIsSetBack(t *testing.T) {
	t.Parallel()

	ahead := time.Date(2027, time.September, 21, 0, 0, 0, 0, time.UTC)

	clock, err := newScanClock(ahead, 0, "15 3 * * *", "UTC")
	if err != nil {
		t.Fatal(err)
	}

	corrected := ahead.AddDate(-1, 0, 0)
	if clock.due(corrected) {
		t.Fatal("the correction of the clock started a scan outside the schedule")
	}

	if slot := corrected.Add(3*time.Hour + 15*time.Minute); !clock.next.Equal(slot) || !clock.due(slot) {
		t.Fatal("the schedule waits for a slot of the wrong date:", clock.next)
	}

	if clock.skipped != 0 {
		t.Fatal("the correction of the clock counted skipped slots:", clock.skipped)
	}
}

// The tick that waited for a long scan carries the time at which it was due: it must not bring back a missed slot.
func TestScanClockKeepsItsSlotAtATickOlderThanTheScan(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, time.September, 21, 0, 0, 0, 0, time.UTC)

	clock, err := newScanClock(start, 0, "* * * * *", "UTC")
	if err != nil {
		t.Fatal(err)
	}

	slot := start.Add(time.Minute)
	if !clock.due(slot) {
		t.Fatal("incorrect cron admission")
	}

	clock.advance(slot.Add(10*time.Minute), false)
	next := clock.next

	if clock.due(slot.Add(schedulingInterval)) || !clock.next.Equal(next) {
		t.Fatal("a slot missed during the scan came back:", clock.next)
	}
}

func TestHashCronDoesNotRehashAtEveryOrdinaryScan(t *testing.T) {
	t.Parallel()

	now := time.Now()
	policy := config.Hash{}

	policy.FullScanSchedule = "15 3 * * *"
	if fullScanDue(policy, now.Add(-48*time.Hour).UnixNano(), now) {
		t.Fatal("cron hash policy became an always-due zero interval")
	}

	if !fullScanDue(policy, 0, now) {
		t.Fatal("first inventory omitted full hashing")
	}

	policy.FullScanSchedule, policy.FullScanInterval = "", time.Hour
	if !fullScanDue(policy, now.Add(-2*time.Hour).UnixNano(), now) {
		t.Fatal("interval hash policy stopped checking age")
	}

	// Recorded while the clock was ahead. Restarts begin the interval again, and could put the scan off for good.
	if !fullScanDue(policy, now.Add(48*time.Hour).UnixNano(), now) {
		t.Fatal("full hashing waits for the date of a clock that was ahead")
	}
}

func TestPollingRunsExistingWholeRepositoryScanner(t *testing.T) {
	t.Parallel()
	runner := makeWorker(t)
	runner.repo, runner.mirror = nil, nil
	runner.catalog.BindCopiedHashes(nil)
	runner.cfg.Watch.Backend = event.Polling
	runner.cfg.Watch.Reconcile.Schedule = "* * * * *"
	runner.cfg.Watch.Reconcile.Interval = 0
	runner.cfg.Integrity.Hash.FullScanSchedule = "* * * * *"
	runner.cfg.Integrity.Hash.FullScanInterval = 0
	start := time.Now().UTC().Truncate(time.Minute)

	err := runner.prepareScanSchedule(start)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(runner.roots[0], "created")

	err = os.WriteFile(path, []byte("first version"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	runner.startWatchers(t.Context())

	if len(runner.watchers) != 0 || runner.status.FanotifyPIDFDLifetime != nil {
		t.Fatal("polling created event watchers")
	}

	runner.checkScanSchedule(start.Add(time.Minute))

	if !runner.dirty || !runner.fullScanRequested {
		t.Fatal("coincident hash and metadata scan not combined")
	}

	runner.flushReconciliation(t.Context(), start.Add(time.Minute))

	if runner.dirty || !runner.status.Scan.Full || runner.status.Scan.Observed == 0 || runner.status.Scan.Hashed != 1 {
		t.Fatalf("existing scanner not reused: %+v", runner.status.Scan)
	}

	err = os.Remove(path)
	if err != nil {
		t.Fatal(err)
	}

	runner.checkScanSchedule(runner.scans.ordinary.next)
	runner.flushReconciliation(t.Context(), time.Now())

	if runner.status.Scan.Result != "complete" || runner.dirty {
		t.Fatal("whole repository deletion scan failed", runner.status.Scan)
	}
}

func TestCronPollingFailureWaitsForNextSlot(t *testing.T) {
	t.Parallel()
	runner := makeWorker(t)
	runner.cfg.Watch.Backend = event.Polling
	runner.cfg.Watch.Reconcile.Schedule = "0 3 * * *"
	runner.failedReconciliation(os.ErrPermission)

	if runner.dirty || runner.fullScanRequested || !runner.pendingError {
		t.Fatal("failed cron scan would retry continuously")
	}
}

func TestPollingDeferredStartupAndShutdownDoNotScan(t *testing.T) {
	t.Parallel()
	runner := makeWorker(t)
	runner.cfg.Watch.Backend = event.Polling
	runner.cfg.Watch.Reconcile.OnStart, runner.cfg.Watch.Reconcile.OnStop = false, false
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := runner.run(ctx, true)
	if err != nil {
		t.Fatal(err)
	}

	if !runner.status.Scan.Started.IsZero() || runner.status.Scan.Initialized {
		t.Fatal("deferred polling scanned on startup or shutdown", runner.status.Scan)
	}
}

// Events delivered while the worker was busy are pending too, although no group holds them yet.
func TestScheduledReconciliationWaitsForQueuedEvents(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)

	err := runner.reconcile(t.Context(), "Initial snapshot")
	if err != nil {
		t.Fatal(err)
	}

	runner.dirty, runner.contaminated = false, false
	queueWrite(t, runner, "queued")

	now := time.Now()
	runner.scheduledSince = now
	runner.flush(t.Context(), now)

	if !runner.manager.HasPending() || runner.scheduledSince.IsZero() {
		t.Fatal("the scan recorded a queued write without its actor", runner.status.Scan)
	}
}

func queueWrite(t *testing.T, runner *worker, name string) {
	t.Helper()

	runner.queue.Send(event.Raw{
		Path: writeSource(t, runner, name, "attributed bytes"), Operation: event.Write, Backend: event.Fanotify,
		Time: time.Now(), Actor: event.Actor{Known: true, PID: 4242, StartTime: 7},
	})
}

// A scheduled reconciliation must not drain a group inside commit.debounce, yet commit.max_delay bounds
// the wait while changes never pause.
func TestScheduledReconciliationWaitsForPendingGroups(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)
	runner.cfg.Commit.Debounce, runner.cfg.Commit.MaxDelay = 5*time.Minute, 15*time.Minute
	runner.manager = grouping.New(runner.cfg.Commit.Grouping, runner.cfg.Commit.Debounce, runner.cfg.Commit.MaxDelay)
	runner.dirty = false
	start := time.Now()
	path := filepath.Join(runner.roots[0], "edited")
	change := func(offset time.Duration) {
		runner.manager.Add(event.Raw{
			Time: start.Add(offset), Path: path, Operation: event.Write, Backend: event.Inotify,
		})
	}

	change(0)
	runner.scheduleReconciliation(start.Add(time.Minute))
	runner.settleScheduledReconciliation(start.Add(4 * time.Minute))

	if runner.dirty {
		t.Fatal("scheduled reconciliation drained a group inside its quiet period")
	}

	if groups := runner.manager.DueWithAttributionDelay(start.Add(5*time.Minute), runner.dirty, 0); len(groups) != 1 {
		t.Fatalf("groups due after the quiet period: %d", len(groups))
	}

	runner.settleScheduledReconciliation(start.Add(5 * time.Minute))

	if !runner.dirty {
		t.Fatal("scheduled reconciliation did not start once the group committed")
	}

	runner.dirty = false

	change(10 * time.Minute)
	runner.scheduleReconciliation(start.Add(10 * time.Minute))

	for minute := 11; minute < 25; minute++ {
		change(time.Duration(minute) * time.Minute)
		runner.settleScheduledReconciliation(start.Add(time.Duration(minute) * time.Minute))

		if runner.dirty {
			t.Fatalf("scheduled reconciliation started after %d minutes of activity", minute-10)
		}
	}

	runner.settleScheduledReconciliation(start.Add(25 * time.Minute))

	if !runner.dirty {
		t.Fatal("commit.max_delay did not bound the wait")
	}
}

// A reconciliation for another cause, such as a flush request, completes while a scheduled one still waits for
// pending groups: it walked everything the scheduled one would, so the next tick must not walk again.
func TestCompletedReconciliationSatisfiesWaitingScheduledOne(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)
	runner.cfg.Commit.Debounce, runner.cfg.Commit.MaxDelay = 5*time.Minute, 15*time.Minute
	runner.manager = grouping.New(runner.cfg.Commit.Grouping, runner.cfg.Commit.Debounce, runner.cfg.Commit.MaxDelay)
	start := time.Now()
	runner.manager.Add(event.Raw{
		Time: start, Path: filepath.Join(runner.roots[0], "edited"), Operation: event.Write, Backend: event.Inotify,
	})

	runner.dirty = false
	runner.scheduleReconciliation(start.Add(time.Minute))

	// A dirty worker drains its groups at once and then reconciles.
	runner.dirty = true
	runner.manager.DueWithAttributionDelay(start.Add(time.Minute), runner.dirty, 0)
	runner.flushReconciliation(t.Context(), start.Add(time.Minute))

	if runner.dirty || runner.status.Scan.Result != "complete" {
		t.Fatal("reconciliation did not complete", runner.status.Scan)
	}

	runner.settleScheduledReconciliation(start.Add(2 * time.Minute))

	if runner.dirty {
		t.Fatal("a scheduled reconciliation repeated the walk that had just completed")
	}
}

// Commits, alerts and reports show the reason: a scheduled scan had no overflow and repeats nothing.
func TestReconciliationReasonTellsRoutineScansFromLosses(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)

	for _, test := range []struct {
		request func()
		reason  string
	}{
		{reason: "scheduled or requested", request: func() { runner.scheduleReconciliation(time.Now()) }},
		{reason: "overflow or retry", request: func() { runner.loseAttribution("kernel loss") }},
	} {
		writeSource(t, runner, "file", test.reason)
		test.request()
		runner.flush(t.Context(), time.Now())

		if got := gitOutput(t, runner, "log", "-1", "--format=%B"); !strings.Contains(got, "Reason: "+test.reason) {
			t.Errorf("commit without the reason %q:\n%s", test.reason, got)
		}
	}
}

func TestCronPollingRetriesActiveIncomingPlan(t *testing.T) {
	t.Parallel()
	runner := makeWorker(t)
	runner.cfg.Watch.Backend = event.Polling
	runner.cfg.Watch.Reconcile.Schedule = "0 3 * * *"
	runner.incoming = new(inbound.Plan)
	runner.failedReconciliation(os.ErrPermission)

	if !runner.dirty || runner.retryAt.IsZero() {
		t.Fatal("scheduled scan deferred recovery of the incoming plan")
	}
}
