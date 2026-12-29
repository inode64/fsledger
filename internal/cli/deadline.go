package cli

import (
	"context"
	"time"

	"github.com/inode64/fsledger/internal/fault"
)

// A blocked filesystem read can outlive the caller. The buffered channel lets the worker
// finish without sharing a result variable with a caller that has already timed out.
func within[T any](ctx context.Context, limit time.Duration, target *T, work func(context.Context) (T, error)) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	type result struct {
		value T
		err   error
	}

	done := make(chan result, 1)

	go func() {
		value, err := work(ctx)
		done <- result{value: value, err: err}
	}()

	select {
	case reply := <-done:
		if reply.err == nil {
			*target = reply.value
		}

		return reply.err
	case <-ctx.Done():
		return fault.Wrap("no answer in time", ctx.Err())
	}
}
