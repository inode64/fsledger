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
// is read: the name it left no longer resolves, but the one it reached does, and its writer is known.
func TestKernelRenameFromDeletedDirectory(t *testing.T) {
	t.Parallel()
	source := t.TempDir()
	staging, target := filepath.Join(source, "staging"), filepath.Join(source, "target")

	err := errors.Join(os.MkdirAll(filepath.Join(staging, "plugin"), 0o700), os.Mkdir(target, 0o700),
		os.WriteFile(filepath.Join(staging, "file"), nil, 0o600))
	if err != nil {
		t.Fatal(err)
	}

	detector := unreadWatcher(t, source)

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

	var reported []string

	for len(detector.queue.Channel) > 0 {
		raw := <-detector.queue.Channel
		resource.OptionalFile(raw.PIDFD)

		if raw.Operation == event.Rename && raw.PID == os.Getpid() {
			reported = append(reported, raw.Path)
		}
	}

	if !slices.Equal(reported, moved) {
		t.Error("moves out of a deleted directory lost their writer:", reported)
	}

	if !detector.ReconciliationPending() {
		t.Error("the names left in the deleted directory were not reconciled")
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
