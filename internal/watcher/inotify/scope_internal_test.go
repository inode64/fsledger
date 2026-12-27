package inotify

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/resource"
	"github.com/inode64/fsledger/internal/watcher"
)

func TestSiblingCreateDoesNotInstallRecursiveWatches(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()

	root, sibling := filepath.Join(parent, "root"), filepath.Join(parent, "sibling")
	for _, path := range []string{root, filepath.Join(sibling, "nested")} {
		err := os.MkdirAll(path, 0o700)
		if err != nil {
			t.Fatal(err)
		}
	}

	detector := newWatcher(t, root)

	err := detector.native.Add(parent)
	if err != nil {
		t.Fatal(err)
	}

	detector.handle(fsnotify.Event{Name: sibling, Op: fsnotify.Create})

	if got := detector.native.WatchList(); len(got) != 1 {
		t.Fatal("installed sibling watches", got)
	}

	detector.handle(fsnotify.Event{Name: root, Op: fsnotify.Create})

	if got := detector.native.WatchList(); len(got) != 2 {
		t.Fatal("lost root recreation coverage", got)
	}
}

// A directory removed between the walk listing it and its watch installation is not coverage loss; a watch
// that cannot be installed on a directory still there is.
func TestVanishedDirectoryIsNotCoverageLoss(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()

	detector := newWatcher(t, parent)

	opened, err := os.Open(parent) //nolint:gosec // The test's own temporary directory.
	if err != nil {
		t.Fatal(err)
	}
	defer resource.Close(opened)

	err = detector.watchDirectory(filepath.Join(parent, "vanished"), int(opened.Fd()))
	if !errors.Is(err, filepath.SkipDir) {
		t.Fatal("vanished directory reported as watch failure", err)
	}

	// A closed instance refuses every watch, as an exhausted max_user_watches would.
	err = detector.native.Close()
	if err != nil {
		t.Fatal(err)
	}

	err = detector.watchDirectory(parent, int(opened.Fd()))
	if err == nil || errors.Is(err, filepath.SkipDir) {
		t.Fatal("real watch failure was hidden", err)
	}
}

// A directory whose parent became a symlink to itself is gone like any other: the parent has its own event.
func TestDirectoryBelowLoopedParentIsNotCoverageLoss(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	directory := filepath.Join(parent, "directory")

	err := os.MkdirAll(directory, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	detector := newWatcher(t, root)

	opened, err := os.Open(directory) //nolint:gosec // The test's own temporary directory.
	if err != nil {
		t.Fatal(err)
	}
	defer resource.Close(opened)

	err = errors.Join(os.RemoveAll(parent), os.Symlink(parent, parent))
	if err != nil {
		t.Fatal(err)
	}

	err = detector.watchDirectory(directory, int(opened.Fd()))
	if !errors.Is(err, filepath.SkipDir) {
		t.Fatal("directory gone with its parent reported as watch failure:", err)
	}

	detector.maintainCoverage(fsnotify.Event{Name: directory, Op: fsnotify.Create})

	if detector.Dirty() {
		t.Fatal("directory gone with its parent reported as lost coverage:", detector.LossReason())
	}
}

// A name that no longer leads to the directory the walk opened, as after a symlink swap, keeps no watch.
func TestMisdirectedWatchIsRemoved(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()

	for _, name := range []string{"listed", "elsewhere"} {
		err := os.Mkdir(filepath.Join(parent, name), 0o700)
		if err != nil {
			t.Fatal(err)
		}
	}

	detector := newWatcher(t, parent)

	//nolint:gosec // The test created this directory in its own temporary tree.
	opened, err := os.Open(filepath.Join(parent, "elsewhere"))
	if err != nil {
		t.Fatal(err)
	}
	defer resource.Close(opened)

	listed := filepath.Join(parent, "listed")

	err = detector.watchDirectory(listed, int(opened.Fd()))
	if !errors.Is(err, filepath.SkipDir) || slices.Contains(detector.native.WatchList(), listed) {
		t.Fatal("watch on another directory than the opened one was kept", err, detector.native.WatchList())
	}

	if _, watched := detector.directories.get(listed); watched {
		t.Fatal("misdirected watch recorded")
	}
}

func TestDirectoryWatchesDropsOnlyRenamedTree(t *testing.T) {
	t.Parallel()

	const (
		oldTree = "/source/old"
		nested  = "/source/old/nested"
	)

	watches := watchesOf(oldTree, nested, "/source/other")
	removed := make([]string, 0, 2)

	err := watches.dropTree(oldTree, func(path string) error {
		removed = append(removed, path)

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	slices.Sort(removed)

	if !slices.Equal(removed, []string{oldTree, nested}) {
		t.Fatal("unexpected watches removed", removed)
	}

	if _, kept := watches.get("/source/other"); !kept || len(watches.names.Subtree("/")) != 1 {
		t.Fatal("unrelated watch was dropped", watches)
	}
}

func TestDirectoryWatchesForgetsStaleKernelEntries(t *testing.T) {
	t.Parallel()

	const oldTree = "/source/old"

	watches := watchesOf(oldTree, "/source/old/nested")

	err := watches.dropTree(oldTree, func(path string) error {
		if path == oldTree {
			return fsnotify.ErrNonExistentWatch
		}

		return os.ErrPermission
	})
	if !errors.Is(err, os.ErrPermission) {
		t.Fatal("watch removal failure was lost", err)
	}

	if len(watches.names.Subtree("/")) != 0 {
		t.Fatal("stale watch bookkeeping was retained", watches)
	}
}

// A watch descriptor the kernel already invalidated (directory deleted or moved on a FUSE such as pmxcfs)
// makes inotify_rm_watch fail with EINVAL: the watch is gone, nothing is lost, the parent reported the event.
func TestDirectoryWatchesIgnoreInvalidatedDescriptors(t *testing.T) {
	t.Parallel()

	const oldTree = "/etc/pve/nodes/old"

	watches := watchesOf(oldTree, "/etc/pve/nodes/old/lxc")

	err := watches.dropTree(oldTree, func(string) error {
		return fmt.Errorf("inotify_rm_watch: %w", unix.EINVAL)
	})
	if err != nil {
		t.Fatal("invalidated descriptor reported as coverage loss", err)
	}

	if len(watches.names.Subtree("/")) != 0 {
		t.Fatal("stale watch bookkeeping was retained", watches)
	}
}

// Fsnotify stops watching a directory that moves, and fails when it is already deleted: that loses nothing.
func TestMovedAndDeletedDirectoriesLoseNothing(t *testing.T) {
	t.Parallel()

	const directories = 200

	root := t.TempDir()
	paths := make([]string, directories)

	for index := range paths {
		paths[index] = filepath.Join(root, strconv.Itoa(index))

		err := os.Mkdir(paths[index], 0o700)
		if err != nil {
			t.Fatal(err)
		}
	}

	detector := startedWatcher(t.Context(), t, root)

	for _, path := range paths {
		moved := path + ".moved"

		err := errors.Join(os.Rename(path, moved), os.Remove(moved))
		if err != nil {
			t.Fatal(err)
		}
	}

	last := filepath.Join(root, "last")
	writeFile(t, last)
	waitEvent(t, detector, last, "")

	if detector.Dirty() {
		t.Fatal("deleted directories were reported as lost coverage:", detector.LossReason())
	}
}

func watchesOf(paths ...string) *directoryWatches {
	watches := &directoryWatches{}
	for index, path := range paths {
		watches.set(path, watcher.DirectoryIdentity{Device: 0, Inode: uint64(index + 1), Birth: 0})
	}

	return watches
}

// Watching again a name swapped for a symlink to another watched directory must neither panic in fsnotify
// nor move the watch.
func TestSwappedWatchedNameDoesNotPanic(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	listed, other := filepath.Join(parent, "listed"), filepath.Join(parent, "other")

	detector := newWatcher(t, parent)

	opened := make(map[string]*os.File)

	for _, name := range []string{listed, other} {
		err := os.Mkdir(name, 0o700)
		if err != nil {
			t.Fatal(err)
		}

		//nolint:gosec // The test created this directory in its own temporary tree.
		opened[name], err = os.Open(name)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { resource.Close(opened[name]) })

		err = detector.watchDirectory(name, int(opened[name].Fd()))
		if err != nil {
			t.Fatal(err)
		}
	}

	err := os.Rename(listed, filepath.Join(parent, "moved"))
	if err == nil {
		err = os.Symlink(other, listed)
	}

	if err != nil {
		t.Fatal(err)
	}

	// The name no longer holds the opened directory: the visit is stale and changes nothing.
	err = detector.watchDirectory(listed, int(opened[listed].Fd()))
	if !errors.Is(err, filepath.SkipDir) {
		t.Fatal("stale visit not skipped", err)
	}

	err = detector.dropTree(listed)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Contains(detector.native.WatchList(), other) {
		t.Fatal("the other directory lost its watch")
	}
}

// A restore walk's visit with a descriptor opened before the reader handled a replacement must leave the
// reader's watch for the new directory alone.
func TestStaleWalkVisitKeepsNewerWatch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	name := filepath.Join(root, "n")

	detector := newWatcher(t, root)

	err := os.Mkdir(name, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	stale, err := os.Open(name) //nolint:gosec // The test's own temporary directory.
	if err != nil {
		t.Fatal(err)
	}
	defer resource.Close(stale)

	err = os.Rename(name, filepath.Join(root, "old"))
	if err == nil {
		err = os.Mkdir(name, 0o700)
	}

	if err == nil {
		err = detector.addTree(name)
	}

	if err != nil {
		t.Fatal(err)
	}

	err = detector.watchDirectory(name, int(stale.Fd()))
	if !errors.Is(err, filepath.SkipDir) || !slices.Contains(detector.native.WatchList(), name) {
		t.Fatal("stale visit removed the newer watch", err, detector.native.WatchList())
	}
}

// Two watched directories swapped with RENAME_EXCHANGE, as mv --exchange does, both stay watched: each name's
// Create comes before the Rename of the directory that left it.
func TestExchangedDirectoriesStayWatched(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")

	for _, directory := range []string{first, second} {
		err := os.Mkdir(directory, 0o700)
		if err != nil {
			t.Fatal(err)
		}
	}

	detector := startedWatcher(t.Context(), t, root)

	err := unix.Renameat2(unix.AT_FDCWD, first, unix.AT_FDCWD, second, unix.RENAME_EXCHANGE)
	if err != nil {
		t.Skip("RENAME_EXCHANGE unsupported:", err)
	}

	// The exchange ends with the Create of the first name; the reader handled every event before it.
	for exchanged := false; !exchanged; {
		select {
		case raw := <-detector.Events():
			exchanged = raw.Path == first && raw.Operation == event.Create
		case <-time.After(3 * time.Second):
			t.Fatal("no event for the exchange")
		}
	}

	for _, directory := range []string{first, second} {
		writeFile(t, filepath.Join(directory, "after"))
		waitEvent(t, detector, filepath.Join(directory, "after"), "")
	}
}

// A directory renamed away and back, as `mv d tmp && mv tmp d`, keeps its name and its recorded identity, but
// fsnotify dropped the watch of the moved directory: the name must be watched again.
func TestDirectoryRenamedBackStaysWatched(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	directory, moved := filepath.Join(root, "directory"), filepath.Join(root, "moved")

	err := os.Mkdir(directory, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	detector := startedWatcher(t.Context(), t, root)

	err = errors.Join(os.Rename(directory, moved), os.Rename(moved, directory))
	if err != nil {
		t.Fatal(err)
	}

	// The rename back ends with the Create of the first name; the reader handled every event before it.
	for back := false; !back; {
		select {
		case raw := <-detector.Events():
			back = raw.Path == directory && raw.Operation == event.Create
		case <-time.After(3 * time.Second):
			t.Fatal("no event for the rename back")
		}
	}

	writeFile(t, filepath.Join(directory, "after"))
	waitEvent(t, detector, filepath.Join(directory, "after"), "")
}

// A failed identity lookup is not a directory that left: skipping it would leave the tree unwatched.
func TestIdentityFailureIsNotASkippedDirectory(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()

	detector := newWatcher(t, parent)

	err := detector.watchDirectory(parent, -1)
	if err == nil || errors.Is(err, filepath.SkipDir) {
		t.Fatal("identity failure was treated as a directory that left", err)
	}
}

// A create that cannot be stated, and is not gone, has to be walked again. Ignoring it leaves the directory
// without a watch and without a loss that would install one.
func TestUnstatedCreateReportsCoverageLoss(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	detector := newWatcher(t, root)

	// A NUL in the name makes Lstat fail with EINVAL, which is not "the name disappeared".
	detector.maintainCoverage(fsnotify.Event{Name: root + "/new\x00dir", Op: fsnotify.Create})

	if !detector.Dirty() {
		t.Fatal("create that could not be stated was ignored")
	}
}
