package git_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	gitrepo "github.com/inode64/fsledger/internal/git"
)

func TestHasHistoryDistinguishesUnbornHeadFromFailure(t *testing.T) {
	t.Parallel()

	repository := newRepository(t)

	history, err := repository.HasHistory(t.Context())
	if err != nil || history {
		t.Fatalf("unborn HEAD: history=%v error=%v", history, err)
	}

	writeRepositoryFile(t, repository, "etc/motd", "v1")
	head := commitDated(t, repository, time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC), "first")

	history, err = repository.HasHistory(t.Context())
	if err != nil || !history {
		t.Fatalf("committed HEAD: history=%v error=%v", history, err)
	}

	err = os.Remove(filepath.Join(repository.Path, ".git", "objects", head[:2], head[2:]))
	if err != nil {
		t.Fatal(err)
	}

	history, err = repository.HasHistory(t.Context())
	if err == nil || history {
		t.Fatalf("lost commit treated as an unborn HEAD: history=%v error=%v", history, err)
	}

	err = os.WriteFile(filepath.Join(repository.Path, ".git", "HEAD"), []byte("not-a-reference\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	history, err = repository.HasHistory(t.Context())
	if err == nil || history {
		t.Fatalf("corrupt HEAD treated as a verdict: history=%v error=%v", history, err)
	}
}

// Asked for its commit, Git answers for a branch whose file it cannot parse as it does for an unborn one. Taken for
// unborn, the archived history looks as if it had never existed.
func TestUnreadableBranchIsNotUnborn(t *testing.T) {
	t.Parallel()

	for _, content := range []string{"", "not-an-object\n"} {
		repository := newRepository(t)
		writeRepositoryFile(t, repository, testFile, "v1")
		commitPaths(t, repository, testFile)

		branch := strings.TrimSpace(repositoryOutput(t, repository, "symbolic-ref", "HEAD"))

		err := os.WriteFile(filepath.Join(repository.Path, ".git", branch), []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}

		history, err := repository.HasHistory(t.Context())
		if err == nil || history {
			t.Errorf("branch %q: history=%v error=%v", content, history, err)
		}

		initial, err := repository.Init(t.Context())
		if err == nil || initial {
			t.Errorf("branch %q: initial=%v error=%v", content, initial, err)
		}
	}
}

const (
	firstSummary  = "unknown: changes detected"
	secondSummary = "alice (1000): vi modified files"
)

// recordHistory adds three files, whose names imitate the other parts of the log, and changes two an hour later. It
// returns both commits, the oldest first.
func recordHistory(t *testing.T, repository *gitrepo.Repository, when time.Time) (string, string) {
	t.Helper()

	writeRepositoryFile(t, repository, "etc/\ncommit M", "v1")
	writeRepositoryFile(t, repository, "etc/motd", "v1")
	writeRepositoryFile(t, repository, "srv/a", "v1")

	first := commitDated(t, repository, when, firstSummary+"\n\nbody")

	writeRepositoryFile(t, repository, "etc/motd", "v2")

	err := os.Remove(filepath.Join(repository.Path, "srv", "a"))
	if err != nil {
		t.Fatal(err)
	}

	return first, commitDated(t, repository, when.Add(time.Hour), secondSummary)
}

func TestHistoryListsTheChangedPathsOfEachCommit(t *testing.T) {
	t.Parallel()

	repository := newRepository(t)
	when := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	first, second := recordHistory(t, repository, when)

	revisions, err := repository.History(t.Context(),
		gitrepo.HistoryQuery{Before: time.Time{}, Path: "", Commits: 10, Paths: 2})
	if err != nil {
		t.Fatal(err)
	}

	want := []gitrepo.Revision{
		{
			Time: when.Add(time.Hour), Commit: second, Summary: secondSummary, Changed: 2,
			Changes: []gitrepo.Change{{Path: "/etc/motd", Status: "M"}, {Path: "/srv/a", Status: "D"}},
		},
		{
			// Only as many paths as asked for, but all of them counted.
			Time: when, Commit: first, Summary: firstSummary, Changed: 3,
			Changes: []gitrepo.Change{{Path: "/etc/\ncommit M", Status: "A"}, {Path: "/etc/motd", Status: "A"}},
		},
	}
	if !reflect.DeepEqual(revisions, want) {
		t.Fatalf("history\n%+v\nwant\n%+v", revisions, want)
	}
}

func TestHistorySelectsCommits(t *testing.T) {
	t.Parallel()

	repository := newRepository(t)
	when := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	first, second := recordHistory(t, repository, when)

	for _, scenario := range []struct {
		before  time.Time
		name    string
		path    string
		want    []string
		commits int
	}{
		{name: "newest", before: time.Time{}, path: "", commits: 1, want: []string{second}},
		{name: "until a date", before: when, path: "", commits: 10, want: []string{first}},
		{name: "of a directory", before: time.Time{}, path: "srv", commits: 10, want: []string{second, first}},
		{name: "of no path", before: time.Time{}, path: "*", commits: 10, want: nil},
	} {
		selected, err := repository.History(t.Context(), gitrepo.HistoryQuery{
			Before: scenario.before, Path: scenario.path, Commits: scenario.commits, Paths: 1,
		})

		hashes := make([]string, 0, len(selected))
		for _, revision := range selected {
			hashes = append(hashes, revision.Commit)
		}

		if err != nil || !slices.Equal(hashes, scenario.want) {
			t.Errorf("%s: %v, %v; want %v", scenario.name, hashes, err, scenario.want)
		}
	}
}
