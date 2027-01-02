// Package grouping batches observed actors without conflating reused process IDs.
package grouping

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/pathindex"
)

const (
	conflictingActors = "conflicting actors"
	// In the last part of max_delay, one lullShare of it, a lull without events ends the wait of a group. A program
	// that rewrites a file at regular intervals is likely to be halfway through when max_delay itself expires.
	lull      = 2 * time.Second
	lullShare = 10
)

// Manager is owned by a single repository event loop.
type Manager struct {
	groups    map[string]*event.Group
	paths     pathindex.Index[string]
	policy    config.Grouping
	debounce  time.Duration
	timeLimit time.Duration
}

// New creates an empty repository-local grouping manager.
func New(policy config.Grouping, debounce, maxDelay time.Duration) *Manager {
	return &Manager{
		paths:     pathindex.Index[string]{},
		policy:    policy,
		debounce:  debounce,
		timeLimit: maxDelay,
		groups:    make(map[string]*event.Group),
	}
}

// Add places an event in its actor's group. Overlapping paths from distinct
// actors are downgraded to unknown because the filesystem retains only one value.
func (m *Manager) Add(raw event.Raw) { m.place(raw) }

// Clear discards all pending groups and their path memberships.
func (m *Manager) Clear() {
	clear(m.groups)
	m.paths = pathindex.Index[string]{}
}

// DueWithAttributionDelay retains unresolved events until delayed attribution can run.
// Explicit draining still takes precedence during reconciliation and shutdown.
func (m *Manager) DueWithAttributionDelay(now time.Time, all bool, delay time.Duration) []event.Group {
	var result []event.Group

	for key, group := range m.groups {
		if all || now.Sub(group.First) >= max(m.timeLimit, delay) ||
			(m.quiet(group, now) && attributionReady(group, now, delay)) {
			result = append(result, *group)
			for path := range group.Paths {
				m.paths.Delete(path)
			}

			delete(m.groups, key)
		}
	}

	slices.SortFunc(result, func(a, b event.Group) int {
		if order := a.First.Compare(b.First); order != 0 {
			return order
		}

		return cmp.Compare(firstPath(a), firstPath(b))
	})

	return result
}

func attributionReady(group *event.Group, now time.Time, delay time.Duration) bool {
	if delay <= 0 || group.Actor.Known {
		return true
	}

	for _, raw := range group.Paths {
		if !raw.Actor.Known && raw.Reason == "" && now.Sub(raw.Time) < delay {
			return false
		}
	}

	return true
}

func firstPath(group event.Group) string {
	first := ""
	for path := range group.Paths {
		if first == "" || path < first {
			first = path
		}
	}

	return first
}

// HasPending reports whether any group is waiting to be drained.
func (m *Manager) HasPending() bool { return len(m.groups) > 0 }

// Pending reports groups and unique path counts.
func (m *Manager) Pending() (int, int) {
	paths := 0
	for _, group := range m.groups {
		paths += len(group.Paths)
	}

	return len(m.groups), paths
}

// quiet reports whether the group has gone without events for debounce, or for a lull near the end of max_delay.
func (m *Manager) quiet(group *event.Group, now time.Time) bool {
	idle := now.Sub(group.Last)

	return idle >= m.debounce || (idle >= lull && now.Sub(group.First) >= m.timeLimit-m.timeLimit/lullShare)
}

func (m *Manager) place(raw event.Raw) *event.Group {
	if raw.Time.IsZero() {
		raw.Time = time.Now()
	}

	key := m.key(raw.Actor)

	// A duplicate leaves path memberships intact. Collecting overlaps can detach them.
	if group := m.duplicate(raw, key); group != nil {
		group.First = minTime(raw.Time, group.First)
		group.Last = maxTime(raw.Time, group.Last)

		return group
	}

	overlaps := m.collect(raw, key)
	if overlaps.conflict {
		key = event.Unknown
		raw.Actor = event.Actor{}
		raw.Reason = conflictingActors
	}

	group := m.groups[key]
	if group == nil {
		group = &event.Group{Actor: m.groupActor(raw.Actor), Paths: make(map[string]event.Raw), First: overlaps.first}
		m.groups[key] = group
	}

	if key == event.Unknown {
		group.Actor = event.Actor{}
	}

	for path, previous := range overlaps.moved {
		previous.Actor, previous.Reason = event.Actor{}, conflictingActors
		group.Paths[path] = previous
		m.paths.Set(path, key)
	}

	// Neither a conflict nor a synthetic change can be attributed by a later event on the same path.
	if reason := group.Paths[raw.Path].Reason; reason != "" {
		raw.Actor, raw.Reason = event.Actor{}, reason
	}

	group.Paths[raw.Path] = raw
	m.paths.Set(raw.Path, key)

	group.First = minTime(overlaps.first, group.First)
	group.Last = maxTime(overlaps.last, group.Last)

	if raw.Reason != "" {
		group.Reason = raw.Reason
	}

	return group
}

type collisions struct {
	first    time.Time
	last     time.Time
	moved    map[string]event.Raw
	conflict bool
}

// Detectors can deliver overlapping events out of order. Moving a path must
// preserve both the start of the wait and the most recent activity.
func (c *collisions) includeTimes(group *event.Group) {
	c.first = minTime(group.First, c.first)
	c.last = maxTime(group.Last, c.last)
}

func sameWrite(previous, raw event.Raw) bool {
	const duplicateWindow = 250 * time.Millisecond

	delta := previous.Time.Sub(raw.Time)
	if previous.Path != raw.Path || delta < -duplicateWindow ||
		delta > duplicateWindow {
		return false
	}

	if previous.Operation == raw.Operation {
		return true
	}

	if (previous.Operation == event.Write || previous.Operation == event.Create) &&
		(raw.Operation == event.Write || raw.Operation == event.Create) {
		return true
	}

	return (previous.Operation == event.Rename && (raw.Operation == event.Create || raw.Operation == event.Remove)) ||
		(raw.Operation == event.Rename && (previous.Operation == event.Create || previous.Operation == event.Remove))
}

func knownDuplicate(group *event.Group, previous, raw event.Raw) bool {
	return raw.Reason == "" && sameWrite(previous, raw) && group.Actor.Known && raw.Backend == event.Inotify &&
		previous.Backend == event.Fanotify && !createAfterWrite(previous, raw)
}

// createAfterWrite reports an inotify creation seen after the attributed write. Without fanotify namespace
// events it is another process replacing the path, such as a rename over it, not the writer's own creation.
func createAfterWrite(previous, raw event.Raw) bool {
	return raw.Operation == event.Create && previous.Operation == event.Write && raw.Time.After(previous.Time)
}

func canEnrich(previous, raw event.Raw) bool {
	return previous.Reason == "" && sameWrite(previous, raw) && raw.Actor.Known && raw.Backend == event.Fanotify &&
		previous.Backend == event.Inotify &&
		!createAfterWrite(raw, previous)
}

func (m *Manager) key(actor event.Actor) string {
	if !m.policy.ByProcess && !m.policy.ByUser {
		return event.Unknown
	}

	if !actor.Known || (m.policy.ByProcess && (actor.PID <= 0 || (actor.StartTime == 0 && actor.Evidence == ""))) {
		return event.Unknown
	}

	key := "known"
	if m.policy.ByProcess {
		key += processKey(actor)
	}

	if m.policy.ByUser {
		if !actor.UserKnown {
			return event.Unknown
		}

		uid := actor.UID
		if m.policy.PreferLoginUID && actor.LoginKnown {
			uid = actor.LoginUID
		}

		key += fmt.Sprintf("/uid:%d/euid:%d", uid, actor.EUID)
	}

	return key
}

func (m *Manager) groupActor(actor event.Actor) event.Actor {
	if !m.policy.ByProcess {
		actor.Evidence = ""
		actor.PID = 0
		actor.StartTime = 0
		actor.Executable = ""
		actor.Name = ""
		actor.Command = ""
	}

	if !m.policy.ByUser {
		actor.UserKnown = false
		actor.LoginKnown = false
		actor.UID = 0
		actor.EUID = 0
		actor.LoginUID = 0
	}

	return actor
}

func (m *Manager) collect(raw event.Raw, key string) *collisions {
	result := &collisions{
		first:    raw.Time,
		last:     raw.Time,
		moved:    make(map[string]event.Raw),
		conflict: false,
	}

	var own []string

	for path, existing := range m.paths.Overlaps(raw.Path) {
		group := m.groups[existing]
		if group == nil {
			result.conflict = true

			m.paths.Delete(path)

			continue
		}

		if existing == key {
			own = append(own, path)

			continue
		}

		result.inspect(group, path, raw)
		m.paths.Delete(path)

		if len(group.Paths) == 0 {
			delete(m.groups, existing)
		}
	}

	m.release(result, key, own)

	return result
}

// release moves the actor's own overlapping entries along with a conflicting
// event, so a path never stays in two groups once the event becomes unknown.
func (m *Manager) release(result *collisions, key string, paths []string) {
	if !result.conflict || key == event.Unknown || len(paths) == 0 {
		return
	}

	group := m.groups[key]
	if group == nil {
		return
	}

	for _, path := range paths {
		result.moved[path] = group.Paths[path]
		delete(group.Paths, path)
		m.paths.Delete(path)
	}

	result.includeTimes(group)

	if len(group.Paths) == 0 {
		delete(m.groups, key)
	}
}

func (c *collisions) inspect(group *event.Group, path string, raw event.Raw) {
	previous := group.Paths[path]
	if !canEnrich(previous, raw) {
		c.conflict = true
		c.moved[path] = previous
	}

	c.includeTimes(group)

	delete(group.Paths, path)
}

func processKey(actor event.Actor) string {
	key := fmt.Sprintf("/pid:%d/start:%d", actor.PID, actor.StartTime)
	if actor.StartTime == 0 {
		key += "/evidence:" + actor.Evidence
	}

	return key
}

func (m *Manager) duplicate(raw event.Raw, key string) *event.Group {
	existing, found := m.paths.Get(raw.Path)
	if !found || existing == key {
		return nil
	}

	group := m.groups[existing]
	if group == nil {
		return nil
	}

	if knownDuplicate(group, group.Paths[raw.Path], raw) {
		return group
	}

	return nil
}
