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
