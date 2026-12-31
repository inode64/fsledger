package notify

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/config"
)

const (
	partsTemplate = "parts"
	partsTail     = "tail"
	// slowWebhook outlasts the interval between two messages to one webhook.
	slowWebhook = slackMessageInterval + 300*time.Millisecond
)

// partsFixture renders an error as exactly one full Slack part followed by partsTail.
func partsFixture(t *testing.T) (map[string]config.Template, string, string) {
	t.Helper()

	head := config.NotificationError + "\n"
	first := head + strings.Repeat("a", slackPartSize-len(head)-1) + "\n"

	return map[string]config.Template{partsTemplate: parsedTemplate(t, "{{.Event}}", "{{.Reason}}")},
		first[len(head):] + partsTail, first
}

// partsWebhook records the text of every accepted post; respond may answer a request itself.
func partsWebhook(
	t *testing.T,
	respond func(writer http.ResponseWriter, request int) bool,
) (*http.Client, string, func() []string) {
	t.Helper()

	var (
		mutex    sync.Mutex
		requests int
		accepted []string
	)

	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Text string `json:"text"`
		}

		err := json.NewDecoder(request.Body).Decode(&payload)
		if err != nil {
			t.Error(err)
		}

		mutex.Lock()
		requests++
		current := requests
		mutex.Unlock()

		if respond(writer, current) {
			return
		}

		mutex.Lock()

		accepted = append(accepted, payload.Text)

		mutex.Unlock()
		writer.WriteHeader(http.StatusOK)
	}))

	// The first call to Client sets URL, so it cannot share an expression with it.
	client := server.Client()

	return client, server.URL, func() []string {
		mutex.Lock()
		defer mutex.Unlock()

		return slices.Clone(accepted)
	}
}

// partsOutbox queues one error carrying reason for the Slack destination schedulingSink.
func partsOutbox(t *testing.T, reason string, notifier config.Notifier) *catalog.Store {
	t.Helper()

	store := sinkOutbox(t, notifier)

	err := store.Announce(t.Context(), config.NotificationError, reason)
	if err != nil {
		t.Fatal(err)
	}

	return store
}

// A part that fails after earlier parts were accepted must not post those parts again, even when the
// retry runs in a restarted sender: the outbox records each accepted prefix.
func TestSlackRetryResumesAfterAcceptedParts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, retryAcceptedParts)
}

func retryAcceptedParts(t *testing.T) {
	t.Helper()

	templates, reason, first := partsFixture(t)
	ctx, cancel := context.WithCancel(t.Context())

	client, endpoint, accepted := partsWebhook(t, func(writer http.ResponseWriter, request int) bool {
		if request != 2 {
			return false
		}

		// The daemon stops while the second part is in flight, so that part is never acknowledged.
		cancel()
		writer.WriteHeader(http.StatusServiceUnavailable)

		return true
	})

	notifier := sinkNotifier(endpoint, partsTemplate)
	store := partsOutbox(t, reason, notifier)
	routing := destinations(map[string]config.Notifier{schedulingSink: notifier})

	deliver := func(attempt context.Context) error {
		sender := New(templates)
		sender.HTTP = client

		return sender.deliverPending(attempt, store, routing, slog.New(slog.DiscardHandler))
	}

	err := deliver(ctx)
	if err == nil {
		t.Fatal("interrupted delivery was acknowledged")
	}

	err = deliver(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if posted := accepted(); !slices.Equal(posted, []string{first, partsTail}) {
		t.Fatalf("posted %d parts, want the first part once and then the tail", len(posted))
	}

	stats, err := store.Stats(t.Context())
	if err != nil || stats.PendingNotifications != 0 {
		t.Fatal(stats, err)
	}
}

// Between two parts of one message the webhook stays reserved, so another message to it waits for the
// last part instead of landing in between, even when the webhook answers slowly.
func TestSlackPartsKeepTheWebhookReserved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, sendDuringParts)
}

func sendDuringParts(t *testing.T) {
	t.Helper()

	templates, reason, first := partsFixture(t)

	client, endpoint, accepted := partsWebhook(t, func(_ http.ResponseWriter, request int) bool {
		if request == 1 {
			time.Sleep(slowWebhook)
		}

		return false
	})

	sender := New(templates)
	sender.HTTP = client
	notifier := sinkNotifier(endpoint, partsTemplate)
	sent := make(chan error, 1)

	go func() {
		message := catalog.Message{Event: config.NotificationError, Reason: reason}

		_, err := sender.Send(t.Context(), notifier, message, nil)
		sent <- err
	}()

	recovery := catalog.Message{Event: config.NotificationRecovery}

	// Probe while the first post is still in flight, then during the pause before the second.
	for _, step := range []time.Duration{
		slackMessageInterval, slowWebhook - slackMessageInterval, slackMessageInterval - time.Nanosecond,
	} {
		synctest.Sleep(step)

		_, err := sender.Send(t.Context(), notifier, recovery, nil)
		if !errors.Is(err, errLocalRateLimit) {
			t.Fatalf("webhook released before the last part: %v", err)
		}
	}

	err := <-sent
	if err != nil {
		t.Fatal(err)
	}

	synctest.Sleep(slackMessageInterval)

	_, err = sender.Send(t.Context(), notifier, recovery, nil)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{first, partsTail, config.NotificationRecovery + "\n"}
	if posted := accepted(); !slices.Equal(posted, want) {
		t.Fatalf("posted %q, want both parts before the other message", headings(posted))
	}
}

// Persisting the accepted prefix can take longer than the interval between two posts.
func TestSlackRateLimitStartsAtTheLastPost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		templates, reason, first := partsFixture(t)
		client, endpoint, accepted := partsWebhook(t, func(http.ResponseWriter, int) bool { return false })
		sender := New(templates)
		sender.HTTP = client
		notifier := sinkNotifier(endpoint, partsTemplate)
		ledger := partsLedger{
			progress: catalog.Progress{},
			record: func(catalog.Progress) error {
				synctest.Sleep(2 * slackMessageInterval)

				return nil
			},
		}

		message := catalog.Message{Event: config.NotificationError, Reason: reason}

		_, err := sender.Send(t.Context(), notifier, message, &ledger)
		if err != nil {
			t.Fatal(err)
		}

		next := catalog.Message{Event: config.NotificationRecovery}

		delay, err := sender.Send(t.Context(), notifier, next, nil)
		if !errors.Is(err, errLocalRateLimit) || delay != slackMessageInterval {
			t.Fatalf("after the last part got delay %v and error %v", delay, err)
		}

		synctest.Sleep(delay)

		_, err = sender.Send(t.Context(), notifier, next, nil)
		if err != nil {
			t.Fatal(err)
		}

		want := []string{first, partsTail, config.NotificationRecovery + "\n"}
		if posted := accepted(); !slices.Equal(posted, want) {
			t.Fatalf("posted %q, want both parts and then one recovery", headings(posted))
		}
	})
}

func headings(texts []string) []string {
	const length = 8

	result := make([]string, len(texts))
	for index, text := range texts {
		result[index] = text[:min(length, len(text))]
	}

	return result
}

// A path cut in two is no longer readable or searchable evidence, so a part ends at a line boundary. Only a
// line longer than a part is cut.
func TestSlackPartsEndAtLineBoundaries(t *testing.T) {
	t.Parallel()

	line := strings.Repeat("a", 1000) + "\n"
	long := strings.Repeat("b", slackPartSize+500) + "\n"

	for _, fixture := range []struct {
		name string
		body string
		want []int
	}{
		{"lines", strings.Repeat(line, 25), []int{11 * len(line), 11 * len(line), 3 * len(line)}},
		{"exact", strings.Repeat("a", slackPartSize-1) + "\n" + line, []int{slackPartSize, len(line)}},
		{"long line", line + long + line, []int{len(line), slackPartSize, 501 + len(line)}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				client, endpoint, accepted := partsWebhook(t, func(http.ResponseWriter, int) bool { return false })
				sender := New(nil)
				sender.HTTP = client

				ledger := partsLedger{record: nil, progress: catalog.Progress{}}

				_, err := sender.slackParts(t.Context(), endpoint, fixture.body, ledger)
				if err != nil {
					t.Fatal(err)
				}

				posted := accepted()
				sizes := make([]int, 0, len(posted))

				for _, part := range posted {
					sizes = append(sizes, len(part))
				}

				if !slices.Equal(sizes, fixture.want) || strings.Join(posted, "") != fixture.body {
					t.Fatalf("part sizes %v, want %v", sizes, fixture.want)
				}
			})
		})
	}
}

// The webhook receives escaped text, but a retry resumes at an offset in the original message.
func TestSlackPartsBoundEscapedText(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		client, endpoint, accepted := partsWebhook(t, func(writer http.ResponseWriter, request int) bool {
			if request == 2 {
				writer.WriteHeader(http.StatusServiceUnavailable)

				return true
			}

			return false
		})

		const escaped = "&amp;&lt;&gt;"

		head := strings.Repeat("á", slackPartSize-len(escaped))
		prefix := head + "&<>"
		body := prefix + "&"

		var saved catalog.Progress

		ledger := partsLedger{
			progress: catalog.Progress{},
			record: func(progress catalog.Progress) error {
				saved = progress

				return nil
			},
		}
		sender := New(nil)
		sender.HTTP = client

		_, err := sender.slackParts(t.Context(), endpoint, body, ledger)
		if posted := accepted(); len(posted) == 1 && utf8.RuneCountInString(posted[0]) > slackPartSize {
			t.Fatalf("first post has %d characters, limit %d", utf8.RuneCountInString(posted[0]), slackPartSize)
		}

		if err == nil || saved.Sent != utf8.RuneCountInString(prefix) {
			t.Fatalf("want a saved prefix before the failed second post, got offset %d and %v", saved.Sent, err)
		}

		ledger.progress = saved

		_, err = sender.slackParts(t.Context(), endpoint, body, ledger)
		if err != nil {
			t.Fatal(err)
		}

		if posted := accepted(); !slices.Equal(posted, []string{head + escaped, "&amp;"}) {
			t.Fatalf("expected a full escaped part and one ampersand after retry, got %d posts", len(posted))
		}
	})
}
