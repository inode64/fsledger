package restore

import (
	"archive/tar"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/resource"
)

type inspectingReader struct {
	io.Reader

	inspect func()
}

func (r inspectingReader) Read(buffer []byte) (int, error) {
	r.inspect()

	return r.Reader.Read(buffer) //nolint:wrapcheck // Preserve io.Reader sentinel errors for io.Copy.
}

const replacementName = "secret"

func replacementFixture(t *testing.T, mode fs.FileMode) (*os.Root, int, fs.FileInfo) {
	t.Helper()

	directory := t.TempDir()

	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { resource.Close(root) })

	parent, err := unix.Open(directory, integrity.DirectoryFlags, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { resource.FD(parent) })

	err = root.WriteFile(replacementName, []byte("original"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = root.Chmod(replacementName, mode)
	if err != nil {
		t.Fatal(err)
	}

	existing, err := root.Lstat(replacementName)
	if err != nil {
		t.Fatal(err)
	}

	return root, parent, existing
}

func assertPermissions(t *testing.T, root *os.Root, name string, want fs.FileMode) {
	t.Helper()

	info, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != want {
		t.Fatalf("%s permissions: %04o, want %04o", name, info.Mode().Perm(), want)
	}
}

func TestWriteRegularKeepsReplacementPrivateUntilCopied(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name string
		mode fs.FileMode
	}{
		{name: "private", mode: 0o600},
		{name: "group executable", mode: 0o750},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			root, parent, existing := replacementFixture(t, scenario.mode)
			reader := inspectingReader{Reader: strings.NewReader("restored"), inspect: func() {
				staged := temporaries(t, root)
				if len(staged) != 1 {
					t.Fatal("staged copies:", staged)
				}

				assertPermissions(t, root, staged[0], 0o600)
			}}

			//nolint:exhaustruct_v5 // The writer only needs the executable bits and modification time.
			err := writeRegular(
				reader,
				&tar.Header{Mode: 0o755, ModTime: time.Unix(0, 0)},
				parent,
				replacementName,
				existing,
			)
			if err != nil {
				t.Fatal(err)
			}

			assertPermissions(t, root, replacementName, scenario.mode)

			content, err := root.ReadFile(replacementName)
			if err != nil || string(content) != "restored" {
				t.Fatal(string(content), err)
			}
		})
	}
}

func TestEntryOffPreservesConcurrentCreation(t *testing.T) {
	t.Parallel()

	root, parent, _ := replacementFixture(t, 0o600)

	err := root.Remove(replacementName)
	if err != nil {
		t.Fatal(err)
	}

	// The destination appears only when content is read, after the overwrite policy was checked.
	reader := inspectingReader{Reader: strings.NewReader("archived"), inspect: sync.OnceFunc(func() {
		writeErr := root.WriteFile(replacementName, []byte("concurrent"), 0o600)
		if writeErr != nil {
			t.Fatal(writeErr)
		}
	})}
	state := new(run)
	state.root = parent
	state.options.Policy = Off

	//nolint:exhaustruct_v5 // Only the entry type, executable bits and modification time are needed here.
	header := &tar.Header{Typeflag: tar.TypeReg, Mode: 0o644, ModTime: time.Unix(0, 0)}

	outcome, reason := state.entry(reader, header, replacementName)
	if outcome != actionFail || reason == "" {
		t.Fatal("concurrent creation was not reported:", outcome, reason)
	}

	content, err := root.ReadFile(replacementName)
	if err != nil || string(content) != "concurrent" {
		t.Fatal("concurrent file was replaced:", string(content), err)
	}

	assertPermissions(t, root, replacementName, 0o600)

	if leftovers := temporaries(t, root); len(leftovers) != 0 {
		t.Fatal("temporary copy left behind:", leftovers)
	}
}

// A replacement that fails must leave the original link in place, and one that succeeds no temporary.
func TestSymlinkReplacementKeepsOriginalOnFailure(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	link := filepath.Join(directory, "link")

	err := os.Symlink("old", link)
	if err != nil {
		t.Fatal(err)
	}

	parent, err := unix.Open(directory, integrity.DirectoryFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer resource.FD(parent)

	existing, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}

	err = writeSymlink(strings.Repeat("x", unix.PathMax+1), parent, "link", existing, time.Unix(0, 0))
	if err == nil {
		t.Fatal("overlong target accepted")
	}

	target, err := os.Readlink(link)
	if err != nil || target != "old" {
		t.Fatal("failed replacement lost the original link", target, err)
	}

	err = writeSymlink("new", parent, "link", existing, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}

	target, err = os.Readlink(link)
	if err != nil || target != "new" {
		t.Fatal("replacement not applied", target, err)
	}

	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 {
		t.Fatal("temporary link left behind", entries, err)
	}
}

// A rename that fails after the temporary link exists must remove it and keep the destination.
func TestSymlinkReplacementRemovesTemporaryOnRenameFailure(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	link := filepath.Join(directory, "link")

	err := os.Symlink("old", link)
	if err != nil {
		t.Fatal(err)
	}

	existing, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}

	// The destination became a directory after the policy check: a link cannot be renamed over it.
	err = os.Remove(link)
	if err == nil {
		err = os.Mkdir(link, 0o700)
	}

	if err != nil {
		t.Fatal(err)
	}

	parent, err := unix.Open(directory, integrity.DirectoryFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer resource.FD(parent)

	err = writeSymlink("new", parent, "link", existing, time.Unix(0, 0))
	if err == nil {
		t.Fatal("link renamed over a directory")
	}

	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Fatal("temporary link left behind or destination changed", entries, err)
	}
}
