package catalog

import (
	"bytes"
	"context"
	"errors"
	"slices"

	"github.com/cockroachdb/pebble/v2"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/filter"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/suspect"
)

const stagedChangeKeySeparator = "\x00"

// stagedChange retains the first and last observed versions of a path in an
// operation. It is committed with the inventory update, so a restart can finish
// its notification without losing evidence or relying on an in-memory buffer.
// Routes and Notify belong to the change alert; Suspicious routes ask to inspect the file.
type stagedChange struct {
	Before     *integrity.Record   `json:"before,omitempty"`
	After      *integrity.Record   `json:"after,omitempty"`
	ID         string              `json:"id"`
	Actor      string              `json:"actor"`
	Routes     []notificationRoute `json:"routes"`
	Suspicious []notificationRoute `json:"suspicious,omitempty"`
	Path       []byte              `json:"path"`
	Observed   int64               `json:"observed"`
	Notify     bool                `json:"notify"`
}

func decodeStagedChange(data []byte) (stagedChange, error) {
	var staged stagedChange

	err := decode(data, &staged, "decode staged change")

	return staged, err
}

func stagedChangeKey(identifier string, path []byte) []byte {
	return key(notificationStagePrefix+identifier+stagedChangeKeySeparator, path)
}

// enqueueObservedChange stages a change of the current operation, which publishes it when it ends.
func (store *Store) enqueueObservedChange(
	transaction *transaction,
	record integrity.Record,
	compared *comparison,
	detail Detail,
	identifier string,
	deliver bool,
	suspicious []notificationRoute,
) error {
	lookup := stagedChangeKey(identifier, record.Path)

	data, err := get(transaction.batch, lookup)
	if err != nil {
		return err
	}

	var staged stagedChange
	if data != nil {
		staged, err = decodeStagedChange(data)
		if err != nil {
			return err
		}
	} else {
		staged.Path = slices.Clone(record.Path)
		staged.ID = identifier
		staged.Routes = store.notificationRoutes()

		if compared.oldData != nil {
			previous := compared.previous
			staged.Before = &previous
		}
	}

	staged.observe(record, compared.currentData != nil, detail.Actor, detail.Observed)
	staged.Notify, staged.Suspicious = deliver, suspicious
	transaction.put(lookup, staged)

	return transaction.err
}

// Metadata or hash availability can change without a difference in compared
// fields. A pending notification must still describe the last observed version.
func refreshStagedObservation(
	transaction *transaction,
	record integrity.Record,
	compared *comparison,
	identifier string,
) error {
	if bytes.Equal(compared.oldData, compared.currentData) {
		return nil
	}

	lookup := stagedChangeKey(identifier, record.Path)

	data, err := get(transaction.batch, lookup)
	if err != nil || data == nil {
		return err
	}

	staged, err := decodeStagedChange(data)
	if err != nil {
		return err
	}

	staged.observe(record, compared.currentData != nil, staged.Actor, observedAt(record))
	transaction.put(lookup, staged)

	return transaction.err
}

func (staged *stagedChange) observe(record integrity.Record, exists bool, actor string, observed int64) {
	staged.After = nil
	if exists {
		staged.After = &record
	}

	staged.Actor = actor
	staged.Observed = observed
}

// The caller holds store.operation throughout inventory updates and publication.
func (store *Store) withNotificationOperation(
	ctx context.Context,
	identifier string,
	observe func(string) (Result, error),
) (Result, error) {
	result := observationResult(identifier)

	// Changes a crash left staged belong to an earlier operation: they are published first.
	err := store.finishStagedChanges(ctx)
	if err != nil {
		return result, err
	}

	result, err = observe(result.ID)

	return result, errors.Join(err, store.finishStagedChanges(ctx))
}

type stagedChangeEntry struct {
	lookup     []byte
	suspicions []suspect.Finding
	detail     Detail
	change     stagedChange
}

// resolve reduces the staged observations to their net change and inspects the file it leaves. It reads the
// file, so it runs before the batch takes the lock that status and senders wait for.
func (entry *stagedChangeEntry) resolve(policy config.Integrity) error {
	detail, err := entry.change.netChange(policy)
	if err != nil {
		return fault.Wrap("finalize staged change", err)
	}

	entry.detail = detail
	if len(entry.change.Suspicious) > 0 && entry.change.rewritten() {
		entry.suspicions = suspect.File(string(entry.change.Path))
	}

	return nil
}

// rewritten reports a regular file whose content is new or cannot be proved to be the previous one.
func (staged *stagedChange) rewritten() bool {
	before, after := staged.Before, staged.After
	if after == nil || after.Type != integrity.TypeRegular {
		return false
	}

	return before == nil || before.Type != integrity.TypeRegular ||
		after.Hash == "" || after.Hash != before.Hash || after.Algorithm != before.Algorithm
}

// finishStagedChanges publishes bounded batches. Removing a stage record and
// queuing its delivery share a transaction, including during crash recovery.
// Each batch resumes after the previous one instead of skipping its tombstones again.
func (store *Store) finishStagedChanges(ctx context.Context) error {
	lower := []byte(notificationStagePrefix)

	for {
		entries, err := store.readStagedChanges(ctx, lower)
		if err != nil {
			return err
		}

		if len(entries) == 0 {
			return nil
		}

		for index := range entries {
			err = ctx.Err()
			if err != nil {
				return fault.Wrap("inspect staged changes", err)
			}

			err = entries[index].resolve(store.policy)
			if err != nil {
				return err
			}
		}

		err = store.publishStagedChanges(entries)
		if err != nil {
			return err
		}

		lower = append(slices.Clone(entries[len(entries)-1].lookup), 0)
	}
}

func (store *Store) readStagedChanges(ctx context.Context, lower []byte) ([]stagedChangeEntry, error) {
	options := &pebble.IterOptions{}
	options.LowerBound, options.UpperBound = lower, upper(notificationStagePrefix)

	entries, size := make([]stagedChangeEntry, 0, transactionBatchSize), 0
	err := store.iterateRange(ctx, notificationStagePrefix, options, func(path, data []byte) error {
		if len(entries) == transactionBatchSize || size >= transactionBatchBytes {
			return errStop
		}

		staged, err := decodeStagedChange(data)
		if err != nil {
			return err
		}

		entries = append(entries, stagedChangeEntry{
			lookup: key(notificationStagePrefix, path), change: staged, detail: Detail{}, suspicions: nil,
		})
		size += len(data)

		return nil
	})

	return entries, withoutStop(err)
}

func (store *Store) publishStagedChanges(entries []stagedChangeEntry) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	return store.commitBatch(func(transaction *transaction) error {
		for _, entry := range entries {
			change, detail := &entry.change, entry.detail
			if change.Notify && detail.Kind != "" && !store.knownFileChange(change, detail.Kind) {
				store.enqueueRoutes(transaction, config.NotificationChange, change.ID, detail, change.Routes)
			}

			if detail.Kind != "" && len(entry.suspicions) > 0 {
				detail.Suspicions = entry.suspicions
				store.enqueueRoutes(transaction, config.NotificationSuspicious, change.ID, detail, change.Suspicious)
			}

			transaction.remove(entry.lookup)
		}

		return nil
	})
}

func (store *Store) knownFileChange(staged *stagedChange, kind string) bool {
	var record *integrity.Record

	switch kind {
	case changeAdded:
		record = staged.After
	case changeDeleted:
		record = staged.Before
	default:
		// Evaluate the final operation: replacing an existing file must still report its changes.
		return false
	}

	return record != nil && record.Type == integrity.TypeRegular && record.Algorithm == config.HashSHA256 &&
		store.ignoreKnown.Match(string(staged.Path), record.Hash, record.Mode&filter.KnownFileModeMask)
}

func (staged *stagedChange) netChange(policy config.Integrity) (Detail, error) {
	previous := integrity.Record{Path: staged.Path}

	current := integrity.Record{Path: staged.Path}
	if staged.Before != nil {
		previous = *staged.Before
	}

	if staged.After != nil {
		current = *staged.After
	}

	fields := verifiedFields(
		previous,
		differences(previous, current, staged.Before != nil, staged.After != nil, policy),
	)

	if len(fields) == 0 && !hasUnverifiedContent(previous, current) {
		return Detail{}, nil
	}

	return newDetail(previous, current, fields, staged.Actor, staged.Observed)
}

// Keep evidence when the observed versions' content cannot be compared. Identical observations do not
// introduce new uncertainty.
func hasUnverifiedContent(previous, current integrity.Record) bool {
	return previous.Type == integrity.TypeRegular && current.Type == integrity.TypeRegular &&
		(previous.Hash == "" || current.Hash == "") && !sameObservation(previous, current)
}
