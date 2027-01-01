package daemon

import (
	"context"
	"path/filepath"
	"time"

	"github.com/inode64/fsledger/internal/config"
)

const (
	startupPublishRetry   = 10 * time.Second
	maximumPublishBackoff = 15 * time.Minute
)

// Publication runs in the repository worker, serialized with commits and maintenance.
func (w *worker) publish(ctx context.Context, now time.Time) {
	settings := w.cfg.Storage.Git
	if w.repo == nil || settings.Remote == "" || w.status.LastCommit == "" || now.Before(w.publishNext) ||
		w.status.LastCommit == w.status.LastPublishedCommit {
		return
	}

	push, cancel := context.WithTimeout(ctx, settings.PushTimeout)
	defer cancel()

	remote, err := config.GitRemote(settings.Remote)
	if err == nil {
		err = w.repo.Publish(push, remote, settings.Branch, w.status.LastCommit)
	}

	if err != nil {
		// A stop cut the push short, which says nothing about the remote.
		if ctx.Err() != nil {
			return
		}

		w.publishDelay = doubledDelay(w.publishDelay, settings.PushInterval, maximumPublishBackoff)
		// The first push can precede network setup. A named remote can use the network too.
		if w.publishNext.IsZero() && !filepath.IsAbs(settings.Remote) {
			w.publishDelay = min(w.publishDelay, startupPublishRetry)
		}

		w.publishNext = time.Now().Add(w.publishDelay)
		w.status.LastPublishError = err.Error()
		w.logger.Warn("Git publication failed", "error", err, "retry_in", w.publishDelay)

		return
	}

	w.publishDelay = 0
	w.publishNext = time.Now().Add(settings.PushInterval)
	w.status.LastPublishedCommit = w.status.LastCommit
	w.status.LastPublished = time.Now()
	w.status.LastPublishError = ""
	w.logger.Info("Git publication completed", "branch", settings.Branch, "commit", w.status.LastCommit)
}
