package cli

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	gitrepo "github.com/inode64/fsledger/internal/git"
	"github.com/inode64/fsledger/internal/mirror"
	"github.com/inode64/fsledger/internal/restore"
)

const (
	restoreUsage = "fsledger " + commandRestore +
		" --repository NAME --date DATE [--overwrite off|always|newer] [--dry-run] " +
		"[--destination DESTINATION] SOURCE [SOURCE ...] [-c configuration]"
	dateLayoutMinute  = "2006-01-02 15:04"
	shortCommit       = 7
	archiveBufferSize = 64 * 1024
	restoreNotice     = "Permissions other than the executable bit, ownership, ACLs and extended attributes " +
		"are not stored in Git mirrors and were not restored"
)

type restoreRequest struct {
	when        time.Time
	repository  string
	destination string
	sources     []string
	policy      restore.Policy
	dryRun      bool
}

func runRestore(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet(commandRestore, flag.ContinueOnError)
	flags.SetOutput(stderr)

	configuration := flags.String("c", config.DefaultPath, "configuration path")
	repository := flags.String("repository", "", "repository name")
	date := flags.String("date", "", "restore the last version committed at or before this date")
	overwrite := flags.String("overwrite", "off", "overwrite policy for existing entries: off, always or newer")
	dryRun := flags.Bool("dry-run", false, "print the planned actions without writing")
	destination := ""

	flags.Func("destination", "absolute destination for a single source (defaults to its original path)",
		func(value string) error {
			// An unset shell variable must not turn into a restore over the original path.
			if value == "" {
				return fault.New("the destination is empty")
			}

			destination = value

			return nil
		})

	operands, done, err := parseCommand(flags, args, stdout)
	if done {
		return err
	}

	if len(operands) == 0 || *repository == "" || *date == "" {
		return fault.New("usage: " + restoreUsage)
	}

	policy, err := restore.ParsePolicy(*overwrite)
	if err != nil {
		return err
	}

	when, err := parseRestoreDate(*date, time.Local) //nolint:gosmopolitan // Operators type local dates.
	if err != nil {
		return err
	}

	sources, err := restorePaths(operands, destination)
	if err != nil {
		return err
	}

	cfg, err := config.Load(*configuration)
	if err != nil {
		return err
	}

	// An interrupted restore removes the temporary copy it was writing next to the destination.
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	return restoreFromRepository(ctx, stdout, cfg, restoreRequest{
		when:        when,
		repository:  *repository,
		sources:     sources,
		destination: destination,
		policy:      policy,
		dryRun:      *dryRun,
	})
}

// parseRestoreDate accepts local dates with optional time, or RFC 3339. A bare date means its end.
func parseRestoreDate(value string, location *time.Location) (time.Time, error) {
	when, err := time.Parse(time.RFC3339, value)
	if err == nil && validTimestampSyntax(value) {
		return when, nil
	}

	for _, layout := range []string{time.DateTime, dateLayoutMinute} {
		wall, parseErr := time.Parse(layout, value)
		if parseErr != nil {
			continue
		}

		// Date normalizes a skipped local time to another instant. Applying the
		// chosen offset must recover the clock reading the operator requested.
		when = time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(),
			wall.Second(), wall.Nanosecond(), location)

		_, offset := when.Zone()
		if !when.Add(time.Duration(offset) * time.Second).Equal(wall) {
			return time.Time{}, fault.New("local time does not exist in " + location.String() + ": " + value)
		}

		return when, nil
	}

	day, err := time.Parse(time.DateOnly, value)
	if err != nil {
		return time.Time{}, fault.New("--date must be YYYY-MM-DD, YYYY-MM-DD HH:MM[:SS] or RFC 3339: " + value)
	}

	when = localDayEnd(day, location)
	if when.Format(time.DateOnly) != value {
		return time.Time{}, fault.New("date does not exist in " + location.String() + ": " + value)
	}

	return when, nil
}

// After a successful RFC 3339 parse, check the syntax Go accepts more liberally.
// In particular an offset such as +00:60 would silently select a different instant.
func validTimestampSyntax(value string) bool {
	if value[len("2006-01-02T15")] != ':' || strings.Contains(value, ",") {
		return false
	}

	if strings.HasSuffix(value, "Z") {
		return true
	}

	// A numeric offset has the same hour and minute bounds as a clock reading.
	_, err := time.Parse("15:04", value[len(value)-len("07:00"):])

	return err == nil
}

// Midnight can be skipped and the last hour can occur twice. Treat the calendar date
// as UTC and search backwards through the local offsets, starting beyond any UTC offset.
func localDayEnd(day time.Time, location *time.Location) time.Time {
	last := day.AddDate(0, 0, 1).Add(-time.Second)
	cursor := last.AddDate(0, 0, 1).In(location)

	for {
		_, offset := cursor.Zone()

		candidate := last.Add(-time.Duration(offset) * time.Second).In(location)
		if candidate.After(cursor) {
			// The clock jumped over the end of the day.
			return cursor
		}

		start, _ := cursor.ZoneBounds()
		if start.IsZero() || !candidate.Before(start) {
			return candidate
		}

		cursor = start.Add(-time.Second)
	}
}

// restorePaths validates all paths before any writes. A destination must be explicit so a second
// source can never silently become the output path of the first.
func restorePaths(operands []string, destination string) ([]string, error) {
	if destination != "" {
		if len(operands) != 1 {
			return nil, fault.New("--destination requires exactly one source")
		}

		err := config.CleanAbsolute(path.Clean(destination))
		if err != nil {
			return nil, err
		}
	}

	sources := make([]string, 0, len(operands))
	seen := make(map[string]struct{}, len(operands))

	for _, operand := range operands {
		source, err := mirror.Relative(path.Clean("/" + operand))
		if err != nil {
			return nil, err
		}

		if _, duplicate := seen[source]; duplicate {
			continue
		}

		seen[source] = struct{}{}

		sources = append(sources, source)
	}

	return sources, nil
}

func restoreFromRepository(ctx context.Context, writer io.Writer, cfg *config.Config, request restoreRequest) error {
	backend, err := recordedHistory(ctx, cfg, request.repository)
	if err != nil {
		return err
	}

	commit, committed, err := backend.CommitBefore(ctx, request.when)
	if err != nil {
		return err
	}

	var summary restore.Summary

	restoreErrors := make([]error, 0, len(request.sources))

	for _, source := range request.sources {
		destination := request.destination
		if destination == "" {
			destination = "/" + source
		}

		result, restoreErr := restoreArchive(ctx, backend, commit, restore.Options{
			Committed: committed, Output: writer, Destination: path.Clean(destination), Prefix: source,
			Policy: request.policy, DryRun: request.dryRun,
		})
		summary.Restored += result.Restored
		summary.Skipped += result.Skipped
		summary.Failed += result.Failed

		if restoreErr == nil {
			continue
		}

		reportErr := reportRestoreFailure(ctx, writer, destination, restoreErr)
		if reportErr != nil {
			return reportErr
		}

		summary.Failed++

		restoreErrors = append(restoreErrors, restoreErr)
	}

	short := commit[:shortCommit]

	_, err = fmt.Fprintf(writer, "Restored %d, skipped %d, failed %d from %s (%s)\n%s\n",
		summary.Restored, summary.Skipped, summary.Failed, short, committed.Format(time.RFC3339), restoreNotice)
	if err != nil {
		return fault.Wrap("write restore summary", err)
	}

	if summary.Failed > 0 {
		return errors.Join(append(restoreErrors, fault.New("restore completed with failures"))...)
	}

	return nil
}

func reportRestoreFailure(ctx context.Context, writer io.Writer, destination string, err error) error {
	if ctx.Err() != nil || errors.Is(err, restore.ErrOutput) {
		return err
	}

	_, outputErr := fmt.Fprintf(writer, "failed %s: %v\n", destination, err)

	return fault.Wrap("write restore failure", outputErr)
}

func restoreArchive(
	ctx context.Context, backend *gitrepo.Repository, commit string, options restore.Options,
) (restore.Summary, error) {
	archive, err := backend.Archive(ctx, commit, options.Prefix)
	if err != nil {
		return restore.Summary{}, err
	}

	summary, err := restore.Apply(ctx, tar.NewReader(bufio.NewReaderSize(archive, archiveBufferSize)), options)
	closeErr := archive.Close()

	if errors.Is(err, restore.ErrSourceMissing) {
		// Git archive ends with the same status for a path the commit lacks and for objects it cannot read.
		recorded, queryErr := backend.Holds(ctx, commit, options.Prefix)
		if queryErr == nil && !recorded {
			return summary, fault.New(options.Prefix + " does not exist in commit " + commit[:shortCommit])
		}

		err = errors.Join(fault.New("cannot read "+options.Prefix+" from commit "+commit[:shortCommit]), queryErr)
	}

	return summary, errors.Join(err, closeErr)
}

// recordedHistory selects an existing Git mirror with at least one commit; Git's own failure on a
// missing HEAD would be opaque because its stderr is discarded.
func recordedHistory(ctx context.Context, cfg *config.Config, name string) (*gitrepo.Repository, error) {
	repo, err := selectRepository(cfg, name)
	if err != nil {
		return nil, err
	}

	if repo.Type != config.RepositoryGit {
		return nil, fault.New(
			"repository " + name + " keeps no contents or history: its type is " + repo.Type + ", not git",
		)
	}

	backend := gitBackend(cfg, name)

	info, err := os.Lstat(filepath.Join(backend.Path, ".git"))
	if err != nil || !info.IsDir() {
		return nil, fault.New("repository has no Git mirror yet: " + name)
	}

	history, err := backend.HasHistory(ctx)
	if err != nil {
		return nil, err
	}

	if !history {
		return nil, fault.New("repository has no recorded history yet: " + name)
	}

	return backend, nil
}
