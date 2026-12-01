package catalog_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/resource"
)

func TestRecordedOutsideReturnsTopmostUnselectedPaths(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	// "lost-x" sorts between "lost" and "lost/nested", which must still be found below "lost".
	roots := []string{filepath.Join(root, "kept"), filepath.Join(root, "lost"), filepath.Join(root, "lost-x")}
	for _, source := range roots {
		err := os.MkdirAll(filepath.Join(source, "nested"), 0o700)
		if err == nil {
			err = os.WriteFile(filepath.Join(source, "nested", "file"), []byte(source), 0o600)
		}

		if err != nil {
			t.Fatal(err)
		}
	}

	store, _, _ := reconciledInventory(t, root, roots...)

	recorded, err := store.RecordedOutside(t.Context(), roots[:1])
	if err != nil || !slices.Equal(recorded, roots[1:]) {
		t.Fatalf("recorded sources outside the selection: %v %v", recorded, err)
	}
}

func TestRecordsVisitsInventoryBesideOperations(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	file := filepath.Join(source, "file")

	err := os.Mkdir(source, 0o700)
	if err == nil {
		err = os.WriteFile(file, []byte("content"), 0o600)
	}

	if err != nil {
		t.Fatal(err)
	}

	store, matcher, scanner := reconciledInventory(t, root, source)

	var observing sync.WaitGroup

	observing.Go(func() {
		_, observeErr := store.Observe(
			t.Context(), scanner, []string{file}, []string{source}, matcher, "unknown", "",
		)
		if observeErr != nil {
			t.Error(observeErr)
		}
	})

	records := make(map[string]integrity.Record)
	err = store.Records(t.Context(), func(record integrity.Record) error {
		records[string(record.Path)] = record

		return nil
	})

	observing.Wait()

	sum := sha256.Sum256([]byte("content"))
	if err != nil || len(records) != 2 || records[source].Type != integrity.TypeDirectory ||
		records[file].Type != integrity.TypeRegular || records[file].Hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("records: %+v %v", records, err)
	}
}

// reconciledInventory opens a catalog under root holding a full scan of sources.
func reconciledInventory(
	t *testing.T, root string, sources ...string,
) (*catalog.Store, *exclude.Matcher, *integrity.Scanner) {
	t.Helper()

	policy, notifications := options(t)

	store, err := catalog.Open(
		t.Context(), filepath.Join(root, "db", "catalog.pebble"), "test", "host", policy, notifications,
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { resource.Close(store) })

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	scanner := integrity.NewScanner(1, 2)

	_, err = store.Reconcile(t.Context(), scanner, sources, matcher, true, "unknown", "")
	if err != nil {
		t.Fatal(err)
	}

	return store, matcher, scanner
}
