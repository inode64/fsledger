package cli

import (
	"context"
	"time"

	"github.com/inode64/fsledger/internal/fault"
)

// within gives work a time limit. A read from a filesystem that hangs cannot be cancelled, so such work is left
// behind: a caller must not use what it writes after an error.
func within(ctx context.Context, limit time.Duration, work func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	done := make(chan error, 1)

	go func() { done <- work(ctx) }()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fault.Wrap("no answer in time", ctx.Err())
	}
}
