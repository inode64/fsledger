package fanotify

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/pathindex"
	"github.com/inode64/fsledger/internal/pathutil"
	"github.com/inode64/fsledger/internal/resource"
	"github.com/inode64/fsledger/internal/watcher"
)

// errOtherFilesystem refuses a mark on a filesystem mounted below the root after Start (or a btrfs subvolume).
// Its events would carry an fsid the root's handle anchor cannot resolve, or the kernel rejects the mark
// (no FID support, mixed fsids); either way every coverage refresh would end in another loss.
var errOtherFilesystem = errors.New("directory is on another filesystem than the watched root")

// Covers reports verified directory-entry coverage in the full FID/name mode.
// Recreated directories must match the marked inode before companion events can be suppressed.
// A path outside the root is never covered: a file root's marked parent also holds its siblings, such as
// another source's directory root, whose events this watcher drops and only inotify then delivers.
func (w *Watcher) Covers(path string) bool {
	if w.mode != ModeDFIDName || w.coverageLost.Load() || w.queue.HasLoss() || !pathutil.Contains(w.path, path) {
		return false
	}

	parent := filepath.Dir(path)

	identity, found := w.markedIdentity(parent)
	if !found && path == w.path {
		identity, found = w.markedRootParent()
	}

	return found && matchesDirectory(parent, identity)
}

func (w *Watcher) markedIdentity(path string) (watcher.DirectoryIdentity, bool) {
	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	return w.marks.Get(path)
}

func (w *Watcher) markedRootParent() (watcher.DirectoryIdentity, bool) {
	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	return w.rootParent, w.rootParent != watcher.DirectoryIdentity{}
}

func (w *Watcher) rememberMark(path string, identity watcher.DirectoryIdentity) {
	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	w.marks.Set(path, identity)
}

func (w *Watcher) clearMarks() {
	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	w.marks = pathindex.Index[watcher.DirectoryIdentity]{}
	w.rootParent = watcher.DirectoryIdentity{}
}

// markRootParent asks for the names created, moved and deleted beside the root: the root's own mark follows the
// directory that a deployment moves away, and only its parent reports the one put in its place. Without this mark,
// as at a mount point, which no rename replaces, inotify reports the root without an actor.
func (w *Watcher) markRootParent() {
	parent := filepath.Dir(w.path)
	if w.mode != ModeDFIDName || parent == w.path {
		return
	}

	var identity watcher.DirectoryIdentity

	directory, err := openDirectory(parent)
	if err == nil {
		identity, err = watcher.IdentifyDescriptor(directory)
		if err == nil {
			err = w.addMark(identity, directory, w.mask&^(unix.FAN_CLOSE_WRITE|unix.FAN_MODIFY))
		}

		resource.FD(directory)
	}

	if err != nil {
		identity = watcher.DirectoryIdentity{}
	}

	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	w.rootParent = identity
}

// mark opens path without following any symlink, so the mark lands on the directory named under the root.
func (w *Watcher) mark(path string) error {
	directory, err := openDirectory(path)
	if err != nil {
		return err
	}

	defer resource.FD(directory)

	return w.markAt(path, directory)
}

func openDirectory(path string) (int, error) {
	parent, name, err := integrity.OpenParent(path)
	if err != nil {
		return -1, fault.Wrap("open directory to mark", err)
	}

	directory, err := integrity.OpenDirectory(parent, name, integrity.DirectoryFlags)
	resource.FD(parent)

	return directory, fault.Wrap("open directory to mark", err)
}

// markAt marks the opened directory, never path itself: path may lead elsewhere by now.
func (w *Watcher) markAt(path string, directory int) error {
	identity, err := watcher.IdentifyDescriptor(directory)
	if err != nil {
		return fault.Wrap("mark "+path, err)
	}

	if !w.coverageLost.Load() {
		if remembered, found := w.markedIdentity(path); found && remembered == identity {
			return nil
		}
	}

	err = w.addMark(identity, directory, w.mask)
	if err != nil {
		return err
	}

	w.rememberMark(path, identity)

	return nil
}

func (w *Watcher) addMark(identity watcher.DirectoryIdentity, directory int, mask uint64) error {
	// The descriptor about to be marked is checked, so a mount racing the walk cannot slip in.
	if identity.Device != w.device {
		return errOtherFilesystem
	}

	err := unix.FanotifyMark(w.fd, unix.FAN_MARK_ADD|unix.FAN_MARK_ONLYDIR, mask, directory, ".")

	return fault.Wrap("mark directory", err)
}

// forgetMarks drops the identities remembered for a directory that left its path and for its subtree. The kernel
// destroys a deleted directory's marks with its inode, and a directory recreated there may reuse the inode number
// (ext4, xfs): the stale identity would let mark skip fanotify_mark and Covers suppress companion events of an
// unmarked directory. The subtree goes too: a moved directory takes it along, and the child deletions of a removed
// one name a parent that may no longer resolve.
func (w *Watcher) forgetMarks(path string) {
	if path == "" || !pathutil.Contains(w.path, path) {
		return
	}

	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	w.marks.DeleteSubtree(path)
}

// Remount marks path again from scratch after the mount table changed there, as inotify's mount follower
// reports: no mark sees a mount or an unmount, the kernel destroyed the marks of an unmounted filesystem, and
// one mounted again may bring back the remembered directory identities. It is safe for concurrent use.
func (w *Watcher) Remount(path string) {
	if !pathutil.Contains(w.path, path) {
		return
	}

	if path == w.path {
		// A file root keeps its mark on the parent, outside the subtree.
		w.clearMarks()
	} else {
		w.forgetMarks(path)
	}

	w.requestTree(path)
}

func (w *Watcher) resetMarks() error {
	if w.fd >= 0 {
		err := unix.FanotifyMark(w.fd, unix.FAN_MARK_FLUSH, 0, unix.AT_FDCWD, "")
		if err != nil {
			return fault.Wrap("flush fanotify marks", err)
		}
	}

	w.clearMarks()

	return nil
}

func matchesDirectory(path string, identity watcher.DirectoryIdentity) bool {
	current, err := watcher.IdentifyPath(path)

	return err == nil && current == identity
}

// PollingRequired remains true while coverage is unverified, the reader has stopped, or directories below
// the root are left unmarked, on another filesystem or beyond the mark limit: as for a nested mount without a
// usable detector at startup, reconciliation covers them.
func (w *Watcher) PollingRequired() bool {
	return w.unmarked.Load() || watcher.PollingRequired(w.done, &w.coverageLost)
}

func (w *Watcher) needsCoverageRefresh(now, lastSweep time.Time) bool {
	if w.mode != ModeDFIDName || w.coverageLost.Load() || now.Sub(lastSweep) >= coverageSweepInterval {
		return true
	}

	info, err := os.Lstat(w.path)
	if err != nil {
		return true
	}

	path := w.path
	if info.IsDir() {
		path = filepath.Join(path, ".fsledger-coverage")
	}

	return !w.Covers(path)
}
