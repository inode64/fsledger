package fanotify

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/resource"
)

//nolint:funlen,gocognit // Keep mode setup, real kernel write and descriptor cleanup together.
func TestKernelFIDOnly(t *testing.T) {
	t.Parallel()
	source := t.TempDir()

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	detector, err := New(source, matcher)
	if err != nil {
		t.Skipf("fanotify unavailable: %v", err)
	}
	defer resource.Close(detector)

	if detector.handles == nil {
		t.Skip("filesystem handles cannot be resolved")
	}

	err = unix.Close(detector.fd)
	if err != nil {
		t.Fatal(err)
	}

	detector.fd = -1

	err = detector.tryMode(unix.FAN_REPORT_FID, 0)
	if err != nil {
		t.Fatal(err)
	}

	err = detector.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(source, "fid-only")

	err = os.WriteFile(path, []byte("FID without a directory name record"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()

	for {
		select {
		case raw := <-detector.Events():
			resource.OptionalFile(raw.PIDFD)

			if raw.Path == path && raw.Operation == event.Write {
				if raw.PID != os.Getpid() {
					t.Fatal("FID-only event lost its actor")
				}

				return
			}
		case <-timer.C:
			t.Fatal("FID-only write event missing")
		}
	}
}

// An update unpacked in a temporary directory is moved into place and the directory removed, often before the move
// is read: the one it reached resolves, and its writer is known. The name it left is known only if the directory was
// marked, and is reconciled otherwise.
func TestKernelRenameFromDeletedDirectory(t *testing.T) {
	t.Parallel()

	for name, marked := range map[string]bool{"marked": true, "forgotten": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assertRenameFromDeletedDirectory(t, marked)
		})
	}
}

func assertRenameFromDeletedDirectory(t *testing.T, marked bool) {
	t.Helper()
	source := t.TempDir()
	staging, target := filepath.Join(source, "staging"), filepath.Join(source, "target")

	err := errors.Join(os.MkdirAll(filepath.Join(staging, "plugin"), 0o700), os.Mkdir(target, 0o700),
		os.WriteFile(filepath.Join(staging, "file"), nil, 0o600))
	if err != nil {
		t.Fatal(err)
	}

	detector := unreadWatcher(t, source)
	if !marked {
		detector.forgetMarks(staging)
	}

	moved := []string{filepath.Join(target, "plugin"), filepath.Join(target, "file")}
	for _, path := range moved {
		err = os.Rename(filepath.Join(staging, filepath.Base(path)), path)
		if err != nil {
			t.Fatal(err)
		}
	}

	err = errors.Join(os.Remove(staging), detector.readBatch(make([]byte, eventBufferSize)))
	if err != nil {
		t.Fatal(err)
	}

	if detector.Dirty() {
		t.Error("a move out of a deleted directory was reported as a loss:", detector.LossReason())
	}

	var reported, left []string

	for len(detector.queue.Channel) > 0 {
		raw := <-detector.queue.Channel
		resource.OptionalFile(raw.PIDFD)

		if raw.Operation == event.Rename && raw.PID == os.Getpid() {
			reported = append(reported, raw.Path)
			left = append(left, raw.OldPath)
		}
	}

	if !slices.Equal(reported, moved) {
		t.Error("moves out of a deleted directory lost their writer:", reported)
	}

	if marked != slices.Equal(left, []string{filepath.Join(staging, "plugin"), filepath.Join(staging, "file")}) {
		t.Errorf("unexpected names in the deleted directory: %q", left)
	}

	if detector.ReconciliationPending() == marked {
		t.Error("the names left in the deleted directory were not reconciled, or needlessly:", !marked)
	}
}

// unreadWatcher marks source as Start does, but starts no reader: every event waits for the test to read it.
func unreadWatcher(t *testing.T, source string) *Watcher {
	t.Helper()

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	detector, err := New(source, matcher)
	if err != nil {
		t.Skipf("fanotify unavailable: %v", err)
	}

	t.Cleanup(func() { resource.Close(detector) })

	if detector.Mode() != ModeDFIDName {
		t.Skipf("directory name handles unavailable: mode=%s", detector.Mode())
	}

	err = detector.markTree(source, nil)
	if err != nil {
		t.Fatal(err)
	}

	return detector
}

// A deployment that builds a site aside and swaps its directory replaces the root itself, whose own mark leaves with
// the old one. The swap names its writer, and the new tree is watched at once, not at the next coverage check.
func TestKernelReplacedRootKeepsItsWriter(t *testing.T) {
	t.Parallel()

	for name, swap := range map[string]func(source, next string) error{
		"two renames": func(source, next string) error {
			return errors.Join(os.Rename(source, source+".old"), os.Rename(next, source))
		},
		"exchange": func(source, next string) error {
			return unix.Renameat2(unix.AT_FDCWD, next, unix.AT_FDCWD, source, unix.RENAME_EXCHANGE)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assertReplacedRoot(t, swap)
		})
	}
}

func assertReplacedRoot(t *testing.T, swap func(source, next string) error) {
	t.Helper()
	parent := t.TempDir()
	source, next := filepath.Join(parent, "site"), filepath.Join(parent, "next")

	err := errors.Join(os.Mkdir(source, 0o700), os.Mkdir(next, 0o700))
	if err != nil {
		t.Fatal(err)
	}

	detector := unreadWatcher(t, source)

	err = errors.Join(os.WriteFile(filepath.Join(parent, "access.log"), nil, 0o600), swap(source, next))
	if err != nil {
		t.Fatal(err)
	}

	assertOnlyWritten(t, detector, source)

	for len(detector.refreshPaths) > 0 {
		err = detector.markTree(<-detector.refreshPaths, nil)
		if err != nil {
			t.Fatal(err)
		}
	}

	path := filepath.Join(source, "index.html")

	err = os.WriteFile(path, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	assertOnlyWritten(t, detector, path)

	if detector.Dirty() {
		t.Fatal("a replaced root was reported as a loss:", detector.LossReason())
	}
}

// assertOnlyWritten reads the waiting events, which must all name path and this process.
func assertOnlyWritten(t *testing.T, detector *Watcher, path string) {
	t.Helper()

	err := detector.readBatch(make([]byte, eventBufferSize))
	if err != nil {
		t.Fatal(err)
	}

	if len(detector.queue.Channel) == 0 || !detector.Covers(path) {
		t.Fatal("change without events, or left to inotify:", path, len(detector.queue.Channel))
	}

	for len(detector.queue.Channel) > 0 {
		raw := <-detector.queue.Channel
		resource.OptionalFile(raw.PIDFD)

		if raw.Path != path || raw.PID != os.Getpid() {
			t.Fatalf("event of another path or writer: %+v", raw)
		}
	}
}
