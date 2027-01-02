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

	for _, generation := range []map[uint64]event.Actor{r.current, r.previous} {
		if known, found := generation[raw.Process]; found {
			return known
		}
	}

	if actor.Known {
		r.remember(raw.Process, actor)
	}

	return actor
}

func (r *Recent) remember(process uint64, actor event.Actor) {
	if r.current == nil || len(r.current) >= recentWriters {
		r.previous, r.current = r.current, make(map[uint64]event.Actor)
	}

	r.current[process] = actor
}
