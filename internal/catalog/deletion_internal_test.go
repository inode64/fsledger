package catalog

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/integrity"
)

func TestDeletionPreservesOperationAndDoesNotScanRoots(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	root := t.TempDir()
	removed := filepath.Join(root, "gone")

	err := os.Mkdir(removed, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{filepath.Join(removed, "file"), filepath.Join(root, "changed")} {
		err = os.WriteFile(path, []byte("initial"), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	scanner := integrity.NewScanner(1, 2)

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	_, err = store.Reconcile(t.Context(), scanner, []string{root}, matcher, true, "initial", "")
	if err != nil {
		t.Fatal(err)
	}

	generation := store.state.Generation

	err = os.RemoveAll(removed)
	if err != nil {
		t.Fatal(err)
	}

	changed := filepath.Join(root, "changed")

	err = os.WriteFile(changed, []byte("changed"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	result, err := store.Observe(
		t.Context(),
		scanner,
		[]string{changed, removed},
		[]string{root},
		matcher,
		"actor",
		"git-trailer-id",
	)
	if err != nil || result.ID != "git-trailer-id" || store.state.Generation != generation {
		t.Fatal("deletion rescanned or changed ID", result, err)
	}

	// The modified file, the removed directory and the file it held.
	if result.Changed != 3 {
		t.Fatalf("subtree deletion recorded %d changes, want 3", result.Changed)
	}
}

// A directory is deleted and its child comes back as a file while the deletions of both are still pending: flushing
// them makes the entry read for the child stale.
func TestObservationForgetsAnEntryItsFlushDeleted(t *testing.T) {
	t.Parallel()

	const parent, child = "/parent", "/parent/child"

	store := testStore(t)
	store.policy.Hash.OnEvent = false
	observeInitial(t, store,
		integrity.Record{Path: []byte(parent), Type: integrity.TypeDirectory, Inode: 1},
		integrity.Record{Path: []byte(child), Type: integrity.TypeDirectory, Inode: 2},
		integrity.Record{Path: []byte(child + "/file"), Type: integrity.TypeRegular, Inode: 3},
	)

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	result := observationResult("")
	batch := store.newBatcher(0, &result, fixtureActorUnknown)

	err = batch.addObservation(t.Context(), deletion([]byte(parent), false), matcher)
	if err != nil {
		t.Fatal(err)
	}

	replacement := integrity.Record{Path: []byte(child), Type: integrity.TypeRegular, Inode: 4}

	record, previous, err := store.prepare(t.Context(), integrity.NewScanner(1, 2), replacement, false)
	if err != nil {
		t.Fatal(err)
	}

	err = errors.Join(
		batch.addObservation(t.Context(), mutation{
			record: record, previous: previous, deleted: false, excluded: false, refreshHash: false,
		}, matcher),
		batch.flush(t.Context()),
	)
	if err != nil {
		t.Fatal(err)
	}

	stats, err := store.Stats(t.Context())
	if err != nil || stats.Entries != 1 {
		t.Fatalf("%d entries counted, one recorded: %v", stats.Entries, err)
	}
}
