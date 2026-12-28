package daemon

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/inode64/fsledger/internal/config"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/watcher/fanotify"
)

const (
	statusInterval    = time.Second
	gitStatusInterval = 30 * time.Second
	statusTimeout     = 2 * time.Second
	// recoveryQuietPeriod damps flapping: a storm of event losses, each healed by its own reconciliation,
	// yields one error and one recovery instead of a pair per reconciliation.
	recoveryQuietPeriod = 5 * time.Minute
	warningLimit        = 16
)

// Status is an atomic local snapshot; Updated permits stale-daemon detection. Paths are the sources
// selected right now. MissingSources match nothing, SkippedSources must not be watched, and
// UnavailableSources are kept because their filesystem, not the source, disappeared. UnmountedPaths are
// recorded mount points nothing is mounted at: the repository waits for them.
type Status struct {
	GitStatusUpdated      time.Time               `json:"git_status_updated"`
	LastPublished         time.Time               `json:"last_published"`
	LastReconciliation    time.Time               `json:"last_reconciliation"`
	LastFetched           time.Time               `json:"last_fetched"`
	Updated               time.Time               `json:"updated"`
	FanotifyPIDFDLifetime *fanotify.PIDFDLifetime `json:"fanotify_pidfd_lifetime,omitempty"`
	Dedupe                *DedupeStatus           `json:"dedupe,omitempty"`
	RemoteCommit          string                  `json:"remote_commit,omitempty"`
	Repository            string                  `json:"repository"`
	Type                  string                  `json:"type"`
	GitStatus             string                  `json:"git_status"`
	AIStatus              string                  `json:"ai_status,omitempty"`
	InboundApplied        string                  `json:"inbound_applied,omitempty"`
	LastPublishedCommit   string                  `json:"last_published_commit"`
	LastPublishError      string                  `json:"last_publish_error"`
	InboundPending        string                  `json:"inbound_pending,omitempty"`
	LastFetchError        string                  `json:"last_fetch_error,omitempty"`
	SyncConflict          string                  `json:"sync_conflict,omitempty"`
	LastCommit            string                  `json:"last_commit"`
	LastChange            string                  `json:"last_change"`
	SyncBlocked           string                  `json:"sync_blocked,omitempty"`
	SkippedSources        []string                `json:"skipped_sources,omitempty"`
	Paths                 []string                `json:"paths"`
	Backends              []string                `json:"backends"`
	Warnings              []string                `json:"warnings"`
	UnstablePaths         []string                `json:"unstable_paths,omitempty"`
	MissingSources        []string                `json:"missing_sources,omitempty"`
	UnavailableSources    []string                `json:"unavailable_sources,omitempty"`
	UnmountedPaths        []string                `json:"unmounted_paths,omitempty"`
	Scan                  ScanStatus              `json:"scan"`
	Catalog               catalog.Stats           `json:"catalog"`
	Reports               catalog.ReportStatus    `json:"reports"`
	PendingGroups         int                     `json:"pending_groups"`
	PendingEvents         int                     `json:"pending_events"`
	Running               bool                    `json:"running"`
}

func (w *worker) warn(message string) {
	w.logger.Warn("repository warning", "reason", message)

	w.pendingError = true
	w.recovered = false
	w.lastWarning = time.Now()

	// Reasons travel with the error and recovery alerts and stay in the status until the repository recovers;
	// repeats (one per lost directory) add nothing. Those that outlive the recovery leave room for later ones.
	if !slices.Contains(w.errorReasons, message) && len(w.recoverableReasons()) < warningLimit {
		w.errorReasons = append(w.errorReasons, message)
	}

	w.refreshWarnings()
}

// advise records a permanent limitation (such as the kernel pidfd advisory) that is neither an error nor
// evidence of lost events: it stays in the status across recoveries.
func (w *worker) advise(message string) {
	if !slices.Contains(w.advisories, message) {
		w.advisories = append(w.advisories, message)
	}

	w.refreshWarnings()
}

// withdraw drops an advisory whose condition ended.
func (w *worker) withdraw(message string) {
	if slices.Contains(w.advisories, message) {
		w.advisories = slices.DeleteFunc(w.advisories, func(advisory string) bool { return advisory == message })
		w.refreshWarnings()
	}
}

// refreshWarnings rebuilds the published list: advisories first, then the warnings since the last recovery,
// then the notifications that a refused recipient holds or that the outbox stopped retrying, which no recovery
// clears.
func (w *worker) refreshWarnings() {
	// Not slices.Concat: it returns nil when both lists are empty, and the status publishes "warnings": [].
	warnings := make([]string, 0, len(w.advisories)+len(w.errorReasons))
	warnings = append(warnings, w.advisories...)
	warnings = append(warnings, w.errorReasons...)
	w.status.Warnings = warnings

	if rejected := w.status.Catalog.RejectedNotifications; rejected > 0 {
		w.status.Warnings = append(w.status.Warnings, fmt.Sprintf(
			"%d queued notifications are not delivered because the mail server refuses a recipient; "+
				"correct the addresses of their notifier, whose old notifications only outbox clear removes",
			rejected,
		))
	}

	if exhausted := w.status.Catalog.ExhaustedNotifications; exhausted > 0 {
		w.status.Warnings = append(w.status.Warnings, fmt.Sprintf(
			"%d queued notifications stopped retrying after %d failed attempts; "+
				"a daemon restart retries them while their notifier is unchanged, outbox clear discards them",
			exhausted, catalog.MaxDeliveryAttempts,
		))
	}
}

func (w *worker) saveStatus(ctx context.Context) {
	w.status.Updated = time.Now()
	w.status.UnstablePaths = slices.Sorted(maps.Keys(w.unstable))

	w.status.PendingGroups, w.status.PendingEvents = w.manager.Pending()
	w.status.PendingEvents += len(w.queue.Channel)

	for _, detector := range w.watchers {
		w.status.PendingEvents += len(detector.Events())
	}

	w.updateGitStatus(ctx)

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
	defer cancel()

	stats, err := w.catalog.Stats(ctx)
	if err == nil {
		w.status.Catalog = stats
		w.status.Scan.Initialized = stats.LastFullScan != 0
		w.refreshWarnings()
	} else {
		w.logger.Warn("catalog status unavailable", "error", err)
	}

	if !w.status.Scan.Initialized || w.pendingError || len(w.status.UnavailableSources) > 0 ||
		len(w.status.UnmountedPaths) > 0 || len(w.status.SkippedSources) > 0 ||
		len(w.unstable) > 0 {
		gapErr := w.catalog.ReportGap(ctx)
		if gapErr != nil {
			w.logger.Warn("cannot record report coverage gap", "error", gapErr)
		}
	}

	w.status.Reports = w.catalog.Reports()

	// Indent as we encode, keeping the existing representation of durations and nil slices.
	data, err := jsonv2.Marshal(&w.status, json.DefaultOptionsV1(), jsontext.WithIndent("  "))
	if err != nil {
		w.logger.Warn("encode status", "error", err)

		return
	}

	err = writeStatus(w.cfg.Runtime, w.name+".json", data)
	if err != nil {
		w.logger.Warn("write status", "error", err)
	}
}

// mirrorChanged makes the next status run git status again; operations that may write the mirror defer it.
func (w *worker) mirrorChanged() { w.gitStatusCurrent = false }

// Git may exhaust its deadline; catalog counters and coverage need their own budget. Only this worker
// writes the mirror, so git status runs again only after one of its operations.
func (w *worker) updateGitStatus(ctx context.Context) {
	if w.repo == nil || w.gitStatusCurrent || time.Now().Before(w.gitStatusNext) {
		return
	}

	w.gitStatusNext = time.Now().Add(gitStatusInterval)
	w.status.GitStatusUpdated = time.Now()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
	defer cancel()

	status, err := w.repo.Status(ctx)
	if err != nil {
		w.status.GitStatus = err.Error()
	} else {
		w.status.GitStatus = status
	}

	w.gitStatusCurrent = err == nil
}

func (w *worker) announceError(ctx context.Context) {
	if !w.pendingError || w.announcedError {
		return
	}

	err := w.catalog.Announce(ctx, config.NotificationError, strings.Join(w.errorReasons, "; "))
	if err != nil {
		w.logger.Warn("cannot queue repository error", "error", err)

		return
	}

	w.announcedError = true
}
