package catalog

import (
	"context"
	"encoding/binary"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cockroachdb/pebble/v2"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/suspect"
)

// FieldChange carries printable values; binary metadata uses JSON/base64 encoding.
type FieldChange struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// Detail is self-contained evidence for one path. BackdatedBy is integrity.Record.Backdated of the
// version that exists, the deleted one for a deletion, so templates flag any change of a backdated file.
// Only suspicious events carry Suspicions.
type Detail struct {
	ChangeID    string            `json:"change_id,omitempty"`
	Kind        string            `json:"kind"`
	Actor       string            `json:"actor"`
	Path        []byte            `json:"path"`
	Fields      []FieldChange     `json:"fields"`
	Suspicions  []suspect.Finding `json:"suspicions,omitempty"`
	Observed    int64             `json:"observed"`
	BackdatedBy time.Duration     `json:"backdated_by,omitempty"`
}

// Message never contains source file contents or transport credentials.
type Message struct {
	Report     *ReportInfo `json:"report,omitempty"`
	Repository string      `json:"repository"`
	Host       string      `json:"host"`
	Hostname   string      `json:"hostname,omitempty"`
	Event      string      `json:"event"`
	ChangeID   string      `json:"change_id"`
	Reason     string      `json:"reason,omitempty"`
	Details    []Detail    `json:"details,omitempty"`
	Count      int         `json:"count"`
}

// Paths lists the path of every detail, byte for byte as recorded.
func (message Message) Paths() []string {
	paths := make([]string, len(message.Details))
	for index := range message.Details {
		paths[index] = string(message.Details[index].Path)
	}

	return paths
}

// Added counts added paths, derived from Details.
func (message Message) Added() int { return message.countKind(changeAdded) }

// Modified counts modified paths.
func (message Message) Modified() int { return message.countKind(changeModified) }

// Deleted counts deleted paths.
func (message Message) Deleted() int { return message.countKind(changeDeleted) }

func (message Message) countKind(kind string) int {
	count := 0

	for _, detail := range message.Details {
		if detail.Kind == kind {
			count++
		}
	}

	return count
}

// Progress is the prefix of one rendered transport message that its destination already accepted.
// Fingerprint identifies that exact rendering, so a retry resumes only while it renders the same text.
type Progress struct {
	Fingerprint string `json:"fingerprint"`
	Sent        int    `json:"sent"`
}

// Delivery tracks one destination independently; acknowledgements remove it permanently.
// Exhausted marks a delivery that stopped retrying; it stays queued, outside the due index. Rejected marks one
// whose last attempt met a recipient refused for good.
type Delivery struct {
	Destination string   `json:"destination"`
	Version     string   `json:"version"`
	LastError   string   `json:"last_error,omitempty"`
	Progress    Progress `json:"progress,omitzero"`
	Message     Message  `json:"message"`
	ID          int64    `json:"id"`
	Attempts    int      `json:"attempts"`
	NextAttempt int64    `json:"next_attempt"`
	Exhausted   bool     `json:"exhausted,omitzero"`
	Rejected    bool     `json:"rejected,omitzero"`
}

// MaxDeliveryAttempts failed attempts stop the automatic retries of one delivery. The sender's backoff
// doubles from two seconds to about 68 minutes, so they span about a day. The delivery keeps its evidence
// until a daemon restart retries it or outbox clear discards it.
const MaxDeliveryAttempts = 32

// MaxDeliveryDelay is the longest delay before another attempt that a destination may ask for.
const MaxDeliveryDelay = 24 * time.Hour

// windowKey keeps the windows of one destination apart, so that ordinary changes never hold a suspicion back.
type windowKey struct{ destination, event string }

// notificationWindow is the open window of one destination and event. Delivery IDs only grow, so first tells
// the deliveries that joined this window from older ones still queued, such as a deferred earlier window.
type notificationWindow struct {
	due      time.Time
	last     time.Time
	opened   time.Time
	duration time.Duration
	first    int64
}

const (
	numberBytes        = 8
	windowGrowthFactor = 2
)

//nolint:gosec // Signed timestamps and positive sequence IDs preserve their bits in internal big-endian keys.
func numberKey(prefix string, value int64) []byte {
	return binary.BigEndian.AppendUint64([]byte(prefix), uint64(value))
}

// readDelivery reads a queued delivery; found is false once it left the outbox.
func (store *Store) readDelivery(identifier int64) (Delivery, bool, error) {
	data, err := get(store.database, numberKey(outboxPrefix, identifier))
	if err != nil || data == nil {
		return Delivery{}, false, err
	}

	delivery, err := decodeDelivery(data)

	return delivery, err == nil, err
}

// storedDelivery adds the bytes of a reason that is not valid UTF-8, which JSON would replace.
type storedDelivery struct {
	*Delivery

	RawReason []byte `json:"raw_reason,omitempty"`
}

func decodeDelivery(data []byte) (Delivery, error) {
	var delivery Delivery

	stored := storedDelivery{Delivery: &delivery, RawReason: nil}

	err := decode(data, &stored, "decode delivery")
	if len(stored.RawReason) != 0 {
		delivery.Message.Reason = string(stored.RawReason)
	}

	return delivery, err
}

func (transaction *transaction) putDelivery(delivery Delivery) {
	stored := storedDelivery{Delivery: &delivery, RawReason: nil}
	if !utf8.ValidString(delivery.Message.Reason) {
		stored.RawReason = []byte(delivery.Message.Reason)
	}

	transaction.put(numberKey(outboxPrefix, delivery.ID), stored)
}

// keyNumber decodes the number numberKey appended after a prefix.
//
//nolint:gosec // The bits are the signed value numberKey encoded.
func keyNumber(suffix []byte) int64 { return int64(binary.BigEndian.Uint64(suffix)) }

//nolint:gosec // Delivery IDs are allocated as positive signed counters.
func deliveryDue(delivery Delivery) []byte {
	return binary.BigEndian.AppendUint64(numberKey(duePrefix, delivery.NextAttempt), uint64(delivery.ID))
}

// enqueueTo persists message for one destination; its callers have already dropped events that are not
// enabled.
func (transaction *transaction) enqueueTo(message Message, route notificationRoute) {
	// enqueueDelivery allocates the next identifier to this message.
	due := transaction.notificationDue(route.Destination, message.Event, transaction.state.NextDelivery+1)
	transaction.enqueueDelivery(message, route.Destination, route.Version, due)
}

func (store *Store) notificationMessage(event, identifier, reason string, details []Detail) Message {
	// The kernel hostname is evidence of where the change was queued; it must never block delivery.
	hostname, err := os.Hostname()
	if err != nil {
		hostname = ""
	}

	return Message{
		Report:     nil,
		Repository: store.Repository,
		Host:       store.Host,
		Hostname:   hostname,
		Event:      event,
		ChangeID:   identifier,
		Reason:     reason,
		Count:      len(details),
		Details:    details,
	}
}

// enqueueDelivery owns the durable routing record, due index and backlog counters.
// Callers choose the delivery time and freeze the destination version beforehand.
func (transaction *transaction) enqueueDelivery(message Message, destination, version string, due time.Time) {
	store := transaction.store
	// A soft watermark reports backlog without silently destroying the sole event evidence.
	if transaction.state.Stats.PendingNotifications >= int64(store.Notifications.MaxPending) {
		transaction.state.Stats.NotificationOverflow++
		if transaction.state.Stats.PendingNotifications == int64(store.Notifications.MaxPending) {
			slog.Warn("notification backlog exceeds configured watermark", "repository", store.Repository)
		}
	}

	transaction.state.NextDelivery++
	delivery := Delivery{
		Destination: destination, Version: version, Message: message, Progress: Progress{},
		ID: transaction.state.NextDelivery, NextAttempt: due.UnixNano(), LastError: "", Attempts: 0,
		Exhausted: false, Rejected: false,
	}
	transaction.putDelivery(delivery)
	transaction.set(deliveryDue(delivery), nil)
	transaction.state.Stats.PendingNotifications++
}

// notificationDue schedules a message whose delivery will receive the identifier next.
func (transaction *transaction) notificationDue(destination, event string, next int64) time.Time {
	store := transaction.store

	now, base := store.now(), store.Notifications.BatchWindow
	if base <= 0 {
		return now
	}

	if !digestible(event) {
		return now.Add(base)
	}

	// Validation keeps max_batch_window at or above batch_window and debounce.
	maximum := store.Notifications.MaxBatchWindow

	key := windowKey{destination: destination, event: event}

	window, exists := transaction.openWindow(key)
	switch {
	case !exists || now.Sub(window.last) > maximum:
		window = notificationWindow{due: now.Add(base), last: now, opened: now, duration: base, first: next}
	case now.Before(window.due):
		window.last = now
	default:
		window.duration = min(windowGrowthFactor*window.duration, maximum)
		window.due = now.Add(window.duration)
		window.last = now
		window.opened, window.first = now, next
	}

	// Every change holds the open window until debounce passes without another one, but never beyond
	// max_batch_window after its first notice. Due moves the deliveries queued earlier in the window.
	if debounce := store.Notifications.Debounce; debounce > 0 && event == config.NotificationChange {
		quiet := now.Add(debounce)
		if limit := window.opened.Add(maximum); quiet.After(limit) {
			quiet = limit
		}

		if quiet.After(window.due) {
			window.due = quiet
		}
	}

	transaction.stageWindow(key, window)

	return window.due
}

func (transaction *transaction) openWindow(key windowKey) (notificationWindow, bool) {
	if transaction.windows != nil {
		window, exists := transaction.windows[key]

		return window, exists
	}

	window, exists := transaction.store.windows[key]

	return window, exists
}

func (transaction *transaction) stageWindow(key windowKey, window notificationWindow) {
	if transaction.windows == nil {
		transaction.windows = maps.Clone(transaction.store.windows)
		if transaction.windows == nil {
			transaction.windows = make(map[windowKey]notificationWindow)
		}
	}

	transaction.windows[key] = window
}

// debounced returns the later time when the open window that delivery joined is now due. Only change
// deliveries never attempted move: a retried or partly sent digest keeps its own schedule.
func (store *Store) debounced(delivery Delivery, now time.Time) (time.Time, bool) {
	if store.Notifications.Debounce <= 0 || delivery.Message.Event != config.NotificationChange ||
		delivery.Attempts > 0 || delivery.Progress.Fingerprint != "" {
		return time.Time{}, false
	}

	window, exists := store.windows[windowKey{delivery.Destination, delivery.Message.Event}]
	if !exists || delivery.ID < window.first || !window.due.After(now) ||
		window.due.UnixNano() <= delivery.NextAttempt {
		return time.Time{}, false
	}

	return window.due, true
}

// Announce queues an operational event in a durable transaction. The reasons name the warnings behind an
// error, or what a recovery recovered from; without them the message carries no evidence at all. Those of an error
// are kept until its recovery, even when neither is subscribed to: the owner asks for them after a restart.
func (store *Store) Announce(ctx context.Context, event string, reasons ...string) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	err := ctx.Err()
	if err != nil {
		return fault.Wrap("announce", err)
	}

	return store.commitBatch(func(transaction *transaction) error {
		state := &transaction.state
		state.Announced = slices.DeleteFunc(slices.Clone(state.Announced), func(announced []byte) bool {
			return slices.Contains(reasons, string(announced))
		})

		if event == config.NotificationError {
			for _, reason := range reasons {
				state.Announced = append(state.Announced, []byte(reason))
			}
		}

		if !store.notifies(event) {
			return nil
		}

		message := store.notificationMessage(event, changeID(), strings.Join(reasons, "; "), nil)
		for _, route := range store.notificationRoutes() {
			transaction.enqueueTo(message, route)
		}

		return nil
	})
}

// AnnouncedErrors returns the reasons of the error notices that no recovery has answered yet.
func (store *Store) AnnouncedErrors() []string {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	reasons := make([]string, 0, len(store.state.Announced))
	for _, reason := range store.state.Announced {
		reasons = append(reasons, string(reason))
	}

	return reasons
}

// Due selects up to 1024 due messages, fewer when they are large, then completes any partly delivered digest
// crossing that boundary.
func (store *Store) Due(ctx context.Context) ([]Delivery, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	const (
		limit = 1024
		// About a page of full messages of several paths: one with a single path can take far more than those.
		limitBytes = limit * notificationBatchBytes
	)

	now := store.now()
	deliveries, size := make([]Delivery, 0), 0

	var postponed []postponement

	err := store.iterateDue(ctx, now, func(suffix, _ []byte) error {
		if len(suffix) != 2*numberBytes {
			return fault.New("invalid delivery schedule key")
		}

		// Postponed deliveries are decoded and rewritten too: they count toward the same bounds.
		if len(deliveries)+len(postponed) == limit || size >= limitBytes {
			return errStop
		}

		data, err := get(store.database, append([]byte(outboxPrefix), suffix[numberBytes:]...))
		if err != nil {
			return err
		}

		size += len(data)

		delivery, err := decodeDelivery(data)
		if err != nil {
			return err
		}

		if due, later := store.debounced(delivery, now); later {
			postponed = append(postponed, postponement{delivery: delivery, due: due})

			return nil
		}

		deliveries = append(deliveries, delivery)

		return nil
	})

	err = withoutStop(err)
	if err != nil {
		return nil, err
	}

	err = store.postpone(postponed)
	if err != nil {
		return nil, err
	}

	return store.resumeDigests(ctx, deliveries)
}

// iterateDue visits the schedule up to now, and then what lies beyond every delay: only a clock that was ahead put it
// there, and it would wait for that date.
func (store *Store) iterateDue(ctx context.Context, now time.Time, visit func([]byte, []byte) error) error {
	options := &pebble.IterOptions{}
	options.LowerBound, options.UpperBound = []byte(duePrefix), numberKey(duePrefix, now.UnixNano()+1)

	err := store.iterateRange(ctx, duePrefix, options, visit)
	if err != nil {
		return err
	}

	latest := now.Add(MaxDeliveryDelay + store.Notifications.MaxBatchWindow)
	options.LowerBound, options.UpperBound = numberKey(duePrefix, latest.UnixNano()+1), upper(duePrefix)

	return store.iterateRange(ctx, duePrefix, options, visit)
}

type postponement struct {
	due      time.Time
	delivery Delivery
}

// postpone moves deliveries to the later due time of their open window without counting an attempt.
// The caller holds store.mutex.
func (store *Store) postpone(postponed []postponement) error {
	if len(postponed) == 0 {
		return nil
	}

	return store.commitBatch(func(transaction *transaction) error {
		for _, item := range postponed {
			delivery := item.delivery
			transaction.remove(deliveryDue(delivery))
			delivery.NextAttempt = item.due.UnixNano()
			transaction.putDelivery(delivery)
			transaction.set(deliveryDue(delivery), nil)
		}

		return nil
	})
}

// DeliveredMany acknowledges every delivery in one durable transaction.
func (store *Store) DeliveredMany(ctx context.Context, identifiers []int64) error {
	_, err := store.updateDeliveries(ctx, identifiers, 0, attempt{})

	return err
}

// RetryMany records a shared retry schedule while preserving per-delivery attempts. It returns how many
// deliveries reached MaxDeliveryAttempts with this failure and stopped retrying.
func (store *Store) RetryMany(
	ctx context.Context, identifiers []int64, delay time.Duration, reason string,
) (int, error) {
	return store.updateDeliveries(
		ctx, identifiers, max(delay, time.Millisecond), attempt{reason: reason, failed: true, rejected: false},
	)
}

// RejectMany is RetryMany for a failure that no retry repairs, a recipient refused for good. The retries go on,
// because the address may be created, but Stats counts these deliveries from the first failure.
func (store *Store) RejectMany(
	ctx context.Context, identifiers []int64, delay time.Duration, reason string,
) (int, error) {
	return store.updateDeliveries(
		ctx, identifiers, max(delay, time.Millisecond), attempt{reason: reason, failed: true, rejected: true},
	)
}

// DeferMany schedules a shared local transport slot without failed attempts.
func (store *Store) DeferMany(ctx context.Context, identifiers []int64, delay time.Duration) error {
	_, err := store.updateDeliveries(ctx, identifiers, max(delay, time.Millisecond), attempt{})

	return err
}

// RetryExhausted gives every delivery that stopped retrying a new retry cycle, due now, while its frozen
// destination is still configured unchanged. The daemon calls it at start, so a restart after repairing a
// relay, credentials or a template sends them. Deliveries frozen for a removed or changed destination stay
// exhausted: they are never redirected.
func (store *Store) RetryExhausted(ctx context.Context) (int, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	var deliveries []Delivery

	kept := int64(0)

	err := store.iterate(ctx, outboxPrefix, func(_, data []byte) error {
		delivery, err := decodeDelivery(data)
		if err != nil {
			return err
		}

		if !delivery.Exhausted {
			return nil
		}

		version, configured := store.versions[delivery.Destination]
		if configured && delivery.Version == version {
			deliveries = append(deliveries, delivery)
		} else {
			kept++
		}

		return nil
	})
	if err != nil {
		return 0, err
	}

	if len(deliveries) == 0 {
		return 0, nil
	}

	err = store.commitBatch(func(transaction *transaction) error {
		now := store.now()

		for _, delivery := range deliveries {
			delivery.Exhausted, delivery.Attempts, delivery.NextAttempt = false, 0, now.UnixNano()
			transaction.putDelivery(delivery)
			transaction.set(deliveryDue(delivery), nil)
		}

		transaction.state.Stats.ExhaustedNotifications = kept

		return nil
	})
	if err != nil {
		return 0, err
	}

	return len(deliveries), nil
}

// ProgressMany records, in one durable transaction, the prefix of a multipart message accepted for every
// delivery it represents. Schedule, attempts and last error are unchanged, so a retry after a failure,
// restart or crash resumes after that prefix instead of posting it again.
func (store *Store) ProgressMany(ctx context.Context, identifiers []int64, progress Progress) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	err := ctx.Err()
	if err != nil {
		return fault.Wrap("record delivery progress", err)
	}

	return store.commitBatch(func(transaction *transaction) error {
		for _, identifier := range identifiers {
			delivery, found, err := store.readDelivery(identifier)
			if err != nil {
				return err
			}

			if !found {
				continue
			}

			delivery.Progress = progress
			transaction.putDelivery(delivery)
		}

		return nil
	})
}

// attempt describes how a transport attempt failed; its zero value stands for an update without one.
type attempt struct {
	reason           string
	failed, rejected bool
}

// updateDeliveries validates and updates the complete delivery set in one Pebble transaction.
func (store *Store) updateDeliveries(
	ctx context.Context,
	identifiers []int64,
	delay time.Duration,
	outcome attempt,
) (int, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	operationErr1 := ctx.Err()
	if operationErr1 != nil {
		return 0, fault.Wrap("update delivery", operationErr1)
	}

	exhausted := 0

	err := store.commitBatch(func(transaction *transaction) error {
		count, stageErr := store.stageDeliveryUpdates(transaction, identifiers, delay, outcome)
		if stageErr != nil {
			return stageErr
		}

		exhausted = count

		return nil
	})
	if err != nil {
		return 0, err
	}

	return exhausted, nil
}

func (store *Store) stageDeliveryUpdates(
	transaction *transaction, identifiers []int64, delay time.Duration, outcome attempt,
) (int, error) {
	now := store.now()
	seen := make(map[int64]bool, len(identifiers))
	exhausted := 0

	for _, identifier := range identifiers {
		if seen[identifier] {
			return 0, fault.New("duplicate delivery identifier")
		}

		seen[identifier] = true

		delivery, found, err := store.readDelivery(identifier)
		if err != nil {
			return 0, err
		}

		if !found {
			continue
		}

		transaction.remove(deliveryDue(delivery))

		if delay == 0 {
			transaction.acknowledge(delivery, now)

			continue
		}

		if transaction.reschedule(delivery, now.Add(delay), outcome) {
			exhausted++
		}
	}

	return exhausted, nil
}

// reschedule records a failed attempt or a local deferral. The failure that reaches MaxDeliveryAttempts
// stops the retries and returns true: the delivery stays queued and counted, outside the due index, so it
// delays neither later deliveries nor their transport slots.
func (transaction *transaction) reschedule(delivery Delivery, due time.Time, outcome attempt) bool {
	if delivery.Exhausted {
		// Only a restart, an acknowledgement or outbox clear changes a delivery that stopped retrying.
		return false
	}

	if outcome.failed {
		delivery.Attempts++
		delivery.LastError = outcome.reason

		if delivery.Rejected {
			transaction.state.Stats.RejectedNotifications--
		}

		if outcome.rejected {
			transaction.state.Stats.RejectedNotifications++
		}

		delivery.Rejected = outcome.rejected
	}

	if outcome.failed && delivery.Attempts >= MaxDeliveryAttempts {
		delivery.Exhausted = true
		transaction.putDelivery(delivery)
		transaction.state.Stats.ExhaustedNotifications++

		return true
	}

	delivery.NextAttempt = due.UnixNano()
	transaction.putDelivery(delivery)
	transaction.set(deliveryDue(delivery), nil)

	return false
}

// DiscardPending drops every queued delivery, due, delayed or exhausted, in one durable transaction. Summary
// evidence held for a discarded report is released as if it had been sent, but no report is recorded
// as delivered. Recorded changes are untouched.
func (store *Store) DiscardPending(ctx context.Context) (int, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()

	// Removals join the batch while iterating: only their keys are held, never every queued message.
	count := 0

	err := store.commitBatch(func(transaction *transaction) error {
		return store.iterate(ctx, outboxPrefix, func(_, data []byte) error {
			delivery, err := decodeDelivery(data)
			if err != nil {
				return err
			}

			count++

			transaction.remove(deliveryDue(delivery))
			transaction.dequeue(delivery)

			return nil
		})
	})
	if err != nil {
		return 0, err
	}

	return count, nil
}

func (transaction *transaction) acknowledge(delivery Delivery, now time.Time) {
	if delivery.Message.Event == ReportEvent {
		transaction.state.Reports.LastDelivered = now.UnixNano()
	}

	transaction.dequeue(delivery)
}

// dequeue removes a delivery, whose due index the caller removed, and releases what it held.
func (transaction *transaction) dequeue(delivery Delivery) {
	if delivery.Message.Event == ReportEvent {
		transaction.acknowledgeReportSummary(delivery.Message)
	}

	transaction.remove(numberKey(outboxPrefix, delivery.ID))
	transaction.state.Stats.PendingNotifications--

	if delivery.Exhausted {
		transaction.state.Stats.ExhaustedNotifications--
	}

	if delivery.Rejected {
		transaction.state.Stats.RejectedNotifications--
	}
}
