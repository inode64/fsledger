package proc

import (
	"context"
	"sync"

	"github.com/inode64/fsledger/internal/event"
)

// recentWriters bounds each of the two generations of Recent.
const recentWriters = 512

// Recent remembers the processes resolved last. A command that writes a file and exits is often gone when its last
// events are resolved: without its earlier identity, they would pass for those of another writer of the same file.
// Only Raw.Process finds a process again, never its PID, which may have been reused.
// The zero value is ready, and it is safe for concurrent use.
type Recent struct {
	current  map[uint64]event.Actor
	previous map[uint64]event.Actor
	mutex    sync.Mutex
}

// Resolve resolves the writer of raw. One that exited since an earlier event keeps what was observed then, which
// misses a later change of user or executable.
func (r *Recent) Resolve(ctx context.Context, raw event.Raw) event.Actor {
	actor := Resolve(ctx, raw)
	if raw.Process == 0 {
		return actor
	}

	r.mutex.Lock()
	defer r.mutex.Unlock()

	// One that exited while it was resolved may lack the program that an earlier event had.
	if actor.Known && actor.Command != "" {
		r.remember(raw.Process, actor)

		return actor
	}

	if known, found := r.find(raw.Process); found {
		return known
	}

	if actor.Known {
		r.remember(raw.Process, actor)
	}

	return actor
}

// Observe remembers the writer of raw unless it is known already. Called as soon as an event is read, it identifies
// short commands that are gone microseconds later, at the cost of one lookup for the other events of a process.
func (r *Recent) Observe(ctx context.Context, raw event.Raw) {
	if raw.Process == 0 {
		return
	}

	r.mutex.Lock()
	_, known := r.find(raw.Process)
	r.mutex.Unlock()

	if !known {
		r.Resolve(ctx, raw)
	}
}

func (r *Recent) find(process uint64) (event.Actor, bool) {
	actor, found := r.current[process]
	if !found {
		actor, found = r.previous[process]
	}

	return actor, found
}

func (r *Recent) remember(process uint64, actor event.Actor) {
	if r.current == nil || len(r.current) >= recentWriters {
		r.previous, r.current = r.current, make(map[uint64]event.Actor)
	}

	r.current[process] = actor
}
