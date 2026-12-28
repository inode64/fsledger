package daemon

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// syncLogged synchronizes once for each hour from the given one on, and returns what the worker logged.
func syncLogged(t *testing.T, runner *worker, hour, times int) string {
	t.Helper()

	var logs bytes.Buffer

	runner.logger = slog.New(slog.NewTextHandler(&logs, nil))

	for offset := range times {
		runner.syncRemote(t.Context(), time.Now().Add(time.Duration(hour+offset)*time.Hour))
	}

	return logs.String()
}

// A divergence stops importing and publishing until somebody resolves it, so the log says when it starts and
// when it ends, but not at each fetch. Like the other remote failures, it is no error of the repository.
func TestDivergenceIsLoggedOnce(t *testing.T) {
	t.Parallel()
	runner, _, editor := incomingWorker(t)
	incomingEdit(t, runner, editor, "a", "remote bytes")
	writeSource(t, runner, "b", "local bytes")

	err := runner.reconcile(t.Context(), "Local before divergence")
	if err != nil {
		t.Fatal(err)
	}

	logs := syncLogged(t, runner, 0, 3)
	if strings.Count(logs, "level=WARN") != 1 || !strings.Contains(logs, "histories have diverged") {
		t.Fatalf("divergence not logged once:\n%s", logs)
	}

	if runner.pendingError {
		t.Fatal("divergence raised an error alert")
	}

	incomingGit(t, editor, "push", "--force", "origin", "HEAD~1:refs/heads/"+runner.cfg.Storage.Git.Branch)

	logs = syncLogged(t, runner, 3, 2)
	if strings.Count(logs, "conflict ended") != 1 || strings.Contains(logs, "level=WARN") {
		t.Fatalf("end of the divergence not logged once:\n%s", logs)
	}
}

func TestFetchFailureIsLoggedOncePerStreak(t *testing.T) {
	t.Parallel()
	runner, remote, _ := incomingWorker(t)

	for streak := range 2 {
		runner.cfg.Storage.Git.Remote = filepath.Join(t.TempDir(), "missing")

		logs := syncLogged(t, runner, 10*streak, 3)
		if strings.Count(logs, "level=WARN") != 1 || !strings.Contains(logs, "Git fetch failed") {
			t.Fatalf("failure streak not logged once:\n%s", logs)
		}

		runner.cfg.Storage.Git.Remote = remote

		logs = syncLogged(t, runner, 10*streak+3, 2)
		if strings.Count(logs, "Git fetch recovered") != 1 || strings.Contains(logs, "level=WARN") {
			t.Fatalf("recovery not logged once:\n%s", logs)
		}
	}
}

// A deferred version has no maximum delay and a path may stay unstable for months: like the other states, what
// postpones an import is logged when it begins, not at each fetch.
func TestPostponedImportIsLoggedOnce(t *testing.T) {
	t.Parallel()
	runner, _, editor := incomingWorker(t)
	target := incomingEdit(t, runner, editor, "a", "remote bytes")
	runner.unstable = map[string]struct{}{pendingPath: {}}

	logs := syncLogged(t, runner, 0, 3)
	if strings.Count(logs, "level=WARN") != 1 || !strings.Contains(logs, "synchronization postponed") {
		t.Fatalf("postponed import not logged once:\n%s", logs)
	}

	runner.unstable = nil

	logs = syncLogged(t, runner, 3, 1)
	if strings.Contains(logs, "level=WARN") || runner.status.InboundApplied != target ||
		runner.status.SyncBlocked != "" {
		t.Fatalf("import not resumed: %+v\n%s", runner.status, logs)
	}
}

// Committing the local version of a conflicted import makes the histories diverge. Both messages describe that one
// stop: the status and the log must not go from one to the other at each reconciliation and fetch.
func TestConflictThatDivergedIsReportedOnce(t *testing.T) {
	t.Parallel()
	runner, _, _ := conflictedIncoming(t)

	warnings := 0

	for hour := range 3 {
		warnings += strings.Count(syncLogged(t, runner, hour, 1), "level=WARN")
		diverged := runner.status.SyncConflict

		err := runner.reconcile(t.Context(), "scheduled")
		if err != nil {
			t.Fatal(err)
		}

		if runner.status.SyncConflict != diverged {
			t.Fatalf("reconciliation replaced conflict %q with %q", diverged, runner.status.SyncConflict)
		}
	}

	if warnings != 1 {
		t.Fatalf("conflict logged %d times", warnings)
	}
}
