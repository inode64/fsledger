// Package daemon coordinates independent repository pipelines.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/inode64/fsledger/internal/aisummary"
	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/dedupe"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/filter"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/notify"
	"github.com/inode64/fsledger/internal/reporting"
	"github.com/inode64/fsledger/internal/resource"

	"github.com/inode64/fsledger/internal/attribution/audit"
	procattr "github.com/inode64/fsledger/internal/attribution/proc"
	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/exclude"
	gitrepo "github.com/inode64/fsledger/internal/git"
	"github.com/inode64/fsledger/internal/grouping"
	"github.com/inode64/fsledger/internal/inbound"
	"github.com/inode64/fsledger/internal/mirror"
	"github.com/inode64/fsledger/internal/mountinfo"
	"github.com/inode64/fsledger/internal/watcher"
	"github.com/inode64/fsledger/internal/watcher/fanotify"
)

const (
	gitOperationTimeout = 30 * time.Second
	// The final reconciliation of 50+ repositories shares one scanner and needs about three minutes. It is
	// measured from the stop request, including any operation grace, so everything ends before the 300 s
	// that the OpenRC script and the systemd unit wait before SIGKILL.
	shutdownGrace  = 270 * time.Second
	eventQueueSize = 8192
	// A failed repository is retried after repositoryRetryDelay, doubling up to maximumRepositoryRetryDelay.
	repositoryRetryDelay        = time.Second
	maximumRepositoryRetryDelay = 5 * time.Minute
	droppedPathBytes            = 16 << 20
	schedulingInterval          = 250 * time.Millisecond
)

type worker struct {
	// scheduledSince is when a scheduled reconciliation began waiting for pending groups; zero otherwise.
	scheduledSince time.Time
	// flushRequested is the time of the flush request that forceCommit serves; see completeFlushRequest.
	flushRequested   time.Time
	gitStatusNext    time.Time
	retryAt          time.Time
	publishNext      time.Time
	fetchNext        time.Time
	unstableRetry    time.Time
	lastPrune        time.Time
	lastWarning      time.Time
	logger           *slog.Logger
	queue            *watcher.Queue
	scanningUnstable map[string]struct{}
	unstable         map[string]struct{}
	incoming         *inbound.Plan
	stopForwarding   func()
	probePIDFD       pidfdProbe
	deferred         map[string]catalog.Deferred
	audit            *audit.Provider
	writers          procattr.Recent
	scanner          *integrity.Scanner
	cfg              *config.Config
	catalog          *catalog.Store
	matcher          *exclude.Matcher
	deferMatcher     *filter.Matcher
	repo             *gitrepo.Repository
	manager          *grouping.Manager
	mirror           *mirror.Sync
	scans            *scanSchedule
	ai               *aisummary.Session
	published        *activeRoots
	name             string
	deferPolicy      string
	watchers         []watcher.Watcher
	errorReasons     []string
	advisories       []string
	roots            []string
	dedupeMemo       dedupe.Memo
	// rootAdvisories are the advisories that name a watched root; see startWatchers.
	rootAdvisories []string
	// mounts are the recorded mount points holding or inside the roots; see recordMounts.
	mounts []string
	// watchedMounts is the mount table the watchers started with; see rebindMounted.
	watchedMounts []mountinfo.Mount
	nextRoots     []string
	returnedRoots []string
	status        Status
	publishDelay  time.Duration
	fetchDelay    time.Duration
	retryDelay    time.Duration
	unstableDelay time.Duration
	// recoveryQuiet is how long a repository must stay free of new warnings before its recovery is
	// announced; lastWarning starts that period again.
	recoveryQuiet time.Duration
	// stopRequested holds the UnixNano time when shutdown began; zero until then.
	stopRequested atomic.Int64
	// partialFullScan holds the UnixNano time of the last full scan left incomplete only by unstable paths.
	// The catalog does not certify it, so it postpones full hashing for this process only.
	partialFullScan   int64
	fullScanRequested bool
	forceCommit       bool
	stopping          bool
	// interrupted marks an operation cut short by shutdown, which the next startup reconciliation resumes.
	interrupted    bool
	initial        bool
	announcedError bool
	pendingError   bool
	// recovered marks a healthy repository whose recovery announcement waits for the quiet period.
	recovered      bool
	dirty          bool
	forceReconcile bool
	contaminated   bool
	sourcesPending bool
	// dedupeDue asks the loop for a deduplication pass after a completed scan of a dedupe repository.
	dedupeDue bool
	// gitStatusCurrent holds while no worker operation has touched the mirror since the last git status:
	// nothing else writes it.
	gitStatusCurrent bool
}

// Run starts repository workers and waits for bounded graceful shutdown. Sources are resolved here and
// re-read by each worker, so absent entries never prevent starting.
func Run(ctx context.Context, cfg *config.Config, logger *slog.Logger) error {
	err := preparePaths(cfg, logger)
	if err != nil {
		return err
	}

	scanner := integrity.NewScanner(cfg.Scan.Workers, cfg.Scan.MaxConcurrent)
	sender := notify.New(cfg.Templates)
	summaries := aisummary.New(cfg.AI)
	probe := sharedPIDFDProbe(fanotify.ProbePIDFDLifetime)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	matchers, err := repositoryMatchers(cfg)
	if err != nil {
		return err
	}

	resolved := cfg.ResolveSources()
	roots := publishRoots(resolved)

	auditProvider := startAudit(ctx, cfg, logger, matchers, roots)
	if auditProvider != nil {
		defer resource.Close(auditProvider)
	}

	failures := make([]error, len(cfg.Repositories))

	var wait sync.WaitGroup
	for index, name := range cfg.Names() {
		wait.Go(func() {
			retrying := false

			err := retryRepository(ctx, logger, name, func() error {
				// A lock or backend failure can outlast the initial source selection.
				sources := resolved[name]
				if retrying {
					sources = cfg.ResolveRepository(name)
					roots[name].store(sources.Roots)
				}

				retrying = true

				return runRepository(ctx, cfg.ForRepository(name), name, logger,
					scanner, sender, auditProvider, summaries, matchers[name], roots[name], sources, probe)
			})
			if err != nil {
				failures[index] = fmt.Errorf("repository %s: %w", name, err)
			}
		})
	}

	wait.Wait()

	return errors.Join(failures...)
}

// retryRepository runs a repository until shutdown. A failure must not stop the others, nor leave this one
// unmonitored until someone restarts the daemon, as when a CLI command held its lock: it is retried with a
// doubling delay. The error returned is the failure that shutdown interrupted, if any.
func retryRepository(ctx context.Context, logger *slog.Logger, name string, run func() error) error {
	var delay time.Duration

	for {
		started := time.Now()

		err := run()
		if err == nil || ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil
		}

		if ctx.Err() != nil {
			logger.Error("repository stopped", "repository", name, "error", err)

			return err
		}

		delay = nextRepositoryRetry(delay, time.Since(started))
		logger.Error("repository stopped", "repository", name, "error", err, "retry_in", delay)

		timer := time.NewTimer(delay)

		select {
		case <-ctx.Done():
			timer.Stop()

			return err
		case <-timer.C:
		}
	}
}

// nextRepositoryRetry doubles the retry delay, unless the failed run outlasted the longest delay: a repository
// that ran that long was healthy, and its next failure starts again from the first delay.
func nextRepositoryRetry(delay, ran time.Duration) time.Duration {
	if ran >= maximumRepositoryRetryDelay {
		delay = 0
	}

	return doubledDelay(delay, repositoryRetryDelay, maximumRepositoryRetryDelay)
}

func runRepository(
	ctx context.Context,
	cfg *config.Config,
	name string,
	logger *slog.Logger,
	scanner *integrity.Scanner,
	sender *notify.Sender,
	auditProvider *audit.Provider,
	summaries *aisummary.Manager,
	matcher *exclude.Matcher,
	published *activeRoots,
	sources config.Sources,
	probe pidfdProbe,
) error {
	lock, err := lockRepository(cfg, name, logger)
	if err != nil {
		return err
	}
	defer resource.Close(lock)

	repo, syncer, initial, err := openBackend(ctx, cfg, name, matcher, published.load())
	if err != nil {
		return err
	}

	if syncer != nil {
		defer resource.Close(syncer)
	}

	// Every repository announces the same count, so whichever opens first sizes the shared cache.
	catalog.ExpectStores(len(cfg.Repositories))

	store, err := catalog.OpenRepository(ctx, cfg, name)
	if err != nil {
		return err
	}
	defer resource.Close(store)

	deliveryCtx, cancelDelivery := context.WithCancel(ctx)

	var delivery sync.WaitGroup

	delivery.Go(func() { sender.Run(deliveryCtx, store, cfg.Notifiers, logger) })

	delivery.Go(func() { reporting.Run(deliveryCtx, store, cfg.Reports, summaries, logger) })
	defer delivery.Wait()
	defer cancelDelivery()

	runner := newWorker(cfg, name, logger, scanner, store, auditProvider, repo, syncer, matcher, published, probe)
	runner.recordSources(sources)

	err = runner.retainRecorded(ctx, sources.Incomplete)
	if err != nil {
		return err
	}

	err = runner.prepareCommit(ctx, summaries)
	if err != nil {
		return err
	}

	return runner.run(ctx, initial)
}

func (w *worker) prepareCommit(ctx context.Context, summaries *aisummary.Manager) error {
	repo := w.cfg.Repositories[w.name]
	if repo.AIEnabled() {
		session, err := summaries.Session(&repo)
		if err != nil {
			return err
		}

		w.ai = session
	}

	err := w.loadDeferral(ctx)
	if err != nil {
		return err
	}

	w.incoming, err = w.catalog.Incoming(ctx)
	if err != nil || w.repo == nil {
		return err
	}

	history, err := w.repo.HasHistory(ctx)
	if err != nil || !history {
		return err
	}

	// Publication must resume even when startup reconciliation is disabled.
	w.status.LastCommit, err = w.repo.Head(ctx)
	if err != nil {
		return err
	}

	w.catalog.ReportHead(w.status.LastCommit)

	return nil
}

func newWorker(
	cfg *config.Config,
	name string,
	logger *slog.Logger,
	scanner *integrity.Scanner,
	store *catalog.Store,
	auditProvider *audit.Provider,
	repo *gitrepo.Repository,
	syncer *mirror.Sync,
	matcher *exclude.Matcher,
	published *activeRoots,
	probe pidfdProbe,
) *worker {
	if syncer != nil {
		store.BindCopiedHashes(syncer.CopiedHash)
	}

	runner := &worker{
		probePIDFD: probe,
		// A full queue never blocks forwarding: it remembers the dropped paths, and latches a loss beyond them.
		queue: watcher.NewRememberingQueue(eventQueueSize, droppedPathBytes),
		// Each run pins its roots afresh, as a restart does; the catalog's recorded mount points outlive both.
		catalog: store, scanner: scanner.ForRepository(),
		audit:          auditProvider,
		cfg:            cfg,
		name:           name,
		repo:           repo,
		mirror:         syncer,
		matcher:        matcher,
		manager:        grouping.New(cfg.Commit.Grouping, cfg.Commit.Debounce, cfg.Commit.MaxDelay),
		logger:         logger.With("repository", name),
		roots:          published.load(),
		published:      published,
		stopForwarding: func() {},
		recoveryQuiet:  recoveryQuietPeriod,
		status: Status{
			Repository: name, Type: cfg.Repositories[name].Type, Paths: published.load(), Running: true,
		},
	}
	// Before anything pins a root, as after a restart.
	runner.restoreMounts()

	// The error notice sent before a restart is still to be answered, and not to be repeated.
	runner.errorReasons = store.AnnouncedErrors()
	runner.announcedError = len(runner.errorReasons) > 0

	return runner
}

func (w *worker) run(ctx context.Context, initial bool) error {
	w.initial = initial || w.catalog.InitialSnapshotPending()

	stopped := context.AfterFunc(ctx, func() { w.stopRequested.Store(time.Now().UnixNano()) })
	defer stopped()

	stopRefresh := keepStatusAlive(filepath.Join(w.cfg.Runtime, w.name+".json"), w.logger)
	defer stopRefresh()

	// Validated before any watcher starts: returning afterwards would leave them and their forwarders running.
	err := w.prepareScanSchedule(time.Now())
	if err != nil {
		return err
	}

	// Event delivery is enabled before snapshotting to close the startup gap. Shutdown closes the watchers.
	// Forwarding starts with them: the detectors' bounded queues would overflow during the first reconciliation.
	w.startWatchers(ctx)
	w.startForwarding(ctx)

	// Journal recovery is mandatory work, independent of optional startup scans.
	if !w.cfg.Watch.Reconcile.OnStart && !w.incomingActive() {
		w.status.Scan.Result = "waiting"
		w.saveStatus(ctx)

		return w.loop(ctx)
	}

	// As in the loop, a stop requested while the watchers started begins no new work: the next start does it.
	if ctx.Err() != nil {
		w.interrupted = true

		return w.loop(ctx)
	}

	message := reconciliationMessage("startup")
	if initial {
		message = "Initial snapshot for " + w.cfg.Server.Name
	}

	operation, cancel := operationContext(ctx)
	err = w.reconcile(operation, message)
	interrupted := w.interruptedByStop(operation, err)

	cancel()

	if err != nil && !interrupted {
		w.failedReconciliation(err)
		w.saveStatus(ctx)
	}

	return w.loop(ctx)
}

func openBackend(
	ctx context.Context,
	cfg *config.Config,
	name string,
	matcher *exclude.Matcher,
	roots []string,
) (*gitrepo.Repository, *mirror.Sync, bool, error) {
	root := cfg.RepositoryPath(name)

	err := config.CheckRepositoryStorage(root, cfg.Repositories[name].Type)
	if err != nil {
		return nil, nil, false, err
	}

	if cfg.Repositories[name].Type != config.RepositoryGit {
		return nil, nil, false, nil
	}

	repo := &gitrepo.Repository{Path: root, Host: cfg.Server.Name, Timeout: cfg.Storage.Git.Timeout}

	initial, err := repo.Init(context.WithoutCancel(ctx))
	if err != nil {
		return nil, nil, false, err
	}

	syncer, err := mirror.Open(root, roots, matcher, cfg.Integrity.Hash.Algorithm)
	if err != nil {
		return nil, nil, false, err
	}

	return repo, syncer, initial, nil
}

func repositoryMatchers(cfg *config.Config) (map[string]*exclude.Matcher, error) {
	matchers := make(map[string]*exclude.Matcher, len(cfg.Repositories))
	for _, name := range cfg.Names() {
		matcher, err := cfg.Matcher(name)
		if err != nil {
			return nil, err
		}

		matchers[name] = matcher
	}

	return matchers, nil
}

func preparePaths(cfg *config.Config, logger *slog.Logger) error {
	// Loading only parses templates. One that cannot render an event would keep every alert to its
	// notifier retrying in the outbox, so it is rejected before any state is created.
	err := notify.CheckTemplates(cfg)
	if err != nil {
		return err
	}

	// The log destination was inspected when it was opened; only state locations remain.
	checkPathsErr := cfg.CheckStoragePaths()
	if checkPathsErr != nil {
		return fault.Wrap("daemon operation", checkPathsErr)
	}

	for _, path := range []string{cfg.Storage.Path, cfg.Runtime} {
		err := os.MkdirAll(path, 0o700)
		if err != nil {
			return fault.Wrap("daemon operation", err)
		}
	}

	forgetUnconfigured(cfg, logger)

	return nil
}

// forgetUnconfigured removes the status snapshots and flush requests of repositories no longer configured.
// A runtime directory that outlives the daemon, as under OpenRC, would otherwise keep them until a reboot.
func forgetUnconfigured(cfg *config.Config, logger *slog.Logger) {
	entries, err := os.ReadDir(cfg.Runtime)
	if err != nil {
		logger.Warn("list runtime directory", "error", err)

		return
	}

	for _, entry := range entries {
		name, found := strings.CutSuffix(entry.Name(), ".json")
		if !found {
			name, found = strings.CutSuffix(entry.Name(), flushRequestSuffix)
		}

		if _, configured := cfg.Repositories[name]; !found || configured || !entry.Type().IsRegular() ||
			strings.HasPrefix(name, ".") {
			continue
		}

		removeSnapshot(cfg.Runtime, entry.Name(), logger)
	}
}

// lockRepository takes the repository and drops the snapshot a previous process left: it must not look
// current while this one starts, nor stay in place when this attempt fails before writing one. Only the
// holder of the lock may remove it.
func lockRepository(cfg *config.Config, name string, logger *slog.Logger) (*resource.DirectoryLock, error) {
	lock, err := resource.LockDirectory(cfg.RepositoryPath(name))
	if err == nil {
		removeSnapshot(cfg.Runtime, name+".json", logger)
	}

	return lock, err
}

// removeSnapshot removes a runtime file a previous process left.
func removeSnapshot(runtime, name string, logger *slog.Logger) {
	err := os.Remove(filepath.Join(runtime, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		logger.Warn("remove previous runtime file", "file", name, "error", err)
	}
}
