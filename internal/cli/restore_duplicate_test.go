package cli_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoreRepeatedSourceIsAttemptedOnce(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name   string
		policy string
		dryRun bool
	}{
		{name: "keep existing", policy: overwriteOff, dryRun: false},
		{name: "replace existing", policy: overwriteAlways, dryRun: false},
		{name: "replace older", policy: "newer", dryRun: false},
		{name: "dry off", policy: overwriteOff, dryRun: true},
		{name: "dry always", policy: overwriteAlways, dryRun: true},
		{name: "dry newer", policy: "newer", dryRun: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			root, invoke := restoreFixture(t)
			target := filepath.Join(root, "original", "config")
			commitRestorePaths(t, root, map[string]string{target: firstVersion})

			args := []string{
				fixtureRepoFlag, restoreRepoName, dateFlag, restoreLatestDate, "--overwrite", scenario.policy,
				target, target, strings.TrimPrefix(target, "/"),
			}
			if scenario.dryRun {
				args = append(args, "--dry-run")
			}

			output, err := invoke(args...)
			if err != nil || strings.Count(output, "restored "+target+"\n") != 1 ||
				!strings.Contains(output, "Restored 1, skipped 0, failed 0 from ") {
				t.Fatal(output, err)
			}

			if !scenario.dryRun {
				assertRestoredFiles(t, map[string]string{target: firstVersion})

				return
			}

			_, err = os.Lstat(filepath.Dir(target))
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("dry run created a destination", err)
			}
		})
	}
}
