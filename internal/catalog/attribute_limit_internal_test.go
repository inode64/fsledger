package catalog

import (
	"testing"

	"github.com/inode64/fsledger/internal/integrity"
)

// Attributes too large to observe are a failed read, reported once, unlike attributes a filesystem
// does not provide.
func TestOversizedAttributesDisplayAsFailedRead(t *testing.T) {
	t.Parallel()

	oversized := integrity.Record{
		Path: []byte("/home/user/oversized"), Type: integrity.TypeRegular, Mtime: 1, Ctime: 1,
		AttributesStatus: integrity.AttributesTooLarge,
	}

	fields, err := describeFields(integrity.Record{}, oversized, []string{changeAdded})
	if err != nil {
		t.Fatal(err)
	}

	detail := Detail{
		ChangeID:    "",
		Kind:        changeAdded,
		Actor:       "",
		Path:        oversized.Path,
		Fields:      fields,
		Observed:    0,
		BackdatedBy: 0,
		Suspicions:  nil,
	}
	want := FieldChange{Field: fieldAttributesStatus, Before: "—", After: integrity.AttributesTooLarge}

	var reported []FieldChange

	for _, field := range detail.DisplayFields() {
		if field.Field == fieldAttributesStatus || field.Field == fieldACL {
			reported = append(reported, field)
		}
	}

	if len(reported) != 1 || reported[0] != want {
		t.Errorf("attributes shown as %q, want %q", reported, want)
	}
}

// Any owner of a file can give it attributes up to the observation limit, so the batches that hold whole entries
// are bounded by their bytes too: a few hundred such files took gigabytes of memory.
func TestLargeAttributesBoundInventoryBatches(t *testing.T) {
	t.Parallel()

	const (
		attributes = 1000 << 10
		bound      = 4 << 20
	)

	store := testStore(t)
	store.Notifications.Use = []string{fixtureDestinationFirst}

	creation := func(index int) mutation {
		record := workloadRecord(index)
		record.Xattrs = []integrity.Attribute{{Name: []byte("user.large"), Value: make([]byte, attributes)}}

		return mutation{record: record, previous: nil, excluded: false, deleted: false, refreshHash: false}
	}
	removal := func(index int) mutation { return deletion(workloadRecord(index).Path, false) }

	for _, update := range []func(int) mutation{creation, removal} {
		held := applyInBatches(t, store, update)
		if held*attributes > bound {
			t.Errorf("a transaction holds %d entries of 1000 KiB", held)
		}

		staged, err := store.readStagedChanges(t.Context(), []byte(notificationStagePrefix))
		if err != nil || len(staged) == 0 || len(staged)*attributes > bound {
			t.Errorf("a page of staged changes holds %d entries of 1000 KiB: %v", len(staged), err)
		}

		err = store.finishStagedChanges(t.Context())
		if err != nil {
			t.Fatal(err)
		}
	}
}

// applyInBatches applies updates of several entries and returns the most that one batch held.
func applyInBatches(t *testing.T, store *Store, update func(int) mutation) int {
	t.Helper()

	const entries = 12

	result := observationResult("")
	batch := store.newBatcher(1, &result, fixtureActorUnknown)
	held := 0

	for index := range entries {
		err := batch.add(t.Context(), update(index))
		if err != nil {
			t.Fatal(err)
		}

		held = max(held, len(batch.pending))
	}

	err := batch.flush(t.Context())
	if err != nil || result.Changed != entries {
		t.Fatalf("changed=%d error=%v", result.Changed, err)
	}

	return held
}
