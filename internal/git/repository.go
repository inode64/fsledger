// Package git encapsulates Git subprocesses without invoking a shell.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
)

// ChangeIDTrailer links a commit to the catalog operation that produced it.
const ChangeIDTrailer = "FSLedger-Change-ID:"

// AppendBeforeTrailer adds a paragraph to a commit message and keeps the change ID trailer last, where Git
// reads trailers. The trailer is the last occurrence: process-controlled text earlier may imitate it.
func AppendBeforeTrailer(message, paragraph string) string {
	body, identifier, found := strings.CutLast(message, "\n"+ChangeIDTrailer+" ")
	if !found {
		return message + "\n\n" + paragraph
	}

	return body + "\n\n" + paragraph + "\n\n" + ChangeIDTrailer + " " + identifier
}

const queryTimeout = 30 * time.Second

// Repository is called only by its owning repository worker.
type Repository struct {
	blobs     *blobSession
	Path      string
	Host      string
	Timeout   time.Duration
	exclusive bool
}

// Init initializes only an independent mirror; returns whether HEAD is absent. It claims the
// repository and removes stale files, so the caller must hold the repository directory lock.
func (r *Repository) Init(ctx context.Context) (bool, error) {
	mkdirAllErr := os.MkdirAll(r.Path, 0o700)
	if mkdirAllErr != nil {
		return false, fmt.Errorf("create repository: %w", mkdirAllErr)
	}

	metadata := filepath.Join(r.Path, ".git")

	info, err := os.Lstat(metadata)
	switch {
	case errors.Is(err, os.ErrNotExist):
		err = r.initializeEmpty(ctx)
		if err != nil {
			return false, err
		}
	case err != nil:
		return false, fault.Wrap("inspect Git metadata", err)
	case !info.IsDir():
		return false, fault.New(".git must be a real directory")
	}

	top, err := r.run(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return false, err
	}

	if strings.TrimSpace(string(top)) != r.Path {
		return false, fault.New("Git worktree is not the configured mirror")
	}

	claimErr := r.claim()
	if claimErr != nil {
		return false, claimErr
	}

	return r.unborn(ctx)
}

func missingGitObject(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}

	exitError, found := errors.AsType[*exec.ExitError](err)

	return found && exitError.ExitCode() == 1
}

// Commit stages the serialized worktree and avoids empty commits.
func (r *Repository) Commit(ctx context.Context, message string) (string, error) {
	runErr := r.Stage(ctx, nil)
	if runErr != nil {
		return "", runErr
	}

	return r.CommitStaged(ctx, message)
}

// Head returns the last commit identifier.
func (r *Repository) Head(ctx context.Context) (string, error) {
	out, err := r.run(ctx, "rev-parse", "--verify", "HEAD")

	return strings.TrimSpace(string(out)), err
}

// HasHistory distinguishes an unborn HEAD from a Git failure; HEAD must peel to a commit.
func (r *Repository) HasHistory(ctx context.Context) (bool, error) {
	unborn, err := r.unborn(ctx)
	if err != nil || unborn {
		return false, err
	}

	// Asked in one step, Git answers for a branch whose commit is lost as it does for an unborn one.
	_, err = r.run(ctx, "rev-parse", "--verify", "HEAD^{commit}")

	return err == nil, err
}

// Status returns Git's stable porcelain representation.
func (r *Repository) Status(ctx context.Context) (string, error) {
	out, err := r.run(ctx, "status", "--porcelain=v1", "--untracked-files=all")

	return string(out), err
}

// CommitStaged records the current index without staging additional paths.
func (r *Repository) CommitStaged(ctx context.Context, message string) (string, error) {
	versions, err := r.StagedVersions(ctx)
	if err != nil {
		return "", err
	}

	return r.CommitVersions(ctx, message, versions)
}

// CommitVersions commits an index snapshot obtained by StagedVersions. The caller
// must serialize repository access and leave the index unchanged between calls.
func (r *Repository) CommitVersions(ctx context.Context, message string, versions map[string]string) (string, error) {
	if len(versions) == 0 {
		return "", nil
	}

	changes, err := describeVersions(versions)
	if err != nil {
		return "", err
	}

	// Stdin avoids ARG_MAX for snapshots containing many paths; no shell is used.
	err = r.runQuiet(
		ctx,
		AppendBeforeTrailer(message, "Changes (paths relative to /):\n"+changes),
		"commit",
		"--file=-",
	)
	if err != nil {
		return "", err
	}

	return r.Head(ctx)
}

// unborn reports whether HEAD names a branch without commits. The first answer alone does not tell it from a branch
// whose file Git cannot parse.
func (r *Repository) unborn(ctx context.Context) (bool, error) {
	_, err := r.run(ctx, "rev-parse", "--verify", "--quiet", "HEAD")
	if err == nil {
		return false, nil
	}

	if !missingGitObject(err) {
		return false, err
	}

	ref, symbolicErr := r.run(ctx, "symbolic-ref", "--quiet", "HEAD")
	if symbolicErr != nil {
		return false, errors.Join(err, symbolicErr)
	}

	_, refErr := r.run(ctx, "show-ref", "--verify", "--quiet", strings.TrimSpace(string(ref)))
	if refErr == nil || !missingGitObject(refErr) {
		return false, errors.Join(err, refErr)
	}

	return true, nil
}

func (r *Repository) run(ctx context.Context, args ...string) ([]byte, error) {
	var stdout bytes.Buffer

	err := r.execute(ctx, "", &stdout, args)
	if err != nil {
		return nil, err
	}

	return stdout.Bytes(), nil
}

// runQuiet runs a command whose output nobody reads. Without a pipe left to drain, Wait returns as soon as
// Git exits: a late EOF can no longer turn a completed write into a reported failure.
func (r *Repository) runQuiet(ctx context.Context, input string, args ...string) error {
	return r.execute(ctx, input, nil, args)
}

// runSetting runs a command whose output nobody reads with one more configuration value, handed over in
// the environment. Git ends the key of a -c argument at the first equals sign, so a key built from caller
// text is only safe here. Like -c, the environment overrides the repository's own configuration.
func (r *Repository) runSetting(ctx context.Context, key, value string, args ...string) error {
	git := r.command(ctx, args)
	git.cmd.Env = append(git.cmd.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0="+key, "GIT_CONFIG_VALUE_0="+value)

	err := git.start()
	if err != nil {
		return err
	}

	return git.wait()
}

// execute pipes only what a caller supplies or reads; a nil stdout is /dev/null.
func (r *Repository) execute(ctx context.Context, input string, stdout io.Writer, args []string) error {
	git := r.command(ctx, args)
	if input != "" {
		git.cmd.Stdin = strings.NewReader(input)
	}

	git.cmd.Stdout = stdout

	err := git.start()
	if err != nil {
		return err
	}

	return git.wait()
}

// process is a prepared Git subprocess whose timeout and error shaping are shared by every caller.
type process struct {
	// expired reports the timeout cause once the command has been reaped.
	expired func() error
	// release removes the files a killed command leaves in an exclusively owned repository.
	release func() error
	cancel  context.CancelFunc
	cmd     *exec.Cmd
}

// command prepares a Git subprocess with the repository environment and timeout.
func (r *Repository) command(ctx context.Context, args []string) process {
	ctx, cancel := r.commandContext(ctx, args)

	// The default core.fsync skips loose objects, the index and references: after a crash HEAD could name
	// lost objects, or an empty index stop every command. Batch fsync is not used: Git documents it as safe
	// only on macOS and Windows filesystems.
	//nolint:gosec // Git receives explicit argument elements without a shell; paths belong to this repository.
	command := exec.CommandContext(ctx, "git", append([]string{
		"-C", r.Path, "--literal-pathspecs", "--no-optional-locks",
		"-c", "gc.autoDetach=false", "-c", "maintenance.autoDetach=false",
		"-c", "core.fsync=added,reference",
	}, args...)...)
	// Keep hooks and foreground maintenance in the command's cancellation group.
	command.SysProcAttr = &syscall.SysProcAttr{}
	command.SysProcAttr.Setpgid = true
	command.Cancel = func() error { return cancelGit(command) }
	command.WaitDelay = commandWaitDelay

	command.Env = append(
		slices.DeleteFunc(os.Environ(), func(value string) bool { return strings.HasPrefix(value, "GIT_") }),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		// A mirror that lost its metadata must fail, not use a repository that holds the storage directory.
		"GIT_CEILING_DIRECTORIES="+filepath.Dir(r.Path),
		"GIT_AUTHOR_NAME=fsledger",
		"GIT_AUTHOR_EMAIL=fsledger@"+r.Host,
		"GIT_COMMITTER_NAME=fsledger",
		"GIT_COMMITTER_EMAIL=fsledger@"+r.Host,
	)

	// Hooks and helpers may print credentials. Keep their output out of errors and persistent diagnostics:
	// nil is /dev/null, without a pipe whose late EOF Wait would have to wait for.
	command.Stderr = nil

	// Restores read a mirror the daemon owns; only the owner may delete its files.
	release := func() error { return nil }
	if r.exclusive {
		release = r.removeStaleFiles
	}

	return process{expired: ctx.Err, release: release, cancel: cancel, cmd: command}
}

// start launches Git; a failed launch releases the timeout immediately.
func (p process) start() error {
	err := p.cmd.Start()
	if err != nil {
		p.cancel()

		return fault.Wrap("Git command failed", err)
	}

	return nil
}

// wait collects the exit status once. Arguments may contain secrets, so the status and the
// cancellation cause are preserved without echoing them.
func (p process) wait() error {
	defer p.cancel()

	err := errors.Join(p.cmd.Wait(), p.expired())
	// A negative exit code is a signal: the cancellation's, or the kernel's when memory runs out.
	if p.expired() != nil || p.cmd.ProcessState.ExitCode() < 0 {
		err = errors.Join(err, killGroup(p.cmd), p.release())
	}

	return fault.Wrap("Git command failed", err)
}

func (r *Repository) commandContext(ctx context.Context, args []string) (context.Context, context.CancelFunc) {
	command := ""
	if len(args) > 0 {
		command = args[0]
	}

	switch command {
	case "archive", "cat-file":
		// Their reader sets the pace: a restore or an incoming synchronization writes and syncs every file
		// while Git waits on the pipe. A blob session bounds each read instead.
		return context.WithCancel(ctx)
	case "rev-parse":
		return context.WithTimeout(ctx, queryTimeout)
	default:
		return context.WithTimeout(ctx, r.bulkTimeout())
	}
}

// bulkTimeout keeps the zero value usable: a Repository built without Timeout gets the default.
func (r *Repository) bulkTimeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}

	return config.DefaultGitTimeout
}

func (r *Repository) initializeEmpty(ctx context.Context) error {
	entries, err := os.ReadDir(r.Path)
	if err != nil {
		return fault.Wrap("read repository directory", err)
	}

	if len(entries) != 0 {
		return fault.New("refuse to initialize nonempty directory: " + r.Path)
	}

	err = r.runQuiet(ctx, "", "init", "--initial-branch=main")

	return err
}
