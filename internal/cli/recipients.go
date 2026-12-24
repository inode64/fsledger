package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/notify"
)

// checkRecipients prints what the mail server of each email notifier says about its addresses and fails if any
// notifier could not deliver to all of them. A Slack webhook cannot be asked without posting a message.
func checkRecipients(ctx context.Context, stdout io.Writer, cfg *config.Config, sender *notify.Sender) error {
	failed := 0

	for _, name := range slices.Sorted(maps.Keys(cfg.Notifiers)) {
		notifier := cfg.Notifiers[name]
		result := "accepted " + strings.Join(notifier.To, ", ")

		if notifier.Type == config.NotifierEmail {
			refused, err := sender.RefusedRecipients(ctx, notifier)

			switch {
			case err != nil:
				failed++
				result = err.Error()
			case len(refused) > 0:
				failed++
				result = "refused " + strings.Join(refused, ", ")
			}
		} else {
			result = "not checked, type " + notifier.Type
		}

		_, err := fmt.Fprintf(stdout, "Notifier %s: %s\n", name, result)
		if err != nil {
			return fault.Wrap("write recipient result", err)
		}
	}

	if failed > 0 {
		return fault.New(fmt.Sprintf("%d notifiers cannot deliver to all their recipients", failed))
	}

	return nil
}
