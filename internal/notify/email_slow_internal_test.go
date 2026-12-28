package notify

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	mail "github.com/wneessen/go-mail"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/resource"
)

// scanningRelay takes a message, scans it for a while and then answers with its verdict.
type scanningRelay struct {
	sender  string
	verdict string
	scan    time.Duration
}

// A relay may scan a message before it answers DATA. It has the message by then: giving up on the answer sends the
// same one again on every retry.
func TestEmailWaitsForARelayThatScansTheMessage(t *testing.T) {
	t.Parallel()

	err := scanningRelay{sender: relayAccepts, verdict: relayAccepts, scan: time.Minute}.send(t)
	if err != nil {
		t.Fatal("an accepted message counts as failed:", err)
	}
}

// Once connected, go-mail hides the cause of a failure from errors.As. The log still has to say what went wrong,
// without the text of the answer, which may quote addresses.
func TestEmailErrorsNameWhatStoppedTheMessage(t *testing.T) {
	t.Parallel()

	for name, testCase := range map[string]struct {
		expected string
		relay    scanningRelay
	}{
		"sender refused": {
			expected: "553", relay: scanningRelay{sender: "553 5.7.1 " + unknownAddress, verdict: relayAccepts, scan: 0},
		},
		"message refused": {
			expected: "554", relay: scanningRelay{sender: relayAccepts, verdict: "554 5.7.1 " + unknownAddress, scan: 0},
		},
		"no answer": {
			expected: "timeout",
			relay:    scanningRelay{sender: relayAccepts, verdict: relayAccepts, scan: 2 * acceptanceTimeout},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := testCase.relay.send(t)
			if err == nil || !strings.Contains(err.Error(), testCase.expected) ||
				strings.Contains(err.Error(), unknownAddress) {
				t.Fatalf("error %q does not say %q", err, testCase.expected)
			}
		})
	}
}

// send delivers one message to the relay over a connection in memory, so the scan takes no real time.
func (relay scanningRelay) send(t *testing.T) error {
	t.Helper()

	var result error

	synctest.Test(t, func(t *testing.T) {
		var serving sync.WaitGroup
		defer serving.Wait()

		near, far := net.Pipe()
		defer resource.Close(near)

		serving.Go(func() { relay.serve(far) })

		notifier := config.Notifier{
			Type: config.NotifierEmail, DSN: "smtps://relay.example.invalid", URL: "", Template: "",
			From: knownAddress, To: []string{knownAddress},
		}

		client, err := New(nil).emailClient(notifier)
		if err != nil {
			t.Fatal(err)
		}

		dial := func(context.Context, string, string) (net.Conn, error) { return near, nil }

		err = mail.WithDialContextFunc(dial)(client)
		if err != nil {
			t.Fatal(err)
		}

		message, err := addressedEmail(notifier)
		if err != nil {
			t.Fatal(err)
		}

		result = sendEmail(t.Context(), client, message)
	})

	return result
}

func (relay scanningRelay) serve(connection net.Conn) {
	defer resource.Close(connection)

	_, err := fmt.Fprint(connection, "220 fixture\r\n")
	lines := bufio.NewScanner(connection)
	content := false

	for err == nil && lines.Scan() {
		reply := relayAccepts

		switch line := lines.Text(); {
		case content && line != ".":
			continue
		case content:
			content = false
			reply = relay.verdict

			time.Sleep(relay.scan)
		case strings.HasPrefix(line, "MAIL"):
			reply = relay.sender
		case line == "DATA":
			content = true
			reply = "354 go on"
		case line == "QUIT":
			reply = "221 bye"
		}

		_, err = fmt.Fprint(connection, reply+"\r\n")
	}
}
