package dedupe_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/dedupe"
	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/resource"
)

// The kernel decides here: tmpfs and ext4 cannot share extents, btrfs and reflink XFS can.
func TestRunOnCatalogInventory(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	source := filepath.Join(root, "source")
	content := []byte(strings.Repeat("x", 256<<10))

	err := os.Mkdir(source, 0o700)
	for _, name := range []string{"one", "two"} {
		if err == nil {
			err = os.WriteFile(filepath.Join(source, name), content, 0o600)
		}
	}

	if err != nil {
		t.Fatal(err)
	}

	var (
		policy        config.Integrity
		notifications config.Notifications
	)

	policy.Hash.Algorithm, policy.Hash.OnEvent = config.HashSHA256, true

	store, err := catalog.Open(
		t.Context(), filepath.Join(root, "db", "catalog.pebble"), "test", "host", policy, notifications,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer resource.Close(store)

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	scanner := integrity.NewScanner(1, 2)

	_, err = store.Reconcile(t.Context(), scanner, []string{source}, matcher, false, "unknown", "")
	if err != nil {
		t.Fatal(err)
	}

	summary, err := dedupe.Run(t.Context(), store.Records, scanner, []string{source}, matcher, nil, 0)
	if err != nil || summary.Groups != 1 || len(summary.Errors) != 0 {
		t.Fatalf("summary %+v: %v", summary, err)
	}

	if summary.Unsupported == 1 {
		t.Skip("filesystem cannot share extents")
	}

	if summary.Files != 1 || summary.Bytes != int64(len(content)) {
		t.Fatalf("summary %+v", summary)
	}
}
