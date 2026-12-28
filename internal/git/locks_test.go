package git_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	gitrepo "github.com/inode64/fsledger/internal/git"
	"github.com/inode64/fsledger/internal/resource"
)

const indexLock = "index.lock"

func plantLock(t *testing.T, repository *gitrepo.Repository, name string) string {
	t.Helper()

	path := filepath.Join(repository.Path, ".git", name)

	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(path, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func TestInitRemovesOrphanedFiles(t *testing.T) {
	t.Parallel()
	repository := newRepository(t)
	writeRepositoryFile(t, repository, testFile, "initial")
	commitPaths(t, repository, testFile)

	// A crashed daemon or an OOM-killed Git leaves these behind; Git never expires them.
	names := []string{
		indexLock,
		"HEAD.lock",
		filepath.Join("refs", "heads", "main.lock"),
		filepath.Join("objects", "maintenance.lock"),
		filepath.Join("objects", "tmp_obj_aB3dE6"),
		filepath.Join("objects", "ab", "tmp_obj_aB3dE6"),
		filepath.Join("objects", "pack", "tmp_pack_aB3dE6"),
		filepath.Join("objects", "info", "commit-graphs", "tmp_graph_aB3dE6"),
	}

	locks := make([]string, 0, len(names))
	for _, name := range names {
		locks = append(locks, plantLock(t, repository, name))
	}

	restarted := &gitrepo.Repository{Path: repository.Path, Host: testHost, Timeout: 0}

	_, err := restarted.Init(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	writeRepositoryFile(t, restarted, testFile, "later")
	commitPaths(t, restarted, testFile)

	for _, lock := range locks {
		_, err = os.Lstat(lock)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatal("orphaned file survived Init", lock, err)
		}
	}
}

// Git reads the packs that a killed git repack left as .tmp-*, and deletes the loose objects that they hold.
func TestInitKeepsFinishedObjects(t *testing.T) {
	t.Parallel()
	repository := newRepository(t)
	// The automatic maintenance of the last commit would join the packs.
	repositoryOutput(t, repository, "config", "maintenance.auto", "false")
	writeRepositoryFile(t, repository, testFile, "packed")
	commitPaths(t, repository, testFile)
	repositoryOutput(t, repository, "repack", "-d", "-q")

	writeRepositoryFile(t, repository, testFile, "repacked")
	commitPaths(t, repository, testFile)

	unnamed := filepath.Join(repository.Path, ".git", "objects", "pack", ".tmp-4242-pack")
	repositoryOutput(t, repository, "pack-objects", "--all", "--unpacked", "-q", unnamed)
	repositoryOutput(t, repository, "prune-packed", "-q")

	writeRepositoryFile(t, repository, testFile, "loose")
	commitPaths(t, repository, testFile)

	restarted := &gitrepo.Repository{Path: repository.Path, Host: testHost, Timeout: 0}

	_, err := restarted.Init(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	for revision, want := range map[string]string{"HEAD~2": "packed", "HEAD~1": "repacked", "HEAD": "loose"} {
		if got := repositoryOutput(t, restarted, "show", revision+":"+testFile); got != want {
			t.Fatalf("%s holds %q, want %q", revision, got, want)
		}
	}
}

func TestTimeoutReleasesKilledCommandLocks(t *testing.T) {
	t.Parallel()
	repository := newRepository(t)
	writeRepositoryFile(t, repository, testFile, "initial")
	commitPaths(t, repository, testFile)
	writeRepositoryFile(t, repository, testFile, "pending")
	// The prepared transaction holds HEAD.lock and the branch lock until the hook returns.
	hook := filepath.Join(repository.Path, ".git", "hooks", "reference-transaction")
	//nolint:gosec // Executable hook is confined to this private test repository.
	err := os.WriteFile(hook, []byte("#!/bin/sh\n[ \"$1\" != prepared ] || sleep 30\n"), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	repository.Timeout = time.Second

	_, err = repository.CommitPaths(t.Context(), "timeout", []string{testFile})
	if err == nil {
		t.Fatal("blocking reference transaction ignored timeout")
	}

	err = os.Remove(hook)
	if err != nil {
		t.Fatal(err)
	}

	repository.Timeout = 0
	commitPaths(t, repository, testFile)

	if got := repositoryOutput(t, repository, "show", "HEAD:file"); got != "pending" {
		t.Fatal("commit after a timeout did not record the change", got)
	}
}

// Restores read the mirror while the daemon writes it, so their cancellation must not touch its locks.
func TestUnclaimedRepositoryKeepsLocks(t *testing.T) {
	t.Parallel()
	owner := newRepository(t)
	writeRepositoryFile(t, owner, testFile, "initial")
	commitPaths(t, owner, testFile)

	head, err := owner.Head(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	lock := plantLock(t, owner, indexLock)
	reader := &gitrepo.Repository{Path: owner.Path, Host: testHost, Timeout: 0}
	ctx, cancel := context.WithCancel(t.Context())

	stream, err := reader.Archive(ctx, head, testFile)
	if err != nil {
		cancel()
		t.Fatal(err)
	}

	cancel()

	err = stream.Close()
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled archive was not reported", err)
	}

	_, err = os.Lstat(lock)
	if err != nil {
		t.Fatal("cancelled reader removed a lock the owner may hold", err)
	}
}

// The kernel ends Git alone when memory runs out: a hook outlives it, and nobody cancelled anything.
func TestCommandKilledFromOutsideReleasesItsLocks(t *testing.T) {
	t.Parallel()
	repository := newRepository(t)
	writeRepositoryFile(t, repository, testFile, "initial")
	commitPaths(t, repository, testFile)
	writeRepositoryFile(t, repository, testFile, "pending")

	metadata, err := os.OpenRoot(filepath.Join(repository.Path, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	defer resource.Close(metadata)

	err = unix.Mkfifo(filepath.Join(metadata.Name(), "alive"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	// Reading ends once no process holds the other end of the pipe.
	alive, err := metadata.OpenFile("alive", os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer resource.Close(alive)

	hook := filepath.Join("hooks", "reference-transaction")
	script := "#!/bin/sh\n[ \"$1\" = prepared ] || exit 0\nexec 3> .git/alive\nkill -KILL $PPID\nsleep 30\n"

	err = metadata.WriteFile(hook, []byte(script), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	_, err = repository.CommitPaths(t.Context(), "killed", []string{testFile})
	if err == nil {
		t.Fatal("the hook did not kill Git")
	}

	err = alive.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err != nil {
		t.Fatal(err)
	}

	_, err = io.ReadAll(alive)
	if err != nil {
		t.Fatal("the hook of a killed Git survived", err)
	}

	err = metadata.Remove(hook)
	if err != nil {
		t.Fatal(err)
	}

	commitPaths(t, repository, testFile)

	if got := repositoryOutput(t, repository, "show", "HEAD:file"); got != "pending" {
		t.Fatal("the commit after a killed one did not record the change", got)
	}
}
