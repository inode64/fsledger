package catalog

import (
	"path/filepath"
	"testing"

	"github.com/inode64/fsledger/internal/filter"
	"github.com/inode64/fsledger/internal/integrity"
)

func TestKnownFilesKeepInventoryAndReportUnexpectedChanges(t *testing.T) {
	t.Parallel()

	record := workloadRecord(0)
	record.Mode = 0o100644
	cfg := testStoreConfig(t)
	cfg.Notifications.IgnoreKnownFiles = []filter.KnownFile{{
		Paths: []string{string(record.Path)}, SHA256: record.Hash, Mode: 0o644,
	}}
	path := filepath.Join(t.TempDir(), "catalog.pebble")
	store := openTestStore(t, path, cfg.Integrity, cfg.Notifications)
	configureReportClock(t, store)

	observeRecords(t, store, "known-add", record)

	if details := operationDetails(t, store, "known-add"); len(details) != 0 {
		t.Fatal("known creation notified", details)
	}

	if store.Reports().Pending != 1 {
		t.Fatal("known creation lost from scheduled report")
	}

	current, exists, err := store.Current(t.Context(), record.Path)
	if err != nil || !exists || current.Hash != record.Hash {
		t.Fatal("known file lost from inventory", err)
	}

	store = reopenTestStore(t, store, path, cfg.Integrity)
	missing := integrity.Record{Path: record.Path}
	observeRecords(t, store, "known-delete", missing)

	if details := operationDetails(t, store, "known-delete"); len(details) != 0 {
		t.Fatal("known deletion notified", details)
	}

	checkKnownFileEdits(t, store, record)
}

func checkKnownFileEdits(t *testing.T, store *Store, record integrity.Record) {
	t.Helper()

	missing := integrity.Record{Path: record.Path}

	observeRecords(t, store, "recreate", record)
	changed := record
	changed.Hash = workloadRecord(1).Hash
	observeRecords(t, store, "content-change", changed)

	if details := operationDetails(t, store, "content-change"); len(details) == 0 {
		t.Fatal("unexpected content suppressed")
	}

	// An operation may see disappearance and recreation; its final change is still a modification.
	observeRecords(t, store, "restore-known", missing, record)

	if details := operationDetails(t, store, "restore-known"); len(details) == 0 {
		t.Fatal("restoring known content hid a modification")
	}

	record.Mode = 0o100666
	observeRecords(t, store, "permission-change", record)

	if details := operationDetails(t, store, "permission-change"); len(details) == 0 {
		t.Fatal("permission change suppressed")
	}

	observeRecords(t, store, "unsafe-delete", missing)

	if details := operationDetails(t, store, "unsafe-delete"); len(details) == 0 {
		t.Fatal("unexpected permissions suppressed on deletion")
	}
}

func TestKnownFilesRequireRegularHashedContentAndMatchingMode(t *testing.T) {
	t.Parallel()

	original := workloadRecord(0)

	for _, variant := range []string{"unknown-hash", "other-algorithm", "symlink", "other-path", "child", "other-mode"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			cfg := testStoreConfig(t)
			cfg.Notifications.IgnoreKnownFiles = []filter.KnownFile{{
				Paths: []string{string(original.Path)}, SHA256: original.Hash, Mode: original.Mode,
			}}
			store := openTestStore(t, filepath.Join(t.TempDir(), "catalog.pebble"), cfg.Integrity, cfg.Notifications)
			record := original

			switch variant {
			case "unknown-hash":
				record.Hash = ""
			case "other-algorithm":
				record.Algorithm = "blake3"
			case "symlink":
				record.Type = integrity.TypeSymlink
			case "other-path":
				record.Path = []byte("/other")
			case "child":
				record.Path = []byte(filepath.Join(string(original.Path), "child"))
			case "other-mode":
				record.Mode = 0o644
			}

			observeRecords(t, store, variant, record)

			if details := operationDetails(t, store, variant); len(details) == 0 {
				t.Fatal("incomplete or different evidence suppressed")
			}
		})
	}
}
