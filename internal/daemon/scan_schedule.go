package daemon

import (
	"context"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/reportclock"
)

// ScanStatus reports observation work, independently of alert delivery.
type ScanStatus struct {
	Next               time.Time     `json:"next"`
	NextFull           time.Time     `json:"next_full"`
	Started            time.Time     `json:"started"`
	Finished           time.Time     `json:"finished"`
	Result             string        `json:"result"`
	Duration           time.Duration `json:"duration_ns"`
	Observed           int64         `json:"observed"`
	Hashed             int64         `json:"hashed"`
	Skipped            uint64        `json:"skipped"`
	SkippedApproximate bool          `json:"skipped_approximate"`
	Initialized        bool          `json:"initialized"`
	Full               bool          `json:"full"`
}

type scanClock struct {
	next time.Time
	// checked is the wall time of the last tick.
	checked     time.Time
	calendar    *reportclock.Schedule
	interval    time.Duration
	skipped     uint64
	approximate bool
}

type scanSchedule struct {
	ordinary scanClock
	full     scanClock
}

func newScanClock(now time.Time, interval time.Duration, expression, zone string) (scanClock, error) {
	clock := scanClock{
		interval:    interval,
		next:        time.Time{},
		checked:     now.Round(0),
		calendar:    nil,
		skipped:     0,
		approximate: false,
	}

	if expression != "" {
		var err error

		clock.calendar, err = reportclock.Parse(expression, zone)
		if err != nil {
			return scanClock{}, err
		}
	}

	clock.setNext(now)

	return clock, nil
}

func (clock *scanClock) setNext(now time.Time) {
	if clock.calendar == nil {
		clock.next = now.Add(clock.interval)

		return
	}

	clock.next = clock.calendar.Next(now)
}

func (clock *scanClock) reached(now time.Time) bool {
	return !clock.next.IsZero() && !clock.next.After(now)
}

func (clock *scanClock) due(now time.Time) bool {
	// Until the date of a slot computed while the clock was ahead there would be no scans. Only an earlier tick tells
	// that the clock was set back: the one that waited for a long scan is older than the slot computed at its end.
	if clock.calendar != nil && now.Before(clock.checked) {
		clock.setNext(now)
	}

	clock.checked = now.Round(0)

	if !clock.reached(now) {
		return false
	}

	clock.advance(now, true)

	return true
}

func (clock *scanClock) advance(now time.Time, consumed bool) {
	if clock.calendar != nil {
		clock.countSkipped(now, consumed)
	}

	clock.setNext(now)
}

func (clock *scanClock) countSkipped(now time.Time, consumed bool) {
	// Bound work after a long suspension. The first deadline is already known.
	const maxAdditionalSlots = 1024

	for slot := 0; clock.reached(now); slot++ {
		if slot > maxAdditionalSlots {
			clock.approximate = true

			return
		}

		if !consumed || slot != 0 {
			clock.skipped++
		}

		clock.next = clock.calendar.Next(clock.next)
	}
}

func (w *worker) prepareScanSchedule(now time.Time) error {
	ordinary, err := newScanClock(now, w.cfg.Watch.Reconcile.Interval,
		w.cfg.Watch.Reconcile.Schedule, w.cfg.Watch.Reconcile.Timezone)
	if err != nil {
		return err
	}

	if ordinary.calendar == nil {
		ordinary.next = now.Add(reconcileOffset(w.name, ordinary.interval))
	}

	full, err := newScanClock(now, w.cfg.Integrity.Hash.FullScanInterval,
		w.cfg.Integrity.Hash.FullScanSchedule, w.cfg.Integrity.Hash.FullScanTimezone)
	if err != nil {
		return err
	}

	w.scans = &scanSchedule{ordinary: ordinary, full: full}
	w.updateScanSchedule()

	return nil
}

func (w *worker) checkScanSchedule(now time.Time) {
	ordinary, full := w.scans.ordinary.due(now), w.scans.full.due(now)
	if ordinary || full {
		w.refreshSources()

		if full || w.periodicReconciliation() {
			w.scheduleReconciliation(now)
		}

		w.fullScanRequested = w.fullScanRequested || full
	}

	w.updateScanSchedule()
}

// scheduleReconciliation requests a scheduled reconciliation, at once when no group is pending.
func (w *worker) scheduleReconciliation(now time.Time) {
	if w.scheduledSince.IsZero() {
		w.scheduledSince = now
	}

	w.settleScheduledReconciliation(now)
}

// settleScheduledReconciliation starts a scheduled reconciliation once no group is pending. Walking
// earlier would record the paths of pending groups without their actors, and draining them would cut
// commit.debounce short, so it waits for them to commit on their own, but never beyond commit.max_delay.
func (w *worker) settleScheduledReconciliation(now time.Time) {
	if w.scheduledSince.IsZero() ||
		(w.manager.HasPending() && now.Sub(w.scheduledSince) < w.cfg.Commit.MaxDelay) {
		return
	}

	w.dirty, w.scheduledSince = true, time.Time{}
}

func (w *worker) updateScanSchedule() {
	w.status.Scan.Next = w.scans.ordinary.next
	w.status.Scan.NextFull = w.scans.full.next
	w.status.Scan.Skipped = w.scans.ordinary.skipped + w.scans.full.skipped
	w.status.Scan.SkippedApproximate = w.scans.ordinary.approximate || w.scans.full.approximate
}

func (w *worker) scheduledPolling() bool {
	return w.cfg.Watch.Backend == event.Polling &&
		(w.cfg.Watch.Reconcile.Schedule != "" || w.cfg.Integrity.Hash.FullScanSchedule != "")
}

func (w *worker) reconcile(ctx context.Context, message string) error {
	defer w.mirrorChanged()

	w.status.Scan.Started = time.Now()
	w.status.Scan.Result = "running"
	w.status.Scan.Full = false
	w.status.Scan.Observed, w.status.Scan.Hashed = 0, 0
	w.saveStatus(ctx)

	err := w.reconcileRun(ctx, message)
	w.status.Scan.Finished = time.Now()
	w.status.Scan.Duration = w.status.Scan.Finished.Sub(w.status.Scan.Started)

	w.status.Scan.Result = passResult(ctx, err, len(w.unstable) > 0)

	if err == nil {
		if len(w.unstable) > 0 {
			w.settlePartialFullScan()
		} else {
			w.fullScanRequested = false
		}

		// Every reconciliation walks all roots: one waiting for pending groups has nothing left to do.
		w.scheduledSince = time.Time{}
		w.scanCompleted()
	}

	if w.scans != nil {
		w.scans.ordinary.advance(w.status.Scan.Finished, false)

		if w.status.Scan.Full {
			w.scans.full.advance(w.status.Scan.Finished, false)
		}

		w.updateScanSchedule()
	}

	w.saveStatus(ctx)

	return err
}

// passResult names how a scan or deduplication pass ended, as status reports it; partial marks one that
// ended without doing all its work.
func passResult(ctx context.Context, err error, partial bool) string {
	switch {
	case stoppedBy(ctx, err):
		return "interrupted"
	case err != nil:
		return "failed"
	case partial:
		return "partial"
	default:
		return "complete"
	}
}

// A full scan left incomplete only by unstable paths still hashed every other entry, and those paths have
// their own retry. Repeating the whole hash pass at each retry would rehash the tree while one file keeps
// changing, so the request is consumed; the catalog keeps last_full_scan for a complete pass.
func (w *worker) settlePartialFullScan() {
	if w.status.Scan.Full {
		w.fullScanRequested = false
		w.partialFullScan = w.status.Scan.Finished.UnixNano()
	}
}

// Cron polling retries at a configured slot rather than repeatedly walking a
// large tree outside its window. Explicit administrative work remains explicit.
func (w *worker) deferScheduledFailure() {
	if w.scheduledPolling() && !w.forceCommit && !w.incomingActive() {
		w.dirty, w.fullScanRequested = false, false
		w.retryAt = time.Time{}
	}
}

// Keep the configuration dependency local to scheduling rather than duplicating
// the scanner's policy or catalogue logic.
func fullScanDue(hash config.Hash, last int64, now time.Time) bool {
	if last == 0 || hash.FullScanSchedule != "" {
		return last == 0
	}

	// Only a clock that was ahead dates a scan in the future: until then there would be no other.
	elapsed := now.Sub(time.Unix(0, last))

	return elapsed < 0 || elapsed >= hash.FullScanInterval
}
