package catalog

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"

	"github.com/inode64/fsledger/internal/fault"
)

const (
	notificationBatchPaths = 64
	notificationBatchBytes = 16 << 10
)

type notificationBatch struct {
	identifier string
	details    []Detail
	bytes      int
}

type notificationRoute struct {
	Destination string `json:"destination"`
	Version     string `json:"version"`
}

// notificationKey separates the batches of one transaction, whose messages carry a single event each.
type notificationKey struct {
	event string
	route notificationRoute
}

func (store *Store) notificationRoutes() []notificationRoute {
	return store.routesTo(store.Notifications.Use)
}

func (store *Store) routesTo(destinations []string) []notificationRoute {
	routes := make([]notificationRoute, 0, len(destinations))
	for _, destination := range destinations {
		routes = append(routes, notificationRoute{Destination: destination, Version: store.versions[destination]})
	}

	return routes
}

func (store *Store) notifies(event string) bool {
	return len(store.Notifications.Use) > 0 && slices.Contains(store.Notifications.Events, event)
}

// Routes already frozen with inventory evidence bypass current subscription
// settings. Recovery must not discard or redirect a previously observed change.
func (store *Store) enqueueRoutes(
	transaction *transaction,
	event, identifier string,
	detail Detail,
	routes []notificationRoute,
) {
	if len(routes) == 0 {
		return
	}

	if store.Notifications.BatchWindow <= 0 {
		for _, route := range routes {
			store.enqueueChange(transaction, notificationKey{event, route}, identifier, []Detail{detail})
		}

		return
	}

	detail.ChangeID = identifier

	encoded, err := json.Marshal(detail)
	if err != nil {
		transaction.err = fault.Wrap("encode notification evidence", err)

		return
	}

	if transaction.notifications == nil {
		transaction.notifications = make(map[notificationKey]notificationBatch)
	}

	for _, route := range routes {
		transaction.batchNotification(detail, len(encoded), notificationKey{event, route})
	}
}

// Only combine unpublished records within this transaction. A delivery already
// handed to a sender is immutable, so its acknowledgement cannot erase new evidence.
func (transaction *transaction) batchNotification(detail Detail, size int, key notificationKey) {
	identifier := detail.ChangeID

	batch, exists := transaction.notifications[key]
	if !exists {
		batch = notificationBatch{identifier: identifier, details: nil, bytes: 0}
	}

	if len(batch.details) >= notificationBatchPaths ||
		(len(batch.details) > 0 && batch.bytes+size > notificationBatchBytes) {
		transaction.store.enqueueChange(transaction, key, batch.identifier, batch.details)
		batch.details, batch.bytes, batch.identifier = nil, 0, identifier
	}

	if batch.identifier != identifier {
		batch.identifier = ""
	}

	batch.details = append(batch.details, detail)
	batch.bytes += size
	transaction.notifications[key] = batch
}

func (transaction *transaction) flushNotifications() {
	keys := slices.SortedFunc(maps.Keys(transaction.notifications), func(first, second notificationKey) int {
		return cmp.Or(
			cmp.Compare(first.route.Destination, second.route.Destination),
			cmp.Compare(first.route.Version, second.route.Version),
			cmp.Compare(first.event, second.event),
		)
	})
	for _, key := range keys {
		batch := transaction.notifications[key]
		transaction.store.enqueueChange(transaction, key, batch.identifier, batch.details)
	}

	transaction.notifications = nil
}

// enqueueChange persists one message about changed paths.
func (store *Store) enqueueChange(
	transaction *transaction,
	key notificationKey,
	identifier string,
	details []Detail,
) {
	transaction.enqueueTo(store.notificationMessage(key.event, identifier, "", details), key.route)
}
