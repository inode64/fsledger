package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/mountinfo"
	"github.com/inode64/fsledger/internal/notify"
	"github.com/inode64/fsledger/internal/resource"
)

// ErrChanges reports a manual verification that recorded changes. Its output is complete, so the
// command exits with status 2 rather than as a failure.
var ErrChanges = errors.New("verify recorded changes")

// printCheck reports absent sources without failing: a shared list names paths of other hosts.
func printCheck(writer io.Writer, cfg *config.Config) error {
	present, absent := 0, 0

	var skipped []string

	resolved := cfg.ResolveSources()
	for _, name := range cfg.Names() {
		sources := resolved[name]
		present += len(sources.Roots)
		absent += len(sources.Missing)

		for _, reason := range sources.Skipped {
			skipped = append(skipped, name+": "+reason)
		}
	}

	_, err := fmt.Fprintf(writer, "Configuration valid: %d repositories; sources: %d present, %d absent, %d skipped\n",
		len(cfg.Repositories), present, absent, len(skipped))
	for _, reason := range skipped {
		if err == nil {
			_, err = fmt.Fprintln(writer, "Skipped source:", reason)
		}
	}

	return fault.Wrap("write check result", err)
}

// effectiveConfiguration is the resolved configuration without credentials.
func effectiveConfiguration(cfg *config.Config) map[string]any {
	notifiers := make(map[string]config.Notifier, len(cfg.Notifiers))
	for name, notifier := range cfg.Notifiers {
		if notifier.DSN != "" {
			notifier.DSN = "[redacted]"
		}

		if notifier.URL != "" {
			notifier.URL = "[redacted]"
		}

		notifiers[name] = notifier
	}

	return map[string]any{
		"sources": cfg.ResolveSources(),
		"paths":   cfg.Paths, "scan": cfg.Scan, "ai": cfg.AI,
		"repositories": cfg.Repositories, "notifiers": notifiers, "exclude": cfg.Exclude,
		"logging": cfg.Logging, "server": cfg.Server, "notifications": cfg.Notifications,
		"reports": cfg.Reports,
	}
}

func printEffective(writer io.Writer, cfg *config.Config) error {
	document, err := yaml.Marshal(effectiveConfiguration(cfg))
	if err != nil {
		return fault.Wrap("encode effective configuration", err)
	}

	_, err = writer.Write(document)

	return fault.Wrap("write effective configuration", err)
}

// verifyCommand runs a manual full scan with the repository lock, so the daemon must be stopped.
func verifyCommand(ctx context.Context, writer io.Writer, cfg *config.Config, name string, forget bool) error {
	_, err := selectRepository(cfg, name)
	if err != nil {
		return err
	}

	err = cfg.CheckPaths()
	if err != nil {
		return err
	}

	return withRepositoryStore(ctx, cfg, name,
		func() error { return initializeInventoryGit(ctx, cfg, name) },
		func(store *catalog.Store) error { return verifyInventory(ctx, writer, cfg, store, name, forget) })
}

// settleUnmounted refuses to verify while nothing is mounted at a recorded mount point of the sources, or of
// the trees recorded outside them, which verify drops: those trees would read as deleted. Records related to
// neither are stale and go, and so do retired ones, as the daemon forgets them. With forget, the unmounted points
// are forgotten first and returned, so what is there now is recorded, deletions included.
func settleUnmounted(
	ctx context.Context,
	store *catalog.Store,
	roots []string,
	matcher *exclude.Matcher,
	forget bool,
) ([]string, error) {
	recorded := store.Mounts()
	if len(recorded) == 0 {
		return nil, nil
	}

	outside, err := store.RecordedOutside(ctx, roots)
	if err != nil {
		return nil, err
	}

	trees := append(slices.Clone(roots), outside...)
	related := slices.DeleteFunc(slices.Clone(recorded), func(point string) bool {
		return !mountinfo.Related(point, trees, matcher.Match)
	})

	unmounted, table, err := integrity.MissingMounts(related)
	if err != nil {
		return nil, err
	}

	retired := slices.DeleteFunc(slices.Clone(unmounted), func(point string) bool {
		return !integrity.Retired(point, trees, recorded, table)
	})
	gone := func(point string) bool { return slices.Contains(retired, point) }
	related, unmounted = slices.DeleteFunc(related, gone), slices.DeleteFunc(unmounted, gone)

	if len(unmounted) > 0 && !forget {
		return nil, fault.New("refuse manual scan while recorded filesystems are not mounted at " +
			strings.Join(
				unmounted,
				", ",
			) + "; mount them, or run verify --forget-unmounted to record what is there now")
	}

	return unmounted, store.RememberMounts(ctx, slices.DeleteFunc(related, func(point string) bool {
		return slices.Contains(unmounted, point)
	}))
}

// withRepositoryStore opens a repository's catalog under the repository lock, so the daemon must be
// stopped. prepare runs once the lock is held and the storage checked, before the catalog opens.
func withRepositoryStore(
	ctx context.Context,
	cfg *config.Config,
	name string,
	prepare func() error,
	use func(*catalog.Store) error,
) error {
	root := cfg.RepositoryPath(name)

	lock, err := resource.LockDirectory(root)
	if err != nil {
		return err
	}
	defer resource.Close(lock)

	err = config.CheckRepositoryStorage(root, cfg.Repositories[name].Type)
	if err != nil {
		return err
	}

	err = prepare()
	if err != nil {
		return err
	}

	store, err := catalog.OpenRepository(ctx, cfg, name)
	if err != nil {
		return err
	}
	defer resource.Close(store)

	return use(store)
}

// requireCatalog refuses to read a repository that has no catalog yet instead of creating an empty one.
func requireCatalog(cfg *config.Config, name string) error {
	info, err := os.Lstat(cfg.CatalogPath(name))
	if err != nil || !info.IsDir() {
		return fault.New("repository has no catalog: " + name)
	}

	return nil
}

func initializeInventoryGit(ctx context.Context, cfg *config.Config, name string) error {
	if cfg.Repositories[name].Type != config.RepositoryGit {
		return nil
	}

	_, err := gitBackend(cfg, name).Init(ctx)

	return err
}

// Catalog-only commands do not need a writable log or access to the sources.
func checkCatalogStorage(cfg *config.Config, name string) error {
	_, err := selectRepository(cfg, name)
	if err != nil {
		return err
	}

	return cfg.CheckStoragePaths()
}

func previewReport(ctx context.Context, writer io.Writer, cfg *config.Config, name string) error {
	err := checkCatalogStorage(cfg, name)
	if err != nil {
		return err
	}

	message, err := catalog.ReadReport(ctx, cfg.CatalogPath(name), name, cfg.Server.Name)
	if err != nil {
		return err
	}

	subject, body, err := notify.ReportText(message)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(writer, "%s\n\n%s", subject, body)

	return fault.Wrap("write report preview", err)
}

// clearOutbox discards the notifications queued by one repository. It takes the repository lock, so the
// daemon must be stopped, and never creates a catalog: a repository without one has nothing queued.
func clearOutbox(ctx context.Context, writer io.Writer, cfg *config.Config, name string) error {
	err := checkCatalogStorage(cfg, name)
	if err != nil {
		return err
	}

	return withRepositoryStore(ctx, cfg, name,
		func() error { return requireCatalog(cfg, name) },
		func(store *catalog.Store) error {
			discarded, discardErr := store.DiscardPending(ctx)
			if discardErr != nil {
				return discardErr
			}

			_, writeErr := fmt.Fprintf(writer, "Discarded %d pending notifications from %s\n", discarded, name)

			return fault.Wrap("write outbox result", writeErr)
		})
}

// inventory is what a manual scan of one repository works with.
type inventory struct {
	scanner   *integrity.Scanner
	matcher   *exclude.Matcher
	roots     []string
	forgotten []string
}

// openInventory prepares a manual scan of a repository whose lock is held. Like the daemon, it refuses to
// scan an incomplete source selection, or recorded filesystems that are not mounted unless forget.
func openInventory(
	ctx context.Context,
	cfg *config.Config,
	store *catalog.Store,
	name string,
	forget bool,
) (inventory, error) {
	sources := cfg.ResolveRepository(name)
	if sources.Incomplete {
		// The skipped sources say which one must become readable again.
		return inventory{}, fault.New("refuse manual scan with incomplete source selection: " +
			strings.Join(sources.Skipped, "; "))
	}

	matcher, err := cfg.Matcher(name)
	if err != nil {
		return inventory{}, err
	}

	forgotten, err := settleUnmounted(ctx, store, sources.Roots, matcher, forget)
	if err != nil {
		return inventory{}, err
	}

	return inventory{
		scanner:   integrity.NewScanner(cfg.Scan.Workers, cfg.Scan.MaxConcurrent),
		matcher:   matcher,
		roots:     sources.Roots,
		forgotten: forgotten,
	}, nil
}

func verifyInventory(
	ctx context.Context,
	writer io.Writer,
	cfg *config.Config,
	store *catalog.Store,
	name string,
	forget bool,
) error {
	work, err := openInventory(ctx, cfg, store, name, forget)
	if err != nil {
		return err
	}

	// Mirror refreshes the daemon left pending stay for it: verify cannot copy them.
	result, err := store.Reconcile(ctx, work.scanner, work.roots, work.matcher, true, "manual verification", "")

	// The changes of the other files are recorded already: a later verification would not find them again.
	unstable, err := integrity.SplitUnstable(err)
	if err != nil {
		return err
	}

	stats, err := store.Stats(ctx)
	if err != nil {
		return err
	}

	err = json.NewEncoder(writer).Encode(struct {
		Forgotten     []string       `json:"forgotten_mounts,omitempty"`
		UnstablePaths []string       `json:"unstable_paths,omitempty"`
		Result        catalog.Result `json:"result"`
		Stats         catalog.Stats  `json:"status"`
	}{work.forgotten, unstable, result, stats})
	if err != nil {
		return fault.Wrap("write verification", err)
	}

	if result.Changed > 0 {
		return ErrChanges
	}

	if len(unstable) > 0 {
		return fault.New("verification left out unstable files: " + strings.Join(unstable, ", "))
	}

	return nil
}
