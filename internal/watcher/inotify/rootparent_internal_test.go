package inotify

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/resource"
	"github.com/inode64/fsledger/internal/watcher"
)

// The "/" watch over a root such as /etc names its events "//etc": the removal of the root itself must still be
// reported under the canonical path and drop its recursive watches.
func TestRootParentRemovalIsCanonical(t *testing.T) {
	t.Parallel()

	const root = "/etc"

	detector := newWatcher(t, root)

	detector.directories.set(root, watcher.DirectoryIdentity{Device: 0, Inode: 1, Birth: 0})
	detector.directories.set(filepath.Join(root, "ssh"), watcher.DirectoryIdentity{Device: 0, Inode: 2, Birth: 0})

	detector.handle(fsnotify.Event{Name: "//etc", Op: fsnotify.Remove})

	select {
	case raw := <-detector.Events():
		if raw.Path != root || raw.Operation != event.Remove {
			t.Fatal("root removal reported under the wrong path", raw)
		}
	default:
		t.Fatal("root removal was dropped")
	}

	if len(detector.directories.names.Subtree("/")) != 0 {
		t.Fatal("stale root watches were retained", detector.directories)
	}
}

// A recreated root reported with the doubled leading slash of the "/" watch must recover its recursive watches.
func TestRootParentCreationRestoresCoverage(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "root")

	err := os.MkdirAll(filepath.Join(root, "nested"), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	detector := newWatcher(t, root)

	detector.handle(fsnotify.Event{Name: "/" + root, Op: fsnotify.Create})

	if got := detector.native.WatchList(); len(got) != 2 {
		t.Fatal("lost root recreation coverage", got)
	}

	if _, watched := detector.directories.get(root); !watched || len(detector.directories.names.Subtree("/")) != 2 {
		t.Fatal("root watch recorded under a non-canonical path", detector.directories)
	}
}

// A consumed loss makes the reader walk the root again: coverage recovers without a restart.
func TestCoverageRecoversAfterLoss(t *testing.T) {
	t.Parallel()

	detector := startedWatcher(t.Context(), t, t.TempDir())

	detector.queue.Lose("inotify queue overflow")

	if !detector.Dirty() {
		t.Fatal("loss not reported")
	}

	deadline := time.Now().Add(5 * time.Second)
	for detector.PollingRequired() {
		if time.Now().After(deadline) {
			t.Fatal("coverage stayed lost after the walk")
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// A new directory put in place of the one holding the root has no watch, nor has the root inside it: the source
// would never be reported again.
func TestReplacedParentIsWatchedAgain(t *testing.T) {
	t.Parallel()

	parent := filepath.Join(t.TempDir(), "app")
	root := filepath.Join(parent, "config")
	replacement := parent + ".new"

	err := errors.Join(os.MkdirAll(root, 0o700), os.MkdirAll(filepath.Join(replacement, filepath.Base(root)), 0o700))
	if err != nil {
		t.Fatal(err)
	}

	detector := startedWatcher(t.Context(), t, root)

	// Exchanging both leaves no moment without a parent, which only the next walk would see back.
	err = unix.Renameat2(unix.AT_FDCWD, replacement, unix.AT_FDCWD, parent, unix.RENAME_EXCHANGE)
	if err != nil {
		t.Skip("filesystem cannot exchange directories", err)
	}

	waitReason(t, detector, root, ParentReason)

	if detector.Dirty() {
		t.Fatal("a deliberate change was reported as lost events", detector.LossReason())
	}

	if !eventually(func() bool { return !detector.PollingRequired() }) {
		t.Fatal("coverage stayed lost after the walk")
	}

	created := filepath.Join(root, "created")
	writeFile(t, created)
	waitEvent(t, detector, created, "")

	// The parent reports the root itself only if it is watched again too.
	err = errors.Join(os.RemoveAll(root), os.Mkdir(root, 0o700))
	if err != nil {
		t.Fatal(err)
	}

	waitEvent(t, detector, root, "")
}

// The move of a directory above the parent takes every watch along, and none reports it: only looking at the parent
// tells that another one stands there, or none. The watcher is not started: its own checks use the same state.
func TestReplacedAncestorIsWatchedAgain(t *testing.T) {
	t.Parallel()

	ancestor := filepath.Join(t.TempDir(), "app")
	root := filepath.Join(ancestor, "current", "config")
	moved, replacement := ancestor+".old", ancestor+".new"

	err := errors.Join(os.MkdirAll(root, 0o700), os.MkdirAll(filepath.Join(replacement, "current", "config"), 0o700))
	if err != nil {
		t.Fatal(err)
	}

	detector := newWatcher(t, root)
	detector.restoreCoverage(t.Context())
	detector.checkParent()

	if detector.PollingRequired() || len(detector.Events()) != 0 {
		t.Fatal("the same parent was taken for another one")
	}

	err = errors.Join(os.Rename(ancestor, moved), os.Rename(replacement, ancestor))
	if err != nil {
		t.Fatal(err)
	}

	detector.checkParent()
	waitReason(t, detector, root, ParentReason)
	detector.restoreCoverage(t.Context())

	if detector.PollingRequired() || !detector.ReconciliationPending() || detector.Dirty() {
		t.Fatal("coverage stayed lost after the walk, or what changed before it was not reconciled")
	}

	created := filepath.Join(root, "created")
	writeFile(t, filepath.Join(moved, "current", "config", "moved"))
	writeFile(t, created)

	if native := <-detector.native.Events; native.Name != created {
		t.Fatal("the watches still follow the directory moved away:", native)
	}

	err = os.Rename(ancestor, replacement)
	if err != nil {
		t.Fatal(err)
	}

	detector.checkParent()
	waitReason(t, detector, root, ParentReason)
	detector.restoreCoverage(t.Context())
	detector.checkParent()

	if !detector.PollingRequired() || len(detector.Events()) != 0 {
		t.Fatal("a missing parent was taken for a covered one, or reported again")
	}
}

// Nothing reports the return of a deleted parent, so every walk that misses it must ask for another one. The
// watcher is not started: its own walks would take the request.
func TestMissingParentIsWaitedFor(t *testing.T) {
	t.Parallel()

	app := filepath.Join(t.TempDir(), "app")
	root := filepath.Join(app, "config", "current")

	detector := newWatcher(t, root)

	detector.restoreCoverage(t.Context())

	if !detector.coverageLost.Load() || detector.Dirty() || len(detector.rewalk) != 1 {
		t.Fatal("a missing parent was taken for a covered one, or no other walk was requested")
	}

	<-detector.rewalk
	writeFile(t, app)
	detector.restoreCoverage(t.Context())

	if !detector.coverageLost.Load() || detector.Dirty() || len(detector.rewalk) != 1 {
		t.Fatal("no other walk was requested for a parent below a file")
	}

	err := errors.Join(os.Remove(app), os.MkdirAll(root, 0o700))
	if err != nil {
		t.Fatal(err)
	}

	detector.restoreCoverage(t.Context())

	if watched := detector.native.WatchList(); detector.coverageLost.Load() || len(watched) != 2 {
		t.Fatal("the parent and the root were not watched after their return", watched)
	}

	if !detector.ReconciliationPending() {
		t.Fatal("changes made before the root was watched again were left to the next scheduled scan")
	}

	detector.restoreCoverage(t.Context())

	if detector.ReconciliationPending() {
		t.Fatal("a walk that found the same parent requested a scan")
	}
}

// The reconciliation of a loss runs before the walk that watches the directories created meanwhile: what changes in
// them in between is reported by nobody. The watcher is not started: its own walks would take the request.
func TestDirectoryFoundAfterALossIsReconciled(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	detector := treeWatcher(t, root)

	err := detector.watchParent()
	if err != nil {
		t.Fatal(err)
	}

	detector.restoreCoverage(t.Context())

	if detector.ReconciliationPending() {
		t.Fatal("a walk that watched nothing new requested a scan")
	}

	created := filepath.Join(root, "created")

	err = os.Mkdir(created, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	detector.restoreCoverage(t.Context())

	if !slices.Contains(detector.native.WatchList(), created) {
		t.Fatal("the directory created during the loss is not watched")
	}

	if !detector.ReconciliationPending() {
		t.Fatal("changes made in a new directory before it was watched were left to the next scheduled scan")
	}
}

// A failed mount follower is not restored by any walk: reconciliation must keep covering mounts.
func TestStoppedMountFollowerKeepsPolling(t *testing.T) {
	t.Parallel()

	detector := newWatcher(t, t.TempDir())

	detector.stopFollowing(nil)

	if detector.PollingRequired() {
		t.Fatal("a closed follower forced polling")
	}

	detector.stopFollowing(os.ErrDeadlineExceeded)

	if !detector.PollingRequired() || !detector.Dirty() {
		t.Fatal("a failed follower was not reported")
	}

	detector.restoreCoverage(t.Context())

	if !detector.PollingRequired() {
		t.Fatal("a walk cleared the failed follower")
	}
}

// A directory created past PATH_MAX cannot be watched or even stat'ed: reconciliation must cover it.
func TestCreationPastPathMaxForcesPolling(t *testing.T) {
	t.Parallel()

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()

	detector, err := New(root, matcher)
	if err != nil {
		t.Fatal(err)
	}
	defer resource.Close(detector)

	name := filepath.Join(root, strings.Repeat(strings.Repeat("d", 250)+"/", 17), "new")
	detector.maintainCoverage(fsnotify.Event{Name: name, Op: fsnotify.Create})

	if !detector.PollingRequired() {
		t.Fatal("a directory past PATH_MAX was left uncovered")
	}
}

// Close waits for a running restore walk, which stops at the next directory once the watcher closes.
func TestRestoreWalkStopsWithItsContext(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	err := os.MkdirAll(filepath.Join(root, "nested"), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	detector := newWatcher(t, root)

	detector.coverageLost.Store(true)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	detector.restoreCoverage(ctx)

	if got := detector.native.WatchList(); len(got) != 0 || !detector.coverageLost.Load() {
		t.Fatal("a cancelled walk went on, or restored coverage:", got)
	}
}

// Without another loss nothing asked for a walk again after one that failed, and the source stayed on scheduled scans.
func TestFailedWalkIsRepeated(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}

	root := t.TempDir()
	unreadable := filepath.Join(root, "unreadable")

	err := os.Mkdir(unreadable, 0o000)
	if err != nil {
		t.Fatal(err)
	}

	detector := newWatcher(t, root)
	detector.coverageLost.Store(true)
	detector.restoreCoverage(t.Context())

	if !detector.coverageLost.Load() {
		t.Fatal("a failed walk restored coverage")
	}

	select {
	case <-detector.rewalk:
	default:
		t.Fatal("a failed walk was the last one")
	}
}

// fsnotify reports a watch it fails to remove after a move while holding the lock its Add and Remove take: the
// error must be read while the reader waits for that lock, or neither ever proceeds.
func TestErrorsDrainWhileTheReaderWaits(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	moved := filepath.Join(root, "moved")

	err := os.Mkdir(moved, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	detector := startedWatcher(t.Context(), t, root)

	// The reader waits for the lock with the directory created first; fsnotify reads the move only after the
	// moved directory is gone, and fails to remove its watch.
	detector.coverage.Lock()
	defer detector.coverage.Unlock()

	err = os.Mkdir(filepath.Join(root, "created"), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	fillEvents(t, detector, root)

	err = errors.Join(os.Rename(moved, moved+".old"), os.Remove(moved+".old"))
	if err != nil {
		t.Fatal(err)
	}

	timeout := time.After(5 * time.Second)

	for removed := false; !removed; {
		select {
		case native := <-detector.native.Events:
			removed = native.Name == moved+".old" && native.Has(fsnotify.Remove)
		case <-timeout:
			failStopped(t, detector)
		}
	}

	// That error loses nothing, while an overflow does.
	detector.native.Errors <- fsnotify.ErrEventOverflow

	if !eventually(detector.Dirty) {
		t.Fatal("the fsnotify error was not reported as a loss")
	}
}

// Before Start, as while it installs the first watches, nobody reads fsnotify's events, yet the error it reports
// for a watch it fails to remove after a move must still be read, or its next Add waits forever.
func TestErrorsDrainBeforeStart(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	moved := filepath.Join(root, "moved")

	err := os.Mkdir(moved, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	detector := newWatcher(t, root)

	err = errors.Join(detector.native.Add(root), detector.native.Add(moved))
	if err != nil {
		t.Fatal(err)
	}

	// fsnotify reads the move only after the moved directory is gone, and fails to remove its watch.
	fillEvents(t, detector, root)

	err = errors.Join(os.Rename(moved, moved+".old"), os.Remove(moved+".old"))
	if err != nil {
		t.Fatal(err)
	}

	added := make(chan error, 1)

	go func() {
		for native := range detector.native.Events {
			if native.Name == moved+".old" && native.Has(fsnotify.Remove) {
				break
			}
		}

		added <- detector.native.Add(root)
	}()

	select {
	case err = <-added:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		failStopped(t, detector)
	}
}

// failStopped fails a test whose fsnotify stopped; reading its pending error lets fsnotify, and so the cleanup,
// go on.
func failStopped(t *testing.T, detector *Watcher) {
	t.Helper()

	select {
	case err := <-detector.native.Errors:
		t.Fatal("fsnotify stopped on an error nobody read:", err)
	default:
		t.Fatal("no event for the removed directory")
	}
}

// fillEvents creates files under root until fsnotify's channel is full: fsnotify then reads no event meanwhile.
func fillEvents(t *testing.T, detector *Watcher, root string) {
	t.Helper()

	for name := range watcher.QueueSize + 1 {
		writeFile(t, filepath.Join(root, strconv.Itoa(name)))
	}

	if !eventually(func() bool { return len(detector.native.Events) == cap(detector.native.Events) }) {
		t.Fatal("fsnotify's channel did not fill")
	}
}

// eventually reports whether condition holds within five seconds.
func eventually(condition func() bool) bool {
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			return false
		}

		time.Sleep(time.Millisecond)
	}

	return true
}

func TestParentReplacedDuringCoverageLoss(t *testing.T) {
	t.Parallel()
	ancestor := filepath.Join(t.TempDir(), "ancestor")
	parent := filepath.Join(ancestor, "parent")
	root := filepath.Join(parent, "file")

	err := os.MkdirAll(parent, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, root)
	detector := newWatcher(t, root)

	err = detector.watchParent()
	if err != nil {
		t.Fatal(err)
	}

	detector.loseCoverage()

	moved := ancestor + ".old"

	err = os.Rename(ancestor, moved)
	if err != nil {
		t.Fatal(err)
	}

	err = os.MkdirAll(parent, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, root)
	detector.restoreCoverage(t.Context())

	if !detector.ReconciliationPending() || detector.PollingRequired() {
		t.Fatal("restoring a file root missed its new parent")
	}

	writeFile(t, filepath.Join(moved, "parent", "stale"))
	writeFile(t, root)

	select {
	case native := <-detector.native.Events:
		if native.Name != root {
			t.Fatal("watch followed the old parent", native)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replacement parent is not watched")
	}
}
