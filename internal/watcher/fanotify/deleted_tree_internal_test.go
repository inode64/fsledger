package fanotify

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/inode64/fsledger/internal/resource"
)

// rm -r deletes a directory right after its files, whose events then carry the handle of a directory that no longer
// has a name. inotify reports the same names without an actor, before or after this watcher reads its events.
func TestKernelDeletedTreeKeepsItsWriter(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	tree := filepath.Join(root, "plugin")
	nested := filepath.Join(tree, "assets")
	names := []string{filepath.Join(nested, "style.css"), nested, filepath.Join(tree, "plugin.php"), tree}

	populate := func() error {
		return errors.Join(
			os.MkdirAll(nested, 0o700), os.WriteFile(names[0], nil, 0o600), os.WriteFile(names[2], nil, 0o600),
		)
	}

	err := populate()
	if err != nil {
		t.Fatal(err)
	}

	detector := unreadWatcher(t, root)

	err = os.RemoveAll(tree)
	if err != nil {
		t.Fatal(err)
	}

	assertCovered(t, detector, names, true)

	err = detector.readBatch(make([]byte, eventBufferSize))
	if err != nil {
		t.Fatal(err)
	}

	missing := make(map[string]bool)
	for _, name := range names {
		missing[name] = true
	}

	for len(detector.queue.Channel) > 0 {
		raw := <-detector.queue.Channel
		resource.OptionalFile(raw.PIDFD)

		if raw.PID != os.Getpid() {
			t.Fatalf("deletion by another writer: %+v", raw)
		}

		delete(missing, raw.Path)
	}

	if len(missing) != 0 || detector.ReconciliationPending() || detector.Dirty() {
		t.Fatal("deletions left without their writer:", missing)
	}

	assertCovered(t, detector, names, true)

	// Nothing is known of what happens in a tree created there until it is marked.
	err = populate()
	if err != nil {
		t.Fatal(err)
	}

	assertCovered(t, detector, names[:3], false)
}

func assertCovered(t *testing.T, detector *Watcher, names []string, covered bool) {
	t.Helper()

	for _, name := range names {
		if detector.Covers(name) != covered {
			t.Fatalf("coverage of %s is not %t", name, covered)
		}
	}
}
