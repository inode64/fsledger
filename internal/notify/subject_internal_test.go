package notify

import (
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/config"
)

// Whoever can create a file chooses its name. A line break in it must neither add a header nor keep the alert from
// being sent, which check cannot foresee.
func TestLineBreaksInEvidenceDoNotStopTheAlert(t *testing.T) {
	t.Parallel()

	notifier := sinkNotifier("https://hooks.example.invalid", "custom")

	for name, testCase := range map[string]struct {
		subject string
		message catalog.Message
	}{
		"path": {
			subject: `{{range .Details}}{{printf "%s" .Path}}{{end}}`,
			message: sampleMessage(config.NotificationChange, sampleChangeID, "",
				sampleDetail("/srv/www/shell\r\nBcc: other@example.invalid", sampleAdded, sampleActor, sampleChangeID)),
		},
		"reason": {
			subject: `{{.Event}}: {{.Reason}}`,
			message: sampleMessage(config.NotificationError, sampleChangeID, "cannot read /srv/www/a\nb"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			sender := New(map[string]config.Template{"custom": parsedTemplate(t, testCase.subject, "{{.Count}}")})

			rendered, err := sender.render(notifier, testCase.message)
			if err != nil {
				t.Fatal("the alert is never sent:", err)
			}

			if strings.ContainsAny(rendered.subject, "\r\n") || !strings.Contains(rendered.subject, `\n`) {
				t.Fatalf("subject %q does not show the line break", rendered.subject)
			}
		})
	}
}
