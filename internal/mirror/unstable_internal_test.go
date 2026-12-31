package mirror

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/resource"
)

func writeUnstableFixture(t *testing.T, path, content string) {
	t.Helper()

	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		t.Fatal(err)
	}
}

func unstableMirror(t *testing.T, directory bool) (*Sync, string, string) {
	t.Helper()
	root, destination := t.TempDir(), t.TempDir()
	hot := filepath.Join(root, "hot")

	previous := hot
	if directory {
		previous = filepath.Join(hot, "child")
	}

	writeUnstableFixture(t, previous, "previous")
	writeUnstableFixture(t, filepath.Join(root, "deleted"), "deleted")

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	syncer, err := Open(destination, []string{root}, matcher, "sha256")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { resource.Close(syncer) })

	err = syncer.ReconcileContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	err = os.RemoveAll(hot)
	if err != nil {
		t.Fatal(err)
	}

	writeUnstableFixture(t, hot, "changing")
	writeUnstableFixture(t, filepath.Join(root, "stable"), "stable")

	err = os.Remove(filepath.Join(root, "deleted"))
	if err != nil {
		t.Fatal(err)
	}

	return syncer, hot, previous
}

func mutateCopies(t *testing.T, syncer *Sync, path string, mutations int) *int {
	t.Helper()

	copyOnly(syncer)

	copies := 0
	syncer.copyContent = func(ctx context.Context, output io.Writer, input io.Reader) error {
		err := copyContent(ctx, output, input)
		if err != nil {
			return err
		}

		limited, bounded := input.(*io.LimitedReader)
		if !bounded {
			t.Fatal("expected bounded source reader")
		}

		file, ok := limited.R.(*os.File)
		if !ok || file.Name() != path {
			return nil
		}

		copies++
		if copies <= mutations {
			writeUnstableFixture(t, path, string(make([]byte, copies)))
		}

		return nil
	}

	return &copies
}

func checkMirrorContent(t *testing.T, syncer *Sync, path, want string) {
	t.Helper()

	relative, err := Relative(path)
	if err != nil {
		t.Fatal(err)
	}

	data, err := syncer.root.ReadFile(relative)
	if err != nil || string(data) != want {
		t.Fatalf("mirror %s: %q, want %q: %v", path, data, want, err)
	}
}

const refreshOperation = "refresh"

//nolint:gocognit // Exercise the same real copy failure through each public entry point and prior file type.
func TestUnstableCopiesPreservePreviousVersionAndOtherChanges(t *testing.T) {
	t.Parallel()

	for _, operation := range []string{"reconcile", "events", "overlapping-events", refreshOperation} {
		for _, directory := range []bool{false, true} {
			t.Run(operation+map[bool]string{false: "-file", true: "-directory"}[directory], func(t *testing.T) {
				t.Parallel()
				syncer, hot, previous := unstableMirror(t, directory)
				copies := mutateCopies(t, syncer, hot, 3)
				root := filepath.Dir(hot)
				stable, deleted := filepath.Join(root, "stable"), filepath.Join(root, "deleted")

				var err error

				switch operation {
				case "reconcile":
					err = syncer.ReconcileContext(t.Context())
				case "events":
					err = syncer.ApplyPaths(t.Context(), []string{hot, stable, deleted})
				case "overlapping-events":
					err = syncer.ApplyPaths(t.Context(), []string{hot, filepath.Dir(hot), stable, deleted, hot})
				case refreshOperation:
					err = syncer.RefreshContext(t.Context(), hot)
				}

				paths, fatal := integrity.SplitUnstable(err)
				if fatal != nil || len(paths) != 1 || paths[0] != hot || *copies != 3 {
					t.Fatal(paths, fatal, *copies)
				}

				checkMirrorContent(t, syncer, previous, "previous")

				if operation != refreshOperation {
					checkMirrorContent(t, syncer, stable, "stable")

					relative, relativeErr := Relative(deleted)
					if relativeErr != nil {
						t.Fatal(relativeErr)
					}

					_, statErr := syncer.root.Stat(relative)
					if !errors.Is(statErr, os.ErrNotExist) {
						t.Fatal("unrelated deletion blocked", statErr)
					}
				}

				syncer.copyContent = copyContent

				err = syncer.ReconcileContext(t.Context())
				if err != nil {
					t.Fatal(err)
				}

				checkMirrorContent(t, syncer, hot, string(make([]byte, 3)))
			})
		}
	}
}

// leaseSource takes a write lease on path, as Samba does for a kernel oplock and nfsd for a delegation,
// and returns the descriptor that holds it.
func leaseSource(t *testing.T, path string) int {
	t.Helper()

	holder, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { resource.FD(holder) })

	_, err = unix.FcntlInt(uintptr(holder), unix.F_SETLEASE, unix.F_WRLCK)
	// A Git process that a parallel test is starting briefly holds a copy of the descriptor that wrote path.
	for errors.Is(err, unix.EAGAIN) && t.Context().Err() == nil {
		time.Sleep(time.Millisecond)

		_, err = unix.FcntlInt(uintptr(holder), unix.F_SETLEASE, unix.F_WRLCK)
	}

	if err != nil {
		if errors.Is(err, unix.EINVAL) {
			t.Skip("temporary filesystem lacks leases")
		}

		t.Fatal(err)
	}

	return holder
}

// A write lease refuses the non-blocking open of the source until its holder gives it up.
func TestLeasedSourceKeepsPreviousVersionAndOtherChanges(t *testing.T) {
	t.Parallel()

	operations := map[string]func(ctx context.Context, syncer *Sync, hot, stable string) error{
		"ReconcileContext": func(ctx context.Context, syncer *Sync, _, _ string) error {
			return syncer.ReconcileContext(ctx)
		},
		"ApplyPaths": func(ctx context.Context, syncer *Sync, hot, stable string) error {
			return syncer.ApplyPaths(ctx, []string{hot, stable})
		},
		"RefreshContext": func(ctx context.Context, syncer *Sync, hot, _ string) error {
			return syncer.RefreshContext(ctx, hot)
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			syncer, hot, previous := unstableMirror(t, false)
			stable := filepath.Join(filepath.Dir(hot), "stable")
			holder := leaseSource(t, hot)

			paths, fatal := integrity.SplitUnstable(operation(t.Context(), syncer, hot, stable))
			if fatal != nil || len(paths) != 1 || paths[0] != hot {
				t.Fatal("leased source was not deferred", paths, fatal)
			}

			checkMirrorContent(t, syncer, previous, "previous")

			// A refresh copies nothing but the leased source.
			if name != "RefreshContext" {
				checkMirrorContent(t, syncer, stable, "stable")
			}

			_, err := unix.FcntlInt(uintptr(holder), unix.F_SETLEASE, unix.F_UNLCK)
			if err != nil {
				t.Fatal(err)
			}

			err = syncer.ReconcileContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			checkMirrorContent(t, syncer, hot, "changing")
		})
	}
}

func TestUnstableCopySucceedsOnThirdAttempt(t *testing.T) {
	t.Parallel()
	syncer, hot, _ := unstableMirror(t, false)
	copies := mutateCopies(t, syncer, hot, 2)

	err := syncer.RefreshContext(t.Context(), hot)
	if err != nil || *copies != 3 {
		t.Fatal(err, *copies)
	}

	checkMirrorContent(t, syncer, hot, string(make([]byte, 2)))
}

func TestCopyRetriesWhenSourceNameIsReplaced(t *testing.T) {
	t.Parallel()
	syncer, hot, _ := unstableMirror(t, false)

	copies := 0
	syncer.copyContent = func(ctx context.Context, output io.Writer, input io.Reader) error {
		err := copyContent(ctx, output, input)
		if err != nil {
			return err
		}

		copies++
		if copies != 1 {
			return nil
		}

		replacement := hot + ".replacement"
		writeUnstableFixture(t, replacement, "replacement")

		return os.Rename(replacement, hot)
	}

	err := syncer.RefreshContext(t.Context(), hot)
	if err != nil || copies != 2 {
		t.Fatal(err, copies)
	}

	checkMirrorContent(t, syncer, hot, "replacement")
}

// A name missing during a copy whose source exists, as a temporary deleted from the mirror by hand, says nothing
// about the source: its copy stays and the path is retried.
func TestMissingTemporaryIsNoDeletion(t *testing.T) {
	t.Parallel()

	for name, apply := range map[string]func(*Sync, string) error{
		"event": func(syncer *Sync, path string) error { return syncer.ApplyPaths(t.Context(), []string{path}) },
		"walk":  func(syncer *Sync, _ string) error { return syncer.ReconcileContext(t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			syncer, source, _ := directorySyncMirror(t)

			err := syncer.ReconcileContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			path := filepath.Join(source, "directory", "first")

			before, err := os.ReadFile(path) //nolint:gosec // Private temporary source.
			if err != nil {
				t.Fatal(err)
			}

			writeUnstableFixture(t, path, "changed")

			syncer.copyContent = func(ctx context.Context, destination io.Writer, reader io.Reader) error {
				temporaries, globErr := filepath.Glob(filepath.Join(syncer.root.Name(), ".fsledger-copy-*"))
				for _, temporary := range temporaries {
					globErr = errors.Join(globErr, os.Remove(temporary))
				}

				return errors.Join(globErr, copyContent(ctx, destination, reader))
			}

			paths, failure := integrity.SplitUnstable(apply(syncer, path))
			if failure != nil || !slices.Equal(paths, []string{path}) {
				t.Fatal("missing temporary not retried", paths, failure)
			}

			checkMirrorContent(t, syncer, path, string(before))
		})
	}
}

func TestSourceDeletedDuringCopyDoesNotFailEventGroup(t *testing.T) {
	t.Parallel()
	syncer, hot, _ := unstableMirror(t, false)
	removed := false
	syncer.copyContent = func(ctx context.Context, output io.Writer, input io.Reader) error {
		err := copyContent(ctx, output, input)
		if err != nil || removed {
			return err
		}

		removed = true

		return os.Remove(hot)
	}

	stable := filepath.Join(filepath.Dir(hot), "stable")

	err := syncer.ApplyPaths(t.Context(), []string{hot, stable})
	if err != nil {
		t.Fatal("concurrent deletion failed the event group", err)
	}

	relative, err := Relative(hot)
	if err != nil {
		t.Fatal(err)
	}

	_, err = syncer.root.Lstat(relative)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("deleted source remains mirrored", err)
	}

	checkMirrorContent(t, syncer, stable, "stable")
}

func TestSourceRootLostDuringCopyPreservesMirror(t *testing.T) {
	t.Parallel()
	syncer, hot, previous := unstableMirror(t, false)
	syncer.copyContent = func(ctx context.Context, output io.Writer, input io.Reader) error {
		err := copyContent(ctx, output, input)
		if err != nil {
			return err
		}

		return os.RemoveAll(filepath.Dir(hot))
	}

	err := syncer.ApplyPaths(t.Context(), []string{hot})
	if !errors.Is(err, integrity.ErrUnavailable) {
		t.Fatal("lost root treated as a source deletion", err)
	}

	checkMirrorContent(t, syncer, previous, "previous")
}

// Two binds of the same directory give the same mount point a new mount ID without reusing the old ID.
func TestKernelMirrorRejectsRemountInsideOperation(t *testing.T) {
	t.Parallel()

	if os.Getenv("FSLEDGER_KERNEL_MOUNT") != "1" {
		t.Skip("opt in with FSLEDGER_KERNEL_MOUNT=1 under unshare -rm")
	}

	syncer, hot, _ := unstableMirror(t, false)
	data, root := filepath.Dir(hot), t.TempDir()
	bind := func() {
		t.Helper()

		err := unix.Mount(data, root, "", unix.MS_BIND, "")
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() {
			unmountErr := unix.Unmount(root, 0)
			if unmountErr != nil {
				t.Error(unmountErr)
			}
		})
	}
	bind()
	syncer.SetSources([]string{root})

	err := syncer.ReconcileContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	bind()

	err = syncer.remove(filepath.Join(root, "hot"))
	if !errors.Is(err, integrity.ErrUnavailable) {
		t.Fatal("removal accepted a new mount", err)
	}

	err = syncer.reconcile(t.Context(), syncer.sources, copyEvent)
	if !errors.Is(err, integrity.ErrUnavailable) {
		t.Fatal("subtree walk accepted a new mount", err)
	}

	err = syncer.ReconcileContext(t.Context())
	if err != nil {
		t.Fatal("next operation refused remount", err)
	}
}
