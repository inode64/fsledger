package catalog

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/cockroachdb/pebble/v2"
)

// The daemon announces its repositories so that their memtable reservations leave the block budget
// intact; a fixed capacity is exhausted by a few dozen open stores. The stores share the memtable budget
// down to a minimum memtable.
func TestSharedCacheAddsMemtableAllowancePerExpectedStore(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		stores   int
		memtable uint64
		capacity int64
	}{
		{0, memtableBudget / memtablesPerStore, sharedCacheBytes + memtableBudget},
		{1, memtableBudget / memtablesPerStore, sharedCacheBytes + memtableBudget},
		{4, memtableBudget / (4 * memtablesPerStore), sharedCacheBytes + memtableBudget},
		{60, minMemtableBytes, sharedCacheBytes + 60*memtablesPerStore*minMemtableBytes},
	} {
		var shared sharedCache

		shared.expect(test.stores)

		cache, memtable := shared.acquire()
		if memtable != test.memtable || cache.MaxSize() != test.capacity {
			t.Errorf("%d stores: memtable %d and cache %d bytes; want %d and %d",
				test.stores, memtable, cache.MaxSize(), test.memtable, test.capacity)
		}

		shared.release()
	}
}

// Pebble's reservation for a settled store must fit the allowance, or every open store eats into the
// budget meant for blocks.
func TestStoreMemtablesFitTheirCacheAllowance(t *testing.T) {
	t.Parallel()

	store := testStore(t)

	caches.mutex.Lock()
	memtable := caches.memtable
	caches.mutex.Unlock()

	// Pebble doubles each new memtable up to the configured size: three times that size reaches it.
	const valueBytes = 64 << 10

	value := bytes.Repeat([]byte("x"), valueBytes)
	for index := range 3 * memtable / valueBytes {
		err := store.database.Set(fmt.Appendf(nil, "fill/%d", index), value, pebble.NoSync)
		if err != nil {
			t.Fatal(err)
		}
	}

	err := store.database.Flush()
	if err != nil {
		t.Fatal(err)
	}

	metrics := store.database.Metrics()

	if reserved := metrics.MemTable.Size + metrics.MemTable.ZombieSize; reserved > memtablesPerStore*memtable {
		t.Fatalf(
			"memtables reserve %d bytes of the shared cache; allowance is %d",
			reserved,
			memtablesPerStore*memtable,
		)
	}

	if metrics.MemTable.Size < memtable {
		t.Fatalf("workload never filled a memtable: %d bytes", metrics.MemTable.Size)
	}
}
