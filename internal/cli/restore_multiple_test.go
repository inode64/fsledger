package cli_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRestoreMultipleOriginalPaths(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name        string
		overwrite   string
		wantSecond  string
		wantSummary string
		existing    bool
	}{
		{
			name: "missing parents", overwrite: overwriteOff, existing: false,
			wantSecond: secondVersion, wantSummary: "Restored 2, skipped 0, failed 0",
		},
		{
			name: "keep existing", overwrite: overwriteOff, existing: true,
			wantSecond: "local", wantSummary: "Restored 1, skipped 1, failed 0",
		},
		{
			name: "replace existing", overwrite: overwriteAlways, existing: true,
			wantSecond: secondVersion, wantSummary: "Restored 2, skipped 0, failed 0",
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			root, invoke := restoreFixture(t)
			first := filepath.Join(root, "original", "one", "first.conf")
			second := filepath.Join(root, "original", "two", "second.conf")
			mirror := filepath.Join(root, "state", restoreRepoName)
			writeFiles(t, mirror, map[string]string{
				strings.TrimPrefix(first, "/"): firstVersion, strings.TrimPrefix(second, "/"): secondVersion,
			})

			when := time.Date(2026, time.March, 4, 10, 0, 0, 0, time.UTC)
			gitRun(t, mirror, when, "add", "-A")
			gitRun(t, mirror, when, "commit", "-q", "-m", "original paths")

			if scenario.existing {
				writeFiles(t, root, map[string]string{"original/two/second.conf": "local"})
			}

			output, err := invoke(fixtureRepoFlag, restoreRepoName, dateFlag, restoreLatestDate,
				"--overwrite", scenario.overwrite, first, second)
			if err != nil {
				t.Fatal(output, err)
			}

			if !strings.Contains(output, scenario.wantSummary) {
				t.Fatal(output)
			}

			assertRestoredFiles(t, map[string]string{first: firstVersion, second: scenario.wantSecond})
		})
	}
}

func assertRestoredFiles(t *testing.T, files map[string]string) {
	t.Helper()

	for target, want := range files {
		content, err := os.ReadFile(target) //nolint:gosec // Test's temporary original paths.
		if err != nil || string(content) != want {
			t.Fatalf("%s: %q, want %q: %v", target, content, want, err)
		}

		entries, err := os.ReadDir(filepath.Dir(target))
		if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(target) {
			t.Fatal("unexpected backup or temporary file", entries, err)
		}
	}
}

func TestRestoreMultiplePathsDryRun(t *testing.T) {
	t.Parallel()

	root, invoke := restoreFixture(t)
	paths := []string{
		filepath.Join(root, "original", "one"),
		filepath.Join(root, "original", "two"),
		filepath.Join(root, "original", "three"),
	}

	files := make(map[string]string, len(paths))
	for _, target := range paths {
		files[strings.TrimPrefix(target, "/")] = target
	}

	mirror := filepath.Join(root, "state", restoreRepoName)
	writeFiles(t, mirror, files)

	when := time.Date(2026, time.March, 4, 10, 0, 0, 0, time.UTC)
	gitRun(t, mirror, when, "add", "-A")
	gitRun(t, mirror, when, "commit", "-q", "-m", "original paths")

	args := append([]string{fixtureRepoFlag, restoreRepoName, dateFlag, restoreLatestDate, "--dry-run"}, paths...)

	output, err := invoke(args...)
	if err != nil || !strings.Contains(output, "Restored 3, skipped 0, failed 0") {
		t.Fatal(output, err)
	}

	for _, target := range paths {
		if !strings.Contains(output, "restored "+target+"\n") {
			t.Fatal(output)
		}
	}

	_, err = os.Lstat(filepath.Join(root, "original"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry run created the original directory", err)
	}
}
