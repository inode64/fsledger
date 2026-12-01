package integrity

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/inode64/fsledger/internal/pathutil"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/resource"
)

const directoryBatchSize = 128

// Scanner shares a global concurrency budget across every repository.
type Scanner struct {
	slots chan *readWorkspace
	scans chan struct{}
	roots RootGuard
}

// NewScanner constructs a bounded pool. Both limits must be positive, as configuration validation ensures.
func NewScanner(workers, concurrent int) *Scanner {
	scanner := &Scanner{
		slots: make(chan *readWorkspace, workers),
		scans: make(chan struct{}, concurrent),
		roots: RootGuard{},
	}
	for range cap(scanner.slots) {
		scanner.slots <- newReadWorkspace()
	}

	return scanner
}

// ForRepository shares the budget but pins source roots apart. Repositories may watch the same root, and one
// accepting a filesystem mounted there again, or forgetting the root, must not hide that change from the walk
// of another, whose Confirm would then pass.
func (scanner *Scanner) ForRepository() *Scanner {
	return &Scanner{slots: scanner.slots, scans: scanner.scans, roots: RootGuard{}}
}

// Observe shares the same global budget with full scans.
func (scanner *Scanner) Observe(
	ctx context.Context,
	path, algorithm string,
	content bool,
	copied HashSource,
) (Record, error) {
	var workspace *readWorkspace

	select {
	case workspace = <-scanner.slots:
	case <-ctx.Done():
		return Record{}, fault.Wrap("observation cancelled", ctx.Err())
	}

	defer func() { scanner.slots <- workspace }()

	const attempts = 3

	var (
		record Record
		err    error
	)
	for range attempts {
		record, err = workspace.read(ctx, path, algorithm, content, copied)
		if !errors.Is(err, ErrUnstable) {
			break
		}
	}

	if errors.Is(err, ErrUnstable) {
		err = UnstablePathsError{path}
	}

	return record, err
}

type observation struct {
	err    error
	record Record
}

// ScanPaths walks only the requested paths while guarding configured roots, not
// temporary subdirectories which may legitimately disappear between events. Without
// directories, directory entries are walked into but never observed or visited.
func (scanner *Scanner) ScanPaths(
	ctx context.Context,
	roots, paths []string,
	matcher *exclude.Matcher,
	algorithm string,
	content, directories bool,
	visit func(Record) error,
	copied HashSource,
) error {
	admissionErr := scanner.admitScan(ctx)
	if admissionErr != nil {
		return admissionErr
	}

	defer func() { <-scanner.scans }()

	if len(paths) == 0 {
		paths = roots
	}

	err := scanner.checkPaths(roots, paths)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan string, cap(scanner.slots))
	results := make(chan observation, cap(scanner.slots))
	walkDone := make(chan error, 1)

	go func() {
		defer close(jobs)

		walkDone <- scanner.walkPaths(ctx, paths, scanWalk{matcher: matcher, jobs: jobs, directories: directories})
	}()

	var workers sync.WaitGroup
	for range cap(scanner.slots) {
		workers.Go(func() {
			for path := range jobs {
				record, err := scanner.Observe(ctx, path, algorithm, content, copied)
				select {
				case results <- observation{record: record, err: err}:
				case <-ctx.Done():
					return
				}
			}
		})
	}

	go func() { workers.Wait(); close(results) }()

	failure := consume(results, visit, cancel)

	return errors.Join(failure, <-walkDone, ctx.Err(), scanner.roots.Confirm(roots))
}

func withinRoots(roots []string, path string) bool {
	return pathutil.ValidAbsolute(path) && pathutil.Within(roots, path)
}

func consume(results <-chan observation, visit func(Record) error, cancel context.CancelFunc) error {
	var failures []error

	stopped := false
	for result := range results {
		if stopped {
			continue
		}

		fatal, err := consumeObservation(result, visit)
		if err != nil {
			failures = append(failures, err)
		}

		if fatal {
			stopped = true

			cancel()
		}
	}

	return errors.Join(failures...)
}

// consumeObservation skips a path gone since the walk queued it, including below a parent replaced by a
// file or a symlink: the walk itself rejects a requested path under such a parent.
func consumeObservation(result observation, visit func(Record) error) (bool, error) {
	if Missing(result.err) {
		return false, nil
	}

	if result.err != nil {
		return false, result.err
	}

	err := visit(result.record)
	if Missing(err) {
		return false, nil
	}

	return err != nil && !errors.Is(err, ErrUnstable), err
}

// CheckRoots verifies source availability independently of individual file observations.
func (scanner *Scanner) CheckRoots(roots []string) error { return scanner.roots.Check(roots) }

// ForgetRoots releases sources that left the configured selection.
func (scanner *Scanner) ForgetRoots(roots []string) { scanner.roots.Forget(roots) }

// RootUnavailable reports a pinned source lost together with its filesystem rather than deleted.
func (scanner *Scanner) RootUnavailable(root string) bool { return scanner.roots.Unavailable(root) }

// Do shares the scan budget with the existing serial Git mirror implementation.
func (scanner *Scanner) Do(ctx context.Context, operation func() error) error {
	var workspace *readWorkspace

	select {
	case workspace = <-scanner.slots:
	case <-ctx.Done():
		return fault.Wrap("scan cancelled", ctx.Err())
	}

	defer func() { scanner.slots <- workspace }()

	return operation()
}

func (scanner *Scanner) checkPaths(roots, paths []string) error {
	for _, path := range paths {
		if !withinRoots(roots, path) {
			return fault.New("scan path outside configured sources: " + path)
		}
	}

	return scanner.CheckRoots(roots)
}

// scanWalk is shared by every step of one walk.
type scanWalk struct {
	matcher     *exclude.Matcher
	jobs        chan<- string
	directories bool
}

// queue hands one path to the observation workers.
func (walk scanWalk) queue(ctx context.Context, path string) error {
	select {
	case walk.jobs <- path:
		return nil
	case <-ctx.Done():
		return fault.Wrap("scan cancelled", ctx.Err())
	}
}

// walk checks entries by name only: walkPaths checked the root's ancestors and no excluded directory is entered.
// Directories are queued before they are opened unless the walk leaves them out; a path that turns out
// not to be a directory is then queued as an ordinary entry. A listed directory whose parent became a file
// or a symlink since is gone with it, while a requested path below such a parent is rejected.
//
//nolint:gocognit // Opening, listing and descending share the error handling of one directory.
func (scanner *Scanner) walk(ctx context.Context, path string, listed bool, walk scanWalk) error {
	if walk.matcher.MatchEntry(path) {
		return nil
	}

	if walk.directories {
		err := walk.queue(ctx, path)
		if err != nil {
			return err
		}
	}

	parent, name, err := OpenParent(path)
	if errors.Is(err, os.ErrNotExist) || (listed && Missing(err)) {
		return nil
	}

	if err != nil {
		return err
	}

	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	resource.FD(parent)

	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		if walk.directories {
			return nil
		}

		return walk.queue(ctx, path)
	}

	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fault.Wrap("open scan directory", err)
	}

	directory := os.NewFile(uintptr(fd), path)
	subdirectories, err := listChildren(ctx, directory, path, walk)
	resource.Close(directory)

	// Each directory is closed before its subdirectories are walked: holding one descriptor per level, a
	// chain built below a source could exhaust the daemon's descriptors.
	for _, child := range subdirectories {
		if err != nil {
			break
		}

		err = scanner.walk(ctx, child, true, walk)
	}

	return err
}

// listChildren queues a directory's other entries in bounded batches and returns its subdirectories.
//
//nolint:gocognit // One batched listing loop; split, the batch bound and the error paths separate.
func listChildren(ctx context.Context, directory *os.File, path string, walk scanWalk) ([]string, error) {
	var subdirectories []string

	for {
		entries, readErr := directory.ReadDir(directoryBatchSize)
		for _, entry := range entries {
			child := filepath.Join(path, entry.Name())

			if entry.IsDir() {
				subdirectories = append(subdirectories, child)

				continue
			}

			if walk.matcher.MatchEntry(child) {
				continue
			}

			err := walk.queue(ctx, child)
			if err != nil {
				return nil, err
			}
		}

		// A directory removed since it was opened reads as ENOENT rather than as empty, and the walk holds
		// it open while it waits for the observation workers. Its entries went with it.
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, os.ErrNotExist) {
			return subdirectories, nil
		}

		if readErr != nil {
			return nil, fault.Wrap("read scan directory", readErr)
		}
	}
}

// Admission is independent of file slots: prepare() may observe a file again
// from the visitor, even with one worker. Waiting must not reserve a file slot.
func (scanner *Scanner) admitScan(ctx context.Context) error {
	select {
	case scanner.scans <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fault.Wrap("scan admission cancelled", ctx.Err())
	}
}

func (scanner *Scanner) walkPaths(ctx context.Context, paths []string, walk scanWalk) error {
	for _, root := range paths {
		if walk.matcher.Match(root) {
			continue
		}

		err := scanner.walk(ctx, root, false, walk)
		if err != nil {
			return err
		}
	}

	return nil
}
