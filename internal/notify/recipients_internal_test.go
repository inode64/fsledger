package notify

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/resource"
)

const (
	knownAddress      = "known@example.invalid"
	unknownAddress    = "unknown@example.invalid"
	greylistedAddress = "greylisted@example.invalid"
	droppedAddress    = "dropped@example.invalid"
	strangerAddress   = "stranger@example.invalid"
	relayAccepts      = "250 ok"
)

// addressRelay is a mail server that refuses, postpones or hangs up on the addresses above.
type addressRelay struct {
	dsn      string
	offers   string
	trust    *tls.Config
	commands []string
	mutex    sync.Mutex
}

func newAddressRelay(t *testing.T) *addressRelay {
	t.Helper()

	certificates := httptest.NewTLSServer(http.NotFoundHandler())
	pool := x509.NewCertPool()
	pool.AddCert(certificates.Certificate())
	server := certificates.TLS.Clone()
	certificates.Close()

	plain, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	listener := tls.NewListener(plain, server)
	relay := &addressRelay{
		dsn: "smtps://" + plain.Addr().String(), offers: "AUTH PLAIN",
		//nolint:exhaustruct_v5 // Only trust roots and the TLS minimum differ from secure library defaults.
		trust:    &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		commands: nil, mutex: sync.Mutex{},
	}

	var sessions sync.WaitGroup

	sessions.Go(func() {
		for {
			connection, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}

			sessions.Go(func() { relay.serve(connection) })
		}
	})

	t.Cleanup(func() {
		resource.Close(listener)
		sessions.Wait()
	})

	return relay
}

func (relay *addressRelay) serve(connection net.Conn) {
	defer resource.Close(connection)

	err := connection.SetDeadline(time.Now().Add(5 * time.Second))
	if err != nil {
		return
	}

	_, err = fmt.Fprint(connection, "220 fixture\r\n")
	lines := bufio.NewScanner(connection)

	for err == nil && lines.Scan() {
		command := lines.Text()

		relay.mutex.Lock()
		relay.commands = append(relay.commands, strings.Fields(command)[0])
		relay.mutex.Unlock()

		reply := relayAccepts

		switch {
		case strings.HasPrefix(command, "EHLO"):
			reply = "250-fixture\r\n250 " + relay.offers
		case strings.HasPrefix(command, "AUTH"):
			reply = "535 5.7.8 bad credentials"
		case strings.Contains(command, unknownAddress), strings.Contains(command, strangerAddress):
			reply = "550 5.1.1 refused"
		case strings.Contains(command, greylistedAddress):
			reply = "450 4.2.0 try again later"
		case strings.Contains(command, droppedAddress):
			return
		case command == "DATA":
			reply = "354 go on"
		case command == "QUIT":
			reply = "221 bye"
		}

		_, err = fmt.Fprint(connection, reply+"\r\n")
	}
}

func (relay *addressRelay) notifier(from string, recipients ...string) config.Notifier {
	return config.Notifier{
		Type: config.NotifierEmail, DSN: relay.dsn, From: from, To: recipients, URL: "", Template: "",
	}
}

func (relay *addressRelay) sender() *Sender {
	sender := New(nil)
	sender.TLS = relay.trust

	return sender
}

// Every address is asked about, whatever the answer to the previous one, and no message begins.
func TestRefusedRecipientsAsksAboutEveryAddressWithoutSending(t *testing.T) {
	t.Parallel()

	for name, testCase := range map[string]struct {
		from       string
		recipients []string
		refused    []string
		fails      bool
	}{
		"accepted": {from: "fsledger <" + knownAddress + ">", recipients: []string{knownAddress}, refused: nil, fails: false},
		"refused among others": {
			from:       knownAddress,
			recipients: []string{unknownAddress, knownAddress, greylistedAddress},
			refused:    []string{unknownAddress + " (550)", greylistedAddress + " (450)"},
			fails:      false,
		},
		"refused sender": {
			from: strangerAddress, recipients: []string{knownAddress},
			refused: []string{strangerAddress + " (550)"}, fails: false,
		},
		"connection lost": {
			from: knownAddress, recipients: []string{unknownAddress, droppedAddress},
			refused: []string{unknownAddress + " (550)"}, fails: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			relay := newAddressRelay(t)

			refused, err := relay.sender().RefusedRecipients(
				t.Context(), relay.notifier(testCase.from, testCase.recipients...),
			)
			if (err != nil) != testCase.fails || !slices.Equal(refused, testCase.refused) {
				t.Fatalf("refused=%q error=%v", refused, err)
			}

			relay.mutex.Lock()
			defer relay.mutex.Unlock()

			if slices.Contains(relay.commands, "DATA") || !slices.Contains(relay.commands, "MAIL") {
				t.Fatalf("commands=%q", relay.commands)
			}
		})
	}
}

// Only a permanent answer about a recipient is reported as one: greylisting and a lost connection may pass.
func TestOnlyPermanentRefusalsCountAsRejected(t *testing.T) {
	t.Parallel()

	for recipient, rejected := range map[string]int64{unknownAddress: 1, greylistedAddress: 0, droppedAddress: 0} {
		t.Run(recipient, func(t *testing.T) {
			t.Parallel()

			relay := newAddressRelay(t)
			notifiers := map[string]config.Notifier{
				schedulingSink: relay.notifier(knownAddress, knownAddress, recipient),
			}
			store := partsOutbox(t, "", notifiers[schedulingSink])

			err := relay.sender().deliverPending(
				t.Context(), store, destinations(notifiers), slog.New(slog.DiscardHandler),
			)
			if err != nil {
				t.Fatal(err)
			}

			stats, err := store.Stats(t.Context())
			if err != nil || stats.PendingNotifications != 1 || stats.RejectedNotifications != rejected {
				t.Fatalf("stats=%+v error=%v; want rejected=%d", stats, err, rejected)
			}
		})
	}
}

// Wrong credentials are the usual mistake in a new notifier. The error tells them from a lost connection.
func TestRefusedCredentialsAreReportedWithTheirCode(t *testing.T) {
	t.Parallel()

	relay := newAddressRelay(t)
	notifier := relay.notifier(knownAddress, knownAddress)
	notifier.DSN = strings.Replace(relay.dsn, "://", "://user:private-password@", 1)

	_, err := relay.sender().RefusedRecipients(t.Context(), notifier)
	if err == nil || !strings.Contains(err.Error(), "535") || strings.Contains(err.Error(), "private-password") {
		t.Fatalf("error %q does not name the answer", err)
	}
}

// Some servers offer only LOGIN or XOAUTH2. No credentials work there, so the error must not look like a lost
// connection.
func TestMissingPlainAuthenticationIsReported(t *testing.T) {
	t.Parallel()

	for _, offers := range []string{"AUTH LOGIN XOAUTH2", "SIZE 1048576"} {
		relay := newAddressRelay(t)
		relay.offers = offers
		notifier := relay.notifier(knownAddress, knownAddress)
		notifier.DSN = strings.Replace(relay.dsn, "://", "://user:private-password@", 1)

		_, err := relay.sender().RefusedRecipients(t.Context(), notifier)
		if err == nil || !strings.Contains(err.Error(), "PLAIN") {
			t.Errorf("%s: error %q does not name the missing authentication", offers, err)
		}
	}
}
