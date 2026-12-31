package cli_test

import (
	"compress/zlib"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/cli"
	"github.com/inode64/fsledger/internal/resource"
)

func commitRestorePaths(t *testing.T, root string, files map[string]string) {
	t.Helper()

	mirror := filepath.Join(root, "state", restoreRepoName)
	for target, body := range files {
		writeFiles(t, mirror, map[string]string{strings.TrimPrefix(target, "/"): body})
	}

	when := time.Date(2026, time.March, 4, 10, 0, 0, 0, time.UTC)
	gitRun(t, mirror, when, "add", "-A")
	gitRun(t, mirror, when, "commit", "-q", "-m", "original paths")
}

func TestRestoreContinuesAfterSourceFailure(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name         string
		wantError    string
		archiveFirst bool
	}{
		{name: "missing source", wantError: "does not exist", archiveFirst: false},
		{name: "blocked parent", wantError: "open destination", archiveFirst: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			root, invoke := restoreFixture(t)
			first := filepath.Join(root, "original", "one", "first.conf")
			second := filepath.Join(root, "original", "two", "second.conf")

			files := map[string]string{second: secondVersion}
			if scenario.archiveFirst {
				files[first] = firstVersion

				writeFiles(t, root, map[string]string{"original/one": "blocked"})
			}

			commitRestorePaths(t, root, files)

			output, err := invoke(fixtureRepoFlag, restoreRepoName, dateFlag, restoreLatestDate, first, second)
			if err == nil || !strings.Contains(err.Error(), scenario.wantError) ||
				!strings.Contains(output, "failed "+first+": ") ||
				!strings.Contains(output, "Restored 1, skipped 0, failed 1") {
				t.Fatal(output, err)
			}

			assertRestoredFiles(t, map[string]string{second: secondVersion})
		})
	}
}

func TestRestoreSourceFailureFitsOneLine(t *testing.T) {
	t.Parallel()

	root, invoke := restoreFixture(t)
	target := root + "/bad\nname"

	output, err := invoke(fixtureRepoFlag, restoreRepoName, dateFlag, restoreLatestDate,
		destinationFlag, target, "/etc/missing\\copy\t\xff")
	if err == nil {
		t.Fatal("missing source was accepted")
	}

	want := "failed " + root + `/bad\nname: etc/missing\\copy\t\xff does not exist in commit `

	line, rest, _ := strings.Cut(output, "\n")
	if !strings.HasPrefix(line, want) || !strings.HasPrefix(rest, "Restored 0, skipped 0, failed 1 from ") {
		t.Fatalf("unexpected failure report: %q", output)
	}
}

// Git archive ends alike for a path the commit lacks and for a tree it cannot read. Reporting the second as the first
// would hide a damaged repository behind an apparent typing mistake.
func TestRestoreReportsUnreadableHistory(t *testing.T) {
	t.Parallel()

	root, invoke := restoreFixture(t)
	removeTrees(t, filepath.Join(root, "state", restoreRepoName, ".git", "objects"))

	output, err := invoke(fixtureRepoFlag, restoreRepoName, dateFlag, restoreLatestDate,
		destinationFlag, filepath.Join(root, "motd"), motdPath)
	if err == nil || strings.Contains(err.Error(), "does not exist") {
		t.Fatal("a damaged repository was reported as a missing path", output, err)
	}
}

// removeTrees deletes the loose tree objects, leaving the commits that name them.
func removeTrees(t *testing.T, objects string) {
	t.Helper()

	removed := 0

	for _, name := range looseObjects(t, objects) {
		if !isTree(t, objects, name) {
			continue
		}

		err := os.Remove(filepath.Join(objects, name))
		if err != nil {
			t.Fatal(err)
		}

		removed++
	}

	if removed == 0 {
		t.Fatal("no tree object found")
	}
}

func looseObjects(t *testing.T, objects string) []string {
	t.Helper()

	names, err := fs.Glob(os.DirFS(objects), "??/*")
	if err != nil {
		t.Fatal(err)
	}

	return names
}

func isTree(t *testing.T, objects, name string) bool {
	t.Helper()

	file, err := os.DirFS(objects).Open(name)
	if err != nil {
		t.Fatal(err)
	}

	defer resource.Close(file)

	content, err := zlib.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}

	const header = "tree "

	kind := make([]byte, len(header))

	_, err = io.ReadFull(content, kind)
	if err != nil {
		t.Fatal(err)
	}

	return string(kind) == header
}

type restoreFailOnceWriter struct {
	failed bool
}

func (w *restoreFailOnceWriter) Write(data []byte) (int, error) {
	if !w.failed {
		w.failed = true

		return 0, io.ErrClosedPipe
	}

	return len(data), nil
}

func TestRestoreStopsAfterOutputFailure(t *testing.T) {
	t.Parallel()

	root, _ := restoreFixture(t)
	first := filepath.Join(root, "original", "one", "first.conf")
	second := filepath.Join(root, "original", "two", "second.conf")
	commitRestorePaths(t, root, map[string]string{first: firstVersion, second: secondVersion})

	err := cli.Run([]string{
		restoreCommand, "-c", filepath.Join(root, fixtureMainYaml),
		fixtureRepoFlag, restoreRepoName, dateFlag, restoreLatestDate, first, second,
	}, new(restoreFailOnceWriter), io.Discard)
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("output failure was lost", err)
	}

	assertRestoredFiles(t, map[string]string{first: firstVersion})

	_, err = os.Lstat(second)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("restore continued after losing its output", err)
	}
}
