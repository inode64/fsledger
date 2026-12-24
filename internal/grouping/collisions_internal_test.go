package grouping

import (
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/event"
)

const (
	collisionRoot  = "/tree"
	collisionChild = "/tree/file"
)

func TestDuplicateDetectionDoesNotDetachOverlappingPaths(t *testing.T) {
	t.Parallel()

	for range 64 {
		now := time.Now()
		group := &event.Group{Actor: event.Actor{Known: true}, First: now, Last: now, Paths: map[string]event.Raw{
			collisionRoot:  {Path: collisionRoot, Backend: event.Fanotify, Operation: event.Create, Time: now},
			collisionChild: {Path: collisionChild, Backend: event.Fanotify, Operation: event.Write, Time: now},
		}}
		manager := New(config.Grouping{}, time.Second, time.Minute)
		manager.groups["known"] = group
		manager.Add(event.Raw{Path: collisionChild, Backend: event.Inotify, Operation: event.Write, Time: now})

		if len(group.Paths) != 2 {
			t.Fatal("duplicate discarded previously detached parent", group.Paths)
		}
	}
}

// Audit names the writer of one event: it settles neither a path two processes wrote, whatever follows it in the
// group, nor may the conflict keep it from the other paths.
func TestConflictMarksItsPathOnly(t *testing.T) {
	t.Parallel()

	const contested, unrelated = "/source/contested", "/source/unrelated"

	now := time.Now()
	manager := New(config.Grouping{ByProcess: true, ByUser: false, PreferLoginUID: false}, time.Second, time.Minute)

	for _, pid := range []int{1, 2} {
		manager.Add(event.Raw{
			Path: contested, Backend: event.Fanotify, Operation: event.Write, Time: now, PID: pid,
			Actor: event.Actor{Known: true, PID: pid, StartTime: 1},
		})
	}

	manager.Add(event.Raw{Path: unrelated, Backend: event.Inotify, Operation: event.Write, Time: now})
	manager.Add(event.Raw{
		Path: "/source/dropped", Backend: event.Unknown, Operation: event.Reconciliation, Time: now, Reason: "overflow",
	})
	manager.Enrich(func(raw event.Raw) event.Actor {
		return event.Actor{Known: raw.Operation == event.Write, PID: 9, StartTime: 1}
	})

	actors := make(map[string]bool)

	for _, group := range manager.DueWithAttributionDelay(now, true, 0) {
		for path := range group.Paths {
			actors[path] = group.Actor.Known
		}
	}

	if actors[contested] || !actors[unrelated] {
		t.Fatal("wrong attribution around a conflict", actors)
	}
}

func TestEnrichmentKeepsConflictDebounce(t *testing.T) {
	t.Parallel()

	now := time.Now()
	manager := New(
		config.Grouping{ByProcess: true, ByUser: false, PreferLoginUID: false},
		time.Second,
		time.Minute,
	)
	manager.groups[event.Unknown] = &event.Group{First: now.Add(-time.Minute), Last: now, Paths: map[string]event.Raw{
		collisionRoot: {
			Path:      collisionRoot,
			Backend:   event.Inotify,
			Operation: event.Write,
			Time:      now.Add(-time.Second),
		},
		collisionChild: {
			Path:      collisionChild,
			Backend:   event.Inotify,
			Operation: event.Write,
			Time:      now.Add(-time.Second),
		},
	}}
	manager.Enrich(func(raw event.Raw) event.Actor {
		pid := 1
		if raw.Path == collisionChild {
			pid = 2
		}

		return event.Actor{Known: true, PID: pid, StartTime: 1}
	})

	group := manager.groups[event.Unknown]
	if group == nil || group.Reason != conflictingActors || !group.Last.Equal(now) {
		t.Fatal("conflict enrichment shortened debounce", group)
	}
}
