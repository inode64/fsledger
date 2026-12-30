package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/filter"
	"github.com/inode64/fsledger/internal/integrity"
)

const suspiciousCode = `<?php system($_GET["c"]);`

// suspiciousStore subscribes one destination to suspicions and none to changes.
func suspiciousStore(t *testing.T) *Store {
	t.Helper()

	store := testStore(t)
	store.Notifications.Use = nil
	store.Notifications.Suspicious.Use = []string{fixtureDestinationOther}

	return store
}

// scriptRecord writes content to name and returns the record a scan would keep of it.
func scriptRecord(t *testing.T, directory, name, content string) integrity.Record {
	t.Helper()

	path := filepath.Join(directory, name)

	err := os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	digest := sha256.Sum256([]byte(content))
	record := workloadRecord(0)
	record.Path, record.Hash = []byte(path), hex.EncodeToString(digest[:])

	return record
}

// suspicions lists the reported file names of the queued suspicious deliveries.
func suspicions(t *testing.T, store *Store) []string {
	t.Helper()

	deliveries, err := store.Due(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	var names []string

	for _, delivery := range deliveries {
		if delivery.Message.Event != config.NotificationSuspicious {
			continue
		}

		if delivery.Destination != fixtureDestinationOther {
			t.Error("suspicion sent to", delivery.Destination)
		}

		for _, detail := range delivery.Message.Details {
			if len(detail.Suspicions) == 0 {
				t.Errorf("no reason for %s", detail.Path)
			}

			names = append(names, filepath.Base(string(detail.Path)))
		}
	}

	return names
}

func TestSuspiciousContentIsReportedOnce(t *testing.T) {
	t.Parallel()

	store, directory := suspiciousStore(t), t.TempDir()
	clean := scriptRecord(t, directory, "clean.php", "<?php echo 1;")
	shell := scriptRecord(t, directory, "shell.php", suspiciousCode)

	observeRecords(t, store, "added", clean, shell)

	if names := suspicions(t, store); len(names) != 1 || names[0] != "shell.php" {
		t.Fatalf("want one suspicion, got %v", names)
	}

	// Neither a new mode nor a deletion brings content to inspect.
	shell.Mode = 0o700
	observeRecords(t, store, "mode", shell)

	shell.Type = ""
	observeRecords(t, store, "deleted", shell)

	clean = scriptRecord(t, directory, "clean.php", suspiciousCode)
	observeRecords(t, store, "modified", clean)

	if names := suspicions(t, store); len(names) != 2 || names[1] != "clean.php" {
		t.Fatalf("want one more suspicion for the rewritten file, got %v", names)
	}
}

// A filter written to silence noise must not hide malicious code, which only its own filter leaves out.
func TestSuspiciousContentIgnoresTheChangeFilter(t *testing.T) {
	t.Parallel()

	everything := []filter.Rule{{Users: nil, CommandRegex: nil, Paths: []string{"/**"}}}

	for _, test := range []struct {
		name         string
		changes, own []filter.Rule
		want         int
	}{
		{"change filter", everything, nil, 1},
		{"own filter", nil, everything, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cfg := testStoreConfig(t)
			cfg.Notifications.Use = []string{fixtureDestinationFirst}
			cfg.Notifications.Ignore = test.changes
			cfg.Notifications.Suspicious = config.Suspicious{Use: []string{fixtureDestinationOther}, Ignore: test.own}
			store := openTestStore(
				t,
				filepath.Join(t.TempDir(), config.CatalogDirectory),
				cfg.Integrity,
				cfg.Notifications,
			)

			observeRecords(t, store, "added", scriptRecord(t, t.TempDir(), "shell.php", suspiciousCode))

			if names := suspicions(t, store); len(names) != test.want {
				t.Errorf("want %d suspicions, got %v", test.want, names)
			}

			if changes := operationDetails(t, store, "added"); len(changes) != 1-test.want {
				t.Errorf("want %d changes, got %+v", 1-test.want, changes)
			}
		})
	}
}

// The inspection happens after the inventory is stored, so an interrupted operation must still make it.
func TestSuspiciousContentIsInspectedAfterARestart(t *testing.T) {
	t.Parallel()

	store := suspiciousStore(t)
	stageRecords(t, store, "interrupted", scriptRecord(t, t.TempDir(), "shell.php", suspiciousCode))

	if names := suspicions(t, store); len(names) != 0 {
		t.Fatal("inspected before the operation ended", names)
	}

	observeRecords(t, store, "recovery")

	if names := suspicions(t, store); len(names) != 1 {
		t.Fatalf("want the interrupted suspicion, got %v", names)
	}
}

// Ordinary changes wait for a quiet period; a suspicion to the same destination leaves after batch_window.
func TestSuspicionsAreNotDebounced(t *testing.T) {
	t.Parallel()

	clock := newDebounceClock(t)
	clock.store.Notifications.Suspicious.Use = clock.store.Notifications.Use
	observeRecords(t, clock.store, "added", scriptRecord(t, t.TempDir(), "shell.php", suspiciousCode))
	clock.queue(30 * time.Second)

	for _, want := range []struct {
		event  string
		offset time.Duration
	}{
		{config.NotificationSuspicious, time.Minute},
		{config.NotificationChange, 6 * time.Minute},
	} {
		deliveries := clock.poll(want.offset)
		if len(deliveries) == 0 {
			t.Fatalf("nothing due after %s", want.offset)
		}

		for _, delivery := range deliveries {
			if delivery.Message.Event != want.event {
				t.Fatalf("%s due after %s", delivery.Message.Event, want.offset)
			}
		}
	}
}
