package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inode64/fsledger/internal/buildinfo"
	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/daemon"
	"github.com/inode64/fsledger/internal/fault"
)

const metricsTimeout = 10 * time.Second

// runMetrics writes in Prometheus text format what the status snapshots hold. It only reads them, so it costs the
// same whatever the size of the sources.
func runMetrics(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet(commandMetrics, flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("c", config.DefaultPath, "configuration path")

	operands, done, err := parseCommand(flags, args, stdout)
	if done {
		return err
	}

	if len(operands) != 0 {
		return fault.New("unexpected arguments")
	}

	var text string

	err = within(context.Background(), metricsTimeout, func(context.Context) error {
		var collectErr error

		text, collectErr = collectMetrics(*path)

		return collectErr
	})
	if err != nil {
		return fault.Wrap("collect metrics", err)
	}

	_, err = io.WriteString(stdout, text)

	return fault.Wrap("write metrics", err)
}

// collectMetrics leaves out a repository whose snapshot cannot be read and fails when that leaves none.
func collectMetrics(path string) (string, error) {
	cfg, err := config.Load(path)
	if err != nil {
		return "", err
	}

	var (
		// known also holds the repositories without a snapshot, of which only that they do not run is known.
		known, published []*daemon.Status
		failures         []error
	)

	for _, name := range cfg.Names() {
		state, err := readStatus(cfg, name)

		switch {
		case errors.Is(err, fs.ErrNotExist):
			known = append(known, &daemon.Status{Repository: name, Type: cfg.Repositories[name].Type})
		case err != nil:
			err = fault.Wrap("status unavailable for "+name, err)
			failures = append(failures, err)
		default:
			known, published = append(known, state), append(published, state)
		}
	}

	if len(known) == 0 {
		return "", errors.Join(failures...)
	}

	for _, failure := range failures {
		slog.Warn("repository left out of the metrics", "error", failure)
	}

	lines := []string{
		"# HELP fsledger_build_info Version of the fsledger that wrote these metrics; always 1.",
		"# TYPE fsledger_build_info gauge",
		fmt.Sprintf("fsledger_build_info{version=%q} 1", buildinfo.Release()),
	}
	lines = append(lines, runningMetric().lines(known)...)

	for _, family := range statusMetrics() {
		lines = append(lines, family.lines(published)...)
	}

	return strings.Join(lines, "\n") + "\n", nil
}

// metric is one value of each repository. value reports false when the repository has none yet.
type metric struct {
	value func(*daemon.Status) (float64, bool)
	name  string
	kind  string
	help  string
}

func gauge(name, help string, value func(*daemon.Status) (float64, bool)) metric {
	return metric{name: name, kind: "gauge", help: help, value: value}
}

// lines is empty without a value to report: a header alone says nothing.
func (family metric) lines(states []*daemon.Status) []string {
	var samples []string

	for _, state := range states {
		value, available := family.value(state)
		if available {
			samples = append(samples, fmt.Sprintf("%s{repository=%q,type=%q} %s", family.name, state.Repository,
				state.Type, strconv.FormatFloat(value, 'f', -1, 64)))
		}
	}

	if len(samples) == 0 {
		return nil
	}

	return slices.Concat([]string{
		"# HELP " + family.name + " " + family.help,
		"# TYPE " + family.name + " " + family.kind,
	}, samples)
}

func runningMetric() metric {
	return gauge("fsledger_running", "Whether the daemon keeps the repository running.",
		flagged(func(state *daemon.Status) bool { return state.Running }))
}

func statusMetrics() []metric {
	return []metric{
		gauge("fsledger_warnings", "Warnings that fsledger status shows.",
			counted(func(state *daemon.Status) int { return len(state.Warnings) })),
		gauge("fsledger_last_reconciliation_timestamp_seconds",
			"End of the last complete reconciliation of the running daemon.",
			dated(func(state *daemon.Status) time.Time { return state.LastReconciliation })),
		gauge("fsledger_last_full_scan_timestamp_seconds", "End of the last complete scan that hashed every file.",
			func(state *daemon.Status) (float64, bool) {
				return time.Duration(state.Catalog.LastFullScan).Seconds(), state.Catalog.LastFullScan != 0
			}),
		gauge("fsledger_last_scan_duration_seconds", "Duration of the last scan of the running daemon.",
			func(state *daemon.Status) (float64, bool) {
				return state.Scan.Duration.Seconds(), !state.Scan.Finished.IsZero()
			}),
		gauge("fsledger_entries", "Entries in the inventory.",
			counted(func(state *daemon.Status) int64 { return state.Catalog.Entries })),
		gauge("fsledger_pending_events", "Observed events not recorded yet.",
			counted(func(state *daemon.Status) int { return state.PendingEvents })),
		gauge("fsledger_deferred_paths", "Paths whose commit is deferred.",
			counted(func(state *daemon.Status) int64 { return state.Catalog.DeferredPaths })),
		gauge("fsledger_unstable_paths", "Paths left out because they kept changing.",
			counted(func(state *daemon.Status) int { return len(state.UnstablePaths) })),
		gauge("fsledger_missing_sources", "Configured sources that match nothing.",
			counted(func(state *daemon.Status) int { return len(state.MissingSources) })),
		gauge("fsledger_skipped_sources", "Sources that cannot be watched.",
			counted(func(state *daemon.Status) int { return len(state.SkippedSources) })),
		gauge("fsledger_unavailable_sources", "Sources whose filesystem disappeared.",
			counted(func(state *daemon.Status) int { return len(state.UnavailableSources) })),
		gauge("fsledger_unmounted_paths", "Recorded mount points with nothing mounted, which the repository waits for.",
			counted(func(state *daemon.Status) int { return len(state.UnmountedPaths) })),
		gauge("fsledger_pending_notifications", "Queued notifications, including the exhausted and the rejected ones.",
			counted(func(state *daemon.Status) int64 { return state.Catalog.PendingNotifications })),
		gauge("fsledger_exhausted_notifications", "Queued notifications that stopped retrying.",
			counted(func(state *daemon.Status) int64 { return state.Catalog.ExhaustedNotifications })),
		gauge("fsledger_rejected_notifications", "Queued notifications with a recipient that the mail server refuses.",
			counted(func(state *daemon.Status) int64 { return state.Catalog.RejectedNotifications })),
		{
			name: "fsledger_notification_overflows_total", kind: "counter",
			help:  "Notifications queued above notifications.max_pending.",
			value: counted(func(state *daemon.Status) int64 { return state.Catalog.NotificationOverflow }),
		},
		gauge("fsledger_last_published_timestamp_seconds", "Last publication of the Git history by the running daemon.",
			dated(func(state *daemon.Status) time.Time { return state.LastPublished })),
		gauge("fsledger_publish_failed", "Whether the last publication of the Git history failed.",
			flagged(func(state *daemon.Status) bool { return state.LastPublishError != "" })),
	}
}

func counted[Number int | int64](read func(*daemon.Status) Number) func(*daemon.Status) (float64, bool) {
	return func(state *daemon.Status) (float64, bool) { return float64(read(state)), true }
}

func dated(read func(*daemon.Status) time.Time) func(*daemon.Status) (float64, bool) {
	return func(state *daemon.Status) (float64, bool) {
		when := read(state)

		return time.Duration(when.UnixNano()).Seconds(), !when.IsZero()
	}
}

func flagged(read func(*daemon.Status) bool) func(*daemon.Status) (float64, bool) {
	return func(state *daemon.Status) (float64, bool) {
		if read(state) {
			return 1, true
		}

		return 0, true
	}
}
