package cli_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/cli"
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
