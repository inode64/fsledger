package git

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/resource"
)

// claim takes over a verified mirror whose directory lock the caller holds. No other Git
// process writes there: the daemon's repository worker and the inventory commands run Git
// serially under that lock, while restores only read, without locks (--no-optional-locks).
// Any existing lock or unfinished object is therefore orphaned, as are those of a command that is killed later.
func (r *Repository) claim() error {
	r.exclusive = true

	err := r.removeStaleFiles()
	if err != nil {
		return err
	}

	return r.preserveContent()
}

// removeStaleFiles deletes the lock files and unfinished objects of Git commands that were killed
// or outlived a crashed daemon. Git never expires a lock, so every later write would fail with
// an opaque exit status. Its automatic maintenance ignores the objects, as large as what the command
// was storing, and each retry would add another. Only an exclusive owner may call it; descendants
// that escaped a killed process group are not covered.
func (r *Repository) removeStaleFiles() error {
	metadata, err := os.OpenRoot(filepath.Join(r.Path, ".git"))
	if err != nil {
		return fault.Wrap("open Git metadata", err)
	}
	defer resource.Close(metadata)

	stale := make([]string, 0)

	err = fs.WalkDir(metadata.FS(), ".", func(name string, entry fs.DirEntry, visitErr error) error {
		switch {
		case errors.Is(visitErr, fs.ErrNotExist):
			// A killed process may still complete its last rename or removal.
			return nil
		case visitErr != nil:
			return visitErr
		case entry.Type().IsRegular() && (strings.HasSuffix(name, ".lock") || unfinishedObject(name)):
			stale = append(stale, name)
		}

		return nil
	})
	if err != nil {
		return fault.Wrap("find stale Git files", err)
	}

	for _, name := range stale {
		err = metadata.Remove(name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fault.Wrap("remove stale Git file", err)
		}
	}

	return nil
}

// unfinishedObject recognizes the name that Git gives an object, a pack or its index until it is complete, as
// git prune does. The .tmp-* packs of a killed git repack are complete: Git reads them, may already have deleted
// the loose objects that they hold, and retires them when it next joins packs. Removing one would lose history.
func unfinishedObject(name string) bool {
	return strings.HasPrefix(name, "objects/") && strings.HasPrefix(path.Base(name), "tmp_")
}
