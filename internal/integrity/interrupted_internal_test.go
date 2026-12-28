package integrity

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/fault"
)

// The runtime preempts goroutines with signals, and a FUSE server may answer the request that one interrupts with
// EINTR: the entry is fine, and failing the whole scan for it would raise an alert.
func TestRetryUnstableRepeatsAnInterruptedCall(t *testing.T) {
	t.Parallel()

	attempts := 0

	err := RetryUnstable("/srv/file", func() error {
		attempts++
		if attempts == 1 {
			return fault.Wrap("stat source", unix.EINTR)
		}

		return nil
	})
	if err != nil || attempts != 2 {
		t.Fatalf("interrupted attempt was not repeated: %d attempts, %v", attempts, err)
	}

	err = RetryUnstable("/srv/file", func() error { return fault.Wrap("stat source", unix.EINTR) })
	if !errors.Is(err, ErrUnstable) {
		t.Fatal("an entry interrupted every time was not deferred", err)
	}
}
