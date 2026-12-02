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

	summary, err := dedupe.Run(
		ctx, w.catalog.Records, w.scanner, w.roots, w.matcher, &w.dedupeMemo, w.cfg.Dedupe.MinFreePercent,
	)
	status.Summary, status.Finished = summary, time.Now()

	// Refused files make the pass partial, as they make fsledger dedupe fail: the operator should see why.
	status.Result = passResult(ctx, err, len(summary.Errors) > 0)
	if err != nil && !stoppedBy(ctx, err) {
		w.logger.Warn("deduplication failed", "error", err)
	}

	attributes := []any{
		"result", status.Result, "groups", summary.Groups, "files", summary.Files, "bytes", summary.Bytes,
		"known", summary.Known, "differs", summary.Differs, "changed", summary.Changed,
		"unsupported", summary.Unsupported, "low_space", summary.LowSpace, "errors", summary.Errors,
	}

	switch {
	case len(summary.Errors) > 0:
		w.logger.Warn("deduplication refused files", attributes...)
	case summary.LowSpace > 0:
		w.logger.Warn("deduplication left files unshared on filesystems low on space", attributes...)
	default:
		w.logger.Info("deduplication finished", attributes...)
	}

	w.saveStatus(ctx)
}
