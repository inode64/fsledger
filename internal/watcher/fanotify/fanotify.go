// Package fanotify implements Linux notification groups directly with x/sys/unix.
// Every mode attributes writes, fid adds attribute changes, and dfid_name creations, deletions and renames.
package fanotify

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/maphash"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/filehandle"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/pathindex"
	"github.com/inode64/fsledger/internal/pathutil"
	"github.com/inode64/fsledger/internal/resource"
	"github.com/inode64/fsledger/internal/watcher"
)

const (
	metadataSize      = 24
	coverageQueueSize = 64
	infoHeaderSize    = 4
	// The kernel fills the buffer for as long as a program keeps writing: a larger one would return its events when it
	// may have exited. One event takes about 1 KiB at most.
	eventBufferSize  = 4096
	pollMilliseconds = 100
	// FAN_ATTRIB requires FID groups: in fd mode, metadata changes come from the companion inotify/polling backend.
	notificationMask = unix.FAN_CLOSE_WRITE | unix.FAN_MODIFY | unix.FAN_EVENT_ON_CHILD
)

// Watcher owns one fanotify group in fd, fid or dfid_name mode, with optional PIDFD records.
type Watcher struct {
	cancel       context.CancelFunc
	coverageDone chan struct{}
	refreshPaths chan string
	refreshAll   chan struct{}
	done         chan struct{}
	handles      *filehandle.Resolver
	matcher      *exclude.Matcher
	observe      func(event.Raw)
	queue        *watcher.Queue
	// marks is shared by the reader, coverage refreshes and Covers.
	marks pathindex.Index[directoryMark]
	// directories finds the path of a marked directory by the key of its handle once it is deleted. marksMutex
	// guards it too.
	directories map[uint64]string
	mode        string
	path        string
	// rootParent is the marked directory that holds the root, kept apart from marks because its mask leaves out the
	// writes to the root's siblings; zero without that mark. marksMutex guards it too.
	rootParent    watcher.DirectoryIdentity
	handleSeed    maphash.Seed
	marksMutex    sync.Mutex
	coverageEpoch uint64
	mask          uint64
	// device is the root's filesystem, the one the handle anchor resolves; marks never leave it.
	device        uint64
	fd            int
	once          sync.Once
	coverageMutex sync.Mutex
	coverageLost  atomic.Bool
	// unmarked reports directories left unmarked below the root, on another filesystem or beyond the mark
	// limit; only a walk of the root clears it.
	unmarked atomic.Bool
	// markLimit reports that the last walk of the root hit the kernel's mark limit.
	markLimit atomic.Bool
	pidfd     bool
}

// New tries PIDFD independently and falls back to ordinary PID events.
func New(path string, matcher *exclude.Matcher) (*Watcher, error) {
	detector := &Watcher{
		refreshPaths: make(
			chan string,
			coverageQueueSize,
		),
		refreshAll:   make(chan struct{}, 1),
		fd:           -1,
		path:         path,
		matcher:      matcher,
		queue:        watcher.NewQueue(watcher.QueueSize),
		done:         make(chan struct{}),
		coverageDone: make(chan struct{}),
		handleSeed:   maphash.MakeSeed(),
	}

	err := detector.initialize()
	if err != nil {
		return nil, err
	}

	return detector, nil
}

// Name identifies this detector's notifications.
func (*Watcher) Name() string { return event.Fanotify }

// OnWriter has observe called with the writer of each event as soon as it is read, before its path is known: a short
// command exits within microseconds. observe must not block nor keep the pidfd, and is set before Start.
func (w *Watcher) OnWriter(observe func(raw event.Raw)) { w.observe = observe }

// LossReason consumes the cause of the loss reported by Dirty.
func (w *Watcher) LossReason() string { return w.queue.LossReason() }

// Events exposes a nonblocking bounded stream.
func (w *Watcher) Events() <-chan *event.Raw { return w.queue.Channel }

// Dirty consumes dropped events and kernel overflow state.
func (w *Watcher) Dirty() bool {
	dirty := w.queue.Dirty()
	if dirty {
		w.invalidateCoverage()
	}

	return dirty
}

// ReconciliationPending consumes routine requests independently of overflow.
func (w *Watcher) ReconciliationPending() bool { return w.queue.ReconciliationPending() }

// MarkLimitReached reports directories left unmarked by the kernel's mark limit, which reconciliation covers.
func (w *Watcher) MarkLimitReached() bool { return w.markLimit.Load() }

// Start installs recursive marks before starting the reader and coverage refresher.
func (w *Watcher) Start(ctx context.Context) error {
	err := w.markTree(w.path, nil)
	if err != nil {
		return fmt.Errorf("fanotify mark %s: %w", w.path, err)
	}

	ctx, w.cancel = context.WithCancel(ctx)
	go w.read(ctx)
	go w.refresh(ctx)

	return nil
}

// Close stops readers before releasing the group and any unconsumed PIDFDs.
func (w *Watcher) Close() error {
	var err error

	w.once.Do(func() {
		if w.cancel != nil {
			w.cancel()
			<-w.done
			<-w.coverageDone
		}

		err = unix.Close(w.fd)

		if w.handles != nil {
			err = errors.Join(err, w.handles.Close())
		}

		for {
			select {
			case raw := <-w.queue.Channel:
				resource.OptionalFile(raw.PIDFD)
			default:
				return
			}
		}
	})

	return fault.Wrap("close fanotify", err)
}

func signed(value []byte) int {
	//nolint:gosec // fanotify's ABI encodes signed 32-bit fd/PID values, including -1.
	return int(int32(binary.NativeEndian.Uint32(value)))
}

// readPIDFD also reports FAN_NOPIDFD, which marks a writer already reaped when the event was read.
func readPIDFD(info []byte) (*os.File, bool, error) {
	var result *os.File

	reaped := false

	for len(info) > 0 {
		if len(info) < infoHeaderSize {
			resource.OptionalFile(result)

			return nil, false, fault.New("truncated fanotify info header")
		}

		length := int(binary.NativeEndian.Uint16(info[2:4]))
		if length < infoHeaderSize || length > len(info) {
			resource.OptionalFile(result)

			return nil, false, fault.New("invalid fanotify info length")
		}

		if info[0] == unix.FAN_EVENT_INFO_TYPE_PIDFD && length >= 8 {
			descriptor := signed(info[4:8])
			reaped = descriptor == unix.FAN_NOPIDFD

			if descriptor >= 0 {
				resource.OptionalFile(result)

				result = os.NewFile(uintptr(descriptor), "fanotify-pidfd")
			}
		}

		info = info[length:]
	}

	return result, reaped, nil
}

func (w *Watcher) markTree(path string, verified map[string]bool) error {
	path = filepath.Clean(path)
	if !pathutil.Contains(w.path, path) {
		return fault.New("refuse fanotify mark outside watched root: " + path)
	}

	if path == w.path {
		w.markRootParent()
	}

	info, err := os.Lstat(path)
	// A name below a parent that became a file or a looping symlink is gone too: the parent has its own event.
	if integrity.Replaced(err) {
		if path == w.path {
			w.unmarked.Store(true)
		}

		return nil
	}

	// A directory too deep to name stays unmarked, left to reconciliation like a walk's deep directories.
	if errors.Is(err, unix.ENAMETOOLONG) {
		w.unmarked.Store(true)

		return nil
	}

	if err != nil {
		return fault.Wrap("stat watched root", err)
	}

	if !info.IsDir() {
		return w.markParent(path, verified)
	}

	if w.matcher.Match(path) {
		return nil
	}

	skipped, limited, err := w.walkTree(path, verified)
	// A subtree cannot tell that nothing else remains unmarked below the root; only a walk of the root can.
	if err == nil && (skipped || path == w.path) {
		w.unmarked.Store(skipped)
	}

	// Likewise, only a walk of the root can tell that the mark limit no longer leaves directories unmarked.
	if err == nil && (limited || path == w.path) {
		w.markLimit.Store(limited)
	}

	return err
}

func markLimit(err error) bool { return errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.ENOMEM) }

// walkTree marks the selected directories below path and reports whether it left directories unmarked, and
// whether the mark limit was the cause. The walk never follows a symlink, even one swapped in meanwhile.
func (w *Watcher) walkTree(path string, verified map[string]bool) (bool, bool, error) {
	skipped, limited := false, false

	deep, err := watcher.WalkDirectories(path, w.matcher.MatchEntry, func(name string, directory int) error {
		markErr := verify(name, w.markAt(name, directory), verified)
		// A filesystem mounted below the root after Start is a boundary, like the nested mounts excluded at startup,
		// but without a watcher of its own: reconciliation covers it. So is a directory beyond the mark limit;
		// treating it as lost coverage would flush and re-mark every 30 seconds. At the root it is lost coverage.
		if name != w.path && (errors.Is(markErr, errOtherFilesystem) || markLimit(markErr)) {
			skipped, limited = true, limited || markLimit(markErr)

			return fs.SkipDir
		}

		return markErr
	})

	// Directories too deep to name stay unmarked, like those on another filesystem.
	return skipped || deep, limited, fault.Wrap("install fanotify marks", err)
}

// pidfdBacklog bounds the pidfds one group keeps queued, far below its queue size.
const pidfdBacklog = 256

const (
	coverageRefreshInterval = 30 * time.Second
	coverageSweepInterval   = 10 * time.Minute
)

func (w *Watcher) refresh(ctx context.Context) {
	defer close(w.coverageDone)

	lastSweep := time.Now()

	ticker := time.NewTicker(coverageRefreshInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case path := <-w.refreshPaths:
			err := w.markTree(path, nil)
			if err != nil {
				w.loss(err.Error())
			}
		case <-w.refreshAll:
			w.refreshCoverage()

			lastSweep = time.Now()
		case now := <-ticker.C:
			if w.needsCoverageRefresh(now, lastSweep) {
				w.refreshCoverage()

				lastSweep = now
			}
		}
	}
}

func (w *Watcher) refreshCoverage() {
	w.coverageMutex.Lock()
	epoch := w.coverageEpoch
	w.coverageMutex.Unlock()

	if w.coverageLost.Load() {
		err := w.resetMarks()
		if err != nil {
			w.loss(err.Error())

			return
		}
	}

	verified := make(map[string]bool)

	err := w.markTree(w.path, verified)
	if err != nil {
		w.loss(err.Error())

		return
	}

	// A root can disappear between stat and the walk. Acknowledge the loss, but leave
	// reconciliation enabled until a later refresh verifies coverage again.
	if len(verified) == 0 {
		w.unmarked.Store(true)
	}

	w.finishCoverageRefresh(epoch, verified)
}

func (w *Watcher) finishCoverageRefresh(epoch uint64, verified map[string]bool) {
	// A loss that arrived during this walk cannot be acknowledged by it.
	w.coverageMutex.Lock()
	defer w.coverageMutex.Unlock()

	if epoch == w.coverageEpoch {
		w.coverageLost.Store(false)
	} else {
		// The walk succeeded, but its snapshot is stale. Retry without waiting for the ticker.
		w.requestCoverageRefresh()
	}

	w.marksMutex.Lock()
	defer w.marksMutex.Unlock()

	var stale []string

	for path, mark := range w.marks.All() {
		if !verified[path] && !matchesDirectory(path, mark.identity) {
			stale = append(stale, path)
		}
	}

	for _, path := range stale {
		mark, _ := w.marks.Get(path)
		w.marks.Delete(path)
		w.forgetHandle(path, mark.handle)
	}
}

func (w *Watcher) loss(reason string) {
	w.invalidateCoverage()
	w.queue.Lose(reason)
}

func (w *Watcher) invalidateCoverage() {
	w.coverageMutex.Lock()
	newlyLost := !w.coverageLost.Swap(true)
	w.coverageEpoch++
	w.coverageMutex.Unlock()

	if newlyLost {
		w.requestCoverageRefresh()
	}
}

func (w *Watcher) requestCoverageRefresh() {
	select {
	case w.refreshAll <- struct{}{}:
	default:
	}
}

// requestTree queues a path already selected by updateDirectoryCoverage. A burst of new directories that
// overflows the queue loses no event: a full refresh marks them, and Covers leaves them to inotify meanwhile.
func (w *Watcher) requestTree(path string) {
	select {
	case w.refreshPaths <- path:
	default:
		w.requestCoverageRefresh()
	}
}

func (w *Watcher) transientPath() {
	w.queue.RequestReconciliation()
}

func (w *Watcher) read(ctx context.Context) {
	defer close(w.done)

	buffer := make([]byte, eventBufferSize)

	for ctx.Err() == nil {
		//nolint:gosec // Linux supplies bounded descriptors/UIDs; the adjacent checks or ABI define the range.
		fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN, Revents: 0}}

		_, err := unix.Poll(fds, pollMilliseconds)
		if errors.Is(err, unix.EINTR) {
			continue
		}

		if err != nil {
			w.loss(err.Error())

			return
		}

		if fds[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			w.loss("fanotify reader lost coverage")

			return
		}

		if fds[0].Revents&unix.POLLIN == 0 {
			continue
		}

		readBatchErr := w.readBatch(buffer)
		if readBatchErr != nil {
			w.loss(readBatchErr.Error())
		}
	}
}

func (w *Watcher) readBatch(buffer []byte) error {
	count, err := unix.Read(w.fd, buffer)
	if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
		return nil
	}

	if err != nil {
		return fault.Wrap("read fanotify", err)
	}

	return w.decode(buffer[:count])
}

func (w *Watcher) decode(buffer []byte) error {
	var result error

	for len(buffer) > 0 {
		if len(buffer) < metadataSize {
			return fault.New("truncated fanotify metadata")
		}

		length := int(binary.NativeEndian.Uint32(buffer[:4]))

		metadata := int(binary.NativeEndian.Uint16(buffer[6:8]))
		if length < metadataSize || length > len(buffer) || metadata < metadataSize || metadata > length {
			return fault.New("invalid fanotify record length")
		}

		record := buffer[:length]
		buffer = buffer[length:]

		err := w.handle(record, metadata)
		result = errors.Join(result, err)
	}

	return result
}

func (w *Watcher) handle(record []byte, metadata int) error {
	descriptor := signed(record[16:20])
	pid := signed(record[20:24])

	if descriptor >= 0 {
		defer resource.FD(descriptor)
	}

	pidfd, reaped, err := readPIDFD(record[metadata:])
	if err != nil {
		return err
	}

	if record[4] != unix.FANOTIFY_METADATA_VERSION {
		resource.OptionalFile(pidfd)

		return fault.New("unsupported fanotify metadata version")
	}

	mask := binary.NativeEndian.Uint64(record[8:16])
	if mask&unix.FAN_Q_OVERFLOW != 0 {
		resource.OptionalFile(pidfd)

		w.loss("FAN_Q_OVERFLOW")

		return nil
	}

	raw := w.writtenBy(pid, pidfd, reaped)

	if descriptor < 0 && w.handles != nil {
		return w.handleFID(record[metadata:], raw, mask)
	}

	if descriptor < 0 {
		resource.OptionalFile(pidfd)

		w.loss("fanotify event without file descriptor")

		return nil
	}

	return w.handleDescriptor(descriptor, raw)
}

// writtenBy starts the event of a writer, identified before anything else is done: a command such as mv exits while
// the paths of its event are resolved.
func (w *Watcher) writtenBy(pid int, pidfd *os.File, reaped bool) event.Raw {
	raw := event.Raw{
		PID: pid, PIDFD: pidfd, Reaped: reaped, Process: processIdentity(pidfd),
		Backend: event.Fanotify, Time: time.Now(), SinceBoot: event.SinceBoot(),
	}

	if w.observe != nil {
		w.observe(raw)
	}

	return raw
}

func (w *Watcher) handleDescriptor(descriptor int, raw event.Raw) error {
	path, err := filehandle.DescriptorPath(descriptor)
	if errors.Is(err, filehandle.ErrDeleted) {
		resource.OptionalFile(raw.PIDFD)
		w.transientPath()

		return nil
	}

	if err != nil {
		resource.OptionalFile(raw.PIDFD)

		return err
	}

	if w.ignored(path) {
		resource.OptionalFile(raw.PIDFD)

		return nil
	}

	raw.Path, raw.Operation = path, event.Write
	w.send(raw)

	return nil
}

// send queues an event. A queued pidfd stays open until the worker resolves its
// process: with every group's queue full, they would exhaust the daemon's descriptors. Past pidfdBacklog the
// process must predate the event instead.
func (w *Watcher) send(raw event.Raw) {
	if raw.PIDFD != nil && len(w.queue.Channel) >= pidfdBacklog {
		resource.OptionalFile(raw.PIDFD)

		raw.PIDFD = nil
	}

	w.queue.Send(raw)
}

// processIdentity returns the inode of a pidfd, which since Linux 6.9 belongs to one process until the next boot,
// even after it exits. Older kernels give every pidfd the same anonymous inode, which identifies nothing.
func processIdentity(pidfd *os.File) uint64 {
	if pidfd == nil {
		return 0
	}

	descriptor := int(pidfd.Fd())

	var system unix.Statfs_t

	err := unix.Fstatfs(descriptor, &system)
	if err != nil || system.Type != unix.PID_FS_MAGIC {
		return 0
	}

	var stat unix.Stat_t

	err = unix.Fstat(descriptor, &stat)
	if err != nil {
		return 0
	}

	return stat.Ino
}

// ignored drops events outside the root, which a file root's marked parent or a directory moved out of the
// root still reports, as well as excluded paths: they would cost procfs resolution only to be discarded.
func (w *Watcher) ignored(path string) bool {
	return !pathutil.Contains(w.path, path) || w.matcher.Match(path)
}

func (w *Watcher) markParent(path string, verified map[string]bool) error {
	parent := filepath.Dir(path)

	markErr := w.mark(parent)
	if path == w.path {
		w.unmarked.Store(markErr != nil)
	}

	return verify(parent, markErr, verified)
}

func verify(path string, err error, verified map[string]bool) error {
	if err == nil && verified != nil {
		verified[path] = true
	}

	if integrity.Replaced(err) {
		return nil
	}

	return err
}
