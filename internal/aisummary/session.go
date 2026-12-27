package aisummary

import (
	"context"
	"errors"
	"time"

	"github.com/inode64/fsledger/internal/config"
)

// acquire bounds preparation and provider attempts together, by the longest timeout of the selected
// profiles and never less than the default. A nil release means the shared budget is occupied; callers
// skip optional AI rather than wait.
func (session *Session) acquire(ctx context.Context) (context.Context, context.CancelFunc) {
	select {
	case session.manager.slots <- struct{}{}:
	default:
		return ctx, nil
	}

	budget := config.DefaultAITimeout
	for _, name := range session.names {
		budget = max(budget, session.manager.profiles[name].Timeout)
	}

	ctx, cancel := context.WithTimeout(ctx, budget)

	return ctx, func() {
		cancel()
		<-session.manager.slots
	}
}

// coolingDown reports that tryProviders would skip every provider. Only tryProviders sets
// cooldowns, from the same serialized caller, so none can start cooling before it runs.
func (session *Session) coolingDown() bool {
	now := time.Now()
	for _, name := range session.names {
		if !now.Before(session.cooldowns[name]) {
			return false
		}
	}

	return true
}

// tryProviders shares timeouts and cooldown handling while callers retain their
// separate input preparation, redaction and local-result policies.
func (session *Session) tryProviders(
	ctx context.Context,
	attempt func(context.Context, string) (string, string, error),
) (string, string) {
	outcome := statusUnavailable

	for _, name := range session.names {
		if ctx.Err() != nil {
			return "", statusTimeout
		}

		if time.Now().Before(session.cooldowns[name]) {
			continue
		}

		provider, cancel := context.WithTimeout(ctx, session.manager.profiles[name].Timeout)
		text, status, err := attempt(provider, name)

		cancel()

		if err == nil {
			return text, status
		}

		session.cooldowns[name] = time.Now().Add(cooldown)

		outcome = statusUnavailable
		if errors.Is(provider.Err(), context.DeadlineExceeded) {
			outcome = statusTimeout
		}
	}

	return "", outcome
}
