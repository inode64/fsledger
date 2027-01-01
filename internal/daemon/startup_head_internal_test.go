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

func TestFirstPublicationRetry(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)
	writeSource(t, runner, "config", "initial")

	err := runner.reconcile(t.Context(), "Initial snapshot")
	if err != nil {
		t.Fatal(err)
	}

	remote := t.TempDir()
	gitOutput(t, runner, "remote", "add", "backup", remote)
	runner.cfg.Storage.Git.Remote = "backup"

	// Only the first push can race network startup. A sustained outage still backs off.
	for _, delay := range []time.Duration{10 * time.Second, time.Minute, 2 * time.Minute} {
		runner.publish(t.Context(), runner.publishNext)

		if runner.publishDelay != delay || runner.status.LastPublishError == "" {
			t.Fatalf("retry in %s, want %s, error %q", runner.publishDelay, delay, runner.status.LastPublishError)
		}
	}

	incomingGit(t, remote, "init", "--bare")
	runner.publish(t.Context(), runner.publishNext)

	if runner.status.LastPublishedCommit != runner.status.LastCommit || runner.status.LastPublishError != "" ||
		runner.publishDelay != 0 {
		t.Fatalf("publication did not recover: %+v", runner.status)
	}

	writeSource(t, runner, "config", "updated")

	err = runner.reconcile(t.Context(), "Local change")
	if err != nil {
		t.Fatal(err)
	}

	gitOutput(t, runner, "remote", "remove", "backup")
	runner.publish(t.Context(), runner.publishNext)

	if runner.publishDelay != runner.cfg.Storage.Git.PushInterval {
		t.Fatalf("later failure retried after %s", runner.publishDelay)
	}
}
