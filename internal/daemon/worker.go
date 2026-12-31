package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/inode64/fsledger/internal/pathutil"

	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/resource"

	procattr "github.com/inode64/fsledger/internal/attribution/proc"
	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/watcher"
)

func (w *worker) loop(ctx context.Context) error {
	tick := time.NewTicker(min(w.cfg.Commit.Debounce, schedulingInterval))
	defer tick.Stop()

	statusTick := time.NewTicker(statusInterval)
	defer statusTick.Stop()

	for {
		// select picks randomly among ready cases; a due tick must not start new work after a stop request.
		if ctx.Err() != nil {
			return w.shutdown(ctx)
		}

		select {
		case <-ctx.Done():
			return w.shutdown(ctx)
		case raw := <-w.queue.Channel:
			w.accept(*raw)
		case now := <-tick.C:
			w.checkScanSchedule(now)
			w.flush(ctx, now)

			if ctx.Err() == nil {
				w.syncRemote(ctx, now)
			}

			if ctx.Err() == nil {
				w.deduplicate(ctx)
			}
		case <-statusTick.C:
			requestErr := w.checkFlushRequest()
			if requestErr != nil {
				w.warn(requestErr.Error())
			}

			w.saveStatus(ctx)
		}
	}
}

func (w *worker) accept(raw event.Raw) {
	normalized, normalizeErr := event.Normalize(raw)
	if normalizeErr != nil {
		w.loseAttribution(normalizeErr.Error())

		return
	}

	raw = normalized

	paths := []string{raw.Path}
	if raw.OldPath != "" {
		paths = append(paths, raw.OldPath)
	}

	for _, path := range paths {
		if !pathutil.Within(w.roots, path) || w.matcher.Match(path) {
			continue
		}

		raw.Path = path
		w.manager.Add(raw)
	}
}

// acceptQueued groups the events delivered while an operation kept the worker busy: a reconciliation started
// before reading them would record their paths without an actor.
func (w *worker) acceptQueued() {
	for range len(w.queue.Channel) {
		w.accept(*<-w.queue.Channel)
	}
}

func (w *worker) startForwarding(ctx context.Context) {
	forwardCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	forwarders := new(sync.WaitGroup)

	for _, detector := range w.watchers {
		forwarders.Go(func() { w.transfer(forwardCtx, detector) })
	}

	w.stopForwarding = func() {
		cancel()
		forwarders.Wait()
	}
}

// stopWatching closes every detector and drops what was already queued: both callers clear the pending
// groups next, since a reconciliation certifies those paths without their actors.
func (w *worker) stopWatching() {
	for _, detector := range w.watchers {
		err := detector.Close()
		if err != nil {
			w.warn(err.Error())
		}
	}

	w.stopForwarding()

	for {
		select {
		case <-w.queue.Channel:
		default:
			return
		}
	}
}

func (w *worker) shutdown(ctx context.Context) error {
	w.stopping = true
	w.stopWatching()
	w.checkLosses()

	shutdown, cancel := context.WithDeadline(context.WithoutCancel(ctx), w.stopDeadline())
	defer cancel()

	// After detectors close, queued actors cannot certify the bytes now on disk.
	// One unknown reconciliation covers pending groups and the final observation gap.
	w.manager.Clear()

	if !w.cfg.Watch.Reconcile.OnStop {
		return w.finishShutdown(ctx, shutdown, nil)
	}

	// Shutdown interrupted a reconciliation or a commit: a full scan now would only delay the stop, and the
	// startup reconciliation covers the same work.
	if w.interrupted && w.cfg.Watch.Reconcile.OnStart {
		w.logger.Info("shutdown reconciliation skipped; startup reconciliation will resume the interrupted work")

		return w.finishShutdown(ctx, shutdown, nil)
	}

	// Final full scan also covers kernel events queued at the moment of shutdown.
	err := w.reconcile(shutdown, reconciliationMessage("shutdown"))

	return w.finishShutdown(ctx, shutdown, err)
}

// stopDeadline measures the shutdown grace from the stop request, which may have waited for an operation.
func (w *worker) stopDeadline() time.Time {
	requested := w.stopRequested.Load()
	if requested == 0 {
		return time.Now().Add(shutdownGrace)
	}

	return time.Unix(0, requested).Add(shutdownGrace)
}

func (w *worker) flush(parent context.Context, now time.Time) {
	// The grace period lets the current operation finish. Only a live parent can start another.
	if parent.Err() != nil {
		return
	}

	ctx, cancel := operationContext(parent)
	defer cancel()

	w.announceError(ctx)
	w.enrichAudit(ctx)

	w.checkLosses()
	w.acceptQueued()

	// An unstable-path retry is a reconciliation too: it waits for pending groups like a scheduled one.
	if len(w.unstable) > 0 && !now.Before(w.unstableRetry) && !w.scheduledPolling() {
		w.scheduleReconciliation(now)
	} else {
		w.settleScheduledReconciliation(now)
	}

	w.flushGroups(ctx, parent, now)

	if parent.Err() != nil {
		return
	}

	w.flushReconciliation(ctx, now)

	if parent.Err() != nil {
		return
	}

	err := w.settleRecovery(ctx, now)
	if err != nil {
		w.logger.Warn("cannot queue repository recovery", "error", err)
	}
}

func (w *worker) flushGroups(ctx, parent context.Context, now time.Time) {
	for _, group := range w.manager.DueWithAttributionDelay(now, w.dirty, w.auditDelay()) {
		w.checkLosses()

		if parent.Err() != nil {
			return
		}

		if w.contaminated {
			break
		}

		err := w.commit(ctx, group)
		if err != nil {
			if !w.interruptedByStop(ctx, err) && !w.sourceRemoved(err) && !w.contaminated {
				w.warn(err.Error())
			}

			w.contaminated = true
			w.dirty = true
		}
	}
}

func (w *worker) transfer(ctx context.Context, detector watcher.Watcher) {
	for {
		select {
		case <-ctx.Done():
			return
		case raw := <-detector.Events():
			if w.nativeCovers(*raw) {
				resource.OptionalFile(raw.PIDFD)

				continue
			}

			w.queue.Send(w.resolveProcess(ctx, *raw))
		}
	}
}

func (w *worker) resolveProcess(ctx context.Context, raw event.Raw) event.Raw {
	if raw.PID > 0 {
		raw.Actor = procattr.Resolve(ctx, raw)
		if !raw.Actor.Known {
			w.logger.Debug("loss of attribution", "pid", raw.PID, "path", raw.Path,
				"reason", raw.Actor.UnavailableReason)
		}
	}

	resource.OptionalFile(raw.PIDFD)
	raw.PIDFD = nil

	return raw
}

//nolint:gocognit // Every detector signal is consumed in one pass over the detectors.
func (w *worker) checkLosses() {
	// Events dropped while the worker was busy, typically reconciling, are observed again without an actor:
	// that downgrades any pending actor of the same path, and avoids another full reconciliation. No Audit
	// record matches a reconciliation, so none can lend these paths an actor. The events queued before a
	// drop are older and go first: read later, one would replace its path's marker and take the newer bytes.
	// Only this worker reads the queue, so all of them are still queued.
	dropped := w.queue.Dropped()
	if len(dropped) > 0 {
		w.acceptQueued()
	}

	for _, path := range dropped {
		w.accept(event.Raw{
			Path:      path,
			Operation: event.Reconciliation,
			Backend:   event.Unknown,
			Reason:    droppedReason,
			Time:      time.Now(),
		})
	}

	if w.queue.Dirty() {
		w.loseAttribution(lossMessage("event loss or watcher coverage loss", w.queue.LossReason()))
	}

	markLimit := false

	for _, detector := range w.watchers {
		// Nothing was lost: the scan waits for pending groups like a scheduled one, once flush has read the queue.
		// Read here, between two commits, the queue would leave groups pending that hold back a scan already due.
		if requester, ok := detector.(interface{ ReconciliationPending() bool }); ok &&
			requester.ReconciliationPending() && w.scheduledSince.IsZero() {
			w.scheduledSince = time.Now()
		}

		if detector.Dirty() {
			reason := ""
			if source, ok := detector.(interface{ LossReason() string }); ok {
				reason = source.LossReason()
			}

			w.loseAttribution(lossMessage(detector.Name()+" event loss or coverage loss", reason))
		}

		if limited, ok := detector.(interface{ MarkLimitReached() bool }); ok && limited.MarkLimitReached() {
			markLimit = true
		}
	}

	// Not a loss: periodic reconciliation covers the unmarked directories, without attribution. Any
	// detector at the limit keeps the advisory.
	if markLimit {
		w.advise(fanotifyMarkLimit)
	} else {
		w.withdraw(fanotifyMarkLimit)
	}
}

const droppedReason = "event queue overflow"

const fanotifyMarkLimit = "fanotify mark limit reached: directories beyond it are covered by periodic " +
	"reconciliation without attribution; grant CAP_SYS_ADMIN or raise fs.fanotify.max_user_marks"

// lossMessage names the cause when the detector reported one, such as a kernel queue overflow.
func lossMessage(summary, reason string) string {
	if reason != "" {
		summary += " (" + reason + ")"
	}

	return summary + "; reconciliation required"
}

// Loss invalidates actors already queued: their paths may now contain unobserved bytes.
func (w *worker) loseAttribution(reason string) {
	if !w.contaminated {
		w.warn(reason)
	}

	w.dirty, w.contaminated = true, true
}

func (w *worker) finishShutdown(ctx, shutdown context.Context, err error) error {
	switch {
	case stoppedBy(shutdown, err):
		w.warn("shutdown grace period exhausted; startup reconciliation will resume unfinished work")

		err = nil
	case errors.Is(err, errFilesystemMissing):
		// The repository was waiting, not failing: the next start waits for the filesystem as this one did.
		w.logger.Warn("shutdown reconciliation skipped while a recorded filesystem is not mounted", "error", err)

		err = nil
	case w.sourceRemoved(err):
		// The next reconciliation, normally the startup one, records the deletion.
		w.logger.Warn("shutdown reconciliation skipped after a source was deleted", "error", err)

		err = nil
	}

	// A held recovery would be forgotten with the process, leaving its error unanswered.
	settleErr := w.settleRecovery(context.WithoutCancel(ctx), time.Now().Add(w.recoveryQuiet))
	if settleErr != nil {
		w.logger.Warn("cannot queue repository recovery", "error", settleErr)
	}

	w.status.Running = false
	w.saveStatus(ctx)

	return fault.Wrap("daemon operation", err)
}

func (w *worker) periodicReconciliation() bool {
	if w.cfg.Watch.Reconcile.Enabled || w.forceReconcile {
		return true
	}

	return slices.ContainsFunc(w.watchers, func(detector watcher.Watcher) bool {
		coverage, ok := detector.(interface{ PollingRequired() bool })

		return ok && coverage.PollingRequired()
	})
}
