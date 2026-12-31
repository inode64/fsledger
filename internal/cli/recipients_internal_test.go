package cli

import (
	"io"
	"strings"
	"testing"
)

func TestRecipientResultKeepsRefusalsAfterDisconnect(t *testing.T) {
	t.Parallel()

	recipients := []string{"unknown@example.invalid", "later@example.invalid", "unanswered@example.invalid"}
	refused := []string{recipients[0] + " (550)", recipients[1] + " (450)"}

	result, accepted := recipientResult(recipients, refused, io.ErrUnexpectedEOF)
	if accepted || !strings.Contains(result, strings.Join(refused, ", ")) ||
		!strings.Contains(result, io.ErrUnexpectedEOF.Error()) || strings.Contains(result, recipients[2]) {
		t.Fatalf("partial SMTP replies: %q, accepted=%t", result, accepted)
	}
}
