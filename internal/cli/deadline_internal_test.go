package cli

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestWithinLeavesHungWorkBehind(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		hung := make(chan struct{})
		defer close(hung)

		err := within(t.Context(), time.Minute, func(context.Context) error {
			<-hung

			return nil
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("hung work ended with %v", err)
		}
	})
}
