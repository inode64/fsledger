package daemon

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/inode64/fsledger/internal/config"
	gitrepo "github.com/inode64/fsledger/internal/git"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/filter"
	"github.com/inode64/fsledger/internal/mirror"
)

func (w *worker) beginIntent(ctx context.Context, message string) (string, string, error) {
	identifier := rand.Text()
	if w.repo == nil {
		return identifier, message, nil
	}

	err := w.catalog.Intent(ctx, identifier)

	return identifier, message + "\n" + gitrepo.ChangeIDTrailer + " " + identifier + "\n", err
}

func (w *worker) commit(ctx context.Context, group event.Group) error {
	defer w.mirrorChanged()

	if w.incomingActive() {
		return fault.New("incoming operation requires recovery before local commits")
	}

	w.scanningUnstable = make(map[string]struct{})
	defer func() { w.scanningUnstable = nil }()

	// A filesystem mounted since the last reconciliation is recorded before its unmount can reach a commit,
	// and a commit waits like a reconciliation while one is missing.
	err := w.waitForMounts(ctx)
	if err != nil {
		return err
	}

	if w.contaminated {
		return fault.New("filesystem mounted at a source; unknown reconciliation required")
	}

	ctx = filter.WithActors(ctx, func(path string) event.Actor { return groupActor(group, path) })

	paths := slices.Sorted(maps.Keys(group.Paths))

	identifier, message, err := w.beginIntent(ctx, groupMessage(group, w.cfg.Commit.Grouping.PreferLoginUID))
	if err != nil {
		return err
	}

	err = w.applyGit(ctx, paths, message)
	if err != nil {
		return err
	}

	result, err := w.catalog.Observe(
		ctx,
		w.scanner,
		paths,
		w.roots,
		w.matcher,
		message,
		identifier,
	)

	err = w.deferUnstable(err)
	if err != nil {
		return err
	}

	w.rememberChange(result)

	if w.repo != nil && len(w.scanningUnstable) == 0 {
		return w.catalog.CompleteIntent(ctx, identifier)
	}

	return nil
}

func (w *worker) applyGit(ctx context.Context, paths []string, message string) error {
	if w.repo == nil {
		return nil
	}

	err := w.scanner.Do(ctx, func() error { return w.mirror.ApplyPaths(ctx, paths) })

	err = w.deferUnstable(err)
	if err != nil {
		return fmt.Errorf("mirror event group: %w", err)
	}

	w.checkLosses()

	if w.contaminated {
		return fault.New("event loss during mirror copy; unknown reconciliation required")
	}

	relative := make([]string, 0, len(paths))
	for _, path := range paths {
		name, err := mirror.Relative(path)
		if err != nil {
			return err
		}

		relative = append(relative, name)
	}

	return w.commitGit(ctx, message, relative)
}

func (w *worker) commitGit(ctx context.Context, message string, paths []string) error {
	if len(w.cfg.Commit.Defer) > 0 || len(w.deferred) > 0 || w.ai != nil {
		return w.gateCommit(ctx, message, paths)
	}

	var (
		hash string
		err  error
	)

	if paths == nil {
		hash, err = w.repo.Commit(ctx, message)
	} else {
		hash, err = w.repo.CommitPaths(ctx, message, paths)
	}

	if err != nil {
		return err
	}

	w.recordCommit(ctx, hash)

	return nil
}

func (w *worker) recordCommit(ctx context.Context, hash string) {
	defer func() { w.catalog.ReportHead(w.status.LastCommit) }()

	if hash != "" {
		w.status.LastCommit = hash
		w.logger.Info("commit created", "commit", hash)

		return
	}

	// HEAD may be newer than the last success: Git records a commit before its hooks and maintenance,
	// where the time limit can stop it, and the retry finds nothing left to commit.
	head, headErr := w.repo.Head(ctx)
	if headErr == nil {
		w.status.LastCommit = head
	}
}

// Status records every scan. Keep routine, unchanged passes out of the operational log.
func (w *worker) scanLogLevel(previous string) slog.Level {
	if w.status.LastReconciliation.IsZero() || w.fullScanRequested || w.contaminated || w.announcedError || w.stopping {
		return slog.LevelInfo
	}

	if w.status.Scan.Full || w.status.LastChange != previous || len(w.unstable) > 0 {
		return slog.LevelInfo
	}

	return slog.LevelDebug
}

func (w *worker) reconcileRun(ctx context.Context, message string) error {
	if w.initial {
		err := w.catalog.SetInitialSnapshotPending(ctx, true)
		if err != nil {
			return err
		}
	}

	err := w.resumeIncoming(ctx)
	if err != nil {
		return err
	}

	w.scanningUnstable = make(map[string]struct{})
	defer func() { w.scanningUnstable = nil }()

	w.announceError(ctx)

	previous := w.status.LastChange
	w.logger.Log(ctx, w.scanLogLevel(previous), "reconciliation started")

	err = w.readySources(ctx)
	if err != nil {
		return err
	}

	identifier, message, err := w.beginIntent(ctx, message)
	if err != nil {
		return err
	}

	if w.repo != nil {
		err = w.scanner.Do(ctx, func() error { return w.mirror.ReconcileContext(ctx) })

		err = w.deferUnstable(err)
		if err != nil {
			return fmt.Errorf("reconcile mirror: %w", err)
		}

		err = w.commitGit(ctx, message, nil)
		if err != nil {
			return err
		}
	}

	err = w.reconcileCatalog(ctx, message, identifier)
	if err != nil {
		return err
	}

	err = w.completeInitialScan(ctx)
	if err != nil {
		return err
	}

	w.finishUnstableScan()
	w.logger.Log(ctx, w.scanLogLevel(previous), "reconciliation completed", "unstable_paths", len(w.unstable))
	w.status.LastReconciliation = time.Now()

	return nil
}

func (w *worker) completeInitialScan(ctx context.Context) error {
	// A path that never settles keeps its own retries and stays in the status: waiting for it would keep an error
	// announced for good, and no later one would be.
	err := w.announceRecovery(ctx)
	if err != nil || !w.initial || len(w.scanningUnstable) != 0 {
		return err
	}

	err = w.catalog.SetInitialSnapshotPending(ctx, false)
	if err == nil {
		w.initial = false
	}

	return err
}

func (w *worker) reconcileCatalog(ctx context.Context, message, identifier string) error {
	stats, err := w.catalog.Stats(ctx)
	if err != nil {
		return err
	}

	// A partial full scan postpones the next full pass as a complete one would, without certifying the catalog.
	last := max(stats.LastFullScan, w.partialFullScan)
	full := w.fullScanRequested || fullScanDue(w.cfg.Integrity.Hash, last, time.Now())
	w.status.Scan.Full = full
	w.saveStatus(ctx)

	result, err := w.catalog.Reconcile(
		ctx, w.scanner, w.roots, w.matcher, full, message, identifier,
	)
	w.status.Scan.Observed, w.status.Scan.Hashed = result.Observed, result.Hashed

	err = w.deferUnstable(err)
	if err != nil {
		return err
	}

	w.rememberChange(result)

	// Work left by a refresh that failed, or by a daemon that stopped before it, is pending here too.
	// complete is false when a forced copy was postponed: its hash key must survive this pass.
	complete := true

	if w.repo != nil {
		complete, err = w.refreshHashes(ctx, message)
		if err != nil {
			return err
		}
	}

	if len(w.scanningUnstable) == 0 {
		err = w.recoverIntents(ctx)
		if err != nil {
			return err
		}
	}

	if !complete {
		return nil
	}

	return w.catalog.ClearOperation(ctx)
}

// refreshHashes copies paths whose content hash changed without a signature change. It reports
// complete only when every such copy finished: ClearOperation would otherwise drop the marker of a
// copy postponed as unstable, and a later pass trusts the unchanged signature and never retries it.
func (w *worker) refreshHashes(ctx context.Context, message string) (bool, error) {
	pending := false
	incomplete := false

	err := w.catalog.ChangedHashes(ctx, func(path string) error {
		pending = true

		refreshErr := w.scanner.Do(ctx, func() error { return w.mirror.RefreshContext(ctx, path) })

		err := w.deferUnstable(refreshErr)
		if err != nil {
			return err
		}

		if refreshErr != nil {
			incomplete = true
		}

		return nil
	})
	if err != nil || !pending {
		return err == nil, err
	}

	err = w.scanner.Do(ctx, w.mirror.SyncDirectories)
	if err != nil {
		return false, fmt.Errorf("refresh mirror: %w", err)
	}

	err = w.commitGit(ctx, message, nil)
	if err != nil {
		return false, err
	}

	return !incomplete, nil
}

func (w *worker) recoverIntents(ctx context.Context) error {
	pending, err := w.catalog.PendingIntents(ctx)
	if err != nil {
		return err
	}
	// A complete unknown reconciliation closes partial Git operations conservatively.
	return w.catalog.CompleteIntents(ctx, pending)
}

func (w *worker) rememberChange(result catalog.Result) {
	if result.Changed > 0 {
		w.status.LastChange = result.ID
	}
}

// announceRecovery runs after every reconciliation that succeeds. The announcement itself waits for the quiet
// period: a relapse inside it belongs to the error already announced. Warnings kept from an earlier recovery
// wait for theirs without an announced error.
func (w *worker) announceRecovery(ctx context.Context) error {
	if !w.announcedError && (w.pendingError || !slices.ContainsFunc(w.errorReasons, w.recoverable)) {
		return nil
	}

	w.recovered = true
	w.pendingError = false

	return w.settleRecovery(ctx, time.Now())
}

// settleRecovery delivers a held recovery once no warning has interrupted the quiet period.
func (w *worker) settleRecovery(ctx context.Context, now time.Time) error {
	if !w.recovered || now.Sub(w.lastWarning) < w.recoveryQuiet {
		return nil
	}

	recovered := w.recoverableReasons()
	if len(recovered) > 0 {
		err := w.catalog.Announce(ctx, config.NotificationRecovery, recovered...)
		if err != nil {
			return err
		}
	}

	w.errorReasons = slices.DeleteFunc(w.errorReasons, w.recoverable)
	w.announcedError = false
	w.recovered = false
	w.refreshWarnings()

	return nil
}

// readySources waits for the recorded filesystems, then pins catalog-side root identities before Git: never
// while a recorded filesystem is missing, whose empty mount point would be pinned. Otherwise a failed initial
// Git commit leaves only the mirror guard initialized and later loss looks like deletion.
func (w *worker) readySources(ctx context.Context) error {
	err := w.waitForMounts(ctx)
	if err != nil {
		return err
	}

	return w.scanner.CheckRoots(w.roots)
}
