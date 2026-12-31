package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	gitrepo "github.com/inode64/fsledger/internal/git"
	"github.com/inode64/fsledger/internal/inbound"
)

func (w *worker) incomingActive() bool { return w.incoming != nil && w.incoming.Conflict == "" }

func (w *worker) syncRemote(ctx context.Context, now time.Time) {
	if !w.cfg.Storage.Git.Bidirectional {
		w.publish(ctx, now)

		return
	}

	if w.repo == nil || w.incomingActive() {
		return
	}

	// An incoming change below a missing filesystem would land on its empty mount point: it waits too.
	if now.Before(w.fetchNext) || len(w.status.UnmountedPaths) > 0 {
		if w.status.SyncBlocked == "" && w.status.SyncConflict == "" {
			w.publish(ctx, now)
		}

		return
	}

	interval := w.cfg.Storage.Git.FetchInterval

	remote, err := w.fetchRemote(ctx)
	if err != nil {
		// A stop cut the fetch short, which says nothing about the remote.
		if ctx.Err() != nil {
			return
		}

		w.fetchDelay = doubledDelay(w.fetchDelay, interval, maximumPublishBackoff)
		// The triggering tick may predate a long reconciliation or network timeout.
		w.fetchNext = time.Now().Add(w.fetchDelay)
		w.setFetchError(err.Error())

		return
	}

	w.fetchDelay = 0
	w.status.RemoteCommit, w.status.LastFetched = remote, time.Now()
	w.fetchNext = w.status.LastFetched.Add(interval)
	w.setFetchError("")

	operation, stop := operationContext(ctx)
	defer stop()

	err = w.syncFetched(operation, remote, now)
	if err == nil {
		return
	}

	reason := err.Error()

	if errors.Is(err, inbound.ErrConflict) {
		w.setSyncConflict(reason)
	} else if reason != w.status.SyncBlocked {
		// A deferred or unstable path may postpone every fetch for days.
		w.logger.Warn("incoming synchronization postponed", "error", err)
	}

	w.status.SyncBlocked = reason
}

// setFetchError records the failure of a fetch, or a successful one with an empty failure. A remote may be
// unreachable for days, so the log says when that starts and ends, not each retry.
func (w *worker) setFetchError(failure string) {
	switch {
	case failure != "" && w.status.LastFetchError == "":
		w.logger.Warn("Git fetch failed", "error", failure)
	case failure == "" && w.status.LastFetchError != "":
		w.logger.Info("Git fetch recovered")
	}

	w.status.LastFetchError = failure
}

// setSyncConflict records what stops synchronization until somebody resolves it, or its end with an empty
// conflict. Each fetch finds the same conflict again, so only a change is logged.
func (w *worker) setSyncConflict(conflict string) {
	if conflict == w.status.SyncConflict {
		return
	}

	w.status.SyncConflict = conflict

	if conflict == "" {
		w.logger.Info("Git synchronization conflict ended")

		return
	}

	w.logger.Warn("Git synchronization stopped by a conflict", "conflict", conflict)
}

func (w *worker) fetchRemote(ctx context.Context) (string, error) {
	settings := w.cfg.Storage.Git

	fetch, cancel := context.WithTimeout(ctx, settings.FetchTimeout)
	defer cancel()

	target, err := config.GitRemote(settings.Remote)
	if err != nil {
		return "", err
	}

	return w.repo.FetchBranch(fetch, target, settings.Branch)
}

func (w *worker) syncFetched(ctx context.Context, remote string, now time.Time) error {
	if remote == "" {
		return w.republishLocal(ctx, now)
	}

	local, err := w.repo.Head(ctx)
	if err != nil {
		return err
	}

	if local == remote {
		return w.discardIncoming(ctx, "")
	}

	localAhead, err := w.repo.IsAncestor(ctx, remote, local)
	if err != nil {
		return err
	}

	if localAhead {
		return w.republishLocal(ctx, now)
	}

	remoteAhead, err := w.repo.IsAncestor(ctx, local, remote)
	if err != nil {
		return err
	}

	if !remoteAhead {
		return w.discardIncoming(ctx, "local and remote histories have diverged; automatic merge is disabled")
	}

	return w.beginIncoming(ctx, local, remote)
}

// A deleted or rewound remote branch invalidates an earlier successful publication.
func (w *worker) republishLocal(ctx context.Context, now time.Time) error {
	err := w.discardIncoming(ctx, "")
	if err != nil {
		return err
	}

	w.status.LastPublishedCommit = ""
	w.publish(ctx, now)

	return nil
}

// discardIncoming drops a conflicted plan once the branch no longer leads local history, and records the conflict
// that remains, if any. Its target was resolved by hand or has diverged: keeping it would restore the old conflict
// at each reconciliation and after restarts.
func (w *worker) discardIncoming(ctx context.Context, remaining string) error {
	if w.incoming != nil && w.incoming.Conflict != "" {
		err := w.catalog.SaveIncoming(ctx, nil)
		if err != nil {
			return err
		}

		w.incoming = nil
	}

	w.status.SyncBlocked = ""
	w.setSyncConflict(remaining)

	return nil
}

func (w *worker) beginIncoming(ctx context.Context, base, target string) error {
	if w.incoming != nil && w.incoming.Target == target && w.incoming.Conflict != "" {
		w.setSyncConflict(w.incoming.Conflict)

		return nil
	}

	if !w.incomingSourcesReady() {
		return fault.New("source selection is changing, incomplete or unavailable")
	}

	w.acceptQueued()

	if w.manager.HasPending() || w.dirty || len(w.deferred) > 0 || len(w.unstable) > 0 {
		return fault.New("local observations or deferred versions are pending")
	}

	// A failure may leave the mirror or catalog partly reconciled: it is retried like any other reconciliation.
	err := w.reconcile(ctx, reconciliationMessage("before incoming synchronization"))
	if err != nil {
		if !w.interruptedByStop(ctx, err) {
			w.failedReconciliation(err)
		}

		return err
	}

	local, err := w.repo.Head(ctx)
	if err != nil {
		return err
	}

	if local != base || len(w.deferred) > 0 || len(w.unstable) > 0 {
		return fault.New("local sources changed before incoming synchronization")
	}

	return w.prepareIncoming(ctx, base, target)
}

func (w *worker) incomingSourcesReady() bool {
	sources := w.cfg.ResolveRepository(w.name)

	return !w.updateSources(sources) && !sources.Incomplete && len(w.status.UnavailableSources) == 0
}

func (w *worker) prepareIncoming(ctx context.Context, base, target string) error {
	status, err := w.repo.Status(ctx)
	if err != nil {
		return err
	}

	if status != "" {
		return fault.New("incoming synchronization requires a clean mirror")
	}

	differences, err := w.repo.TreeChanges(ctx, base, target)
	if err != nil {
		return err
	}

	policy, err := w.incomingPolicy()
	if err != nil {
		return err
	}

	var plan *inbound.Plan

	err = w.scanner.Do(ctx, func() error {
		return w.repo.WithBlobs(func(reader *gitrepo.Repository) error {
			var prepareErr error

			plan, prepareErr = inbound.Prepare(ctx, reader, w.roots, w.matcher, base, target, policy, differences)

			return prepareErr
		})
	})
	// Like the path limit, an oversized blob rejects the change set instead of failing transiently.
	if errors.Is(err, gitrepo.ErrIncomingBlobTooLarge) {
		err = errors.Join(inbound.ErrConflict, err)
	}

	if errors.Is(err, inbound.ErrConflict) {
		return w.rejectIncoming(ctx, base, target, policy, err)
	}

	if err != nil {
		return err
	}

	err = w.repo.PinIncoming(ctx, target)
	if err != nil {
		return err
	}

	err = w.catalog.SaveIncoming(ctx, plan)
	if err != nil {
		return err
	}

	w.incoming = plan
	w.status.InboundPending = target
	w.dirty, w.contaminated = true, true
	w.manager.Clear()

	return w.resumeIncoming(ctx)
}

// rejectIncoming records a change set refused before any mutation like a conflict found while applying it;
// otherwise each fetch of the same target would repeat the reconciliation and the refused preparation.
func (w *worker) rejectIncoming(ctx context.Context, base, target, policy string, conflict error) error {
	// Without changes the record is never applied: it only holds the conflict until the branch moves.
	rejected := &inbound.Plan{
		ID: "", Base: base, Target: target, Policy: policy,
		Conflict: conflict.Error(), Roots: nil, Changes: nil, Done: 0,
	}

	err := w.catalog.SaveIncoming(ctx, rejected)
	if err != nil {
		return err
	}

	w.incoming = rejected

	return conflict
}

func (w *worker) incomingPolicy() (string, error) {
	data, err := yaml.Marshal(struct {
		Excludes   []string          `yaml:"excludes"`
		Internal   []string          `yaml:"internal"`
		Repository config.Repository `yaml:"repository"`
	}{w.cfg.Exclude, w.cfg.InternalPaths(), w.cfg.Repositories[w.name]})
	if err != nil {
		return "", fault.Wrap("encode incoming policy", err)
	}

	digest := sha256.Sum256(data)

	return hex.EncodeToString(digest[:]), nil
}

func (w *worker) resumeIncoming(ctx context.Context) error {
	if w.incoming == nil {
		return nil
	}

	if w.incoming.Conflict != "" {
		// Once synchronization is disabled, nobody has to resolve the conflict and no fetch would drop its plan.
		if !w.cfg.Storage.Git.Bidirectional {
			return w.discardIncoming(ctx, "")
		}

		w.setSyncConflict(w.incoming.Conflict)

		return nil
	}

	w.status.InboundPending = w.incoming.Target

	// A journaled change below a missing filesystem would land on its empty mount point: it waits too.
	err := w.waitForMounts(ctx)
	if err != nil {
		return err
	}

	err = w.applyIncoming(ctx)
	if err == nil {
		return nil
	}

	if errors.Is(err, inbound.ErrConflict) {
		// A conflicting plan is never applied again: clear before reconciliation records the temporary as local.
		cleanupErr := w.incoming.ClearTemporary()
		if cleanupErr != nil {
			w.logger.Warn("incoming temporary cleanup failed", "error", cleanupErr)
		}

		w.incoming.Conflict = err.Error()

		saveErr := w.catalog.SaveIncoming(ctx, w.incoming)
		if saveErr != nil {
			w.incoming.Conflict = ""

			return saveErr
		}

		w.setSyncConflict(err.Error())
		w.status.InboundPending = ""
		w.dirty, w.contaminated = true, true

		return nil
	}

	return err
}

func (w *worker) applyIncoming(ctx context.Context) error {
	defer w.mirrorChanged()

	policy, err := w.incomingPolicy()
	if err != nil {
		return err
	}

	if !w.cfg.Storage.Git.Bidirectional || policy != w.incoming.Policy || w.repo == nil {
		return incomingConflict("configuration changed while incoming operation was pending")
	}

	head, err := w.repo.Head(ctx)
	if err != nil {
		return err
	}

	if head != w.incoming.Base && head != w.incoming.Target {
		return incomingConflict("local HEAD changed while incoming operation was pending")
	}

	err = w.scanner.Do(ctx, func() error {
		return w.repo.WithBlobs(func(reader *gitrepo.Repository) error {
			return w.incoming.Apply(ctx, reader, func() error { return w.catalog.SaveIncoming(ctx, w.incoming) })
		})
	})
	if err != nil {
		return err
	}

	err = w.scanner.Do(ctx, func() error { return w.mirror.ReconcileContext(ctx) })
	if err != nil {
		return err
	}

	err = w.repo.AdoptIncoming(ctx, head, w.incoming.Target)
	if errors.Is(err, gitrepo.ErrIncomingTreeChanged) {
		return errors.Join(inbound.ErrConflict, err)
	}

	if err != nil {
		return err
	}

	return w.finishIncoming(ctx)
}

func (w *worker) finishIncoming(ctx context.Context) error {
	message := "git-remote:" + w.incoming.Target

	result, err := w.catalog.Reconcile(ctx, w.scanner, w.roots, w.matcher, true, message, "")
	if err != nil {
		return err
	}

	w.rememberChange(result)

	// The import wrote the same bytes to its paths in the sources and the mirror. Refreshes of other paths,
	// and those pending from earlier reconciliations, stay for reconcileCatalog.
	imported := make([][]byte, 0, len(w.incoming.Changes))
	for _, change := range w.incoming.Changes {
		imported = append(imported, change.Path)
	}

	err = w.catalog.DropRefreshes(ctx, result.ID, imported)
	if err != nil {
		return err
	}

	err = w.catalog.SaveIncoming(ctx, nil)
	if err != nil {
		return err
	}

	w.recordCommit(ctx, w.incoming.Target)
	w.status.InboundApplied = w.incoming.Target
	w.status.InboundPending, w.status.SyncBlocked = "", ""
	w.setSyncConflict("")
	w.incoming = nil
	w.dirty, w.contaminated = true, true
	w.manager.Clear()
	w.logger.Info("incoming synchronization completed", "commit", w.status.InboundApplied)

	return nil
}

func incomingConflict(message string) error {
	return errors.Join(inbound.ErrConflict, fault.New(message))
}
