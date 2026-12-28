package notify

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"os"
	"strings"

	mail "github.com/wneessen/go-mail"

	"github.com/inode64/fsledger/internal/fault"
)

// errRecipientRejected is a permanent refusal: no retry delivers the message while the address stays configured.
var errRecipientRejected = errors.New(
	"email delivery failed: the SMTP server rejected a recipient; check the addresses in to",
)

// firstPermanentReply starts the SMTP replies that a later attempt does not change (RFC 5321, section 4.2.1).
const firstPermanentReply = 500

// emailDeliveryError identifies actionable transport failures without exposing
// server responses, credentials, addresses or certificate contents in durable errors.
func emailDeliveryError(err error) error {
	if err == nil {
		return nil
	}

	var (
		hostname    x509.HostnameError
		certificate *tls.CertificateVerificationError
		network     net.Error
	)

	switch {
	case errors.As(err, &hostname):
		return fault.New("email delivery failed: TLS certificate hostname mismatch; check tls_server_name")
	case errors.As(err, &certificate):
		return fault.New("email delivery failed: TLS certificate verification failed")
	case errors.Is(err, context.Canceled):
		return fault.New("email delivery failed: operation cancelled")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return fault.New("email delivery failed: transport timeout")
	}

	refused, found := errors.AsType[*mail.SendError](err)
	if found {
		return sendingError(refused)
	}

	// Before that, the server may refuse the connection itself or the credentials.
	answer, found := errors.AsType[*textproto.Error](err)
	if found {
		return fault.New(fmt.Sprintf("email delivery failed: the SMTP server answered %d", answer.Code))
	}

	// go-mail has no typed error for a missing STARTTLS or AUTH, and its error for a missing PLAIN starts like the one
	// for AUTH. Match only these fixed messages; all other errors keep the sanitized fallback.
	const (
		missingSTARTTLS = `STARTTLS mode set to: "TLSMandatory", but target host does not support STARTTLS`
		missingAuth     = "server does not support SMTP AUTH"
	)

	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		if cause.Error() == missingSTARTTLS {
			return fault.New("email delivery failed: SMTP server does not support required STARTTLS")
		}

		if strings.HasPrefix(cause.Error(), missingAuth) {
			return fault.New("email delivery failed: SMTP server does not offer PLAIN authentication")
		}
	}

	return fault.New("email delivery failed")
}

// sendingError says which step stopped a message once connected. SendError keeps its cause as text only, so a timeout
// is known by the fixed message of the standard library. The answer of the server is left out: it may quote addresses.
func sendingError(refused *mail.SendError) error {
	code := refused.ErrorCode()

	switch {
	// The whole message is refused with one of its recipients: the others get nothing either.
	case refused.Reason == mail.ErrSMTPRcptTo && code >= firstPermanentReply:
		return errRecipientRejected
	case refused.Reason == mail.ErrSMTPRcptTo && code != 0:
		return fault.New("email delivery failed: the SMTP server refused a recipient for now")
	case code != 0:
		return fault.New(fmt.Sprintf("email delivery failed: %s: the SMTP server answered %d", refused.Reason, code))
	case strings.Contains(refused.Error(), os.ErrDeadlineExceeded.Error()):
		return fault.New("email delivery failed: transport timeout")
	}

	return fault.New("email delivery failed: " + refused.Reason.String())
}
