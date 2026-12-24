package notify

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"

	mail "github.com/wneessen/go-mail"

	"github.com/inode64/fsledger/internal/buildinfo"
	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
)

const (
	// emailSlogan repeats the README tagline; a test keeps the two in step.
	emailSlogan = "Detect unexpected file changes, investigate incidents, and recover recorded versions on Linux."
	projectURL  = "https://github.com/inode64/fsledger"
)

// emailFooter is the signature every email ends with, after the "-- " delimiter mail clients recognize.
func emailFooter() string {
	return "\n-- \nFSledger | " + buildinfo.Release() + "\n" + emailSlogan + "\n" + projectURL + "\n"
}

// withFooter leaves exactly one blank line between the body, however a template ends, and the signature.
func withFooter(body string) string {
	return strings.TrimRight(body, "\n") + "\n" + emailFooter()
}

func (sender *Sender) email(ctx context.Context, notifier config.Notifier, rendered renderedNotification) error {
	client, err := sender.emailClient(notifier)
	if err != nil {
		return err
	}

	message, err := addressedEmail(notifier)
	if err != nil {
		return err
	}

	message.Subject(rendered.subject)
	message.SetBodyString(mail.TypeTextPlain, withFooter(rendered.body))

	if rendered.messageID != "" {
		message.SetMessageIDWithValue(rendered.messageID)
	}

	smtpClient, err := client.DialToSMTPClientWithContext(ctx)
	if err != nil {
		return emailDeliveryError(err)
	}

	err = client.SendWithSMTPClient(smtpClient, message)

	// The DATA reply settles delivery before QUIT; failing an accepted message
	// here would resend it with a new Message-ID on every retry.
	closeEmailSession(smtpClient, client.CloseWithSMTPClient(smtpClient))

	return emailDeliveryError(err)
}

func addressedEmail(notifier config.Notifier) (*mail.Msg, error) {
	message := mail.NewMsg()

	err := message.From(notifier.From)
	if err != nil {
		return nil, fault.New("invalid email sender")
	}

	err = message.To(notifier.To...)
	if err != nil {
		return nil, fault.New("invalid email recipients")
	}

	return message, nil
}

// closeEmailSession takes the result of QUIT: a failed one leaves the connection open.
func closeEmailSession(session io.Closer, quitErr error) {
	if quitErr != nil {
		slog.Warn("email connection close failed", "error", errors.Join(quitErr, session.Close()))
	}
}

func defaultMailPort(scheme string) int {
	const submissionPort, implicitTLSPort = 587, 465
	if scheme == config.MailSchemeSMTPS {
		return implicitTLSPort
	}

	return submissionPort
}

func (sender *Sender) emailClient(notifier config.Notifier) (*mail.Client, error) {
	endpoint, err := config.MailURL(notifier.DSN)
	if err != nil {
		return nil, err
	}

	options := []mail.Option{
		mail.WithTimeout(transportTimeout),
		mail.WithTLSPolicy(mail.TLSMandatory),
		mail.WithPort(defaultMailPort(endpoint.Scheme)),
		// Each connection carries one message and QUIT follows; a failed RSET
		// after an accepted DATA would otherwise requeue a delivered message.
		mail.WithoutRset(),
	}
	if endpoint.Scheme == config.MailSchemeSMTPS {
		options = append(options, mail.WithSSL())
	}

	if endpoint.Port() != "" {
		port, parseErr := strconv.Atoi(endpoint.Port())
		if parseErr != nil {
			return nil, fault.New("invalid email port")
		}

		options = append(options, mail.WithPort(port))
	}

	if tlsConfig := sender.mailTLS(endpoint.Query().Get("tls_server_name")); tlsConfig != nil {
		options = append(options, mail.WithTLSConfig(tlsConfig))
	}

	if endpoint.User != nil {
		password, _ := endpoint.User.Password()
		options = append(
			options,
			mail.WithSMTPAuth(mail.SMTPAuthPlain),
			mail.WithUsername(endpoint.User.Username()),
			mail.WithPassword(password),
		)
	}

	client, err := mail.NewClient(endpoint.Hostname(), options...)
	if err != nil {
		return nil, fault.New("invalid email transport options")
	}

	return client, nil
}

// mailTLS separates the dial address from the verified certificate identity for VPN relays.
func (sender *Sender) mailTLS(serverName string) *tls.Config {
	if serverName == "" {
		return sender.TLS
	}

	//nolint:exhaustruct_v5 // Preserve secure TLS defaults; only set the minimum version and verified name.
	configuration := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName}
	if sender.TLS != nil {
		configuration = sender.TLS.Clone()
		configuration.ServerName = serverName
	}

	return configuration
}
