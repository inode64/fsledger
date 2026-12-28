package catalog

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/pathutil"
)

const (
	transactionBatchSize = 256
	// transactionBatchBytes bounds the same batches where an entry carries up to 1 MiB of attributes.
	transactionBatchBytes = 4 << 20
	changeAdded           = "added"
	changeDeleted         = "deleted"
	changeModified        = "modified"
)

// Result identifies one observation operation, not an archived version.
type Result struct {
	ID       string `json:"id"`
	Observed int64  `json:"observed"`
	Hashed   int64  `json:"hashed"`
	Changed  int    `json:"changed"`
}
type mutation struct {
	previous    *storedRecord
	record      integrity.Record
	excluded    bool
	deleted     bool
	refreshHash bool
}

// weight adds up the parts of an update that can be large: the stored version and the attributes of the new one.
func (update mutation) weight() int {
	size := len(update.previous.data)
	for _, attribute := range slices.Concat(update.record.Xattrs, update.record.ACL) {
		size += len(attribute.Name) + len(attribute.Value)
	}

	return size
}

// storedRecord is valid only within the serialized inventory operation that read it.
type storedRecord struct {
	data   []byte
	record integrity.Record
}

// Reconcile streams the inventory and prunes missing files only after a successful scan.
func (store *Store) Reconcile(
	ctx context.Context,
	scanner *integrity.Scanner,
	roots []string,
	matcher *exclude.Matcher,
	full bool, actor, identifier string,
) (Result, error) {
	store.operation.Lock()
	defer store.operation.Unlock()

	return store.withNotificationOperation(ctx, identifier, func(operationID string) (Result, error) {
		return store.reconcileSubtrees(ctx, scanner, roots, matcher, full, actor, operationID)
	})
}

func (store *Store) beginOperation(ctx context.Context) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	err := ctx.Err()
	if err != nil {
		return fault.Wrap("begin inventory", err)
	}

	return store.commitBatch(func(transaction *transaction) error {
		// Pending mirror refreshes outlive the operation: only their consumer clears them, once done.
		transaction.state.Generation++

		return nil
	})
}

func (store *Store) reconcileSubtrees(
	ctx context.Context,
	scanner *integrity.Scanner,
	roots []string,
	matcher *exclude.Matcher,
	full bool, actor, identifier string,
	paths ...string,
) (Result, error) {
	store.setScanActive(true)
	defer store.setScanActive(false)

	result := observationResult(identifier)

	operationErr1 := store.beginOperation(ctx)
	if operationErr1 != nil {
		return result, operationErr1
	}

	generation := store.generation()
	batch := store.newBatcher(generation, &result, actor)

	algorithm := store.policy.Hash.Algorithm
	err := scanner.ScanPaths(ctx, roots, paths, matcher, algorithm, full, store.policy.Directories,
		func(record integrity.Record) error {
			update, err := store.scanMutation(ctx, scanner, record, full)
			if err != nil {
				return err
			}

			result.Observed++
			// Full scans also verify digests supplied by this operation's mirror copy,
			// whose hash timestamp legitimately precedes the catalog observation.
			if update.record.Hash != "" && (full || update.record.HashedAt >= update.record.Observed) {
				result.Hashed++
			}

			return batch.add(ctx, update)
		},
		store.copiedHashes,
	)
	// Keep successfully observed paths even when another path is temporarily unstable.
	flushErr := batch.flush(ctx)

	unstable, fatal := integrity.SplitUnstable(err)
	if fatal != nil || flushErr != nil {
		return result, errors.Join(err, flushErr)
	}

	// A recorded filesystem unmounted during the walk left an empty mount point: delete nothing then.
	mountErr := integrity.CheckMounts(store.Mounts())
	if mountErr != nil {
		return result, errors.Join(err, mountErr)
	}

	result, finishErr := store.finishScan(ctx, generation, result, actor, full, paths, matcher, unstable)

	return result, errors.Join(err, finishErr)
}

func (store *Store) scanMutation(
	ctx context.Context, scanner *integrity.Scanner, record integrity.Record, full bool,
) (mutation, error) {
	prepared, previous, err := store.prepare(ctx, scanner, record, full)

	return mutation{
		record: prepared, previous: previous, deleted: false,
		refreshHash: full && store.copiedHashes != nil, excluded: false,
	}, err
}

func (store *Store) finishScan(
	ctx context.Context,
	generation uint64,
	result Result,
	actor string,
	full bool,
	scopes []string,
	matcher *exclude.Matcher,
	unstable []string,
) (Result, error) {
	// One ordered pass, rather than restarting at the first surviving entry for each deletion batch.
	batch := store.newBatcher(generation, &result, actor)

	err := store.scanMarkers(ctx, scopes, func(path, data []byte) error {
		if len(data) != numberBytes {
			return fault.New("invalid scan marker")
		}

		if binary.BigEndian.Uint64(data) == generation || pathutil.Within(unstable, string(path)) {
			return nil
		}

		return batch.add(ctx, deletion(slices.Clone(path), matcher.Match(string(path))))
	})
	if err != nil {
		return result, err
	}

	err = batch.flush(ctx)
	if err != nil {
		return result, err
	}
	// A subtree cannot certify completeness or hash freshness of the whole inventory.
	if !full || len(scopes) != 0 || len(unstable) != 0 {
		return result, nil
	}

	return result, store.completeScan()
}

func (store *Store) completeScan() error {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	return store.commitBatch(func(transaction *transaction) error {
		transaction.state.Stats.LastFullScan = time.Now().UnixNano()

		return nil
	})
}

func (store *Store) scanMarkers(ctx context.Context, scopes []string, visit func([]byte, []byte) error) error {
	if len(scopes) == 0 {
		return store.iterate(ctx, seenPrefix, visit)
	}

	for _, scope := range scopes {
		err := store.iterate(ctx, seenPrefix+scope, func(suffix, data []byte) error {
			// A scope named /a must never include siblings such as /ab.
			if len(suffix) != 0 && !strings.HasPrefix(string(suffix), "/") {
				return nil
			}

			return visit(append([]byte(scope), suffix...), data)
		})
		if err != nil {
			return err
		}
	}

	return nil
}

func (store *Store) prepare(
	ctx context.Context,
	scanner *integrity.Scanner,
	record integrity.Record,
	full bool,
) (integrity.Record, *storedRecord, error) {
	if record.Type != integrity.TypeRegular || full {
		return record, nil, nil
	}

	previous, data, err := readRecord(store.database, record.Path)
	if err != nil {
		return record, nil, err
	}

	cached := &storedRecord{record: previous, data: data}
	exists := data != nil

	unchanged := exists && integrity.SameVersion(previous, record) && previous.Algorithm == store.policy.Hash.Algorithm
	if unchanged {
		record.Hash, record.Algorithm = previous.Hash, previous.Algorithm
		record.HashedAt, record.NoAtime = previous.HashedAt, previous.NoAtime

		return record, cached, nil
	}

	if exists && !store.policy.Hash.OnEvent {
		// Metadata now describes another version. Its content remains unverified
		// until a full scan; the old digest is not evidence for this observation.
		record.Hash, record.Algorithm = "", ""
		record.HashedAt, record.NoAtime = 0, false

		return record, cached, nil
	}

	record, err = scanner.Observe(ctx, string(record.Path), store.policy.Hash.Algorithm, true, store.copiedHashes)

	return record, cached, err
}

// Observe updates affected paths, limiting directory reconciliation to that subtree.
func (store *Store) Observe(
	ctx context.Context,
	scanner *integrity.Scanner,
	paths, roots []string,
	matcher *exclude.Matcher,
	actor, identifier string,
) (Result, error) {
	store.operation.Lock()
	defer store.operation.Unlock()

	rootErr := scanner.CheckRoots(roots)
	if rootErr != nil {
		return Result{}, rootErr
	}

	return store.withNotificationOperation(ctx, identifier, func(operationID string) (Result, error) {
		return store.observePaths(ctx, scanner, paths, roots, matcher, actor, observationResult(operationID))
	})
}

func observationResult(identifier string) Result {
	if identifier == "" {
		identifier = changeID()
	}

	return Result{ID: identifier}
}

func (store *Store) observePaths(
	ctx context.Context,
	scanner *integrity.Scanner,
	paths, roots []string,
	matcher *exclude.Matcher,
	actor string,
	result Result,
) (Result, error) {
	var (
		directories []string
		failure     error
	)

	batch := store.newBatcher(0, &result, actor)

	for _, path := range paths {
		if matcher.Match(path) {
			continue
		}

		update, reconcile, err := store.readAffected(ctx, scanner, path)
		failure = errors.Join(failure, err)

		_, fatal := integrity.SplitUnstable(err)
		if fatal != nil {
			// Keep earlier valid observations when a later path cannot be read.
			flushErr := batch.flush(ctx)

			return result, errors.Join(failure, flushErr)
		}

		if err != nil {
			continue
		}

		if reconcile {
			directories = append(directories, path)

			continue
		}

		err = batch.addObservation(ctx, update, matcher)
		if err != nil {
			return result, err
		}
	}

	err := batch.flush(ctx)
	if err != nil {
		return result, err
	}

	result, err = store.observeDirectories(ctx, scanner, directories, roots, matcher, actor, result)

	return result, errors.Join(failure, err)
}

func (store *Store) observeDirectories(
	ctx context.Context,
	scanner *integrity.Scanner,
	directories, roots []string,
	matcher *exclude.Matcher,
	actor string,
	result Result,
) (Result, error) {
	if len(directories) == 0 {
		return result, nil
	}

	// Share one scan generation across the affected subtrees. Explicit file events
	// are still observed separately: they may require hashing despite equal metadata.
	subtrees, err := store.reconcileSubtrees(
		ctx, scanner, roots, matcher, false, actor, result.ID, pathutil.CompactRoots(directories)...,
	)
	result.Changed += subtrees.Changed

	return result, err
}

// batcher applies mutations in bounded transactions and accumulates their outcome.
type batcher struct {
	store      *Store
	result     *Result
	actor      string
	pending    []mutation
	bytes      int
	generation uint64
}

func (store *Store) newBatcher(generation uint64, result *Result, actor string) *batcher {
	return &batcher{
		store: store, result: result, actor: actor, generation: generation,
		pending: make([]mutation, 0, transactionBatchSize), bytes: 0,
	}
}

func (batch *batcher) add(ctx context.Context, update mutation) error {
	// The transaction holds the stored version as well, so it has to count before the batch is applied.
	if update.previous == nil {
		record, data, err := readRecord(batch.store.database, update.record.Path)
		if err != nil {
			return err
		}

		update.previous = &storedRecord{record: record, data: data}
	}

	batch.pending = append(batch.pending, update)

	batch.bytes += update.weight()
	if len(batch.pending) < transactionBatchSize && batch.bytes < transactionBatchBytes {
		return nil
	}

	return batch.flush(ctx)
}

// flush reports cancellation even when nothing is pending, so callers need no separate check.
func (batch *batcher) flush(ctx context.Context) error {
	if len(batch.pending) == 0 {
		return fault.Wrap("apply observations", ctx.Err())
	}

	changed, err := batch.store.apply(ctx, batch.pending, batch.generation, batch.result.ID, batch.actor)
	batch.result.Changed += changed
	batch.pending, batch.bytes = batch.pending[:0], 0

	return err
}

// addObservation removes descendants of missing names and non-directory replacements.
func (batch *batcher) addObservation(ctx context.Context, update mutation, matcher *exclude.Matcher) error {
	if !update.deleted && update.record.Type == integrity.TypeDirectory {
		return batch.add(ctx, update)
	}

	prefix := string(update.record.Path) + "/"
	// Only pending descendants require a flush; ordinary file events retain batching.
	for _, pending := range batch.pending {
		if strings.HasPrefix(string(pending.record.Path), prefix) {
			err := batch.flush(ctx)
			if err != nil {
				return err
			}

			// The entry may have been among the pending ones, so what was read before the flush is stale.
			update.previous = nil

			break
		}
	}

	err := batch.add(ctx, update)
	if err != nil {
		return err
	}

	// A scan retires an excluded entry without an announcement. An event that removes its parent has
	// to do the same, or a pattern added since the last scan still reports that path as deleted.
	return batch.store.iterate(ctx, currentPrefix+prefix, func(suffix, _ []byte) error {
		path := append([]byte(prefix), suffix...)

		return batch.add(ctx, deletion(path, matcher.Match(string(path))))
	})
}

func (store *Store) generation() uint64 {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	return store.state.Generation
}

func (store *Store) readAffected(
	ctx context.Context,
	scanner *integrity.Scanner,
	path string,
) (mutation, bool, error) {
	record, err := scanner.Observe(
		ctx,
		path,
		store.policy.Hash.Algorithm,
		store.policy.Hash.OnEvent,
		store.copiedHashes,
	)
	if integrity.Missing(err) {
		return deletion([]byte(path), false), false, nil
	}

	if err != nil {
		return mutation{}, false, err
	}

	if record.Type == integrity.TypeDirectory {
		return mutation{}, true, nil
	}

	update := mutation{
		record:      record,
		deleted:     false,
		previous:    nil,
		excluded:    false,
		refreshHash: false,
	}
	if !store.policy.Hash.OnEvent {
		update.record, update.previous, err = store.prepare(ctx, scanner, record, false)
		// prepare observes a new file again to hash it; it may have vanished meanwhile.
		if integrity.Missing(err) {
			return deletion([]byte(path), false), false, nil
		}
	}

	return update, false, err
}

// deletion records that path no longer exists; an excluded one is retired without an announcement.
func deletion(path []byte, excluded bool) mutation {
	return mutation{
		record:      integrity.Record{Path: path},
		deleted:     true,
		previous:    nil,
		excluded:    excluded,
		refreshHash: false,
	}
}
