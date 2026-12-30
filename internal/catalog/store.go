// Package catalog persists current observations and pending deliveries.
package catalog

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cockroachdb/pebble/v2"
	"github.com/cockroachdb/pebble/v2/sstable"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/filter"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/reportclock"
	"github.com/inode64/fsledger/internal/resource"
)

const (
	catalogFormat           = "fsledger-pebble-protobuf-snappy-1"
	currentPrefix           = "e/"
	seenPrefix              = "s/"
	hashPrefix              = "h/"
	intentPrefix            = "i/"
	outboxPrefix            = "o/"
	duePrefix               = "d/"
	notificationStagePrefix = "n/"
	stateKey                = "meta/state"
	formatKey               = "meta/format"
	sharedCacheBytes        = 32 << 20
	memtableBudget          = 32 << 20
	minMemtableBytes        = 512 << 10
	// Pebble charges a store's memtables to its cache: the mutable one and the arena kept for recycling.
	memtablesPerStore = 2
	maximumByte       = 0xff
)

// A process-wide cache bounds block memory across independently locked repositories.
//
// Pebble reserves every store's memtables out of the cache it is given. With a fixed capacity a few dozen
// stores reserve all of it, no block stays cached and each lookup reloads and decompresses its blocks.
// The capacity therefore adds a memtable allowance per expected store, which leaves sharedCacheBytes
// for blocks however many repositories the daemon serves.
//
// The expected stores share memtableBudget. Each scan batch writes records, their scan markers and the
// state under distant prefixes, so every flush of a small memtable spans most of the key space and its
// compaction rewrites most of the level below: with a 512 KiB memtable an initial inventory of a million
// files wrote 50 times the catalog's size. A process with few catalogs, such as a dedupe daemon or the
// CLI, gives each a larger one instead.
type sharedCache struct {
	cache    *pebble.Cache
	users    int
	expected int
	memtable uint64
	mutex    sync.Mutex
}

//nolint:gochecknoglobals // Shared ownership is protected by the mutex and released after the last store closes.
var caches sharedCache

// ExpectStores declares how many catalogs this process keeps open together. It sizes the next shared
// cache and the memtables of the stores that open with it, so the daemon calls it before opening its
// repositories.
func ExpectStores(count int) { caches.expect(count) }

func (shared *sharedCache) expect(count int) {
	shared.mutex.Lock()
	defer shared.mutex.Unlock()

	shared.expected = count
}

// acquire returns the shared cache and the memtable size of the store that opens with it.
func (shared *sharedCache) acquire() (*pebble.Cache, uint64) {
	shared.mutex.Lock()
	defer shared.mutex.Unlock()

	if shared.cache == nil {
		stores := int64(max(shared.expected, 1))
		memtable := max(memtableBudget/(memtablesPerStore*stores), minMemtableBytes)
		shared.memtable = uint64(memtable)
		shared.cache = pebble.NewCache(sharedCacheBytes + stores*memtablesPerStore*memtable)
	}

	shared.users++

	return shared.cache, shared.memtable
}

func (shared *sharedCache) release() {
	shared.mutex.Lock()
	defer shared.mutex.Unlock()

	shared.users--
	if shared.users == 0 {
		shared.cache.Unref()
		shared.cache = nil
	}
}

// Store serializes writes per repository; scans share a separate operation lock.
// Its integrity settings are fixed at Open; a change requires closing and reopening the store.
type Store struct {
	reportCalendar *reportclock.Schedule
	now            func() time.Time
	ignore         *filter.Matcher
	ignoreSuspect  *filter.Matcher
	ignoreKnown    *filter.KnownFiles
	copiedHashes   integrity.HashSource
	database       *pebble.DB
	versions       map[string]string
	windows        map[windowKey]notificationWindow
	reportHead     string
	Repository     string
	Host           string
	policy         config.Integrity
	reports        config.Reports
	Notifications  config.Notifications
	state          diskState
	mutex          sync.Mutex
	operation      sync.Mutex
	scanActive     bool
}

// Stats describes live state, never cumulative change history. ExhaustedNotifications counts the pending
// notifications that stopped retrying, and RejectedNotifications those whose last attempt ended with the mail
// server refusing a recipient for good.
type Stats struct {
	DeferredPaths          int64 `json:"deferred_paths"`
	DeferredSince          int64 `json:"deferred_since"`
	Entries                int64 `json:"entries"`
	NotificationOverflow   int64 `json:"notification_overflow"`
	PendingNotifications   int64 `json:"pending_notifications"`
	ExhaustedNotifications int64 `json:"exhausted_notifications,omitzero"`
	RejectedNotifications  int64 `json:"rejected_notifications,omitzero"`
	LastFullScan           int64 `json:"last_full_scan"`
}

type diskState struct {
	// Mounts are the mount points recorded for the sources; see RememberMounts. One that is not valid UTF-8 is
	// quoted, because JSON would replace its bytes; no other starts with a quote.
	Mounts []string `json:"mounts,omitempty"`
	// Announced are the reasons of the error notices that no recovery has answered yet; see Announce.
	Announced              [][]byte    `json:"announced,omitempty"`
	Reports                reportState `json:"reports"`
	Stats                  Stats       `json:"stats"`
	Generation             uint64      `json:"generation"`
	NextDelivery           int64       `json:"next_delivery"`
	InitialSnapshotPending bool        `json:"initial_snapshot_pending,omitempty"`
}

// Open opens the current directory format.
func Open(
	ctx context.Context,
	path, repository, host string,
	policy config.Integrity,
	notifications config.Notifications,
) (*Store, error) {
	ignore, identityErr := filter.Compile(notifications.Ignore)
	ignoreSuspect, suspectErr := filter.Compile(notifications.Suspicious.Ignore)
	ignoreKnown, contentErr := filter.CompileKnownFiles(notifications.IgnoreKnownFiles)

	err := errors.Join(identityErr, suspectErr, contentErr)
	if err != nil {
		return nil, err
	}

	operationErr1 := ctx.Err()
	if operationErr1 != nil {
		return nil, fault.Wrap("open catalog", operationErr1)
	}

	operationErr2 := checkDirectory(path)
	if operationErr2 != nil {
		return nil, operationErr2
	}

	options := &pebble.Options{}
	options.Logger = engineLogger{repository: repository}
	options.EnsureDefaults()
	options.Cache, options.MemTableSize = caches.acquire()

	options.CompactionConcurrencyRange = func() (int, int) { return 1, 1 }
	for index := range options.Levels {
		options.Levels[index].Compression = func() *sstable.CompressionProfile { return sstable.SnappyCompression }
	}

	database, err := pebble.Open(path, options)
	if err != nil {
		caches.release()

		return nil, fault.Wrap("open Pebble catalog", err)
	}

	store := &Store{
		now:    time.Now,
		ignore: ignore, ignoreSuspect: ignoreSuspect, ignoreKnown: ignoreKnown,
		windows:       make(map[windowKey]notificationWindow),
		database:      database,
		Repository:    repository,
		Host:          host,
		policy:        policy,
		Notifications: notifications,
	}

	err = store.initialize()
	if err != nil {
		resource.Close(store)

		return nil, err
	}

	return store, nil
}

func checkDirectory(path string) error {
	err := config.CheckDirectory("catalog", path)
	if err != nil {
		return err
	}
	// #nosec G703 -- CheckDirectory rejects a catalog path through a symlink or a non-directory.
	return fault.Wrap("create catalog directory", os.MkdirAll(path, 0o700))
}

// BindDestinations freezes routing identity when a delivery is enqueued.
func (store *Store) BindDestinations(notifiers map[string]config.Notifier) {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	store.versions = make(map[string]string, len(notifiers))
	for name, notifier := range notifiers {
		store.versions[name] = config.NotifierVersion(notifier)
	}
}

// Close releases the database and its shared cache reference after users have stopped.
func (store *Store) Close() error {
	err := store.database.Close()

	caches.release()

	return fault.Wrap("close catalog", err)
}

// Stats returns persisted counters without scanning the inventory.
func (store *Store) Stats(ctx context.Context) (Stats, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	return store.state.Stats, fault.Wrap("catalog status", ctx.Err())
}

// RememberMounts records the mount points that hold or lie inside the sources, kept across restarts: while
// one is not mounted the repository waits, since its tree would read as deleted.
func (store *Store) RememberMounts(ctx context.Context, mounts []string) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	recorded := slices.Clone(mounts)
	for index, point := range recorded {
		if !utf8.ValidString(point) {
			recorded[index] = strconv.Quote(point)
		}
	}

	if slices.Equal(store.state.Mounts, recorded) {
		return nil
	}

	err := ctx.Err()
	if err != nil {
		return fault.Wrap("record mount points", err)
	}

	return store.commitBatch(func(transaction *transaction) error {
		transaction.state.Mounts = recorded

		return nil
	})
}

// Mounts returns the recorded mount points, those of the previous process after a restart.
func (store *Store) Mounts() []string {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	mounts := slices.Clone(store.state.Mounts)
	for index, point := range mounts {
		unquoted, err := strconv.Unquote(point)
		if err == nil {
			mounts[index] = unquoted
		}
	}

	return mounts
}

// BindCopiedHashes is called by the owner before inventory operations begin.
func (store *Store) BindCopiedHashes(source integrity.HashSource) { store.copiedHashes = source }

func (store *Store) initialize() error {
	format, err := get(store.database, []byte(formatKey))
	if err != nil {
		return err
	}

	err = store.loadState(format)
	if err != nil {
		return err
	}

	if format != nil {
		return nil
	}

	return store.commitBatch(func(transaction *transaction) error {
		transaction.set([]byte(formatKey), []byte(catalogFormat))

		return nil
	})
}

func changeID() string                      { return rand.Text() }
func key(prefix string, path []byte) []byte { return append([]byte(prefix), path...) }
func upper(prefix string) []byte {
	result := append([]byte(nil), prefix...)
	for index := len(result) - 1; index >= 0; index-- {
		if result[index] == maximumByte {
			continue
		}

		result[index]++

		return result[:index+1]
	}

	return nil
}

func encode(value any) ([]byte, error) {
	data, err := json.Marshal(value)

	return data, fault.Wrap("encode catalog value", err)
}

// decode reads a stored value into target; operation names it in the error.
func decode(data []byte, target any, operation string) error {
	return fault.Wrap(operation, json.Unmarshal(data, target))
}

type reader interface {
	Get(lookup []byte) ([]byte, io.Closer, error)
}

func get(source reader, lookup []byte) ([]byte, error) {
	data, closer, err := source.Get(lookup)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, nil
	}

	if err != nil {
		return nil, fault.Wrap("read catalog value", err)
	}

	copied := append([]byte{}, data...)

	return copied, fault.Wrap("release catalog value", closer.Close())
}

func readRecord(source reader, path []byte) (integrity.Record, []byte, error) {
	data, err := get(source, key(currentPrefix, path))
	if err != nil || data == nil {
		return integrity.Record{}, data, err
	}

	record, err := unpack(data, path)

	return record, data, err
}

type transaction struct {
	notifications map[notificationKey]notificationBatch
	// windows stages debounce state. It is published only after the batch commits, so a failure
	// cannot postpone later deliveries behind a notification that was never stored.
	windows map[windowKey]notificationWindow
	err     error
	store   *Store
	batch   *pebble.Batch
	state   diskState
}

func (store *Store) begin() *transaction {
	return &transaction{
		notifications: nil,
		windows:       nil,
		store:         store,
		batch:         store.database.NewIndexedBatch(),
		state:         store.state,
		err:           nil,
	}
}

// commitBatch runs change against a new batch and closes that batch either way.
// Nil commits the batch; any other error leaves the catalog as it was.
func (store *Store) commitBatch(change func(*transaction) error) error {
	transaction := store.begin()
	defer resource.Close(transaction.batch)

	err := change(transaction)
	if err != nil {
		return err
	}

	return transaction.commit()
}

func (transaction *transaction) set(lookup, value []byte) {
	if transaction.err == nil {
		transaction.err = transaction.batch.Set(lookup, value, nil)
	}
}

func (transaction *transaction) remove(lookup []byte) {
	if transaction.err == nil {
		transaction.err = transaction.batch.Delete(lookup, nil)
	}
}

func (transaction *transaction) clear(prefix string) {
	if transaction.err == nil {
		transaction.err = transaction.batch.DeleteRange([]byte(prefix), upper(prefix), nil)
	}
}

func (transaction *transaction) put(lookup []byte, value any) {
	data, err := encode(value)
	if err != nil {
		transaction.err = err

		return
	}

	transaction.set(lookup, data)
}

func (transaction *transaction) commit() error {
	transaction.flushNotifications()
	transaction.put([]byte(stateKey), transaction.state)

	if transaction.err != nil {
		return fault.Wrap("prepare catalog transaction", transaction.err)
	}

	err := transaction.batch.Commit(pebble.Sync)
	if err != nil {
		return fault.Wrap("commit catalog transaction", err)
	}

	transaction.store.state = transaction.state
	if transaction.windows != nil {
		transaction.store.windows = transaction.windows
	}

	return nil
}

func (store *Store) iterate(ctx context.Context, prefix string, visit func([]byte, []byte) error) error {
	options := &pebble.IterOptions{}
	options.LowerBound, options.UpperBound = []byte(prefix), upper(prefix)

	return store.iterateRange(ctx, prefix, options, visit)
}

func (store *Store) iterateRange(
	ctx context.Context, prefix string, options *pebble.IterOptions, visit func([]byte, []byte) error,
) error {
	iterator, err := store.database.NewIter(options)
	if err != nil {
		return fault.Wrap("iterate catalog", err)
	}
	defer resource.Close(iterator)

	for iterator.First(); iterator.Valid(); iterator.Next() {
		err = ctx.Err()
		if err != nil {
			return fault.Wrap("iterate catalog", err)
		}

		err = visit(iterator.Key()[len(prefix):], iterator.Value())
		if err != nil {
			return err
		}
	}

	return fault.Wrap("iterate catalog", iterator.Error())
}

func (store *Store) loadState(format []byte) error {
	if format == nil {
		return store.checkEmpty()
	}

	if string(format) != catalogFormat {
		return fault.New("unsupported catalog format")
	}

	data, err := get(store.database, []byte(stateKey))
	if err != nil {
		return err
	}

	err = json.Unmarshal(data, &store.state)

	return fault.Wrap("decode catalog state", err)
}

func (store *Store) checkEmpty() error {
	iterator, err := store.database.NewIter(nil)
	if err != nil {
		return fault.Wrap("inspect catalog", err)
	}
	defer resource.Close(iterator)

	if iterator.First() {
		return fault.New("unversioned nonempty catalog")
	}

	return fault.Wrap("inspect catalog", iterator.Error())
}
