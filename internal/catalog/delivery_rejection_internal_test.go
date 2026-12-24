package catalog

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/resource"
)

// A refused recipient is counted from its first failure, once per delivery, until another outcome replaces it.
func TestRejectedDeliveriesAreCountedWhileTheirLastFailureIsARejection(t *testing.T) {
	t.Parallel()

	store := testStore(t)
	store.Notifications.Use = []string{fixtureDestinationFirst}

	first, second := announcePair(t, store)

	expect := func(step string, want int64) {
		t.Helper()

		stats, err := store.Stats(t.Context())
		if err != nil || stats.RejectedNotifications != want {
			t.Fatalf("%s: rejected=%d error=%v; want %d", step, stats.RejectedNotifications, err, want)
		}
	}

	reject := func(identifiers ...int64) {
		t.Helper()

		_, err := store.RejectMany(t.Context(), identifiers, time.Millisecond, "recipient refused")
		if err != nil {
			t.Fatal(err)
		}
	}

	reject(first, second)
	reject(first)
	expect("two refused, one of them twice", 2)

	// A local rate limit is not an attempt, so it says nothing new about the recipient.
	err := store.DeferMany(t.Context(), []int64{first}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	expect("deferred without an attempt", 2)

	_, err = store.RetryMany(t.Context(), []int64{first}, time.Millisecond, "timeout")
	if err != nil {
		t.Fatal(err)
	}

	expect("failed for another reason", 1)

	err = store.DeliveredMany(t.Context(), []int64{second})
	if err != nil {
		t.Fatal(err)
	}

	expect("delivered", 0)

	reject(first)
	expect("refused again", 1)

	_, err = store.DiscardPending(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	expect("discarded", 0)
}

// The count belongs to the catalog: a restart does not wait for the next attempt to know about the refusal.
func TestRejectedDeliveriesSurviveARestart(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), config.CatalogDirectory)
	store := testStoreAt(t, path)
	store.Notifications.Use = []string{fixtureDestinationFirst}

	first, _ := announcePair(t, store)

	_, err := store.RejectMany(t.Context(), []int64{first}, time.Hour, "recipient refused")
	if err != nil {
		t.Fatal(err)
	}

	resource.Close(store)
	store.database = nil

	stats, err := testStoreAt(t, path).Stats(t.Context())
	if err != nil || stats.RejectedNotifications != 1 {
		t.Fatalf("rejected=%d error=%v", stats.RejectedNotifications, err)
	}
}
