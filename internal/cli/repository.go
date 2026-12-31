package cli

import (
	"context"
	"os"
	"path"
	"path/filepath"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	gitrepo "github.com/inode64/fsledger/internal/git"
	"github.com/inode64/fsledger/internal/mirror"
)

// selectRepository resolves the --repository operand of per-repository commands.
func selectRepository(cfg *config.Config, name string) (config.Repository, error) {
	repo, exists := cfg.Repositories[name]
	if !exists {
		return config.Repository{}, fault.New("select an existing repository with --repository")
	}

	return repo, nil
}

// gitBackend addresses the Git mirror of a configured repository without touching it.
func gitBackend(cfg *config.Config, name string) *gitrepo.Repository {
	return &gitrepo.Repository{
		Path:    cfg.RepositoryPath(name),
		Host:    cfg.Server.Name,
		Timeout: cfg.Repositories[name].Storage.Git.Timeout,
	}
}

// Both restore and MCP history interpret source names relative to the filesystem root.
func historyPath(source string) (string, error) {
	return mirror.Relative(path.Clean("/" + source))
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
