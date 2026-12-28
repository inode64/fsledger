package daemon

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/grouping"
	"github.com/inode64/fsledger/internal/watcher"
)

// A due unstable-path retry waits for pending groups as a scheduled reconciliation does: draining them
// would cut commit.debounce, and with Audit its correlation delay, short.
func TestUnstableRetryKeepsPendingGroupsDebounced(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)
	runner.cfg.Commit.Debounce, runner.cfg.Commit.MaxDelay = time.Hour, 2*time.Hour
	runner.manager = grouping.New(runner.cfg.Commit.Grouping, time.Hour, 2*time.Hour)

	file := writeSource(t, runner, "file", "before")

	err := runner.reconcile(t.Context(), "first")
	if err != nil {
		t.Fatal(err)
	}

	writeSource(t, runner, "file", "after")

	now := time.Now()
	actor := event.Actor{
		PID: 10, StartTime: 100, UID: 4242, LoginUID: 4242, UserKnown: true, LoginKnown: true, Known: true,
	}
	runner.accept(event.Raw{Path: file, Actor: actor, Backend: event.Fanotify, Operation: event.Write, Time: now})
	runner.unstable = map[string]struct{}{filepath.Join(runner.roots[0], "elsewhere"): {}}
	runner.unstableRetry = now.Add(-time.Second)

	runner.flush(t.Context(), now.Add(time.Second))

	if groups, _ := runner.manager.Pending(); groups != 1 ||
		strings.Contains(gitOutput(t, runner, "log", "--format=%B"), "4242") {
		t.Fatal("an unstable retry committed a group before its debounce", groups)
	}

	runner.flush(t.Context(), now.Add(3*time.Hour))

	if groups, _ := runner.manager.Pending(); groups != 0 || runner.status.Scan.Started.Before(now) ||
		!strings.Contains(gitOutput(t, runner, "log", "--format=%B"), "4242") {
		t.Fatal("the unstable retry never ran", groups, runner.status.Scan.Started)
	}
}

// A scan that a watcher asks for is no loss: fanotify wants one whenever a nested tree is removed. Draining the pending
// groups for it would cut commit.debounce, and with Audit its correlation delay, short.
func TestWatcherRequestKeepsPendingGroupsDebounced(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)
	runner.cfg.Commit.Debounce, runner.cfg.Commit.MaxDelay = time.Hour, 2*time.Hour
	runner.manager = grouping.New(runner.cfg.Commit.Grouping, time.Hour, 2*time.Hour)

	err := runner.reconcile(t.Context(), "first")
	if err != nil {
		t.Fatal(err)
	}

	detector := watcher.NewQueue(1)
	runner.watchers = []watcher.Watcher{&queuedDetector{Queue: detector}}

	queueWrite(t, runner, "file")

	started := runner.status.Scan.Started
	now := time.Now()

	// A long removal asks for a scan again and again.
	for tick := range 3 {
		detector.RequestReconciliation()
		runner.flush(t.Context(), now.Add(time.Duration(tick)*time.Second))
	}

	if groups, _ := runner.manager.Pending(); groups != 1 || !runner.status.Scan.Started.Equal(started) {
		t.Fatalf("a watcher request drained the pending groups: %d left", groups)
	}

	runner.flush(t.Context(), now.Add(3*time.Hour))

	if groups, _ := runner.manager.Pending(); groups != 0 || runner.status.Scan.Started.Equal(started) {
		t.Fatal("the requested reconciliation never ran", groups)
	}
}

// stormDetector models a removal in progress: every look at its requests finds another one, and one more event.
type stormDetector struct {
	queuedDetector

	event func()
}

func (detector *stormDetector) ReconciliationPending() bool {
	detector.event()

	return true
}

// commit.max_delay bounds the wait of a requested scan also while events keep arriving between the commits of the
// pending groups: with those events pending, the scan would wait for the end of the removal, and every tick would
// commit whatever it finds.
func TestWatcherRequestRunsDuringAStorm(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)
	runner.manager = grouping.New(runner.cfg.Commit.Grouping, time.Hour, 2*time.Hour)

	err := runner.reconcile(t.Context(), "first")
	if err != nil {
		t.Fatal(err)
	}

	runner.watchers = []watcher.Watcher{&stormDetector{
		Queue: watcher.NewQueue(1), event: func() { queueWrite(t, runner, "file") },
	}}

	started := runner.status.Scan.Started
	now := time.Now()
	runner.flush(t.Context(), now)

	if !runner.status.Scan.Started.Equal(started) {
		t.Fatal("the scan did not wait for the pending groups")
	}

	runner.flush(t.Context(), now.Add(3*time.Hour))

	if runner.status.Scan.Started.Equal(started) {
		t.Fatal("the requested scan waited beyond commit.max_delay")
	}
}
