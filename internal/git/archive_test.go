package git_test

import (
	"archive/tar"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	gitrepo "github.com/inode64/fsledger/internal/git"
)

// commitDated records every working tree change with a fixed committer date, bypassing the
// repository wrapper because it strips GIT_* variables from the environment.
func commitDated(t *testing.T, repository *gitrepo.Repository, when time.Time, message string) string {
	t.Helper()

	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", message}} {
		//nolint:gosec // Explicit Git arguments and a private temporary repository, without a shell.
		command := exec.CommandContext(t.Context(), "git", append([]string{"-C", repository.Path}, args...)...)
		command.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.org",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.org",
			"GIT_AUTHOR_DATE="+when.Format(time.RFC3339),
			"GIT_COMMITTER_DATE="+when.Format(time.RFC3339),
		)

		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatal(string(output), err)
		}
	}

	return strings.TrimSpace(repositoryOutput(t, repository, "rev-parse", "HEAD"))
}

func TestCommitBeforeSelectsLatestCommitAtOrBeforeDate(t *testing.T) {
	t.Parallel()

	repository := newRepository(t)
	first := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	second := first.Add(48 * time.Hour)

	writeRepositoryFile(t, repository, "etc/motd", "v1")
	firstHash := commitDated(t, repository, first, "first")
	writeRepositoryFile(t, repository, "etc/motd", "v2")
	secondHash := commitDated(t, repository, second, "second")

	for _, scenario := range []struct {
		when      time.Time
		committed time.Time
		name      string
		want      string
	}{
		{name: "exact first", when: first, want: firstHash, committed: first},
		{name: "between", when: first.Add(time.Hour), want: firstHash, committed: first},
		{name: "after second", when: second.Add(time.Hour), want: secondHash, committed: second},
	} {
		commit, committed, err := repository.CommitBefore(t.Context(), scenario.when)
		if err != nil || commit != scenario.want || !committed.Equal(scenario.committed) {
			t.Fatalf("%s: %q %v %v", scenario.name, commit, committed, err)
		}
	}

	_, _, err := repository.CommitBefore(t.Context(), first.Add(-time.Second))
	if err == nil || !strings.Contains(err.Error(), "no commit at or before") {
		t.Fatalf("expected a missing commit error, got %v", err)
	}
}

// A date before 1973-03-03 must not be handed to Git as a bare @N: Git reads that as an approxidate
// and returns HEAD instead of the commit at that instant.
func TestCommitBeforeKeepsDatesNearTheEpoch(t *testing.T) {
	t.Parallel()

	repository := newRepository(t)
	when := time.Unix(1000, 0).UTC()
	later := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)

	writeRepositoryFile(t, repository, "etc/motd", "old")

	old := commitDated(t, repository, when, "old")

	writeRepositoryFile(t, repository, "etc/motd", "new")
	commitDated(t, repository, later, "new")

	commit, committed, err := repository.CommitBefore(t.Context(), when)
	if err != nil || commit != old || !committed.Equal(when) {
		t.Fatal(commit, committed, err)
	}

	_, _, err = repository.CommitBefore(t.Context(), when.Add(-time.Second))
	if err == nil || !strings.Contains(err.Error(), "no commit at or before") {
		t.Fatal(err)
	}

	// Nothing precedes the epoch. A negative @N is no raw date either: as an approxidate it matched HEAD.
	for _, early := range []time.Time{time.Unix(-1, 0), time.Date(1926, time.November, 11, 0, 0, 0, 0, time.UTC)} {
		_, _, err = repository.CommitBefore(t.Context(), early)
		if err == nil || !strings.Contains(err.Error(), "no commit at or before") {
			t.Fatal(early, err)
		}
	}
}

func TestArchiveStreamsTreeAndReportsMissingPath(t *testing.T) {
	t.Parallel()

	repository := newRepository(t)
	writeRepositoryFile(t, repository, "etc/ssh/sshd_config", "config")
	commit := commitDated(t, repository, time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC), "tree")

	archive, err := repository.Archive(t.Context(), commit, "etc/ssh")
	if err != nil {
		t.Fatal(err)
	}

	var names []string

	reader := tar.NewReader(archive)

	for {
		header, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}

		if nextErr != nil {
			t.Fatal(nextErr)
		}

		// Git prefixes the stream with a pax global header carrying the commit identifier.
		if header.Typeflag != tar.TypeXGlobalHeader {
			names = append(names, header.Name)
		}
	}

	err = archive.Close()
	if err != nil || strings.Join(names, " ") != "etc/ etc/ssh/ etc/ssh/sshd_config" {
		t.Fatal(names, err)
	}

	missing, err := repository.Archive(t.Context(), commit, "etc/missing")
	if err != nil {
		t.Fatal(err)
	}

	content, err := io.ReadAll(missing)
	if err != nil || len(content) != 0 {
		t.Fatal(len(content), err)
	}

	err = missing.Close()
	if err == nil {
		t.Fatal("missing path did not fail")
	}
}

// Whoever extracts the archive sets its pace, so the time limit of Git commands does not apply.
func TestArchiveOutlivesTheCommandTimeout(t *testing.T) {
	t.Parallel()

	const (
		size  = 1 << 20 // Far above the pipe buffer: Git is still writing when the limit passes.
		limit = 100 * time.Millisecond
	)

	repository := newRepository(t)
	writeRepositoryFile(t, repository, "etc/large", strings.Repeat("x", size))
	commit := commitDated(t, repository, time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC), "large")
	repository.Timeout = limit

	archive, err := repository.Archive(t.Context(), commit, "etc/large")
	if err != nil {
		t.Fatal(err)
	}

	time.Sleep(3 * limit)

	content, err := io.ReadAll(archive)
	if err != nil || len(content) < size {
		t.Fatal("archive cut short", len(content), err)
	}

	err = archive.Close()
	if err != nil {
		t.Fatal(err)
	}
}
