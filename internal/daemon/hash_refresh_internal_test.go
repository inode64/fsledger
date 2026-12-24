package daemon

import (
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/resource"
)

// A forced copy that stays unstable must keep the hash marker. Clearing it would make the next
// reconciliation trust the unchanged signature and leave the old mirror bytes in place.
func TestUnstableHashRefreshKeepsItsMarker(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)
	runner.catalog.BindCopiedHashes(runner.mirror.CopiedHash)
	runner.cfg.Watch.Reconcile.Enabled = false

	path := writeSource(t, runner, "tracked", "original")

	err := runner.reconcile(t.Context(), "Initial snapshot")
	if err != nil {
		t.Fatal(err)
	}

	writeSource(t, runner, "tracked", "rewritten bytes")

	_, err = runner.catalog.Reconcile(t.Context(), runner.scanner, runner.roots, runner.matcher, true, "hash", "")
	if err != nil {
		t.Fatal(err)
	}

	holder, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	// A write lease makes every copy unstable: opening the file to read it breaks the lease.
	_, err = unix.FcntlInt(uintptr(holder), unix.F_SETLEASE, unix.F_WRLCK)
	if err != nil {
		t.Skip("leases unavailable", err)
	}

	err = runner.reconcile(t.Context(), "hash changed")

	resource.FD(holder)

	if err != nil || len(runner.unstable) != 1 {
		t.Fatal("unstable refresh became a failure", err, runner.unstable)
	}

	if pending := pendingRefreshes(t, runner); !slices.Contains(pending, path) {
		t.Fatal("unstable refresh dropped its marker", pending)
	}

	// The lease holder never wrote, so only a new event or a retry copies the path again.
	writeSource(t, runner, "tracked", "rewritten bytes")

	err = runner.reconcile(t.Context(), "retry hash refresh")
	if err != nil {
		t.Fatal(err)
	}

	if pending := pendingRefreshes(t, runner); len(pending) != 0 {
		t.Fatal("completed refresh kept its marker", pending)
	}

	checkGitContent(t, runner, path, "rewritten bytes")
}
