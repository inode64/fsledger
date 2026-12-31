package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/notify"
)

// checkRecipients prints what the mail server of each email notifier says about its addresses and fails if any
// notifier could not deliver to all of them. A Slack webhook cannot be asked without posting a message.
func checkRecipients(ctx context.Context, stdout io.Writer, cfg *config.Config, sender *notify.Sender) error {
	failed := 0

	for _, name := range cfg.NotifierNames() {
		notifier := cfg.Notifiers[name]
		result := "not checked, type " + notifier.Type

		if notifier.Type == config.NotifierEmail {
			var accepted bool

			refused, err := sender.RefusedRecipients(ctx, notifier)

			result, accepted = recipientResult(notifier.To, refused, err)
			if !accepted {
				failed++
			}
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

func recipientResult(recipients, refused []string, err error) (string, bool) {
	// A disconnect can leave earlier RCPT replies and the transport error together.
	if len(refused) > 0 {
		result := "refused " + strings.Join(refused, ", ")
		if err != nil {
			result += ". Check incomplete (" + err.Error() + ")"
		}

		return result, false
	}

	if err != nil {
		return err.Error(), false
	}

	return "accepted " + strings.Join(recipients, ", "), true
}
