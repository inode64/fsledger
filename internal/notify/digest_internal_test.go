package notify

import (
	"strings"
	"testing"
	"text/template"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/config"
)

func TestIndivisibleDigestSkipsRedundantRendering(t *testing.T) {
	t.Parallel()

	for _, body := range []string{"small", strings.Repeat("x", digestEmailBytes+1), "{{.MissingField}}"} {
		t.Run(body[:min(len(body), 16)], func(t *testing.T) {
			t.Parallel()

			checkIndivisibleDigest(t, body)
		})
	}
}

func checkIndivisibleDigest(t *testing.T, body string) {
	t.Helper()

	renders := 0
	subject := template.Must(template.New("count").Funcs(template.FuncMap{
		"count": func() string {
			renders++

			return "subject"
		},
	}).Parse("{{count}}"))
	sender := New(nil)
	sender.templates[""] = config.Template{Subject: subject, Body: template.Must(template.New("body").Parse(body))}
	deliveries := []catalog.Delivery{
		{
			ID:          1,
			Destination: schedulingSink,
			Version:     "",
			LastError:   "",
			Progress:    catalog.Progress{},
			Attempts:    0,
			NextAttempt: 0,
			Exhausted:   false,
			Rejected:    false,
			Message: catalog.Message{
				Event:  config.NotificationChange,
				Count:  digestMaxPaths,
				Reason: "indivisible evidence",
			},
		},
		{
			ID: 2, Destination: schedulingSink, Version: "", LastError: "", Progress: catalog.Progress{},
			Attempts: 0, NextAttempt: 0, Exhausted: false, Rejected: false,
			Message: catalog.Message{Event: config.NotificationChange, Count: 1, Reason: "deferred evidence"},
		},
	}
	notifier := config.Notifier{Type: config.NotifierEmail, Template: "", DSN: "", From: "", To: nil, URL: ""}

	digest := catalog.MergeMessages(deliveries)[0]
	if len(digest.Deliveries) != 2 {
		t.Fatal("fixture did not merge both deliveries")
	}

	chunk, measured := sender.digestChunk(notifier, digest)
	if measured != nil || renders != 0 || len(chunk.Deliveries) != 1 || chunk.Deliveries[0].ID != 1 ||
		chunk.Message.Count != digestMaxPaths || chunk.Message.Reason != "indivisible evidence" {
		t.Fatal("indivisible delivery was rendered early or changed")
	}

	// An invalid transport prevents delivery; template errors must still be reported first.
	_, err := sender.Send(t.Context(), notifier, chunk.Message, nil)
	if renders != 1 || err == nil {
		t.Fatal("message was rendered repeatedly or its failure was swallowed", renders, err)
	}

	if body == "{{.MissingField}}" && !strings.Contains(err.Error(), "render notification body: template") {
		t.Fatal("template error was hidden", err)
	}
}

func TestEmailDigestCountsTheDeliveredBody(t *testing.T) {
	t.Parallel()

	const subject = "Notice"

	notifier := config.Notifier{Type: config.NotifierEmail, Template: "edge", DSN: "", From: "", To: nil, URL: ""}

	for _, extra := range []int{0, 1} {
		body := strings.Repeat("x", digestEmailBytes-len(subject)-len(withFooter(""))+extra)
		sender := New(map[string]config.Template{"edge": parsedTemplate(t, subject, body+"\n")})

		rendered, fits := sender.digestFits(notifier, catalog.Message{Event: config.NotificationChange})

		size := len(rendered.subject) + len(withFooter(rendered.body))
		if size != digestEmailBytes+extra || fits != (extra == 0) {
			t.Errorf("email of %d bytes: fits=%t, limit=%d", size, fits, digestEmailBytes)
		}
	}
}

func TestDigestChunkSearchesCompactPrefixesBeforeDetailedOnes(t *testing.T) {
	t.Parallel()

	deliveries := make([]catalog.Delivery, 5)
	for index, count := range []int{100, 100, 50, 1, 1} {
		deliveries[index].ID = int64(index + 1)
		deliveries[index].Message = catalog.Message{Event: config.NotificationChange, Count: count}
	}

	body := "{{if or .Detailed (gt .Count 251)}}" + strings.Repeat("x", digestSlackRunes+1) + "{{end}}compact"
	sender := New(map[string]config.Template{"compact-prefix": parsedTemplate(t, "Notice", body)})
	notifier := config.Notifier{
		Type:     config.NotifierSlack,
		Template: "compact-prefix",
		DSN:      "",
		From:     "",
		To:       nil,
		URL:      "",
	}

	chunk, rendered := sender.digestChunk(notifier, catalog.MergeMessages(deliveries)[0])
	if chunk.Message.Count != 251 || rendered == nil || rendered.body != "compact" {
		t.Fatal("missed the compact prefix", chunk.Message.Count)
	}
}
