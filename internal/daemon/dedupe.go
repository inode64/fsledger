package daemon

import (
	"context"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/dedupe"
)

// DedupeStatus reports the last deduplication pass of a dedupe repository.
type DedupeStatus struct {
	Started  time.Time      `json:"started"`
	Finished time.Time      `json:"finished"`
	Result   string         `json:"result"`
	Summary  dedupe.Summary `json:"summary"`
}

// scanCompleted schedules a deduplication pass in a dedupe repository: the scan left its hashes current.
func (w *worker) scanCompleted() {
	w.dedupeDue = w.cfg.Repositories[w.name].Type == config.RepositoryDedupe
}

// deduplicate runs the pass a completed scan scheduled. It runs in the worker, since a dedupe repository
// has no commits to delay and the status file stays fresh meanwhile. ctx ends with the daemon, unlike an
// operation's context, so a stop never waits for a pass.
func (w *worker) deduplicate(ctx context.Context) {
	if !w.dedupeDue {
		return
	}

	w.dedupeDue = false

	var status DedupeStatus

	status.Started, status.Result = time.Now(), "running"
	w.status.Dedupe = &status
	w.saveStatus(ctx)

	summary, err := dedupe.Run(ctx, w.catalog.Records, w.scanner, w.roots, w.matcher, &w.dedupeMemo)
	status.Summary, status.Finished = summary, time.Now()

	switch {
	case stoppedBy(ctx, err):
		status.Result = "interrupted"
	case err != nil:
		status.Result = "failed"

		w.logger.Warn("deduplication failed", "error", err)
	case len(summary.Errors) > 0:
		// As fsledger dedupe fails then: the kernel refused files for a reason the operator should see.
		status.Result = "partial"
	default:
		status.Result = "complete"
	}

	attributes := []any{
		"result", status.Result, "groups", summary.Groups, "files", summary.Files, "bytes", summary.Bytes,
		"known", summary.Known, "differs", summary.Differs, "changed", summary.Changed,
		"unsupported", summary.Unsupported, "errors", summary.Errors,
	}
	if len(summary.Errors) > 0 {
		w.logger.Warn("deduplication refused files", attributes...)
	} else {
		w.logger.Info("deduplication finished", attributes...)
	}

	w.saveStatus(ctx)
}
