package mirror

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/resource"
)

// copyOnly makes syncer copy as on a filesystem without reflinks, for tests that hook reading the source.
func copyOnly(syncer *Sync) {
	syncer.clone = func(int, int) error { return unix.EOPNOTSUPP }
}

// cloneMirror opens a mirror of a fresh tree holding one file, before anything is copied.
func cloneMirror(t *testing.T, content string) (*Sync, string) {
	t.Helper()

	source := filepath.Join(t.TempDir(), "file")
	writeUnstableFixture(t, source, content)

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	syncer, err := Open(t.TempDir(), []string{filepath.Dir(source)}, matcher, "sha256")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { resource.Close(syncer) })

	return syncer, source
}

// cloneable is large enough to be cloned rather than copied.
func cloneable(fill string) string {
	return strings.Repeat(fill, integrity.MinimumSharedSize)
}

// writeClone stands in for a clone that leaves data in the destination.
func writeClone(data string) func(int, int) error {
	return func(destination, _ int) error {
		_, err := unix.Pwrite(destination, []byte(data), 0)

		return fault.Wrap("write clone", err)
	}
}

func checkCopied(t *testing.T, syncer *Sync, path, content string) {
	t.Helper()

	relative, err := Relative(path)
	if err != nil {
		t.Fatal(err)
	}

	data, err := syncer.root.ReadFile(relative)
	if err != nil || string(data) != content {
		t.Fatalf("mirror %s holds %d bytes, want %d: %v", path, len(data), len(content), err)
	}

	sum := sha256.Sum256([]byte(content))
	if syncer.hashes[path].digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("copied digest of %s does not describe the mirror bytes", path)
	}
}

func TestCopyFallsBackWhenCloneFails(t *testing.T) {
	t.Parallel()

	content := cloneable("c")

	for name, clone := range map[string]func(int, int) error{
		"unsupported":      func(int, int) error { return unix.EOPNOTSUPP },
		"other filesystem": func(int, int) error { return unix.EXDEV },
		"transient":        func(int, int) error { return unix.EAGAIN },
		"partial": func(destination, source int) error {
			return errors.Join(writeClone(content[:len(content)/2])(destination, source), unix.EINVAL)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			syncer, source := cloneMirror(t, content)
			syncer.clone = clone

			err := syncer.ReconcileContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			checkCopied(t, syncer, source, content)
		})
	}
}

func TestSmallFilesAreCopied(t *testing.T) {
	t.Parallel()

	syncer, source := cloneMirror(t, "content")
	syncer.clone = func(int, int) error {
		t.Error("cloned a small file")

		return unix.EOPNOTSUPP
	}

	err := syncer.ReconcileContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	checkCopied(t, syncer, source, "content")
}

func TestClonedCopyDigestDescribesMirrorBytes(t *testing.T) {
	t.Parallel()

	syncer, source := cloneMirror(t, cloneable("c"))
	syncer.clone = writeClone(cloneable("f"))

	err := syncer.ReconcileContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	checkCopied(t, syncer, source, cloneable("f"))
}

func TestCloneRetriesWhenSourceChanges(t *testing.T) {
	t.Parallel()

	syncer, source := cloneMirror(t, cloneable("c"))

	clones := 0
	syncer.clone = func(destination, from int) error {
		data, err := os.ReadFile(source) //nolint:gosec // The source is this test's own temporary file.
		if err != nil {
			return fault.Wrap("read clone source", err)
		}

		err = writeClone(string(data))(destination, from)
		if err != nil {
			return err
		}

		clones++
		if clones == 1 {
			writeUnstableFixture(t, source, cloneable("r"))
		}

		return nil
	}

	err := syncer.ReconcileContext(t.Context())
	if err != nil || clones != 2 {
		t.Fatal(err, clones)
	}

	checkCopied(t, syncer, source, cloneable("r"))
}

func TestShortCloneIsRejected(t *testing.T) {
	t.Parallel()

	content := cloneable("c")
	syncer, source := cloneMirror(t, content)
	syncer.clone = writeClone(content[:len(content)/2])

	err := syncer.ReconcileContext(t.Context())
	if err == nil || !strings.Contains(err.Error(), "source size differs") {
		t.Fatal("short clone accepted", err)
	}

	relative, err := Relative(source)
	if err != nil {
		t.Fatal(err)
	}

	_, err = syncer.root.Lstat(relative)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("short clone mirrored", err)
	}
}

// The other tests simulate clones; this one shares real extents where the temporary directory's
// filesystem supports reflinks, such as btrfs or XFS.
func TestCloneSharesExtentsWhereSupported(t *testing.T) {
	t.Parallel()

	content := cloneable("c")
	syncer, source := cloneMirror(t, content)

	var cloneErr error

	syncer.clone = func(destination, from int) error {
		cloneErr = unix.IoctlFileClone(destination, from)

		return fault.Wrap("clone", cloneErr)
	}

	err := syncer.ReconcileContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if cloneErr != nil {
		t.Skip("filesystem cannot share extents:", cloneErr)
	}

	checkCopied(t, syncer, source, content)
}
