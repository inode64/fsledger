package cli

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/dedupe"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
)

// dedupeCommand rescans a dedupe repository, hashing only what changed, then makes its identical files
// share extents. It takes the repository lock, so its daemon must be stopped; other types never dedupe.
func dedupeCommand(ctx context.Context, writer io.Writer, cfg *config.Config, name string) error {
	repo, err := selectRepository(cfg, name)
	if err != nil {
		return err
	}

	if repo.Type != config.RepositoryDedupe {
		return fault.New("dedupe requires a repository of type dedupe: " + name)
	}

	err = cfg.CheckPaths()
	if err != nil {
		return err
	}

	return withRepositoryStore(ctx, cfg, name,
		func() error { return nil },
		func(store *catalog.Store) error { return deduplicateInventory(ctx, writer, cfg, store, name) })
}

func deduplicateInventory(
	ctx context.Context,
	writer io.Writer,
	cfg *config.Config,
	store *catalog.Store,
	name string,
) error {
	work, err := openInventory(ctx, cfg, store, name, false)
	if err != nil {
		return err
	}

	result, err := store.Reconcile(ctx, work.scanner, work.roots, work.matcher, false, "manual deduplication", "")

	unstable, err := integrity.SplitUnstable(err)
	if err != nil {
		return err
	}

	summary, err := dedupe.Run(
		ctx, store.Records, work.scanner, work.roots, work.matcher, nil, cfg.Repositories[name].Dedupe.MinFreePercent,
	)
	if err != nil {
		return err
	}

	err = json.NewEncoder(writer).Encode(struct {
		UnstablePaths []string       `json:"unstable_paths,omitempty"`
		Result        catalog.Result `json:"result"`
		Dedupe        dedupe.Summary `json:"dedupe"`
	}{unstable, result, summary})
	if err != nil {
		return fault.Wrap("write deduplication", err)
	}

	if len(summary.Errors) > 0 {
		return fault.New("deduplication refused files: " +
			strings.Join(slices.Sorted(maps.Keys(summary.Errors)), ", "))
	}

	return nil
}
