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

		var value string

		err := within(t.Context(), time.Minute, &value, func(context.Context) (string, error) {
			<-hung

			return "late reply", nil
		})
		if value != "" || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("hung work returned %q, %v", value, err)
		}
	})
}

func TestWithinDiscardsPartialResults(t *testing.T) {
	t.Parallel()

	var value string

	err := within(t.Context(), time.Minute, &value, func(context.Context) (string, error) {
		return "partial reply", context.Canceled
	})
	if value != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("failed work returned %q, %v", value, err)
	}
}
