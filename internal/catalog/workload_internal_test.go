package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/resource"
)

const workloadDirectoryFiles = 1000

//nolint:gosec // Synthetic indices are nonnegative and bounded by the explicit workload size.
func workloadRecord(index int) integrity.Record {
	path := fmt.Sprintf("/data/dir-%06d/file-%08d", index/workloadDirectoryFiles, index)
	digest := sha256.Sum256([]byte(path))

	return integrity.Record{
		Path:             []byte(path),
		Type:             fixtureRegular,
		Algorithm:        fixtureSHA256,
		Hash:             hex.EncodeToString(digest[:]),
		Size:             4096,
		Inode:            uint64(index + 1),
		UID:              1000,
		GID:              1000,
		Mode:             0o600,
		Mtime:            1700000000000000000,
		Ctime:            1700000000000000000,
		Atime:            1700000000000000000,
		Observed:         1700000000000000000,
		AttributesStatus: "available",
	}
}

// TestCatalogWorkload is opt-in; it measures this runtime adapter without reading physical source files.
func TestCatalogWorkload(t *testing.T) {
	t.Parallel()

	requested := os.Getenv("FSLEDGER_BENCH_RECORDS")
	if requested == "" {
		t.Skip("set FSLEDGER_BENCH_RECORDS for the runtime storage workload")
	}

	count, err := strconv.Atoi(requested)
	if err != nil || count < 1000 {
		t.Fatal("invalid workload size")
	}

	directory := filepath.Join(t.TempDir(), "catalog.pebble")
	store := testStoreAt(t, directory)
	store.Notifications.Use = nil
	started := time.Now()

	loadWorkload(t, store, count)

	loaded := time.Now()

	mutateWorkload(t, store, count/100, false)

	modified := time.Now()

	mutateWorkload(t, store, count/1000, true)

	deleted := time.Now()

	err = store.ClearOperation(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	verifyWorkload(t, store, count-count/1000)

	checked := time.Now()
	size := compactSize(t, store, directory)
	t.Logf(
		"WORKLOAD records=%d bytes=%d load=%s update_1pct=%s delete_0.1pct=%s verify=%s total=%s",
		count,
		size,
		loaded.Sub(started),
		modified.Sub(loaded),
		deleted.Sub(modified),
		checked.Sub(deleted),
		time.Since(started),
	)
}

func mutateWorkload(t *testing.T, store *Store, count int, deleted bool) {
	t.Helper()

	for start := 0; start < count; start += transactionBatchSize {
		identifier := changeID()

		records := make([]integrity.Record, 0, transactionBatchSize)
		for index := start; index < min(start+transactionBatchSize, count); index++ {
			record := workloadRecord(index)
			if deleted {
				record = integrity.Record{Path: record.Path}
			} else {
				record.Hash = strings.Repeat("f", 64)
			}

			records = append(records, record)
		}

		observeRecords(t, store, identifier, records...)
	}
}

func verifyWorkload(t *testing.T, store *Store, expected int) {
	t.Helper()

	count := 0

	err := store.iterate(t.Context(), currentPrefix, func(path, data []byte) error {
		_, decodeErr := unpack(data, path)
		if decodeErr != nil {
			return decodeErr
		}

		count++

		return nil
	})
	if err != nil || count != expected {
		t.Fatalf("expected %d records, got %d: %v", expected, count, err)
	}

	stats, err := store.Stats(t.Context())
	if err != nil || stats.Entries != int64(expected) {
		t.Fatal("invalid workload counters", stats, err)
	}
}

//nolint:gosec // Private opt-in fixture; validated nonnegative file sizes and block counts fit uint64.
func compactSize(t *testing.T, store *Store, directory string) uint64 {
	t.Helper()

	err := store.database.Flush()
	if err != nil {
		t.Fatal(err)
	}

	err = store.database.Compact(t.Context(), []byte{0}, []byte{255}, true)
	if err != nil {
		t.Fatal(err)
	}

	err = store.Close()
	if err != nil {
		t.Fatal(err)
	}

	store.database = nil

	var size, allocated uint64

	err = filepath.WalkDir(directory, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if entry.IsDir() {
			return nil
		}

		info, statErr := os.Stat(path)
		if statErr != nil {
			return fault.Wrap("stat benchmark file", statErr)
		}

		if info.Size() < 0 {
			t.Fatal("negative file size")
		}

		size += uint64(info.Size())

		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Blocks < 0 {
			t.Fatal("missing Linux allocation")
		}

		const blockBytes = 512

		allocated += uint64(stat.Blocks) * blockBytes

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Logf("CLOSED logical_bytes=%d allocated_bytes=%d", size, allocated)

	return size
}

func loadWorkload(t *testing.T, store *Store, count int) {
	t.Helper()

	for start := 0; start < count; start += transactionBatchSize {
		records := make([]integrity.Record, 0, transactionBatchSize)
		for index := start; index < min(start+transactionBatchSize, count); index++ {
			records = append(records, workloadRecord(index))
		}

		observeRecords(t, store, "initial", records...)
	}
}

// BenchmarkScanWrites reports what Pebble writes for each record a scan observes, in the WAL, in flushes
// and in compactions, against the live table size. Every scan marks each entry seen, so an unchanged
// rescan writes too. The walk is depth first but lists each directory in its on-disk order, not in key
// order: tree visits directories, and files within each, in a random order, as a walk does; sorted is
// the best case and shuffled the worst. A process expecting 32 stores gives each the smallest memtable.
func BenchmarkScanWrites(b *testing.B) {
	for _, stores := range []int{1, 32} {
		for _, count := range []int{10_000, 100_000, 1_000_000} {
			for _, order := range scanOrders(count) {
				benchmarkScanWritesCase(b, stores, count, order)
			}
		}
	}
}

func benchmarkScanWritesCase(b *testing.B, stores, count int, order scanOrder) {
	b.Helper()

	caches.expect(stores)
	defer caches.expect(0)

	b.Run(fmt.Sprintf("stores=%d/initial/%s/n=%d", stores, order.name, count), func(b *testing.B) {
		b.ReportAllocs()

		var written pebbleBytes

		for b.Loop() {
			store := benchmarkStore(b)
			before := measureWrites(store)

			scanWorkload(b, store, order.indices)
			settle(b, store)

			written = written.add(measureWrites(store).since(before))
			written.Live += liveBytes(store)

			resource.Close(store)
		}

		written.report(b, count)
	})
	b.Run(fmt.Sprintf("stores=%d/rescan/%s/n=%d", stores, order.name, count), func(b *testing.B) {
		b.ReportAllocs()

		store := benchmarkStore(b)
		defer resource.Close(store)

		scanWorkload(b, store, order.indices)
		settle(b, store)

		var written pebbleBytes

		for b.Loop() {
			before := measureWrites(store)

			scanWorkload(b, store, order.indices)
			settle(b, store)

			written = written.add(measureWrites(store).since(before))
			written.Live += liveBytes(store)
		}

		written.report(b, count)
	})
}

type scanOrder struct {
	name    string
	indices []int
}

//nolint:gosec // A reproducible order, not a secret.
func scanOrders(count int) []scanOrder {
	random := rand.New(rand.NewPCG(1, 2))

	sorted := make([]int, count)
	for index := range sorted {
		sorted[index] = index
	}

	shuffled := slices.Clone(sorted)

	random.Shuffle(count, func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })

	directories := slices.Collect(slices.Chunk(slices.Clone(sorted), workloadDirectoryFiles))
	random.Shuffle(len(directories), func(i, j int) { directories[i], directories[j] = directories[j], directories[i] })

	tree := make([]int, 0, count)

	for _, files := range directories {
		random.Shuffle(len(files), func(i, j int) { files[i], files[j] = files[j], files[i] })
		tree = append(tree, files...)
	}

	return []scanOrder{{"sorted", sorted}, {"tree", tree}, {"shuffled", shuffled}}
}

func benchmarkStore(b *testing.B) *Store {
	b.Helper()

	var (
		policy        config.Integrity
		notifications config.Notifications
	)

	policy.Hash.Algorithm, policy.Hash.OnEvent = fixtureSHA256, true

	store, err := Open(b.Context(), filepath.Join(b.TempDir(), config.CatalogDirectory), "bench", "host", policy,
		notifications)
	if err != nil {
		b.Fatal(err)
	}

	return store
}

// scanWorkload runs one scan generation over unchanged records, in the order of indices, as reconcileSubtrees
// applies them.
func scanWorkload(b *testing.B, store *Store, indices []int) {
	b.Helper()

	err := store.beginOperation(b.Context())
	if err != nil {
		b.Fatal(err)
	}

	generation := store.generation()
	result := observationResult("bench")
	batch := store.newBatcher(generation, &result, "bench")

	for _, index := range indices {
		err = batch.add(b.Context(), mutation{
			record: workloadRecord(index), previous: nil, excluded: false, deleted: false, refreshHash: false,
		})
		if err != nil {
			b.Fatal(err)
		}
	}

	err = batch.flush(b.Context())
	if err == nil {
		matcher, matcherErr := exclude.New()
		if matcherErr != nil {
			b.Fatal(matcherErr)
		}

		_, err = store.finishScan(b.Context(), generation, result, "bench", false, nil, matcher, nil)
	}

	if err != nil {
		b.Fatal(err)
	}
}

// pebbleBytes counts what Pebble wrote, and Live the table size it keeps.
type pebbleBytes struct {
	WAL, Flushed, Compacted, Live uint64
}

func measureWrites(store *Store) pebbleBytes {
	metrics := store.database.Metrics()
	measured := pebbleBytes{WAL: metrics.WAL.BytesWritten, Flushed: 0, Compacted: 0, Live: 0}

	for _, level := range &metrics.Levels {
		measured.Flushed += level.TableBytesFlushed
		measured.Compacted += level.TableBytesCompacted
	}

	return measured
}

// settle flushes what a scan left in the memtable, so that a larger memtable does not hide its flush, and
// waits for the compactions in progress. Compactions below their trigger stay pending until a later
// iteration: rescans need several to count them.
func settle(b *testing.B, store *Store) {
	b.Helper()

	err := store.database.Flush()
	if err != nil {
		b.Fatal(err)
	}

	for store.database.Metrics().Compact.NumInProgress > 0 {
		time.Sleep(time.Millisecond)
	}
}

//nolint:gosec // Table sizes are nonnegative.
func liveBytes(store *Store) uint64 {
	var live uint64
	for _, level := range &store.database.Metrics().Levels {
		live += uint64(level.TablesSize)
	}

	return live
}

func (measured pebbleBytes) since(before pebbleBytes) pebbleBytes {
	return pebbleBytes{
		WAL: measured.WAL - before.WAL, Flushed: measured.Flushed - before.Flushed,
		Compacted: measured.Compacted - before.Compacted, Live: 0,
	}
}

func (measured pebbleBytes) add(other pebbleBytes) pebbleBytes {
	return pebbleBytes{
		WAL: measured.WAL + other.WAL, Flushed: measured.Flushed + other.Flushed,
		Compacted: measured.Compacted + other.Compacted, Live: measured.Live + other.Live,
	}
}

func (measured pebbleBytes) report(b *testing.B, count int) {
	b.Helper()

	records := float64(count) * float64(b.N)
	b.ReportMetric(float64(measured.WAL+measured.Flushed+measured.Compacted)/records, "written-B/record")
	b.ReportMetric(float64(measured.WAL)/records, "wal-B/record")
	b.ReportMetric(float64(measured.Flushed)/records, "flushed-B/record")
	b.ReportMetric(float64(measured.Compacted)/records, "compacted-B/record")
	b.ReportMetric(float64(measured.Live)/records, "live-B/record")
}
