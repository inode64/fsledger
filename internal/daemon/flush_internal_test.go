package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A flush request is a plain file the daemon finds by name: asking twice is the same request, and a link planted
// in its place is refused, by the CLI and by the daemon, instead of being followed.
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
