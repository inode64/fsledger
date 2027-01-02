package fanotify

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/resource"
)

// A short command may exit while the path of its event is resolved, and long before the event leaves the queue.
func TestWriterIsObservedBeforeItsEventIsHandled(t *testing.T) {
	t.Parallel()

	descriptor, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		t.Skip("pidfd unavailable:", err)
	}

	pidfd := os.NewFile(uintptr(descriptor), "pidfd")

	t.Cleanup(func() { resource.Close(pidfd) })

	detector := new(Watcher)
	observed := 0

	detector.OnWriter(func(raw event.Raw) {
		observed++

		if raw.Path != "" || raw.PIDFD != pidfd || raw.Process != processIdentity(pidfd) {
			t.Errorf("the writer was observed late or without its identity: %+v", raw)
		}
	})

	raw := detector.writtenBy(os.Getpid(), pidfd, false)
	if observed != 1 || raw.Process != processIdentity(pidfd) {
		t.Fatalf("the writer was not observed once: %d %+v", observed, raw)
	}
}
