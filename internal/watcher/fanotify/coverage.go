package fanotify

import (
	"errors"
	"hash/maphash"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/filehandle"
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
// A marked directory that is gone stays covered: every name in it left before it did, and the kernel queued those
// events for this watcher. The inotify ones, without an actor, may come later and would conflict with them.
func (w *Watcher) Covers(path string) bool {
	if !w.Covering(path) {
		return false
	}

	parent := filepath.Dir(path)

	identity, found := w.markedIdentity(parent)
	if !found && path == w.path {
		identity, found = w.markedRootParent()
	}

	return found && heldDirectory(parent, identity)
}

// Covering reports that directories are marked as they appear around path, whether or not its own one is yet.
func (w *Watcher) Covering(path string) bool {
	return w.mode == ModeDFIDName && !w.coverageLost.Load() && !w.queue.HasLoss() && pathutil.Contains(w.path, path)
}

// directoryMark is what is remembered of a marked directory. A server may have more than 100,000 of them, so it
// keeps a key of the handle instead of the handle. One that departed keeps its path alone, with no identity that a
// directory created there could match, until a refresh of the coverage.
type directoryMark struct {
	identity watcher.DirectoryIdentity
	handle   uint64
}

func (w *Watcher) markedIdentity(path string) (watcher.DirectoryIdentity, bool) {
	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	mark, found := w.marks.Get(path)

	return mark.identity, found
}

func (w *Watcher) markedRootParent() (watcher.DirectoryIdentity, bool) {
	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	return w.rootParent, w.rootParent != watcher.DirectoryIdentity{}
}

// rememberMark records the directory marked at path, with the key of its handle or zero without one.
func (w *Watcher) rememberMark(path string, identity watcher.DirectoryIdentity, handle uint64) {
	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	if previous, found := w.marks.Get(path); found {
		w.forgetHandle(path, previous.handle)
	}

	w.marks.Set(path, directoryMark{identity: identity, handle: handle})

	if handle == 0 {
		return
	}

	if w.directories == nil {
		w.directories = make(map[uint64]string)
	}

	w.directories[handle] = path
}

// forgetHandle needs marksMutex held. The directory may be remembered under another path by now.
func (w *Watcher) forgetHandle(path string, handle uint64) {
	if w.directories[handle] == path {
		delete(w.directories, handle)
	}
}

func (w *Watcher) handleKey(handle filehandle.Handle) uint64 {
	return maphash.Bytes(w.handleSeed, handle.Bytes)
}

// directoryPath names the directory of an event. The kernel cannot name one deleted since, as rm -r does with each
// one it empties: the path it was marked under does, unless the root is another directory by now.
func (w *Watcher) directoryPath(handle filehandle.Handle) (string, error) {
	path, err := w.handles.Path(handle)
	if !transientFIDError(err) {
		return path, err
	}

	w.marksMutex.Lock()
	remembered, found := w.directories[w.handleKey(handle)]
	root, marked := w.marks.Get(w.path)
	w.marksMutex.Unlock()

	if found && marked && heldDirectory(w.path, root.identity) {
		return remembered, nil
	}

	return "", err
}

func (w *Watcher) clearMarks() {
	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	w.marks = pathindex.Index[directoryMark]{}
	w.directories = nil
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
		// Without a mark, only inotify tells what leaves the directory.
		w.forgetMarks(path)

		return err
	}

	var key uint64

	if w.handles != nil {
		handle, handleErr := w.handles.Of(directory)
		if handleErr == nil {
			key = w.handleKey(handle)
		}
	}

	w.rememberMark(path, identity, key)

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

// departMarks drops the identities remembered for a directory that left its path and for its subtree. The kernel
// destroys a deleted directory's marks with its inode, and a directory recreated there may reuse the inode number
// (ext4, xfs): the stale identity would let mark skip fanotify_mark and Covers suppress companion events of an
// unmarked directory. The subtree goes too: a moved directory takes it along, and the child deletions of a removed
// one name a parent that may no longer resolve.
func (w *Watcher) departMarks(path string) {
	if path == "" || !pathutil.Contains(w.path, path) {
		return
	}

	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	for name, mark := range w.marks.Subtree(path) {
		w.forgetHandle(name, mark.handle)
		w.marks.Set(name, directoryMark{})
	}
}

// forgetMarks drops everything remembered for a directory and its subtree.
func (w *Watcher) forgetMarks(path string) {
	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	for name, mark := range w.marks.Subtree(path) {
		w.forgetHandle(name, mark.handle)
	}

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

// heldDirectory reports that path still names the directory, or nothing since it was deleted or moved away.
func heldDirectory(path string, identity watcher.DirectoryIdentity) bool {
	current, err := watcher.IdentifyPath(path)

	return integrity.Replaced(err) || (err == nil && current == identity)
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
