package grouping_test

import (
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/grouping"
)

func actor(pid int, start uint64, uid uint32) event.Actor {
	return event.Actor{
		PID:        pid,
		StartTime:  start,
		UID:        uid,
		EUID:       0,
		LoginUID:   uid,
		Known:      true,
		UserKnown:  true,
		LoginKnown: true,
	}
}

func policy() config.Grouping {
	return config.Grouping{ByProcess: true, ByUser: true, PreferLoginUID: true}
}

func TestIdentity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		first, second event.Actor
		groups        int
	}{
		{"same", actor(10, 100, 1000), actor(10, 100, 1000), 1},
		{"different user", actor(10, 100, 1000), actor(10, 100, 1001), 2},
		{"different process", actor(10, 100, 1000), actor(11, 100, 1000), 2},
		{"reused PID", actor(10, 100, 1000), actor(10, 200, 1000), 2},
		{event.Unknown, event.Actor{}, event.Actor{}, 1},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			manager := grouping.New(policy(), time.Second, 10*time.Second)
			now := time.Now()
			manager.Add(event.Raw{Path: "/a", Time: now, Actor: testCase.first})
			manager.Add(event.Raw{Path: "/b", Time: now, Actor: testCase.second})

			groups, paths := manager.Pending()
			if groups != testCase.groups || paths != 2 {
				t.Fatalf("groups=%d paths=%d", groups, paths)
			}
		})
	}
}

func TestDebounceAndMaximum(t *testing.T) {
	t.Parallel()

	manager := grouping.New(policy(), 2*time.Second, 5*time.Second)

	now := time.Now()
	for second := range 5 {
		manager.Add(event.Raw{Path: "/a", Time: now.Add(time.Duration(second) * time.Second)})

		if len(manager.DueWithAttributionDelay(now.Add(time.Duration(second)*time.Second), false, 0)) != 0 {
			t.Fatal("premature flush")
		}
	}

	if len(manager.DueWithAttributionDelay(now.Add(5*time.Second), false, 0)) != 1 {
		t.Fatal("max delay did not expire")
	}

	manager.Add(event.Raw{Path: "/a", Time: now})

	if len(manager.DueWithAttributionDelay(now.Add(2*time.Second), false, 0)) != 1 {
		t.Fatal("debounce did not expire")
	}
}

// A program that rewrites a file in two steps every minute, as cron managers do, keeps the group from ever going
// quiet, and a max_delay of whole minutes always expires while it writes: the first step was committed as a change.
func TestPeriodicRewriteCommitsBetweenBursts(t *testing.T) {
	t.Parallel()

	const (
		tick     = 250 * time.Millisecond
		maxDelay = 5 * time.Minute
	)

	manager := grouping.New(policy(), maxDelay, maxDelay)
	start := time.Now()
	last, pending := time.Time{}, time.Time{}
	commits := 0

	for elapsed := time.Duration(0); elapsed < time.Hour; elapsed += tick {
		now := start.Add(elapsed)

		if second := elapsed % time.Minute; second == 0 || second == time.Second {
			manager.Add(event.Raw{Path: "/crontab", Time: now})

			last = now

			if pending.IsZero() {
				pending = now
			}
		}

		if len(manager.DueWithAttributionDelay(now, false, 0)) == 0 {
			continue
		}

		if now.Sub(last) < 2*time.Second || now.Sub(pending) > maxDelay {
			t.Fatalf("committed %s after a write and %s after the first one", now.Sub(last), now.Sub(pending))
		}

		commits, pending = commits+1, time.Time{}
	}

	if commits != 12 {
		t.Fatalf("commits in an hour: %d", commits)
	}
}

// A lull ends the wait only when max_delay is about to expire, and not before the delayed attribution.
func TestLullCommitsOnlyNearMaximumDelay(t *testing.T) {
	t.Parallel()

	manager := grouping.New(policy(), 5*time.Minute, 10*time.Minute)
	start := time.Now()
	manager.Add(event.Raw{Path: "/a", Time: start})
	manager.Add(event.Raw{Path: "/a", Time: start.Add(8*time.Minute + 50*time.Second)})

	for _, test := range []struct {
		after, delay time.Duration
		groups       int
	}{
		{after: 8*time.Minute + 59*time.Second, delay: 0, groups: 0},
		{after: 9 * time.Minute, delay: 30 * time.Second, groups: 0},
		{after: 9 * time.Minute, delay: 0, groups: 1},
	} {
		groups := manager.DueWithAttributionDelay(start.Add(test.after), false, test.delay)
		if len(groups) != test.groups {
			t.Fatalf("%d groups after %s with an attribution delay of %s", len(groups), test.after, test.delay)
		}
	}
}

func TestDelayedAttributionPreservesDeadlines(t *testing.T) {
	t.Parallel()

	manager := grouping.New(policy(), time.Second, 3*time.Second)
	first := time.Now()
	manager.Add(event.Raw{Path: "/a", Time: first})
	manager.Add(event.Raw{Path: "/a", Time: first.Add(2*time.Second + 500*time.Millisecond)})
	manager.Enrich(func(event.Raw) event.Actor { return actor(10, 100, 1000) })

	if len(manager.DueWithAttributionDelay(first.Add(2*time.Second+800*time.Millisecond), false, 0)) != 0 {
		t.Fatal("enrichment shortened debounce")
	}

	if groups := manager.DueWithAttributionDelay(first.Add(3*time.Second), false, 0); len(groups) != 1 {
		t.Fatal("enrichment extended max_delay")
	}
}

func TestOverlappingActorsBecomeUnknown(t *testing.T) {
	t.Parallel()

	manager := grouping.New(policy(), time.Second, 10*time.Second)
	manager.Add(event.Raw{Path: "/a", Actor: actor(1, 1, 1000), Backend: event.Fanotify, Operation: event.Write})
	manager.Add(event.Raw{Path: "/a/b", Actor: actor(2, 2, 1001), Backend: event.Fanotify, Operation: event.Write})

	groups := manager.DueWithAttributionDelay(time.Now(), true, 0)
	if len(groups) != 1 || groups[0].Actor.Known || len(groups[0].Paths) != 2 {
		t.Fatalf("unsafe overlap grouping: %+v", groups)
	}
}

func TestDetectorEnrichmentBothOrders(t *testing.T) {
	t.Parallel()

	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "inotify first", true: "fanotify first"}[reverse], func(t *testing.T) {
			t.Parallel()

			manager := grouping.New(policy(), time.Second, 10*time.Second)

			events := []event.Raw{
				{Path: "/a", Backend: event.Inotify, Operation: event.Write},
				{Path: "/a", Backend: event.Fanotify, Operation: event.Write, Actor: actor(1, 1, 1000)},
			}
			if reverse {
				events[0], events[1] = events[1], events[0]
			}

			for _, raw := range events {
				manager.Add(raw)
			}

			groups := manager.DueWithAttributionDelay(time.Now(), true, 0)
			if len(groups) != 1 || !groups[0].Actor.Known {
				t.Fatalf("lost fanotify attribution: %+v", groups)
			}
		})
	}
}

func TestDisabledProcessGroupingDoesNotInventAProcess(t *testing.T) {
	t.Parallel()

	settings := policy()
	settings.ByProcess = false
	manager := grouping.New(settings, time.Second, 10*time.Second)
	manager.Add(event.Raw{Path: "/a", Actor: actor(1, 1, 1000)})
	manager.Add(event.Raw{Path: "/b", Actor: actor(2, 2, 1000)})

	groups := manager.DueWithAttributionDelay(time.Now(), true, 0)
	if len(groups) != 1 || !groups[0].Actor.Known || groups[0].Actor.PID != 0 || !groups[0].Actor.UserKnown {
		t.Fatalf("unsafe user-only grouping: %+v", groups)
	}
}

func TestOutOfOrderNotificationsDoNotShortenDebounce(t *testing.T) {
	t.Parallel()

	manager := grouping.New(policy(), time.Second, 10*time.Second)
	now := time.Now()
	manager.Add(event.Raw{Path: "/a", Time: now.Add(time.Second)})
	manager.Add(event.Raw{Path: "/a", Time: now})

	if len(manager.DueWithAttributionDelay(now.Add(time.Second), false, 0)) != 0 {
		t.Fatal("older event shortened debounce")
	}
}

func TestOutOfOrderDetectorDeadlines(t *testing.T) {
	t.Parallel()

	first := time.Now()
	last := first.Add(200 * time.Millisecond)
	inotify := event.Raw{Path: replacedPath, Backend: event.Inotify, Operation: event.Write}
	fanotify := event.Raw{Path: replacedPath, Backend: event.Fanotify, Operation: event.Write, Actor: actor(1, 1, 1000)}
	other := fanotify
	other.Actor = actor(2, 2, 1001)

	for _, test := range []struct {
		name           string
		earlier, later event.Raw
		maxDelay       time.Duration
		wantKnown      bool
	}{
		{"enrichment keeps debounce", fanotify, inotify, 10 * time.Second, true},
		{"duplicate keeps maximum delay", inotify, fanotify, time.Second, true},
		{"conflict keeps debounce", fanotify, other, 10 * time.Second, false},
	} {
		manager := grouping.New(policy(), time.Second, test.maxDelay)
		test.earlier.Time, test.later.Time = first, last
		manager.Add(test.later)
		manager.Add(test.earlier)

		deadline := first.Add(min(test.maxDelay, last.Sub(first)+time.Second))
		if early := manager.DueWithAttributionDelay(deadline.Add(-time.Nanosecond), false, 0); len(early) != 0 {
			t.Errorf("%s: flushed early", test.name)

			continue
		}

		groups := manager.DueWithAttributionDelay(deadline, false, 0)
		if len(groups) != 1 || groups[0].Actor.Known != test.wantKnown ||
			!groups[0].First.Equal(first) || !groups[0].Last.Equal(last) {
			t.Errorf("%s: groups at deadline: %+v", test.name, groups)
		}
	}
}

func TestClearReleasesPathMemberships(t *testing.T) {
	t.Parallel()

	manager := grouping.New(policy(), time.Second, 10*time.Second)
	manager.Add(event.Raw{Path: "/a", Actor: actor(1, 1, 1000)})
	manager.Add(event.Raw{Path: "/b", Actor: actor(2, 2, 1001)})
	manager.Clear()

	if groups, paths := manager.Pending(); groups != 0 || paths != 0 {
		t.Fatalf("groups=%d paths=%d after clearing", groups, paths)
	}

	manager.Clear()
	manager.Add(event.Raw{Path: "/a/child", Actor: actor(3, 3, 1002)})

	groups := manager.DueWithAttributionDelay(time.Now(), true, 0)
	if len(groups) != 1 || !groups[0].Actor.Known || groups[0].Actor.PID != 3 || len(groups[0].Paths) != 1 {
		t.Fatalf("cleared paths affected the new group: %+v", groups)
	}
}

func TestSyntheticCreatesNeverInheritWriters(t *testing.T) {
	t.Parallel()

	writer := actor(12, 1, 1000)
	synthetic := event.Raw{Path: "/config", Backend: event.Inotify, Operation: event.Create, Reason: "parent replaced"}
	create := event.Raw{Path: synthetic.Path, Backend: event.Fanotify, Operation: event.Create, Actor: writer}
	ordinary := event.Raw{Path: synthetic.Path, Backend: event.Inotify, Operation: event.Create}

	for _, events := range [][]event.Raw{{synthetic}, {synthetic, create}, {create, synthetic}, {synthetic, ordinary}} {
		manager := grouping.New(policy(), time.Second, time.Minute)
		for _, raw := range events {
			manager.Add(raw)
		}

		manager.Enrich(func(event.Raw) event.Actor { return writer })

		groups := manager.DueWithAttributionDelay(time.Now(), true, 0)
		if len(groups) != 1 || groups[0].Actor.Known || groups[0].Paths[synthetic.Path].Actor.Known {
			t.Errorf("synthetic event inherited a writer: %+v", groups)
		}
	}
}
