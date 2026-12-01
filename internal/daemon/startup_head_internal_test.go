package daemon

import (
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/aisummary"
)

func TestPrepareCommitPublishesExistingHistoryWithoutStartupScan(t *testing.T) {
	t.Parallel()
	runner := makeWorker(t)
	writeSource(t, runner, "existing", "unpublished content")

	err := runner.reconcile(t.Context(), "Initial snapshot")
	if err != nil {
		t.Fatal(err)
	}

	expected := runner.status.LastCommit
	remote := t.TempDir()
	incomingGit(t, remote, "init", "--bare")
	runner.cfg.Storage.Git.Remote = remote
	runner.cfg.Watch.Reconcile.OnStart = false
	// A new worker has no in-memory HEAD even though its repository survives a restart.
	runner.status.LastCommit = ""
	runner.catalog.ReportHead("")

	err = runner.prepareCommit(t.Context(), aisummary.New(nil))
	if err != nil {
		t.Fatal(err)
	}

	runner.publish(t.Context(), time.Now())

	if runner.status.LastPublishedCommit != expected || runner.status.LastPublishError != "" {
		t.Fatalf("existing HEAD %q was not published: %+v", expected, runner.status)
	}

	actual := incomingGit(t, remote, "rev-parse", "refs/heads/"+runner.cfg.Storage.Git.Branch)
	if actual != expected {
		t.Fatalf("remote HEAD = %q, want %q", actual, expected)
	}
}

func TestPrepareCommitWithoutHistory(t *testing.T) {
	t.Parallel()

	for _, backend := range []string{"git", "database"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()

			runner := makeWorker(t)
			if backend == "database" {
				runner.repo = nil
			}

			err := runner.prepareCommit(t.Context(), aisummary.New(nil))
			if err != nil || runner.status.LastCommit != "" {
				t.Fatalf("prepare empty repository: HEAD=%q, error=%v", runner.status.LastCommit, err)
			}
		})
	}
}
