package notify_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/inode64/fsledger/internal/resource"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/notify"
)

const (
	transportTemplate = "transport"
	testWebhook       = "https://example.com/secret"
)

func TestSlackTransportAndRateLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		received := make(chan string, 1)

		sender := notify.New(map[string]config.Template{
			transportTemplate: parsedTemplate(t, "Subject {{.Repository}}", "Body {{.Repository}}"),
		})
		sender.HTTP = rateLimitedWebhook(t, received)
		notifier := config.Notifier{
			Type: testSlackType, URL: testWebhook, DSN: "", From: "", To: nil, Template: transportTemplate,
		}
		message := catalog.Message{Repository: "repo", Event: testChangeEvent, Count: 1}

		delay, err := sender.Send(t.Context(), notifier, message, nil)
		if err == nil || delay != 2*time.Second || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%v %v", delay, err)
		}

		if body := <-received; body != "Subject repo\nBody repo" {
			t.Fatal(body)
		}

		synctest.Sleep(delay - time.Nanosecond)

		left, err := sender.Send(t.Context(), notifier, message, nil)
		if err == nil || left != time.Nanosecond {
			t.Fatalf("just before retry: delay %v, error %v", left, err)
		}

		// Once Retry-After expires, only cancellation can prevent the next delivery.
		synctest.Sleep(time.Nanosecond)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err = sender.Send(ctx, notifier, message, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled retry: %v", err)
		}
	})
}

func rateLimitedWebhook(t *testing.T, received chan<- string) *http.Client {
	t.Helper()

	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.TLS == nil {
			t.Error("webhook did not use TLS")
		}

		var payload struct {
			Text string `json:"text"`
		}

		err := json.NewDecoder(request.Body).Decode(&payload)
		if err != nil {
			t.Error(err)
		}

		received <- payload.Text

		writer.Header().Set("Retry-After", "2")
		writer.WriteHeader(http.StatusTooManyRequests)
	}))

	return server.Client()
}

// A body that fails after Slack has answered must not change that answer. Retrying a 2xx would send
// the message again, and a 429 still waits for Retry-After.
func TestSlackBodyReadDoesNotReplaceTheStatus(t *testing.T) {
	t.Parallel()

	t.Run("accepted", func(t *testing.T) {
		t.Parallel()

		delay, err := sendBrokenSlack(t, http.StatusOK, "")
		if err != nil || delay != 0 {
			t.Fatal(delay, err)
		}
	})

	t.Run("rate limit", func(t *testing.T) {
		t.Parallel()

		delay, err := sendBrokenSlack(t, http.StatusTooManyRequests, "2")
		if err == nil || delay != 2*time.Second || !strings.Contains(err.Error(), "rate limit") ||
			strings.Contains(err.Error(), "secret") {
			t.Fatal(delay, err)
		}
	})
}

func TestSlackRetryAfterDate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()

		for _, fixture := range []struct {
			date time.Time
			want time.Duration
		}{
			{now.Add(5 * time.Minute), 5 * time.Minute},
			{now.Add(2 * catalog.MaxDeliveryDelay), catalog.MaxDeliveryDelay},
			{now.Add(-time.Minute), time.Minute},
		} {
			after := fixture.date.Format(http.TimeFormat)

			delay, err := sendBrokenSlack(t, http.StatusTooManyRequests, after)
			if err == nil || delay != fixture.want {
				t.Errorf("Retry-After %q: delay %v, want %v, error %v", after, delay, fixture.want, err)
			}
		}
	})
}

// sendBrokenSlack promises a body and closes before it arrives, so the client read fails after the status.
func sendBrokenSlack(t *testing.T, status int, after string) (time.Duration, error) {
	t.Helper()

	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, err := io.Copy(io.Discard, request.Body)
		if err != nil {
			t.Error(err)
		}

		if after != "" {
			writer.Header().Set("Retry-After", after)
		}

		writer.Header().Set("Content-Length", "8")
		writer.WriteHeader(status)

		hijacker, ok := writer.(http.Hijacker)
		if !ok {
			t.Error("cannot close the Slack body early")

			return
		}

		conn, _, err := hijacker.Hijack()
		if err != nil {
			t.Error(err)

			return
		}

		err = conn.Close()
		if err != nil {
			t.Error(err)
		}
	}))

	sender := notify.New(map[string]config.Template{
		transportTemplate: parsedTemplate(t, "Subject {{.Repository}}", "Body {{.Repository}}"),
	})
	sender.HTTP = server.Client()

	return sender.Send(
		t.Context(),
		config.Notifier{
			Type: testSlackType, URL: testWebhook, DSN: "", From: "", To: nil, Template: transportTemplate,
		},
		catalog.Message{Repository: "repo", Event: testChangeEvent, Count: 1}, nil,
	)
}

func TestEmailImplicitTLS(t *testing.T) {
	t.Parallel()

	for _, serverName := range []string{"", "example.com", "wrong.invalid"} {
		t.Run("certificate-name="+serverName, func(t *testing.T) {
			t.Parallel()
			checkEmailImplicitTLS(t, serverName, false)
		})
	}
}

//nolint:cyclop,funlen,gocognit,gocyclo // Ordered integration fixture keeps setup, transitions and assertions together.
func checkEmailImplicitTLS(t *testing.T, serverName string, report bool) {
	t.Helper()

	certificateServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	tlsConfig := certificateServer.TLS.Clone()
	pool := x509.NewCertPool()
	pool.AddCert(certificateServer.Certificate())
	certificateServer.Close()

	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	secure := tls.NewListener(listener, tlsConfig)
	defer resource.Close(secure)

	received := make(chan string, 1)
	failure := make(chan error, 1)

	go func() {
		connection, acceptErr := secure.Accept()
		if acceptErr != nil {
			failure <- acceptErr

			return
		}
		defer resource.Close(connection)

		deadlineErr := connection.SetDeadline(time.Now().Add(5 * time.Second))
		if deadlineErr != nil {
			failure <- deadlineErr

			return
		}

		reader := bufio.NewReader(connection)

		write := func(text string) error {
			_, writeErr := fmt.Fprint(connection, text)

			return fault.Wrap("write SMTP fixture", writeErr)
		}

		writeErr := write("220 localhost SMTP\r\n")
		if writeErr != nil {
			failure <- writeErr

			return
		}

		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil {
				failure <- readErr

				return
			}

			response := "250 OK\r\n"

			switch {
			case strings.HasPrefix(line, "EHLO"):
				response = "250-localhost\r\n250 AUTH PLAIN\r\n"
			case strings.HasPrefix(line, "DATA"):
				writeErr := write("354 send data\r\n")
				if writeErr != nil {
					failure <- writeErr

					return
				}

				var body strings.Builder

				for {
					part, dataErr := reader.ReadString('\n')
					if dataErr != nil {
						failure <- dataErr

						return
					}

					if part == ".\r\n" {
						break
					}

					_, writeErr = body.WriteString(part)
					if writeErr != nil {
						failure <- writeErr

						return
					}
				}

				received <- body.String()
			case strings.HasPrefix(line, "QUIT"):
				writeErr := write("221 bye\r\n")
				if writeErr != nil {
					failure <- writeErr
				}

				return
			}

			writeErr := write(response)
			if writeErr != nil {
				failure <- writeErr

				return
			}
		}
	}()

	sender := notify.New(map[string]config.Template{
		"mail": parsedTemplate(t, "Subject {{.Repository}}", "Body {{.Repository}}"),
	})
	//nolint:exhaustruct_v5 // Only trust roots and the TLS minimum differ from secure library defaults.
	sender.TLS = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}

	notifier := config.Notifier{
		Type: "email", URL: "", Template: "mail",
		DSN:  "smtps://" + listener.Addr().String(),
		From: "sender@example.org",
		To:   []string{"receiver@example.org"},
	}

	if serverName != "" {
		notifier.DSN += "?tls_server_name=" + serverName
	}

	message := catalog.Message{Repository: "fixture", Event: testChangeEvent, Count: 1}
	if report {
		message.Event = catalog.ReportEvent
		message.ChangeID = "stable-part"
		message.Report = &catalog.ReportInfo{
			Aggregate: nil,
			ID:        "stable", Summary: "ReportTest", AIStatus: "disabled",
			Items: nil, From: 1, Until: 2, Part: 1, More: false, CoverageGap: false,
		}
	}

	_, err = sender.Send(
		t.Context(),
		notifier,
		message, nil,
	)
	if sender.TLS.ServerName != "" {
		t.Fatal("shared TLS configuration was mutated")
	}

	if serverName == "wrong.invalid" {
		if err == nil || !strings.Contains(err.Error(), "TLS certificate hostname mismatch") ||
			strings.Contains(err.Error(), serverName) {
			t.Fatal("certificate error missing or unsanitized", err)
		}

		return
	}

	if err != nil {
		t.Fatal(err)
	}

	select {
	case body := <-received:
		if report && (!strings.Contains(body, "ReportTest") || !strings.Contains(body, "@fsledger.invalid>")) {
			t.Fatal("report identity or body missing", body)
		}

		if !report && (!strings.Contains(body, "Subject: Subject fixture") || !strings.Contains(body, "Body fixture")) {
			t.Fatal(body)
		}

		assertEmailFooter(t, body)
	case err = <-failure:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("no mail received")
	}
}

func TestReportEmailImplicitTLS(t *testing.T) {
	t.Parallel()
	checkEmailImplicitTLS(t, "", true)
}
