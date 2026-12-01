package catalog

import (
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/resource"
)

// resumedFingerprint identifies the rendering whose first parts were accepted.
const resumedFingerprint = "partly delivered rendering"

// partlyDeliveredDigest queues three changes to one destination, as one digest whose first parts were accepted,
// and leaves only its last member due: the others wait for a retry of their own.
func partlyDeliveredDigest(t *testing.T) (*Store, []int64, *time.Time) {
	t.Helper()

	store := testStore(t)
	store.Notifications.Use = []string{fixtureDestinationFirst}

	now := time.Unix(1000, 0)
	store.now = func() time.Time { return now }

	transaction := store.begin()
	for _, path := range []string{"/path/a", "/path/b", "/path/c"} {
		enqueueObserved(store, transaction, path, notificationTestDetail(path))
	}

	err := transaction.commit()
	resource.Close(transaction.batch)

	if err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Hour)

	due, err := store.Due(t.Context())
	if err != nil || len(due) != 3 {
		t.Fatal(due, err)
	}

	identifiers := []int64{due[0].ID, due[1].ID, due[2].ID}

	err = store.ProgressMany(t.Context(), identifiers, Progress{Fingerprint: resumedFingerprint, Sent: 12000})
	if err != nil {
		t.Fatal(err)
	}

	_, err = store.RetryMany(t.Context(), identifiers[:2], time.Hour, "temporary")
	if err != nil {
		t.Fatal(err)
	}

	return store, identifiers, &now
}

// A digest partly delivered resumes whole, members not yet due included: sending only some of them would change
// its rendering and resend the parts already accepted.
func TestDueResumesPartlyDeliveredDigestWhole(t *testing.T) {
	t.Parallel()

	store, identifiers, _ := partlyDeliveredDigest(t)

	due, err := store.Due(t.Context())
	if err != nil || len(due) != len(identifiers) {
		t.Fatalf("resumed %d of %d members: %v", len(due), len(identifiers), err)
	}

	for index, delivery := range due {
		if delivery.ID != identifiers[index] || delivery.Progress.Fingerprint != resumedFingerprint {
			t.Fatalf("member %d: %+v", index, delivery)
		}
	}
}

// A partly delivered digest with an exhausted member is held back whole, its other members stopped as well, until
// a restart retries them together.
func TestDueHoldsBackPartlyDeliveredDigestWithExhaustedMember(t *testing.T) {
	t.Parallel()

	store, identifiers, now := partlyDeliveredDigest(t)

	for range MaxDeliveryAttempts {
		*now = now.Add(2 * time.Hour)

		_, err := store.RetryMany(t.Context(), identifiers[:1], time.Hour, "temporary")
		if err != nil {
			t.Fatal(err)
		}
	}

	due, err := store.Due(t.Context())
	if err != nil || len(due) != 0 {
		t.Fatalf("a digest with an exhausted member was resumed: %d %v", len(due), err)
	}

	stats, err := store.Stats(t.Context())
	if err != nil || stats.ExhaustedNotifications != int64(len(identifiers)) ||
		stats.PendingNotifications != int64(len(identifiers)) {
		t.Fatal(stats, err)
	}
}
