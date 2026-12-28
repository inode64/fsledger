package mirror_test

import (
	"os"
	"path/filepath"
	"testing"
)

// Linux names are bytes: a directory named in Latin-1 is mirrored, committed and pruned like any other.
func TestDirectoryNamesThatAreNotUTF8AreReconciled(t *testing.T) {
	t.Parallel()

	const latin1, invalid = "caf\xe9", "nested\xff"

	source := t.TempDir()
	repository, syncer := gitMirror(t, source)
	directory := filepath.Join(source, latin1)
	kept := filepath.Join(directory, invalid, "kept")
	stale := []string{filepath.Join(directory, "first"), filepath.Join(directory, "second")}

	writeFiles(t, append([]string{kept}, stale...)...)
	must(t, syncer.ReconcileContext(t.Context()))

	must(t, os.Remove(stale[0]))
	must(t, syncer.ReconcileContext(t.Context()))

	must(t, os.Remove(stale[1]))
	must(t, syncer.ApplyPaths(t.Context(), []string{directory}))

	hash, err := repository.Commit(t.Context(), "snapshot")
	must(t, err)
	checkCommitted(t, repository, hash, mirrorRelative(t, kept)...)
}
