package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/filter"
)

// A flush request is a plain file the daemon finds by name: asking twice before it does is the same request, and a link
// planted in its place is refused, by the CLI and by the daemon, instead of being followed.
func TestFlushRequestIsIdempotentAndRefusesLinks(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)

	for range 2 {
		err := RequestFlush(runner.cfg, runner.name)
		if err != nil {
			t.Fatal("a repeated flush request failed", err)
		}
	}

	request := filepath.Join(runner.cfg.Runtime, runner.name+flushRequestSuffix)

	info, err := os.Lstat(request)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatal("no regular flush request", info, err)
	}

	target := filepath.Join(t.TempDir(), "target")

	err = os.Remove(request)
	if err == nil {
		err = os.Symlink(target, request)
	}

	if err != nil {
		t.Fatal(err)
	}

	err = RequestFlush(runner.cfg, runner.name)
	if err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatal("a link in place of the flush request was accepted", err)
	}

	err = runner.checkFlushRequest()
	if err == nil || runner.forceCommit {
		t.Fatal("the daemon followed a link in place of the flush request", err)
	}

	_, err = os.Lstat(target)
	if !os.IsNotExist(err) {
		t.Fatal("the link target was created", err)
	}

	err = RequestFlush(runner.cfg, "missing")
	if err == nil {
		t.Fatal("a flush of an unknown repository was queued")
	}
}

// A request repeated while the first one runs may ask for a change that the walk had already passed: it is another one.
func TestFlushRequestedDuringAFlushIsNotLost(t *testing.T) {
	t.Parallel()

	runner, noise, _ := deferFixture(t, []filter.Rule{{Paths: []string{noisePattern}, Users: nil, CommandRegex: nil}})

	flush := func() {
		t.Helper()

		err := RequestFlush(runner.cfg, runner.name)
		if err != nil {
			t.Fatal(err)
		}
	}

	flush()

	err := runner.checkFlushRequest()
	if err != nil || !runner.forceCommit {
		t.Fatal("request not taken", err)
	}

	err = runner.reconcile(t.Context(), "flush")
	if err != nil {
		t.Fatal(err)
	}

	// The reconciliation has walked the tree but not ended the request yet.
	writeSource(t, runner, "noise", "changed behind the walk")
	flush()

	err = runner.completeFlushRequest()
	if err != nil {
		t.Fatal(err)
	}

	commitEvent(t, runner, noise, event.Actor{})

	err = runner.checkFlushRequest()
	if err != nil || !runner.forceCommit {
		t.Fatalf("repeated request lost with %d deferred paths: %v", len(runner.deferred), err)
	}

	runner.flush(t.Context(), time.Now())

	if len(runner.deferred) != 0 || runner.forceCommit {
		t.Fatal("repeated request did not finish")
	}
}
